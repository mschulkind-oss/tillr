---
title: "Release unleased ghost PendingWork pool berths, extend workers reclaim, and diagnose WAL checkpoint fence readers"
status: accepted
stage: DECIDED
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - drain
  - planner
  - pool-caps
  - workers-reclaim
  - wal
  - checkpoint
  - design
summary: "Closes verified unleased PendingWork ghost-berth gaps in CollectActiveAgentPools and CollectActiveExpressAgents (a tree-supported reproduction mechanism for 4/5 lanes leased alongside ordinary pool cap 5/5 when the external run's store row is unavailable), extends tillr-drain workers reclaim to safely retire unleased or non-running ghost PendingWork berths without signaling live lanes, and records the verified code-level WAL checkpoint fence timeout diagnosis for observeSlotIdle, readPassPlansStore, GatherDeadOrphanedRuns, and withPollReaderMode."
depends-on:
  - ./drain-quota-burn-and-scope-controls.md
  - ./tillr-fallback-inventory.md
  - ../reference/store-checkpoint-restart.md
  - ../reference/tillr-request-amendment.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Release unleased ghost `PendingWork` pool berths, extend `workers reclaim`, and diagnose WAL checkpoint fence readers

**Status:** 2026-12-22. Decided; not built (verified on `3537bed9b836829a43a22f16795490721fc858ee`). Decisions [`D-GUB1`](#D-GUB1)–[`D-GUB3`](#D-GUB3) in the [Decision Ledger](#5-decision-ledger) are the designer's decisions, written from an operator-filed request to answer a worker definition conflict; they are not owner rulings, and the owner may overturn any of them.

> **In short.** On `3537bed9b836`, leased dead-PID runs with a recorded `runner_start` already release their pool berth in `runHoldsNoPoolBerth` (`5e02f1940a38`), and `procguard.Workers` already judges liveness by `LiveRunWorkerPIDs` (`TILLR_RUN_ID` + `TILLR_LOOP_STORE` environment scan) rather than raw PID existence. Because the external reporter's live `.tillr/state.db` row for `run-item-design-design-vpc-optimization-delivery-order-a3-n3` is unavailable in this tree, static inspection cannot prove which exact branch that specific run entered; however, the **unleased `PendingWork` loop** in `CollectActiveAgentPools` and `CollectActiveExpressAgents` is a verified, tree-supported reproduction mechanism consistent with `4/5 lanes leased` alongside `agent-limit: ordinary pool cap 5/5`, because it skips `ReadHeldReadyItemIDs` on non-ready unleased handoffs, skips `conditionhold.Load` across all unleased work, and skips terminal/liveness and pause checks on single-node `work.Ready` entries. [`D-GUB1`](#D-GUB1) closes those unleased `PendingWork` gaps in both ordinary and express pools while preserving `runHoldsNoPoolBerth`'s conservative leased-worker guard ([`OQ-QB3`](./drain-quota-burn-and-scope-controls.md#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up), [`D-FB1`](./tillr-fallback-inventory.md#D-FB1)). [`D-GUB2`](#D-GUB2) extends `tillr-drain workers reclaim <run-id>` (`drain.ReclaimGhostWorker`) so operators can safely retire unleased or non-running ghost `PendingWork` berths without signaling or killing any live lane. [`D-GUB3`](#D-GUB3) delivers the design-seat diagnosis of the four named WAL checkpoint readers without duplicating WAL code work.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), standing owner ruling [`OQ-QB3`](./drain-quota-burn-and-scope-controls.md#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up) (*"Every running agent holds a counted slot"*; never drop a potentially live worker from concurrency counts) and designer decision [`D-FB1`](./tillr-fallback-inventory.md#D-FB1) (no silent fallbacks) prune dropping identity-unknown leased PIDs, and standard engineering settles every remaining detail below.

**Reads with:**
- [Drain quota-burn and scope controls](./drain-quota-burn-and-scope-controls.md#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up) ([`OQ-QB3`](./drain-quota-burn-and-scope-controls.md#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up))
- [Dead-PID finished workflow settlement](./dead-pid-finished-workflow-settlement.md) (`D-DPF1`–`D-DPF5`)
- [Store checkpoint restart reference](../reference/store-checkpoint-restart.md) (`D-SCR1`–`D-SCR5`, [`OQ-SCR1`](../reference/store-checkpoint-restart.md#OQ-SCR1))
- [Request amendment reference](../reference/tillr-request-amendment.md) (`P1`, `P3`, `P6`, `F1`–`F7`)

---

## 1. Diagnosis on `3537bed9b836`

Checked directly against the repository at `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22):

1. **Why the build worker's leased-lane reproduction passed unmodified:**
   - In [`tools/tillr-drain/internal/planner/running_agents.go`](../../tools/tillr-drain/internal/planner/running_agents.go), `runHoldsNoPoolBerth` (updated in `5e02f1940a38`) already frees a leased lane whose `runs` row is `running`, has a dead `runner_pid` + non-empty `runner_start`, is not condition-parked, and is absent from `liveRuns` in the same loop domain.
   - `runHoldsNoPoolBerth` deliberately keeps a leased berth when `liveRuns == nil`, when `runner_pid > 0` exists without `runner_start` (`pidExists(int(runnerPID))`), or when a PID-less row is still within `procguard.NoPIDSpawnGrace`. Keeping a leased berth when liveness is unknown enforces [`OQ-QB3`](./drain-quota-burn-and-scope-controls.md#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up) and [`D-FB1`](./tillr-fallback-inventory.md#D-FB1).
   - Moreover, a leased-lane ghost produces `5/5 lanes leased`, not the reported `4/5 lanes leased` with `ordinary pool cap 5/5`.

2. **Tree-supported mechanism for `4/5 lanes leased` alongside `agent-limit: ordinary pool cap 5/5` (`waiting_on` naming a stale `item-design-*` run):**
   - `CollectActiveAgentPools` and `CollectActiveExpressAgents` in [`tools/tillr-drain/internal/planner/running_agents.go`](../../tools/tillr-drain/internal/planner/running_agents.go) have two loops: first over active `lanes WHERE state = 'leased'`, then over reconstructed `works` (`PendingWork`) to preserve berths for unleased workflows handing off between nodes or settling in an item directory.
   - When an item-directory run (such as an `item-design-*` run) exits and releases its lane lease, `lanes` shows `4/5` leased while the second loop over `works` can still insert `WorkRunID(work)` (or `node.RunRequest.RunID`) into `active`, surfacing that stale run ID in `ActiveOrdinaryAgentSummary` (`DeferredBy` -> `waiting_on` in `why.go`).
   - Without the external store row (item 4 below), static code cannot prove that `run-item-design-design-vpc-optimization-delivery-order-a3-n3` entered one of these branches rather than another reservation path (such as a read-only group or document desk), but three verified gaps in the unleased `works` loop of **both** `CollectActiveAgentPools` and `CollectActiveExpressAgents` directly reproduce an unleased, workerless run holding a pool berth:
     1. **Unleased non-ready `works` never check `ReadHeldReadyItemIDs`:** `readyItemIDs` is gathered only for `work.Ready == true`, and `heldReadyItems[itemID]` is checked only inside `if work.Ready`. When `!work.Ready && !leasedLanes[lane]` and `WorkCurrentNodeHandedOff(r, work)` is true (any `run.StateExited` record not rejected by `endedWithoutHandoff`), an unleased item-directory run still occupies a berth even if the item is `blocked` (on `owner`, `design` with open `question_waits` via `item.ReadQuestionWaits`, or any non-design waiter), below the active milestone cutoff (`BelowMilestoneCutoffIDs`), held by `drainmodel.ReasonIntakeSourcePaused`, or blocked by an unfinished `item.EdgeKindBlockedBy` edge (prior fixes `989a99b22931`, `99b8cc2cc282`, and `77aa4a77` extended `ReadHeldReadyItemIDs`, which only runs on `work.Ready`).
     2. **Unleased `works` never check `conditionhold.Load`:** `runItemConditionParked` runs only inside `runHoldsNoPoolBerth` on leased lanes. An unleased `work.Ready` or handed-off `PendingWork` whose item is parked on an active condition wait still holds an ordinary or express pool berth.
     3. **Single-node `work.Ready` skips terminal-record, berth-liveness, and pause checks:** Inside `if work.Ready`, `runhistory.TerminalRecord(r, node.RunRequest.RunID)` is checked only when `len(nodes) > 1`, and neither `pausedPendingWorkFn(r, work)` nor `runHoldsNoPoolBerth(r, at, node.RunRequest.RunID, work, liveRuns)` is checked. A single-node `work.Ready` whose `RunID` already has a terminal `runs` row or provably dead runner, or whose work is paused, keeps holding a pool berth.

3. **Where `tillr-drain workers reclaim <run-id>` already works and where it refuses unleased/non-running ghost berths (correcting the conflict brief):**
   - `procguard.Workers` ([`tools/tillr-drain/internal/procguard/workers.go`](../../tools/tillr-drain/internal/procguard/workers.go)) sets `Worker.Alive` from `procguard.LiveRunWorkerPIDs(storePath)` (processes carrying `TILLR_RUN_ID=<runID>` and `TILLR_LOOP_STORE=<resolved storePath>`) and `presence.ForeignRunLive` for foreign-domain owners; it does **not** use `pidExists(runner_pid)`. Thus `drain.ReclaimGhostWorker` ([`tools/tillr-drain/drain/worker_gate.go`](../../tools/tillr-drain/drain/worker_gate.go)) already reclaims a leased running row whose recorded PID was recycled or lacked `runner_start` when no live process matches `TILLR_RUN_ID` + `TILLR_LOOP_STORE`.
   - What `ReclaimGhostWorker` actually refuses today is an **unleased** or **non-running** ghost berth: `Workers()` enumerates only `lanes WHERE state = 'leased'` and unsettled `read_only_runs`, so an unleased `PendingWork` reservation fails with `"workers reclaim <run>: run is not a leased worker"`, and a leased lane whose `runs` row is already terminal or missing fails with `"workers reclaim <run>: run is not marked running"`.

4. **External store facts outside the tree (`F2`):**
   - The reporter's live `.tillr/state.db` row for `run-item-design-design-vpc-optimization-delivery-order-a3-n3` (from `project:forms-auto-qa/agent`), prior item ID `item-request-6ff91c7e81`, and `item-request-784e090fc3` are absent from this repository's git history and tracked files (verified with `git show` and `git log --all --grep` returning zero matches on `3537bed9b836`). Build workers are denied `.tillr/` and reproduce the defect from the verified code paths above.

---

## 2. Unleased `PendingWork` pool-cap accounting (`D-GUB1`)

In [`tools/tillr-drain/internal/planner/running_agents.go`](../../tools/tillr-drain/internal/planner/running_agents.go), apply the following uniform exclusions to the second (`works`) loop of **both** `CollectActiveAgentPools` and `CollectActiveExpressAgents`:

1. **Extend held-item filtering to all unleased `works`:**
   - Collect `unleasedItemIDs` across every candidate `work` in `works` where `lane := work.Decision.LaneID; lane != "" && !leasedLanes[lane]` (not only `work.Ready == true`), skipping already-excluded `Done`, `LaneReleased`, `LaneBusyByOther`, `settledItems`, and opposite-pool entries.
   - Pass `unleasedItemIDs` to `ReadHeldReadyItemIDs(r, unleasedItemIDs)` (keeping its existing semantics: active milestone cutoff, `blocked` with non-`"design"` waiter, `blocked` with `"design"` waiter and open `question_waits`, latest `intake-source-paused` dispatch hold, and unfinished `blocked_by` edges).
   - Skip any unleased `work` (`!leasedLanes[lane]`) whose `itemID` is in the resulting held set — covering `work.Ready`, non-ready workflow continuation/settlement, and ordinary implicit-workflow (`work.Decision.Workflow == nil`) settlement.
   - Preserve the existing `design`-waiter carve-out inside `ReadHeldReadyItemIDs`: a `blocked` item waiting on `"design"` with **zero** open `question_waits` remains unheld so the design seat dispatches normally.

2. **Exclude condition-parked items from all unleased `works`:**
   - Load active condition holds once per call via `conditionhold.Load(r)` when at least one unleased `work` is under consideration (or reuse the map across the loop) and skip any unleased `work` with `len(waits[itemID]) > 0`.

3. **Close single-node `work.Ready` ghost berths without disturbing fresh continuations:**
   - Inside `if work.Ready` (for both ordinary and express pools):
     - When `pausedPendingWorkFn != nil`, skip the work if `pausedPendingWorkFn(r, work)` returns `true`.
     - For every `node` in `ParallelNodes(work.Decision)` with a non-nil `node.RunRequest` and `!IsCommandDecision(node)`, check `runhistory.TerminalRecord(r, node.RunRequest.RunID)` regardless of whether `len(nodes) == 1` or `len(nodes) > 1`; if `rec != nil`, skip `node`.
     - Also call `runHoldsNoPoolBerth(r, at, node.RunRequest.RunID, work, liveRuns)`; if it returns `true`, skip `node`. Because `runHoldsNoPoolBerth` returns `(false, nil)` on `sql.ErrNoRows`, a fresh `work.Ready` whose next-node `RunID` has not yet created a `runs` row keeps its continuation berth intact, while a stale `work.Ready` whose `runs` row already ended or lost its worker frees the berth.

4. **Preserve `runHoldsNoPoolBerth`'s leased-lane safety rule:**
   - Do **not** weaken `runHoldsNoPoolBerth` to drop a leased running row whose `runner_pid > 0` exists without `runner_start` or when `liveRuns == nil`. That conservative guard enforces [`OQ-QB3`](./drain-quota-burn-and-scope-controls.md#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up) and [`D-FB1`](./tillr-fallback-inventory.md#D-FB1).

5. **Regression tests required in the build commit:**
   - Ordinary pool (`CollectActiveAgentPools`) and express pool (`CollectActiveExpressAgents`) unit tests in `tools/tillr-drain/internal/planner/running_agents_test.go` covering:
     - An unleased item-directory `item-design-*` run whose worker exited (`StateExited`, releasing its lane lease so leased lanes are `4/5`) while the item is held (e.g., `blocked` on `owner`, `blocked` on `design` with open `question_waits`, or `blocked_by` / milestone cutoff) does **not** count toward ordinary or express pool caps.
     - An unleased `PendingWork` (both `work.Ready` and non-ready handoff) whose item is condition-parked (`conditionhold`) does **not** count toward ordinary or express pool caps.
     - A single-node `work.Ready` whose `RunRequest.RunID` already has a terminal record (or dead `runs` row under `runHoldsNoPoolBerth`) or is paused does **not** count, whereas a fresh unheld `work.Ready` with no `runs` row yet **does** keep its continuation berth.

---

## 3. Extending `tillr-drain workers reclaim <run-id>` for unleased and non-running ghost berths (`D-GUB2`)

Keep `tillr-drain workers reclaim <run-id>` ([`tools/tillr-drain/workers.go`](../../tools/tillr-drain/workers.go), `drain.ReclaimGhostWorker` in [`tools/tillr-drain/drain/worker_gate.go`](../../tools/tillr-drain/drain/worker_gate.go)) as the single safe operator CLI path — adding no `--force` bypass over proven live workers and never signaling or killing any process:

1. **Liveness safety gate first (zero signals, zero kills):**
   - Scan `procguard.LiveRunWorkerPIDs(storePath)` (and check `presence.ForeignRunLive` when the target `PendingWork` or worker is owned by another domain).
   - If `runID` has a live process (or live foreign-domain proof), refuse immediately with `"workers reclaim <run>: worker is still live; no changes made"` and perform zero store writes.

2. **Path A — Leased worker with `runs.state = 'running'` (existing behavior, preserved):**
   - When `runID` appears in `procguard.Workers` and has a `runs` row with `state = 'running'`, keep the existing `procguard.NoPIDSpawnGrace` guard for PID-less rows and reap via `selfheal.ReapDeadOrphanedRunsTx`.

3. **Path B — Unleased or non-running ghost `PendingWork` / stale-lease berth (new):**
   - When Path A does not apply (either `runID` is absent from `Workers` because its lane is unleased, or its `runs` row is already terminal or missing), inspect `readPendingHistory(r)` in `ReadTx` for any non-`Done` `PendingWork` matching `runID` (via `byRun[runID]`, `WorkRunID(work) == runID`, or any `ParallelNodes(work.Decision)` member whose `RunRequest.RunID == runID`), and also check whether `worker != nil` (stale lease whose `runs` row is not `running`).
   - If neither a matching active `PendingWork` nor a stale leased worker exists, refuse with a clear usage error (`"workers reclaim <run>: run is not an active worker or ghost berth"`).
   - If a matching `PendingWork` has parallel nodes and **any** sibling parallel node is live in `livePIDs`, refuse with `"workers reclaim <run>: parallel sibling worker is still live; no changes made"` so reclaiming never interferes with a live lane.
   - In one `WriteTx`, re-verify the run is still unretired (returning `reclaimed = false` if another writer already retired or replaced it), leave any existing terminal `runs` row untouched, release any stale lane lease strictly matching `lanes.run_id = runID` (never touching any lane leased to a different run), and record:
     - `runhistory.ExaminationDoneKind` (`"drain.examined"` in `tools/tillr-drain/internal/runhistory/pending.go`, object type `"run"`, object ID matching a key that resolves in `byRun` — `runID` when `byRun[runID] != nil`, otherwise `WorkRunID(work)`) so `readPendingHistory` (`tools/tillr-drain/internal/planner/pass.go` and `pending_cache.go`) marks `work.Done = true` and `CollectActiveAgentPools` / `CollectActiveExpressAgents` immediately drop the berth; and
     - `runhistory.LaneReleasedKind` (`"drain.lane-released"`, `laneReleased{LaneID: laneID, Cause: laneReleaseReap}`) when `laneID != ""` so lane-release history stays consistent with reap provenance.

4. **CLI help and verification tests:**
   - Ensure `reclaimWorkerFace` help text in [`tools/tillr-drain/workers.go`](../../tools/tillr-drain/workers.go) (and `tools/tillr-drain/README.md` if it lists `workers` subcommands) states that `tillr-drain workers reclaim <run-id>` safely retires both dead leased workers and unleased/non-running ghost pool berths without signaling live lanes.
   - Add tests in `tools/tillr-drain/workers_test.go` (or `drain/worker_gate_test.go`) proving:
     - Reclaiming an unleased ghost `PendingWork` berth clears it from `CollectActiveAgentPools` / `CollectActiveExpressAgents` while leaving live leased lanes untouched.
     - Reclaiming a leased lane whose `runs` row is already terminal releases the stale lease and retires the berth without mutating the terminal `runs` row.
     - Reclaiming a run whose OS process is live (or whose parallel sibling is live) is refused with zero store changes and zero signals.

---

## 4. WAL checkpoint fence timeout diagnosis (Req 3, `D-GUB3`)

Requirement 3 asks to *"Diagnose why the WAL checkpoint fence times out under these readers; link to item-request-784e090fc3 (planning ReadTx) rather than duplicating it."* That diagnosis belongs to the `design` seat (`F1` `share_seat: "design"` in `amendment-statement.json`) and is recorded here so the `build` worker does not duplicate WAL code work or touch denied `.tillr/` state.

### 4.1 Verified checkpoint fence mechanics on `3537bed9b836`

- `CheckpointOwner` (`cycle.steps` in [`tools/tillr/store/checkpoint.go`](../../tools/tillr/store/checkpoint.go)) runs two `readFence.holdAndDrain` beats (`tools/tillr/store/read_fence.go`) sharing `checkpointFenceBudget` (`5s` on `3537bed9b836` since `7195e5ca10fa`; older rolled binaries before `7195e5ca10fa` used `250ms`, which is still the stale value printed in Section 5 of [the store checkpoint restart reference](../reference/store-checkpoint-restart.md#5-current-values)).
- If any in-process `ReadTx` stays open past the remaining `checkpointFenceBudget`, `holdAndDrain` sets `c.FenceTimedOut = true`, samples `open_reads`, and immediately reopens read admission so heartbeats stay live. Without quiescence at `restart-write`, `_walRestartLog` cannot acquire `WAL_READ_LOCK(1..4)`, so the WAL never resets to frame 1.
- Separately, `storelog.ReadWALFenced` ([`tools/tillr-drain/internal/storelog/wal_keeper.go`](../../tools/tillr-drain/internal/storelog/wal_keeper.go), `WALReadFenceWait = 5s`) blocks new planner-fenced readers behind a pending or active checkpoint.

### 4.2 Why the four named readers trigger `fence_timed_out=true` and ~217% loop CPU

| Reader | Location | Verified behavior on `3537bed9b836` | Why it blocks WAL restart under load |
| :--- | :--- | :--- | :--- |
| `readPassPlansStore` | [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) | Refactored in `65c6e958ac32` to pass a per-callback short `ReadTx` wrapped in `storelog.ReadWALFenced`; `readPassPlansWith` closes its initial `ReadTx` before `liveRunProcessIDs` and question-source selection. | Still runs full-history folds (`readPendingHistory`) inside individual callbacks; over an uncheckpointed ~159 MB / 10,136-frame WAL, SQLite WAL-index and frame scans stretch fold latency toward or past `checkpointFenceBudget` (especially on pre-`7195e5ca10fa` `250ms` rolled binaries). The broader single-snapshot vs split-read trade-off remains open in [`OQ-SCR1`](../reference/store-checkpoint-restart.md#OQ-SCR1). |
| `observeSlotIdle` | [`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go) | Opens a fresh `store.OpenRead` after each pass and holds one `ReadTx` across `readPendingHistory`, `readExpressByID`, and `collectActiveOrdinaryAgents` **without** `storelog.ReadWALFenced`. | Duplicates the full pending-history fold right after every pass without yielding to the planner WAL fence, directly competing with `readFence` Beats 1 and 2. |
| `GatherDeadOrphanedRuns` | [`tools/tillr-drain/internal/selfheal/orphan_reap.go`](../../tools/tillr-drain/internal/selfheal/orphan_reap.go) | Runs `/proc` discovery after `ReadTx`, but holds one `ReadTx` across the `runs WHERE state = 'running'` scan, `host.ReadPendingViews(r)` (another pending-history fold), `procguard.LeasesWithNoExpiry(r)`, per-row `events` lookups, and `procguard.DispatchSessionEnded`, **without** `storelog.ReadWALFenced`. | Scales with running-row and event history inside one unfenced `ReadTx`, holding a WAL reader slot across the checkpoint drain window. |
| `withPollReaderMode` | [`tools/tillr-drain/drain/restart_work.go`](../../tools/tillr-drain/drain/restart_work.go) | Persistent `*store.Store` handle with callback-scoped `ReadTx` (not a persistent SQLite transaction), holding `pollReaderMu.RLock` across each callback at a 50 ms poll cadence **without** `storelog.ReadWALFenced`. | Cache-miss callbacks and concurrent poll goroutines create dense overlapping reads across an uncheckpointed WAL. |

**Positive-feedback loop:** Once any reader outlives `checkpointFenceBudget`, `fence_timed_out=true` aborts quiescence and leaves the WAL uncheckpointed; each subsequent uncheckpointed cycle appends more frames (reaching ~159 MB / 10,136 frames across 30+ cycles), making every full-history fold in `observeSlotIdle`, `readPassPlansStore`, `GatherDeadOrphanedRuns`, and `withPollReaderMode` scan more WAL frames and burn continuous CPU (~217%), which in turn guarantees the next fence beat times out too.

### 4.3 Scope boundary and operator link to `item-request-784e090fc3`

- **No duplicate WAL code change:** Per Requirement 3 (*"link to item-request-784e090fc3 (planning ReadTx) rather than duplicating it"*) and [`P3`](../reference/tillr-request-amendment.md#11-standing-principles), this item makes no changes to `tools/tillr/store`, `observeSlotIdle`, `readPassPlansStore`, `GatherDeadOrphanedRuns`, or `withPollReaderMode`.
- **Operator/whale follow-up:** `item-request-784e090fc3` is not present in this repository's tracked files or git history and belongs to the live store (`.tillr/` is denied to workers). The whale/operator should attach this diagnosis to `item-request-784e090fc3` (noting specifically: verify the reporter is running a rolled binary containing `7195e5ca10fa` and `65c6e958ac32`, and consider wrapping `observeSlotIdle` and `GatherDeadOrphanedRuns` in `storelog.ReadWALFenced` / eliminating `observeSlotIdle`'s redundant `readPendingHistory` fold under `item-request-784e090fc3` and [`OQ-SCR1`](../reference/store-checkpoint-restart.md#OQ-SCR1)).

---

## 5. Decision Ledger

All `D-GUB*` rows below are **designer decisions** (from an operator-filed request); none is an owner ruling, and the owner may overturn any of them.

| ID | Decision (designer; owner may overturn) | Date | Section | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-GUB1"></a>`D-GUB1` | Close unleased `PendingWork` ghost-berth gaps uniformly in `CollectActiveAgentPools` and `CollectActiveExpressAgents`: apply `ReadHeldReadyItemIDs` and `conditionhold.Load` to all unleased `works` (ready and non-ready), and gate `work.Ready` (including single-node stages) on `pausedPendingWorkFn`, `runhistory.TerminalRecord`, and `runHoldsNoPoolBerth`, while preserving `runHoldsNoPoolBerth`'s conservative leased-lane guard for unknown liveness / PID-without-`runner_start` ([`OQ-QB3`](./drain-quota-burn-and-scope-controls.md#4-control-2-truthful-concurrency-accounting-and-reopen-ramp-up), [`D-FB1`](./tillr-fallback-inventory.md#D-FB1)). | 2026-12-22 | [Section 2](#2-unleased-pendingwork-pool-cap-accounting-d-gub1) | No |
| <a id="D-GUB2"></a>`D-GUB2` | Extend `tillr-drain workers reclaim <run-id>` (`drain.ReclaimGhostWorker`) so that after verifying no live process (`procguard.LiveRunWorkerPIDs` / `presence.ForeignRunLive`) backs the run or any parallel sibling, it also safely retires unleased or non-running ghost `PendingWork` berths (and stale leases whose `runs` row is already terminal/missing) in one `WriteTx` via `runhistory.ExaminationDoneKind` (`"drain.examined"`, keyed so `*e.ObjectID` resolves in `byRun`) and `runhistory.LaneReleasedKind` (`"drain.lane-released"`, `cause: "reap"`) without touching terminal `runs` rows or signaling any live lane. | 2026-12-22 | [Section 3](#3-extending-tillr-drain-workers-reclaim-run-id-for-unleased-and-non-running-ghost-berths-d-gub2) | No |
| <a id="D-GUB3"></a>`D-GUB3` | Deliver Requirement 3's WAL checkpoint fence diagnosis on the `design` seat in [Section 4](#4-wal-checkpoint-fence-timeout-diagnosis-req-3-d-gub3) (`F1` `share_seat: "design"`), make no duplicate WAL code changes in this item, and route live-store linking to `item-request-784e090fc3` to the operator/whale (`F1`/`F2`). | 2026-12-22 | [Section 4](#4-wal-checkpoint-fence-timeout-diagnosis-req-3-d-gub3) | No |
