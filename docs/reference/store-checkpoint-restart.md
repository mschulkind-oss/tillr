---
title: "Store checkpoint restart - two-beat read fencing and WAL catch-up"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: 79e3712f38245a5e6e97a40e727e5c0fcc991062
covers:
  - tools/tillr/store/read_fence.go
  - tools/tillr/store/read_counters.go
  - tools/tillr/store/checkpoint.go
  - tools/tillr/store/writequeue.go
  - tools/tillr-drain/drain/pass_observation.go
  - tools/tillr-drain/internal/storelog/wal_keeper.go
tags: [tillr, store, sqlite, wal, checkpoint, reference]
summary: "How CheckpointOwner restarts the SQLite write-ahead log under dense in-process reads using a bounded two-beat read fence, write-queue tail catch-up, checkpoint-before-CPU heartbeat ordering, and per-call-site missed-cycle attribution."
vantage:
  status-chip: true
---

# Store checkpoint restart - two-beat read fencing and WAL catch-up

**Status:** Verified 2026-12-03 against `79e3712f38245a5e6e97a40e727e5c0fcc991062`. Designer's decisions [`D-SCR1`](#D-SCR1)–[`D-SCR5`](#D-SCR5) (from an operator-filed request) are recorded in [Why it's this way](#6-why-its-this-way); the owner may overturn any of them.

A running drain loop checkpoints the SQLite store's write-ahead log (WAL) through `CheckpointOwner` (`tools/tillr/store`). When a single loop process issues dense, overlapping short reads across concurrent goroutines, SQLite's four shared WAL reader slots (`WAL_READ_LOCK(1..4)`) stay occupied across cycles and defeat `_walRestartLog`'s single non-blocking probe at `restart-write` commit. To restart the log reliably without stalling writes or heartbeats, an owner cycle pauses new in-process reads behind a bounded two-beat `readFence`, catches up concurrent in-process writes under `writeQueue` before `restart-write`, runs checkpoints ahead of process-CPU telemetry on the loop's heartbeat, and records per-call-site read attribution whenever a cycle still misses a restart.

| Component | Lives in |
| :--- | :--- |
| Process-wide per-store `readFence` and call-site attribution | `tools/tillr/store` (`readFence`, `ReadStartSite`, `OpenReadSite`) |
| SQLite connector and connection admission | `tools/tillr/store` (`countingConnector`, `countingConn`) |
| Two-beat checkpoint cycle and tail catch-up | `tools/tillr/store` (`CheckpointOwner`, `Checkpointed`, `cycle`) |
| In-process write serialization and commit counter | `tools/tillr/store` (`writeQueue`) |
| Heartbeat checkpoint-before-CPU ordering | `tools/tillr-drain/drain` (`(*Loop).keepSessionAlive`) |
| Missed-restart event payload and retry backoff | `tools/tillr-drain/internal/storelog` (`CheckpointNotRestartedFact`, `CheckpointRetryDelay`) |

**Reads with:** [Durability and checkpoints](../../tools/tillr-store/README.md#durability-and-checkpoints), [Observing remaining contention](./tillr-store-contention.md#observing-remaining-contention), and [the item-graph storage design](../design/tillr-storage.md).

---

## 1. Invariants and SQLite WAL restart conditions

Inside `modernc.org/sqlite`, `CheckpointOwner`'s `restart-write` commit executes `_walRestartLog` and resets the WAL header to frame 1 with a new salt if and only if two conditions hold at the same instant:

1. **Condition A (`nBackfill == mxFrame` at `restart-write` `BEGIN IMMEDIATE`):** `PRAGMA wal_checkpoint(PASSIVE)` copied every frame through `mxFrame` (no reader held a snapshot older than `pre-write`), and no writer committed a new frame between `PASSIVE` and `restart-write`. Otherwise `restart-write` claims `WAL_READ_LOCK(1..4)` instead of `WAL_READ_LOCK(0)` and skips `_walRestartLog`.
2. **Condition B (all four `WAL_READ_LOCK(1..4)` slots free at `restart-write` commit):** `_walLockExclusive(pWal, WAL_READ_LOCK(1), WAL_NREADER-1)` succeeds on a single non-blocking try. Any active reader bound to `WAL_READ_LOCK(1..4)` makes `_walLockExclusive` return `SQLITE_BUSY`, which `_walFrames` masks so `restart-write` appends at the tail of the WAL.

Three invariants govern how `CheckpointOwner` satisfies both conditions:

1. **Writer-latency invariant:** Bulk WAL-to-database copying and `fsync` calls never run while holding `WAL_WRITE_LOCK` or `writeQueue`.
2. **Heartbeat liveness invariant:** An in-process read that stays open indefinitely never stalls `(*Loop).keepSessionAlive` or `(*Loop).beat`.
3. **Deterministic restart under short reads:** Concurrent short in-process reads and concurrent in-process writes reliably yield `Restarted == true` without requiring an idle loop.

### What this mechanism does not cover

- **External reader processes:** `readFence` coordinates only connections inside the loop's own process. A reader in `tillr-view`, `tillr-watch`, or an ad-hoc `tillr` CLI handle can still hold `WAL_READ_LOCK(1..4)` across `restart-write`.
- **Unowned writable handle closes:** `(*Store).Close` (`checkpointIfDue`) runs without `readFence` (`cycle.fenced == false`). Only `CheckpointOwner` cycles fence in-process reads.

> [!WARNING]
> Do not replace `PASSIVE` plus `restart-write` with `PRAGMA wal_checkpoint(RESTART)` and `busy_timeout`. `PRAGMA wal_checkpoint(RESTART)` acquires `WAL_WRITE_LOCK` up front across busy-waits and disk `fsync`s, pushes the new WAL header `fsync` onto the next ordinary writer, and stalls every writer in the process if a reader stays open.

> [!WARNING]
> Do not hold `readFence` closed across bulk `PRAGMA wal_checkpoint(PASSIVE)`. Readers started after `pre-write` take snapshots at `mxFrame` or newer and never block `PASSIVE` from copying frames up to `mxFrame`, so keeping the fence closed during disk I/O stalls reads for zero benefit.

> [!WARNING]
> Never wait on `ctx.Done()` inside `holdAndDrain`. A single leaked read on any goroutine would stall `(*Loop).keepSessionAlive` until the context cancels and expire the session lease.

---

## 2. Two-beat bounded `readFence` and `writeQueue` tail catch-up

### Process-wide per-store `readFence`

`tools/tillr/store` maintains a process-wide registry of `*readFence` instances keyed by canonical store path (`canonicalStorePath`, matching `writeQueueFor` and `lockPath`). Every `*sql.DB` opened by `openSQLite` or `openStampSQLite` passes through `countingConnector` and `countingConn`:

- **Operations that wait at `readFence` when closed:**
  - Read-only transactions (`countingConn.BeginTx` with `opts.ReadOnly == true`, lease kind `"read_tx"`), released strictly after the underlying `driver.Tx` `Commit` or `Rollback` returns.
  - Top-level autocommit queries (`countingConn.QueryContext`, `countingStmt.QueryContext`, and `countingStmt.Query` when `!inTx`, lease kind `"query"`), released strictly after `countingRows.Close()` closes the underlying rows.
  - Top-level non-`BEGIN` statements on `mode=ro` connections (`countingConn.ExecContext` and `countingStmt.ExecContext` when `readOnly && !inTx`, lease kind `"query"`).
  - Fresh-handle setup (`countingConnector.Connect`, `!inTx` `countingConn.Ping`, and `!inTx` non-`BEGIN` `countingConn.Prepare` / `PrepareContext`), which acquire non-counted leases (`countStart = false`) so `_sqlite3InitOne`'s implicit `sqlite_schema` read transaction cannot hold `WAL_READ_LOCK(1..4)` across a closed fence without double-counting `read_starts`. `openStampSQLite` connections likewise participate in fencing without incrementing `startsTotal`.
- **Operations that never wait at `readFence` (self-deadlock prevention):**
  - `CheckpointOwner` internal connections (`cfg.owner == true`, so `o.writer`, `o.keeper`, and sidecar carry `fence == nil`).
  - Write transactions (`!opts.ReadOnly`, raw `BEGIN` in migrations, and any goroutine where `HoldsWrite()` is true).
  - Same-goroutine nested reads (`f.held[me] > 0`), which are admitted immediately and tracked in `f.active` so an outer read can finish instead of waiting on itself.

### Two-beat cycle and tail catch-up

An owner cycle (`cycle.steps` with `fenced == true`) shares a single per-cycle wait budget (`checkpointFenceBudget`, sub-second) across two beats:

1. **Beat 1 (`pre-write` and `pin`):** `holdAndDrain` closes `f.gate` and waits on a local timer for `f.active` to reach zero. If the timer expires, `c.FenceTimedOut` is set, open leases are sampled, and `f.reopen()` runs immediately so queued readers proceed. Otherwise, `pre-write` commits, `pin` opens on `o.keeper`, `writesBeforePassive` is read from `writeQueue.committedSeq()`, and `f.reopen()` unblocks readers.
2. **Unfenced bulk `PASSIVE`:** `PRAGMA wal_checkpoint(PASSIVE)` runs with `readFence` open and `writeQueue` free, copying frames and syncing without blocking readers or writers.
3. **Beat 2 (`writeQueue` tail catch-up and `restart-write`):** If Beat 1 did not time out and budget remains (and bulk `PASSIVE` either ran or returned busy with `LogFrames < 0`), `holdAndDrain` closes `f.gate` again up to the remaining cycle budget. The cycle then enters `writeQueueFor(path).enter` so no in-process `WriteTx` commits before `restart-write`. When `!c.Complete()` or `writeQueue.committedSeq() != writesBeforePassive`, the cycle rolls Beat 1's `pin` back, calls `repin` at the current WAL end, and runs a delta `PASSIVE` checkpoint. `restart-write` then rolls `pin` back inside `BEGIN IMMEDIATE` and commits, executing `_walRestartLog`. `defer` hooks release `writeQueue` and reopen `readFence` on every exit path.

### Heartbeat ordering

In `(*Loop).keepSessionAlive` (`tools/tillr-drain/drain`), the checkpoint check runs before the process-CPU sample. The heartbeat primes the baseline at startup and owns periodic process-CPU sampling; passes do not sample independently. Restarting the WAL first prevents `drain.process-cpu`'s `queue.changed` notification from waking the loop's wildcard notify subscriber into a pass read just as `CheckpointOwner` begins its cycle, while `tools/tillr/store` continues publishing `drain.process-cpu` and `drain.checkpoint-not-restarted` for `tillr-watch` and `tillr-view`.

---

## 3. Missed-cycle attribution (`drain.checkpoint-not-restarted`)

During an owner cycle, `readFence` captures raw `runtime.Callers` program counters on top-level admissions (`countStart == true`) and open leases. Cycles that restart the WAL (or skip for `WriterBusy` / `PinBusy`) pay zero symbolication cost. Only when `!c.Restarted && !c.WriterBusy && !c.PinBusy` does `endCycle` resolve frames via `runtime.CallersFrames` (skipping `runtime.`, `database/sql.`, and non-test `store` frames) into `store.Checkpointed` and `storelog.CheckpointNotRestartedFact`:

- **`fence_timed_out`:** `true` when `holdAndDrain` hit the cycle's `checkpointFenceBudget` with `active > 0`.
- **`read_starts_total` and `read_starts`:** Total top-level in-process reads started during the cycle and the top call sites (`ReadStartSite`: `site`, `starts`), sorted by descending `starts`.
- **`open_reads`:** In-process reads still open when a fence timed out (or at `restart-write` if none timed out, `OpenReadSite`: `site`, `kind`, `count`, `max_age_ms`), sorted by descending `max_age_ms`. Both slices are always serialized as JSON arrays (empty `[]` when empty).

Operators and watch rules read one event payload directly:

- `fence_timed_out == true` with non-empty `open_reads` names the slow or leaked in-process Go call site that outlived the fence.
- `fence_timed_out == false` with `read_starts_total == 0` and empty `open_reads` isolates an external reader process outside the loop.

---

## 4. Verification tests

- **Store-level (`tools/tillr/store`, `checkpoint_cycle_test.go`):** `TestDenseShortReadsWithConcurrentWritersRestartEveryCycle`, `TestAMissedCycleNamesTheReadsInItsWay`, plus fence timeout, nested same-goroutine read, and dense fresh `OpenRead` loop tests.
- **Loop-level (`tools/tillr-drain/drain`, `checkpoint_retry_test.go`):** `TestDenseInProcessLoopReadsDoNotPreventCheckpointRestart` (zero external handles, concurrent loop readers and writer, every cycle restarts), `TestOpenInProcessReadDoesNotStallHeartbeatOrCheckpoint` (stuck read triggers `fence_timed_out`, advances `drain_sessions.refreshed_at`, attributes `holdStuckReadForTest` and `(*Loop).withPollReader`, and restarts on the next cycle after release), and `TestCheckpointNotRestartedPayloadCarriesReadAttribution`.

---

## 5. Current values

Verified at `79e3712f38245a5e6e97a40e727e5c0fcc991062`. The prose above explains what each of these is for; this table is the only place the numbers themselves are stated.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Per-cycle fence wait budget (`checkpointFenceBudget`) | `250ms` | `tools/tillr/store/read_fence.go` |
| Missed-cycle attribution list cap (`attributionSites`) | `16` sites | `tools/tillr/store/read_fence.go` |
| Unowned close checkpoint threshold (`CheckpointFrames`) | `1000` frames | `tools/tillr/store/checkpoint.go` |
| Loop checkpoint cadence (`CheckpointInterval`) | `1m` | `tools/tillr-drain/internal/storelog/wal_keeper.go` |
| Pre-checkpoint heartbeat allowance (`CheckpointAllowance`) | `30s` | `tools/tillr-drain/internal/storelog/wal_keeper.go` |
| Missed-restart log report threshold (`LogReportFrames`) | `16384` frames | `tools/tillr-drain/internal/storelog/wal_keeper.go` |
| Session liveness grace (`SessionGrace`) | `5s` | `tools/tillr-drain/stop/explanation.go` |

---

## 6. Why it's this way

Designer's decisions [`D-SCR1`](#D-SCR1)–[`D-SCR5`](#D-SCR5) (from an operator-filed request; the owner may overturn any of them):

| ID | Ruling |
| :--- | :--- |
| <a id="D-SCR1"></a>`D-SCR1` | Use a per-canonical-path two-beat `readFence` at `countingConnector`/`countingConn` bounded by `checkpointFenceBudget`, keeping bulk `PASSIVE` unfenced; reject `PRAGMA wal_checkpoint(RESTART)` with `busy_timeout`, a continuous whole-cycle fence, and snapshot-sharing alone. |
| <a id="D-SCR2"></a>`D-SCR2` | Enter `writeQueue` in Beat 2 before `restart-write` and re-pin + run a delta `PASSIVE` whenever `!c.Complete()` or `writeQueue.committedSeq()` advanced during bulk `PASSIVE` (without `FenceTimedOut` or `Busy`). |
| <a id="D-SCR3"></a>`D-SCR3` | Run `l.checkpointIfDueUnlessStopped` ahead of `l.recordProcessCPUSync` in `(*Loop).keepSessionAlive` while keeping `drain.process-cpu` and `drain.checkpoint-not-restarted` notifications intact for `tillr-watch` and `tillr-view`. |
| <a id="D-SCR4"></a>`D-SCR4` | Capture raw `runtime.Callers` PCs during owner cycles and symbolize only on missed restarts (`!Restarted && !WriterBusy && !PinBusy`) into `fence_timed_out`, `read_starts_total`, `read_starts`, and `open_reads`. |
| <a id="D-SCR5"></a>`D-SCR5` | Verify loop behavior with `TestDenseInProcessLoopReadsDoNotPreventCheckpointRestart` and `TestOpenInProcessReadDoesNotStallHeartbeatOrCheckpoint` asserting recorded state rather than elapsed time. |

## Open owner decision: planner read transaction split

| ID | Decision | Date | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-SCR1"></a>[`OQ-SCR1`](#OQ-SCR1) | **Open owner decision.** Whether `readPassPlansWith` keeps one read transaction for the planner snapshot. A: split it into short independent reads (lanes, pending work, leases, quota, per-item waits), accepting that the planner no longer sees one consistent snapshot. B: keep one snapshot and shrink its work by measuring each read and moving heavy probes out, accepting that the 250ms fence budget may still be exceeded under drain load. | 2026-12-18 | [Section 1](#1-invariants-and-sqlite-wal-restart-conditions) | No |
