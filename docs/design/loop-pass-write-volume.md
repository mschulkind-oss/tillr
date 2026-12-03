---
title: "Own-process write bytes on drain.loop-pass and in-memory SQLite temporary storage"
status: accepted
stage: DECIDED
stage-since: 2026-11-30
created: 2026-11-30
updated: 2026-11-30
tags: [tillr, drain, store, sqlite, observability, design]
summary: "Report the loop process's own filesystem bytes written per pass as write_bytes on drain.loop-pass via Linux getrusage(RUSAGE_SELF) (ru.Oublock * 512), which accumulates live and exited threads of the loop process in sig->oublock while keeping waited-for child processes separate in sig->coublock. Because a 2026-11-30 measurement of the live ten-lane tillr-drain loop (PID 6588) showed 474,099,712 own write_bytes in 60.00 s alongside 104 unlinked /var/tmp SQLite temporary files summing to 481,437,945 peak bytes, set _pragma=temp_store(MEMORY) on both writable and read-only connections in tools/tillr/store/open.go."
next: "Build D-LPW1 through D-LPW3 across tools/tillr-drain/internal/storelog, tools/tillr-watch/internal/wire, tools/tillr/store/open.go, and tools/tillr-store/README.md (with just pack-sync), citing the recorded 2026-11-30 live-drain measurement and temporary-file decision in the commit; the owner may review and overturn D-LPW1 through D-LPW3."
depends-on:
  - ./tillr-watch.md#D-TW45
  - ./tillr-storage.md
  - ../reference/workspace-tmpfs-scratch.md
vantage:
  status-chip: true
---

# Own-process write bytes on `drain.loop-pass` and in-memory SQLite temporary storage

**Author:** Agent
**Date:** 2026-11-30
**Status:** In Review — verified at `80bd11ff698a`. [`D-LPW1`](#D-LPW1) through [`D-LPW3`](#D-LPW3) are not built yet (`rg -n 'WriteBytes|write_bytes' tools/tillr-drain/internal/storelog tools/tillr-watch/internal/wire` returns nothing; `rg -n 'temp_store' tools/tillr/store` returns nothing).
**Needs your ruling:** None — the [Decision Ledger](#decision-ledger) holds three designer's decisions ([`D-LPW1`](#D-LPW1), [`D-LPW2`](#D-LPW2), [`D-LPW3`](#D-LPW3)) answering an operator request, which the owner may overturn.
**Reads with:** [`tillr-watch.md`](./tillr-watch.md) ([`D-TW45`](./tillr-watch.md#D-TW45), the `drain.loop-pass` pass record), [`tillr-storage.md`](./tillr-storage.md) (usage faults and the SQLite store), [`workspace-tmpfs-scratch.md`](../reference/workspace-tmpfs-scratch.md) (disk versus RAM-backed scratch), [`tillr-store-contention.md`](../reference/tillr-store-contention.md), and [the store's own reference](../../tools/tillr-store/README.md).

---

<!-- vantage: block emphasis=strong tone=note -->
> **Executive summary.** Over a `60.00 s` pass window on `2026-11-30` (`18:54:17Z..18:55:17Z`), the live ten-lane `tillr-drain loop` (`PID 6588`) accrued `1,829,163,008` `write_bytes` in `/proc/6588/io` (contaminated by waited-for child subprocesses) and `474,099,712` `write_bytes` (`474.10 MB`, `~28.45 GB/h`) on the loop process's own threads, while opening `104` short-lived unlinked `/var/tmp/#<inode> (deleted)` SQLite temporary files up to `9,239,479` bytes each (`481,437,945` bytes summed peak `st_size`). Under [`D-LPW1`](#D-LPW1), `drain.loop-pass` adds `write_bytes` measured from `getrusage(RUSAGE_SELF)` (`ru.Oublock * 512` on Linux), which preserves writes from loop threads that exit mid-pass while excluding all child processes. Because SQLite temporary files account for essentially all of that `474.10 MB/min` own-process disk write volume, [`D-LPW2`](#D-LPW2) adds `_pragma=temp_store(MEMORY)` to both writable and read-only store connection strings in [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go), and [`D-LPW3`](#D-LPW3) settles single-commit delivery from an isolated lane using the live-drain measurement recorded in [§2](#2-verified-live-drain-write-volume-and-temporary-file-measurement).

---

## 1. Problem, Terms, and Why the Conflict Is Resolved in One Build

### Terms

- **Loop pass record (`drain.loop-pass`):** the per-pass telemetry event (`LoopPassKind` in [`tools/tillr-drain/internal/storelog/loop_pass.go`](../../tools/tillr-drain/internal/storelog/loop_pass.go), introduced under [`D-TW45`](./tillr-watch.md#D-TW45)) written about once a minute by `RecordLoopPass` with pass wall duration (`wall_ms`), per-phase durations (`phases_ms`), per-step completion durations (`completion_steps_ms`), and the slowest step (`slowest_step`, `slowest_step_ms`).
- **Own-process write bytes (`write_bytes`):** filesystem block-backed bytes dirtied during a pass by threads of the `tillr-drain loop` process itself (live and exited), excluding all child processes spawned by the loop (`git`, `tillr-gate`, `tillr-land`, `tillr-run`, and heavy trunk proofs).
- **SQLite temporary storage (`PRAGMA temp_store`):** where SQLite (`modernc.org/sqlite v1.61.0` in [`tools/tillr/go.mod`](../../tools/tillr/go.mod)) places transient `TEMP` tables, transient indices, `ORDER BY` / `GROUP BY` sorter spill files, and materialized CTEs or subqueries. At `0` (`DEFAULT`), SQLite creates unlinked files under `/var/tmp` (when `SQLITE_TMPDIR` and `TMPDIR` are unset); at `2` (`MEMORY`), it keeps temporary structures in process RAM.

### Why the worker's three-part definition conflict is resolved without splitting the item

A build run raised a definition conflict with three objections:

- a live drain does not emit the new `drain.loop-pass` field until after instrumentation lands and restarts;
- a lane worker may not touch `.tillr/`, the main checkout, or a running drain process ([`tillr-worker-outside-work.md`](../reference/tillr-worker-outside-work.md)); and
- the conditional `PRAGMA temp_store=MEMORY` change in [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go) depends on whether SQLite temporary files are a material share of the live drain's own writes.

All three points resolve cleanly without splitting the request or relaxing lane isolation ([`D-LPW3`](#D-LPW3)):

1. **Measuring the live drain's own write volume and SQLite temporary-file share did not require `drain.loop-pass` to carry `write_bytes` first.** On Linux, the kernel already exposes per-thread block writes in `/proc/<pid>/task/<tid>/io` (excluding waited-for children) and open unlinked temporary files in `/proc/<pid>/fd`, without opening `.tillr/state.db` or mutating any live state.
2. **That live-drain measurement has been taken and is recorded permanently in [§2](#2-verified-live-drain-write-volume-and-temporary-file-measurement).** Across one `60.00 s` interval of the live ten-lane `tillr-drain loop` on `2026-11-30`, the loop's own threads wrote `474,099,712` block bytes (`474.10 MB`), while `104` unlinked `/var/tmp` SQLite temporary files reached `481,437,945` summed peak bytes — virtually 100% of the loop process's own disk writes.
3. **The conditional branch is therefore settled (`PRAGMA temp_store=MEMORY` is enabled), and the lane worker needs zero access outside its worktree.** The worker builds [`D-LPW1`](#D-LPW1) and [`D-LPW2`](#D-LPW2), proves child exclusion and temporary-file elimination with self-contained Go tests in `tools/tillr-drain` and `tools/tillr/store`, and records the [§2](#2-verified-live-drain-write-volume-and-temporary-file-measurement) live-drain figure and resulting `PRAGMA temp_store=MEMORY` decision both in its commit message and in [`tools/tillr-store/README.md`](../../tools/tillr-store/README.md).

---

## 2. Verified Live-Drain Write Volume and Temporary-File Measurement

On `2026-11-30`, the active `tillr-drain loop` process for this repository (`PID 6588`, `--lanes 10`, `Linux 7.3.5-zen1-1-zen x86_64`, `SQLITE_TMPDIR` and `TMPDIR` unset in `/proc/6588/environ`, btrfs root filesystem) was observed read-only through `/proc/6588` across a `60.00 s` window (`2026-11-30T18:54:17Z..2026-11-30T18:55:17Z`, matching `LoopPassInterval = time.Minute` in [`tools/tillr-drain/internal/storelog/loop_pass.go`](../../tools/tillr-drain/internal/storelog/loop_pass.go)):

- **Method:** `1,056` sweeps of `/proc/6588/task/<tid>/io` at `50 ms` cadence (tracking monotonic per-TID cumulative deltas across `40` observed loop threads so threads exiting mid-window neither subtract prior writes nor drop in-window deltas) paired with `26,407` sweeps of `/proc/6588/fd` (`readlink` + `stat` on unlinked `/var/tmp/#<inode> (deleted)` descriptors) at `2 ms` cadence, alongside start/end snapshots of `/proc/6588/io`.
- **Prior cumulative process counter before the window (`1h 18m 34s` uptime):** `/proc/6588/io` already held `write_bytes = 510,247,817,216` (`510.25 GB`) because Linux folds every waited-for gate, replay, git, and proof child process into the parent's `/proc/<pid>/io`.

| Quantity measured over `60.00 s` (`2026-11-30T18:54:17Z..18:55:17Z`) | Measured value | Share / interpretation |
| --- | --- | --- |
| `/proc/6588/io` `write_bytes` delta (parent + waited-for children) | `1,829,163,008` bytes (`1,829.16 MB`) | `3.86x` the loop's own writes; `74.1%` (`1,355.06 MB`) came from reaped child processes |
| `/proc/6588/io` `wchar` delta (parent + waited-for children) | `1,545,413,226` bytes (`1,545.41 MB`) | Syscall-level bytes including pipes, logs, and child stdout/stderr |
| **Loop's own threads `write_bytes` delta (children excluded)** | **`474,099,712` bytes (`474.10 MB`)** | **`~28.45 GB/h` of host block writes from `tillr-drain` alone** |
| Loop's own threads `wchar` delta (children excluded) | `444,545,905` bytes (`444.55 MB`) | Syscall write bytes issued by `PID 6588`'s own threads |
| **Unlinked `/var/tmp/#<inode> (deleted)` SQLite temp files in `/proc/6588/fd`** | **`104` distinct files; max `9,239,479` bytes (`9.24 MB`); summed peak `st_size = 481,437,945` bytes (`481.44 MB`)** | **Material — accounts for essentially 100% of the loop's own `474.10 MB` disk write volume** |

### Why read-only queries generated those `/var/tmp` temporary files

In `modernc.org/sqlite v1.61.0` ([`tools/tillr/go.mod`](../../tools/tillr/go.mod)), `PRAGMA temp_store` defaults to `0` (`DEFAULT`, file-backed). When `SQLITE_TMPDIR` and `TMPDIR` are unset, SQLite's unix VFS creates, `unlink`s, writes, and closes temporary B-tree and sorter spill files in `/var/tmp` — **even on `mode=ro` read-only connections** (`openReadFresh` in [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go)). Even without `fsync`, writing pages to an unlinked file on a disk-backed filesystem dirties kernel page-cache buffers (`task_io_account_write`), accruing full `write_bytes` and `ru_oublock` charges (summed peak `st_size` slightly exceeds `wchar` and `write_bytes` where SQLite extends or rewrites pages within the same temporary file, while `write_bytes` slightly exceeds `wchar` due to `4,096`-byte page alignment).

Controlled verification on the same host confirmed the mechanism directly: running a single read-only `SELECT payload FROM items ORDER BY k DESC` over `1,500` rows of `4 KiB` each (`~6 MiB` table) on `file:<path>?mode=ro&_pragma=busy_timeout(5000)` (`PRAGMA temp_store = 0`) produced `12,337,152` bytes of own-process `RUSAGE_SELF` writes (`ru.Oublock * 512`), whereas appending `&_pragma=temp_store(MEMORY)` (`PRAGMA temp_store = 2`) reduced own-process `RUSAGE_SELF` writes to `0` bytes.

---

## 3. Measuring Own-Process Bytes Written on `drain.loop-pass`

This section settles [`D-LPW1`](#D-LPW1) as a designer's decision answering the operator request; the owner may overturn it.

### Why `getrusage(RUSAGE_SELF)` wins over `/proc/self/io` and `/proc/self/task/*/io`

Linux maintains process I/O counters in two places inside `signal_struct` and `task_struct`, and their aggregation rules differ sharply when child processes are reaped or when Go runtime OS threads exit (for example, threads tainted by `runtime.LockOSThread` around `os/exec` subprocess launches):

| Candidate measure | Waited-for child processes (`wait4` / `waitid`) | Loop OS threads that exit mid-pass (`__exit_signal`) | Syscall / FD cost per sample | Suitability |
| --- | --- | --- | --- | --- |
| `/proc/self/io` (`write_bytes`, `whole=1` in `fs/proc/base.c`) | **Included** (`wait_task_zombie` folds child `ioac` into `sig->ioac`) | Included (`__exit_signal` folds thread `ioac` into `sig->ioac`) | 1 file open + read | **Rejected:** counts every reaped `git` and `tillr-gate` child (`1,829.16 MB` vs `474.10 MB` on `PID 6588`) |
| `sum(/proc/self/task/*/io)` (`write_bytes`, `whole=0`) | Excluded (`sig->ioac` is omitted) | **Lost on thread exit** (exited thread's cumulative `t->ioac` disappears from the sum) | `1 + N_threads` file opens (`~40` per sample) | **Rejected:** goes negative whenever a thread exits (`-2,175,545,344` bytes observed over `65.05 s` on `PID 6588` when `39` threads exited) |
| **`syscall.Getrusage(syscall.RUSAGE_SELF, &ru)` (`ru.Oublock * 512`)** ([`D-LPW1`](#D-LPW1), chosen) | **Excluded** (`wait_task_zombie` adds child blocks into `sig->coublock`, returned only for `RUSAGE_CHILDREN`) | **Included** (`__exit_signal` adds `task_io_get_oublock(tsk)` into `sig->oublock`, summed with live threads in `k_getrusage`) | **1 syscall, 0 file descriptors** | **Chosen:** exact 512-byte kernel `write_bytes >> 9` counter for all live and exited loop threads, with zero child contamination |

In Linux `kernel/sys.c` (`k_getrusage`) and `include/linux/task_io_accounting_ops.h`, `task_io_get_oublock(t)` equals `t->ioac.write_bytes >> 9` (`write_bytes / 512`), and block-backed page writes are accounted in 4 KiB pages (`task_io_account_write`), which are exact multiples of `512` bytes (`tmpfs` mounts such as `/dev/shm` do not dirty block-backed pages and add `0` to both `write_bytes` and `ru_oublock`). Verified on this host: a `2,097,152`-byte write on a `runtime.LockOSThread()` goroutine whose OS thread exits advances `RUSAGE_SELF` (`ru.Oublock * 512`) by `2,097,152` and `RUSAGE_CHILDREN` by `0`, while a waited-for child writing `4,194,304` bytes advances `RUSAGE_SELF` by `0` and `RUSAGE_CHILDREN` by `4,194,304` (their sum matching `/proc/self/io` `write_bytes = 6,291,456` to the byte).

### `LoopPassFact` schema and `LoopPassTimer` contract (`D-LPW1`)

1. **Event field (`write_bytes`):**
   - `LoopPassFact` in [`tools/tillr-drain/internal/storelog/loop_pass.go`](../../tools/tillr-drain/internal/storelog/loop_pass.go) (re-exported through `type LoopPassFact = storelog.LoopPassFact` in [`tools/tillr-drain/drain/storelog_bridge.go`](../../tools/tillr-drain/drain/storelog_bridge.go)) and `LoopPassFact` in [`tools/tillr-watch/internal/wire/types.go`](../../tools/tillr-watch/internal/wire/types.go) add:
     ```go
     WriteBytes int64 `json:"write_bytes"`
     ```
   - `write_bytes` omits `omitempty` — matching `WallMS int64` (`` `json:"wall_ms"` ``) — so passes that perform zero block-backed writes after [`D-LPW2`](#D-LPW2) explicitly serialize `"write_bytes":0` rather than dropping the key, while historical `drain.loop-pass` rows in existing stores decode cleanly as `0`.
2. **Pass start/end sampling inside `internal/storelog`:**
   - `internal/storelog` adds platform files following `tools/tillr-drain`'s existing Linux/non-Linux split ([`watcher_linux.go`](../../tools/tillr-drain/internal/bgactors/watcher_linux.go) / [`watcher_other.go`](../../tools/tillr-drain/internal/bgactors/watcher_other.go)): on `linux`, `selfWriteBytes()` calls `syscall.Getrusage(syscall.RUSAGE_SELF, &ru)` and returns `max(0, int64(ru.Oublock)*512)` (`0` on error); on `!linux`, `selfWriteBytes()` returns `0`. Using stdlib `syscall` preserves [`tools/tillr-drain/internal/storelog/doc.go`](../../tools/tillr-drain/internal/storelog/doc.go)'s `// tillr-arch: layer=1 imports=drainmodel` header without new internal imports.
   - `LoopPassTimer` records the pass-start own-write byte reading in `NewLoopPassTimer(now func() time.Time)` (preserving `NewLoopPassTimer`'s signature and keeping an injectable byte-reader seam in `storelog` for deterministic tests), and exposes the clamped pass delta `max(0, endBytes - startBytes)` when `RecordLoopPass` finishes the pass (`0` when `p.Timer == nil`).
   - Keeping the start snapshot on `LoopPassTimer` adds **zero** fields and **zero** mutexes to `drain.Loop` (staying within `maxLoopFields = 159` and `maxLoopMutexes = 26` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)), **zero** new domain `.go` files in `tools/tillr-drain/drain/`, and **zero** lines to the 10-line bridge wrappers in [`tools/tillr-drain/drain/storelog_bridge.go`](../../tools/tillr-drain/drain/storelog_bridge.go).
3. **Compatibility with watch rules and event contracts:**
   - [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) (`drain.loop-pass`), [`drain-loop-no-pass.toml`](../../tools/tillr-watch/rules/drain-loop-no-pass.toml), and [`drain-pass-step-slow.toml`](../../tools/tillr-watch/rules/drain-pass-step-slow.toml) remain compatible without rule changes; watch expressions can also read `event.write_bytes` directly as a numeric event field.

---

## 4. In-Memory SQLite Temporary Storage in the Store Open Path

This section settles [`D-LPW2`](#D-LPW2) as a designer's decision answering the operator request; the owner may overturn it.

### Both branches of `dsn` in `tools/tillr/store/open.go` set `_pragma=temp_store(MEMORY)`

In [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go), `dsn(path string, readOnly bool, wait time.Duration) string` builds the `modernc.org/sqlite` URI for every standard `*store.Store` connection:

- **Writable handles (`readOnly == false`):** `openWritable` ([`open.go`](../../tools/tillr/store/open.go)), `openSharedWritable` ([`share.go`](../../tools/tillr/store/share.go)), and `CheckpointOwner`'s writer (`ownCheckpoints` in [`checkpoint.go`](../../tools/tillr/store/checkpoint.go)) use:
  ```text
  file:<path>?_pragma=busy_timeout(<ms>)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=wal_autocheckpoint(0)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)
  ```
- **Read-only handles (`readOnly == true`):** `openReadFresh` (`OpenRead` and `ReadWithoutCreating` in [`open.go`](../../tools/tillr/store/open.go), which append `&readonly_shm=1`, `&immutable=1`, or `&readonly_shm=0` onto `dsn(path, true, ...)`), `attachSidecar` ([`open.go`](../../tools/tillr/store/open.go)), `leaseStamp` ([`share.go`](../../tools/tillr/store/share.go)), `ApplyPlan` ([`plan.go`](../../tools/tillr/store/plan.go)), and `CheckpointOwner`'s keeper ([`checkpoint.go`](../../tools/tillr/store/checkpoint.go)) use:
  ```text
  file:<path>?mode=ro&_pragma=busy_timeout(<ms>)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)
  ```
- **Standalone connection strings:** `Recover` in [`tools/tillr/store/recover.go`](../../tools/tillr/store/recover.go) (rollback-journal recovery) and `inventoryTables` in [`tools/tillr-store/inventory.go`](../../tools/tillr-store/inventory.go) (`tillr-store inventory`) open one-shot `sql.Open("sqlite", ...)` handles outside `dsn`; including `_pragma=temp_store(MEMORY)` on them is permitted and harmless, while `dsn` in [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go) is the required contract covering every `tillr-drain` and library `*store.Store` handle.

### Safety, memory footprint, and durability invariants

- **Durability and WAL recovery are untouched:** `PRAGMA temp_store=MEMORY` governs only transient scratch structures (`TEMP` tables/indices, `ORDER BY` / `GROUP BY` sorter spills, and CTE/subquery materializations) that never survive connection close under any `temp_store` mode. Committed rows, `state.db-wal`, `synchronous=NORMAL`, `wal_autocheckpoint=0`, and `CheckpointOwner` passive/truncate checkpoints behave identically.
- **Bounded per-query RAM footprint:** On the live ten-lane `tillr-drain loop` measured in [§2](#2-verified-live-drain-write-volume-and-temporary-file-measurement), the largest single temporary file across `104` spills was `9.24 MB` (`9,239,479` bytes), and each transient buffer is freed immediately when its statement steps to completion — trading a few megabytes of short-lived heap memory for eliminating `~474 MB/min` (`~28.45 GB/h`) of `/var/tmp` block writes.
- **Store reference and pack mirror:** [`tools/tillr-store/README.md`](../../tools/tillr-store/README.md) documents `PRAGMA temp_store=MEMORY` alongside `synchronous=NORMAL` and `wal_autocheckpoint=0` together with the `2026-11-30` live-drain measurement (keeping its `> [!WARNING]` / `> **Known gaps.**` callout byte-identical as checked by `tillr-docs-check`, and syncing [`yolo-packs/tillr/files/local/share/tillr/tillr-store/README.md`](../../yolo-packs/tillr/files/local/share/tillr/tillr-store/README.md) via `just pack-sync`).

---

## 5. Verification and Commit Requirements

Under [`D-LPW1`](#D-LPW1)–[`D-LPW3`](#D-LPW3), the resumed build run verifies and records the change completely within its lane worktree:

1. **Child-process exclusion and exited-thread preservation (`tools/tillr-drain/internal/storelog`):**
   - Unit tests on `LoopPassTimer` and `RecordLoopPass` verify `write_bytes` serialization on `drain.loop-pass` (including `"write_bytes":0` when zero bytes were written and `0` when `Timer == nil`).
   - On Linux, integration tests in `tools/tillr-drain/internal/storelog` verify both guarantees:
     - spawning and `cmd.Wait()`-ing a child process that writes multi-megabyte output to a disk-backed file adds `0` to `selfWriteBytes()` (or stays strictly below the child's write size while a parent disk write is counted); and
     - writing to a disk-backed temporary file on a `runtime.LockOSThread()` goroutine that exits before the end sample is still counted in `selfWriteBytes()`.
2. **Watch wire mirror (`tools/tillr-watch`):**
   - Decode/contract tests in [`tools/tillr-watch`](../../tools/tillr-watch/contract_fixture_test.go) cover `write_bytes` on `wire.LoopPassFact` alongside existing `drain.loop-pass` fields.
3. **In-memory SQLite `temp_store` across writable and read-only handles (`tools/tillr/store`):**
   - Store open tests assert `PRAGMA temp_store` reports `2` (`MEMORY`) on both `store.Open` (writable) and `store.OpenRead` / `store.ReadWithoutCreating` (read-only) handles, and on Linux verify that a multi-megabyte `ORDER BY` query over a store handle produces `0` `/var/tmp` spill writes.
4. **Required commit message and reference documentation (`c5`, `c7`):**
   - The build commit message explicitly states how `drain.loop-pass`'s `write_bytes` measure (`syscall.Getrusage(syscall.RUSAGE_SELF, &ru)`, `ru.Oublock * 512` on Linux) excludes child processes (`wait_task_zombie` accounts reaped children into `sig->coublock` for `RUSAGE_CHILDREN`, whereas `RUSAGE_SELF` sums only live threads plus `sig->oublock` from exited threads of the loop process itself).
   - The build commit message and [`tools/tillr-store/README.md`](../../tools/tillr-store/README.md) both state the `2026-11-30` live-drain measurement from [§2](#2-verified-live-drain-write-volume-and-temporary-file-measurement) (`474,099,712` own `write_bytes` / `474.10 MB` in `60.00 s` on ten-lane `PID 6588`, with `104` unlinked `/var/tmp` SQLite temporary files up to `9,239,479` bytes and `481,437,945` bytes summed peak `st_size`) and the decision it led to (`_pragma=temp_store(MEMORY)` in `tools/tillr/store/open.go`).

---

## Decision Ledger

| ID | Decision | Date | Settled in | Built |
| --- | --- | --- | --- | --- |
| <a id="D-LPW1"></a>`D-LPW1` | **Designer's decision (from an operator request); the owner may overturn this.** `drain.loop-pass` (`storelog.LoopPassFact` in [`tools/tillr-drain/internal/storelog/loop_pass.go`](../../tools/tillr-drain/internal/storelog/loop_pass.go) and `wire.LoopPassFact` in [`tools/tillr-watch/internal/wire/types.go`](../../tools/tillr-watch/internal/wire/types.go)) adds `WriteBytes int64` (`` `json:"write_bytes"` ``, always serialized), computed from start/end snapshots on `LoopPassTimer` (`max(0, end - start)`). On Linux, the counter reads `syscall.Getrusage(syscall.RUSAGE_SELF, &ru)` (`max(0, int64(ru.Oublock)*512)`), which includes live and exited threads of the loop process (`sig->oublock`) while excluding all child processes (`sig->coublock`, `RUSAGE_CHILDREN`); non-Linux builds stub the counter to `0`. | 2026-11-30 | [§3](#3-measuring-own-process-bytes-written-on-drainloop-pass) | No |
| <a id="D-LPW2"></a>`D-LPW2` | **Designer's decision (from an operator request); the owner may overturn this.** Because the `2026-11-30` live-drain measurement in [§2](#2-verified-live-drain-write-volume-and-temporary-file-measurement) (`474,099,712` own `write_bytes` in `60.00 s` on ten-lane `PID 6588`, alongside `104` unlinked `/var/tmp` SQLite temporary files up to `9,239,479` bytes and `481,437,945` bytes summed peak `st_size`) proves SQLite temporary files account for essentially all of the loop process's own disk writes, `dsn` in [`tools/tillr/store/open.go`](../../tools/tillr/store/open.go) appends `&_pragma=temp_store(MEMORY)` (`PRAGMA temp_store = 2`) on both its writable and `readOnly` (`mode=ro`) branches, documented with the measurement in [`tools/tillr-store/README.md`](../../tools/tillr-store/README.md) (synced via `just pack-sync`). | 2026-11-30 | [§2](#2-verified-live-drain-write-volume-and-temporary-file-measurement), [§4](#4-in-memory-sqlite-temporary-storage-in-the-store-open-path) | No |
| <a id="D-LPW3"></a>`D-LPW3` | **Designer's decision (from an operator request); the owner may overturn this.** The item ships as a single self-contained build commit without lane access to `.tillr/`, the main checkout, or a live drain process: [§2](#2-verified-live-drain-write-volume-and-temporary-file-measurement) supplies the verified `2026-11-30` live-drain measurement, and the resumed build commit implements [`D-LPW1`](#D-LPW1) and [`D-LPW2`](#D-LPW2), proves child exclusion and `PRAGMA temp_store=MEMORY` in Go tests, and states both the child-excluding mechanism and the `2026-11-30` live-drain measurement and temporary-file decision in its commit message and [`tools/tillr-store/README.md`](../../tools/tillr-store/README.md). | 2026-11-30 | [§1](#1-problem-terms-and-why-the-conflict-is-resolved-in-one-build), [§5](#5-verification-and-commit-requirements) | No |
