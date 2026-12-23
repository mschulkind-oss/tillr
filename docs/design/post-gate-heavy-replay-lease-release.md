---
title: "Release ordinary examination leases while queued for post-gate heavy replays"
status: accepted
stage: DECIDED
verified: 2026-12-23
tags: [tillr, drain, lane-lease, heavy-replay, capacity, design]
summary: "Settles the lane-lease release, restore, and retry protocol when a passed candidate queues behind the single-token rollingGateCoordinator slot during post-gate heavy replays, preserving candidates and worker sessions in both item-worktree and pool-lane modes."
---

# Release ordinary examination leases while queued for post-gate heavy replays

This design settles the lease-lifecycle contract for passed candidates whose post-gate heavy check replays (`judgeRequired` and `settleGatePassedRedHeavy`) queue behind the process-wide single-token `rollingGateCoordinator` in `tools/tillr-drain`. It is **accepted and decided (`stage: DECIDED`), not yet built**.

All `D-PHRL*` decisions below are **designer decisions** (authored by the `design` seat in response to an operator-filed request) that the owner may overturn. Standing owner rulings cited here ([`OQ-UD2`](./unattended-drain.md#14-decision-ledger), `R-GTC4`, [`OQ-GTC1`](../reference/gate-test-capacity.md#why-its-this-way), [`OQ-GTC3`](../reference/gate-test-capacity.md#why-its-this-way), [`OQ-TRM1`](./trunk-repair-on-moving-trunk.md#decision-ledger), and [Operating rulings](../reference/operating-rulings.md)) are applied directly under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); zero unanswered owner questions remain.

---

## 1. Ground truth on `3b5dcddb`

Verified on `HEAD` `3b5dcddb6aa86f0e202c2b79016fbe95fda62355`:

1. **Post-gate heavy replay call chain.** After a candidate passes its fast gate (`GatePassed` or `GatePassedInherited`) in `(*Loop).verifyStepOnce` (`tools/tillr-drain/drain/loop.go`), two post-gate heavy-check steps execute before `postGateReview` and `landCandidate`:
   - `(*Loop).judgeRequired` (`tools/tillr-drain/drain/heavy_revert.go`) replays required full-suite checks for previously reverted items.
   - `(*Loop).settleGatePassedRedHeavy` (`tools/tillr-drain/drain/trunk.go`) replays currently active red heavy checks whose declared `reads` overlap the candidate's changed paths.
   Both invoke `RequiredCheckStep.JudgeRequired` (aliased in `tools/tillr-drain/drain/heavyproof_bridge.go` from `tools/tillr-drain/internal/heavyproof/heavy_revert.go`, with `judgeRequired` passing `selectors[id]` and `settleGatePassedRedHeavy` passing `""`) -> `(*ProcessSteps).JudgeHeavy` (`tools/tillr-drain/drain/gatespans_bridge.go`) -> `gatespans.JudgeHeavy` (`tools/tillr-drain/internal/gatespans/heavy_steps.go`) -> `coalescedJudgeHeavy` (`tools/tillr-drain/internal/gatespans/heavy_flight.go`), which dispatches `go-test:` selectors to `JudgeHeavyGo` (`tools/tillr-drain/internal/gatespans/heavy_go.go`) and declaration suites to `judgeHeavy` (`tools/tillr-drain/internal/gatespans/heavy_steps.go`).
2. **Process-wide one-token serialization without cross-worktree coalescing.** Both `JudgeHeavyGo` and declaration-suite `judgeHeavy` call `acquireRollingGateSlot` (`tools/tillr-drain/internal/gatespans/rolling_gate.go`), which acquires `rollingGateCoordinator.slot` (`make(chan struct{}, 1)`) — one token across all heavy checks, trunk proofs, loop revisions, and step examinations in the process. Because `coalescedJudgeHeavy` keys on `(canonicalRollingPath(dir), rev, only)`, distinct candidate worktrees never coalesce and instead serialize behind `rollingGateCoordinator.slot`.
3. **Why examination leases stay held while queued.** `(*Loop).claimWorkerSettlement` (`tools/tillr-drain/drain/worker_gate.go`) and the planner examination claim path (`tools/tillr-drain/drain/pass.go`) acquire a no-expiry examination lease via `run.LeaseLane(tx, d.LaneID, d.RunRequest.RunID, nil, at)`, writing `lanes.state = 'leased'` with `leased_until IS NULL` (classified as canonical `examining` by `tools/tillr-drain/internal/lanelease/classify.go`). Neither `judgeRequired` nor `settleGatePassedRedHeavy` calls `candidate.ReleaseLaneBeforeReplay` (unlike `(*Loop).judgeTrunkChecks` in `tools/tillr-drain/drain/trunk.go`, which does so before base/trunk replay). Moreover:
   - In **item-worktree mode** (`ItemWorktrees == true`, `LaneID == ItemID`), `(*Loop).releaseCandidateMode` (`tools/tillr-drain/drain/held_lane.go`) pins `candidate.HeadSHA` and returns `(false, nil)` without releasing the `examining` lease.
   - In **pool-lane mode** (`ItemWorktrees == false`), `JudgeRequired` receives `candidate.Worktree` directly; releasing a pool lane while still executing `JudgeRequired` inside that same directory would race the next worker assigned to the lane.
4. **Lease impact across modes.**
   - In **pool-lane mode**, `readLanesWithRuns` (`tools/tillr-drain/internal/planner/plan.go`) marks every `lanes.state = 'leased'` row with `leased_until IS NULL` as `Held[laneID] = true`, and `freeLane` skips held pool lanes, so queued examining leases directly starve ordinary pool-lane dispatch.
   - In **item-worktree mode**, `CollectActiveAgentPools` (`tools/tillr-drain/internal/planner/running_agents.go`) already excludes finished candidates via `CandidateInGateNotAgent` and `runHoldsNoPoolBerth` (for terminal runs), and `freeLaneForItem` (`itemLane`) uses each item's own directory. However, retaining an active `examining` row (`lanes.state = 'leased'`, `leased_until IS NULL`) while merely queued on `rollingGateCoordinator.slot` keeps the lane reported as an active examination in `tools/tillr-view/running.go` and [Examining gate lane occupancy](./examining-gate-lane-occupancy.md) (`D-EGO1`, `D-EGO4`), holds `Held[laneID] = true` in `readLanesWithRuns`, and violates the principle that queued waits do not hold active examination leases.
5. **Existing `lane_lease` transitions already cover the lifecycle.** `tools/tillr-drain/internal/lanelease/lane-lease.sm` (rendered to [lane_lease](../reference/lane-lease-transitions.md)) and `tools/tillr-drain/internal/lanelease/tx_handlers.go` already declare and implement:
   - `examining --> retaining-candidate` on `retain_candidate` (`HasPendingCandidate` / `RetainCandidateLease`, advancing `LeaseEpoch > prev`, persisting `retention_state = 'retaining-candidate'` and legacy `state = 'idle'` with `run_id` preserved and `leased_until` cleared via `run.TransitionLane`),
   - `retaining-candidate --> examining` on `claim_examination` (`CanClaimExamination` / `AcquireExaminationLease`, advancing `LeaseEpoch > prev`), and
   - `examining --> free` and `retaining-candidate --> free` on `release` (`LeaseMatchesHolder` / `ReleaseLaneToFree`, advancing `LeaseEpoch > prev`).

---

## 2. Rejected alternatives and why standing rulings prune them (`D-PHRL1`)

Three alternatives were raised against the filed request:

1. **Bounded wait that fails back to queued (rejected by standing rulings).** Failing or aborting a queued post-gate replay after a short timer contradicts [Operating rulings: no arbitrary short timeouts](../reference/operating-rulings.md#04-no-arbitrary-short-timeouts), `R-GTC4` in [Gate test capacity](../reference/gate-test-capacity.md) (*steady-progress work is not failed merely because load stretches elapsed time*), and `D-BRD1`/`D-BRD3` in [Base replay deadline alignment](./base-replay-deadline-alignment.md#decision-ledger) (which supersede the timeout parts of `D-BRF3` with no wall-clock replay-flight timeout). Queued replays wait until the coordinator slot is free or the caller's context is cancelled.
2. **Adding a new `lane_lease` state (rejected as unnecessary churn).** `lane_lease` already defines `retaining-candidate` (no-expiry candidate retention with legacy `state = 'idle'`, excluded from `examining[]` by `D-EGO1` in [Examining gate lane occupancy](./examining-gate-lane-occupancy.md), and excluded from `CollectActiveAgentPools` because `state != 'leased'`). Adding a bespoke `queued-replay` state would duplicate `retaining-candidate` across statemap, `run/machines.go`, `lanelease/classify.go`, `planner`, and `tillr-view` for zero semantic gain.
3. **Always releasing to `free` and tearing down item worktrees (rejected in item-worktree mode).** Destroying or resetting an item's dedicated directory `<lane-root>/<item-id>/worktree` while queued and re-staging it minutes later adds unnecessary Git and file churn, contradicting [Operating rulings: pooling, file churn, and CPU oversubscription](../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription) and Rule 4 ([`OQ-UD2`](./unattended-drain.md#14-decision-ledger)) in [Unattended drain](./unattended-drain.md#64-rule-4-workers-are-limited-worktrees-are-not). Releasing to `free` is reserved for **pool-lane mode**, where another item actually needs the numbered checkout.

---

## 3. Settled contract: slot-wait hooks, lease release, restore guard, and retry (`D-PHRL2`, `D-PHRL3`, `D-PHRL4`, `D-PHRL5`)

### 3.1 Slot-wait and acquire hooks (`D-PHRL2`)

`internal/gatespans` carries optional wait/acquire callbacks on `context.Context` (e.g., `RollingSlotHooks{OnWait func(context.Context) error, OnAcquired func(context.Context) (execDir string, cleanup func(), err error)}`, installed by `drain` around `JudgeRequired` / `JudgeHeavy` calls in `judgeRequired` and `settleGatePassedRedHeavy`; exact identifier names are the designer's suggestion and may be adjusted by the implementer so long as the contract below holds), and extends `acquireRollingGateSlot` / `(*rollingGateCoordinator).acquire` to return `(runCtx context.Context, execDir string, release func(), err error)`:

1. **Uncontended fast path (zero extra store writes).** Inside `(*rollingGateCoordinator).acquire` (`tools/tillr-drain/internal/gatespans/rolling_gate.go`), when `c.active[key]` is absent and a non-blocking send to `c.slot` succeeds immediately, `OnWait` and `OnAcquired` are **not** called; `acquire` returns `execDir = dir`, and the caller keeps its existing `examining` lease and executes with zero extra SQLite transactions.
2. **Contended path (must queue on `c.active[key]` or `c.slot`).**
   - Before blocking on `<-waitCh` or `c.slot <- struct{}{}`, `acquire` invokes `OnWait(ctx)` once for the wait. If `OnWait` fails, `acquire` does not block and returns the error.
   - Once `c.active[key]` is registered and `c.slot` is acquired (and before returning `runCtx` to run `go test` or `tillr-gate --heavy-tree`), `acquire` invokes `OnAcquired(runCtx)`.
   - If `OnAcquired(runCtx)` returns a non-nil error, `acquire` immediately calls `releaseInProcess()` (freeing `c.slot` and deleting `c.active[key]`) and returns that error without launching any subprocess.
   - When `OnAcquired(runCtx)` returns a non-empty `execDir`, `acquire` returns that `execDir` (otherwise `dir`) and wraps any non-nil `cleanup` callback into the returned `release` function so the temporary checkout is released or removed on defer after `c.slot` is freed.
   - **Call-site directory rebinding.** Both `acquireRollingGateSlot` consumers must honor the returned `execDir` rather than executing against pre-acquisition paths captured from the original `dir`:
     - In `JudgeHeavyGo` (`tools/tillr-drain/internal/gatespans/heavy_go.go`), when `execDir != dir`, rebind `dir = execDir` and `root = filepath.Join(execDir, module)` immediately after `acquireRollingGateSlot` returns, before `privateGoReplayGitConfig`, `cmd.Dir = root`, scratch-parent fallback (`filepath.Dir(dir)`), and failure-path `LegacyLogPath(ctx, cfg.LaneRoot, dir, id)`.
     - In declaration-suite `judgeHeavy` (`tools/tillr-drain/internal/gatespans/heavy_steps.go`), construct (or rebind) the `--worktree` argument in `args` and `cmd.Dir` using `execDir` **after** `acquireRollingGateSlot` returns rather than running `tillr-gate` against the pre-acquisition `dir`.
   - If `ctx` is cancelled while queued, `acquire` cleans up `c.active[key]` (if registered) and returns `context.Cause(ctx)` without calling `OnAcquired`.
3. **Multi-check loops and cross-phase persistence.** Both `judgeRequired` and `settleGatePassedRedHeavy` may iterate over multiple check IDs, and `(*Loop).verifyStepOnce` calls `judgeRequired` before `settleGatePassedRedHeavy` on the same candidate. Each check call carries the hooks so a candidate holds an `examining` lease only while actively executing a check inside `c.slot`, never while queued behind another heavy run. In pool-lane mode, **whenever any replay phase or check invocation is entered with `candidate.LaneReleasedForReplay()` already true** (whether a later check in the same loop or the first check of `settleGatePassedRedHeavy` after `judgeRequired` released the lane), the caller must resolve a temporary detached Git worktree checked out at pinned `candidate.HeadSHA` **before** calling `JudgeRequired` (and pass that detached directory instead of `candidate.Worktree` — also using it for any fallback `changedPaths` lookup in `settleGatePassedRedHeavy`), cleaning up the temporary worktree when the phase or verification completes so even an uncontended acquisition that skips `OnAcquired` never reads the released pool checkout.
4. **`ReplayStep.Replay` fallback in `settleGatePassedRedHeavy`.** When `RequiredCheckStep` is absent and `settleGatePassedRedHeavy` falls back to `replayStep.Replay(ctx, *candidate, candidate.HeadSHA, []string{id})`, apply the same pre-replay lease downgrade / release before calling `Replay` (which already executes in its own replay checkout rather than `candidate.Worktree`), and restore on return in item-worktree mode.

### 3.2 Item-worktree lease downgrade and restore guard (`D-PHRL3`)

In item-worktree mode, the item owns `<lane-root>/<item-id>/worktree`, so no other item will be dispatched into that directory.

- **On `OnWait` (before blocking on `rollingGateCoordinator.slot`):**
  1. Ensure `candidate.HeadSHA` is pinned via `pinCandidateHead` (idempotent; preserves the candidate commit durably and leaves `runs` and worker session records untouched).
  2. In one `store.WriteTx`, verify durable examination ownership (`examinationOwnedBy`) and read the lane via `lanelease.ReadTxSnapshot(tx, candidate.LaneID, "")`. If the lane is in canonical `examining` state for `candidate.RunID`, transition it using `lane_lease` event `retain_candidate` (`HasPendingCandidate` -> `RetainCandidateLease`, advancing `LeaseEpoch > prev`).
  3. Record the returned `retainedEpoch` in memory for the restore guard.
  4. Keep `l.examiningRuns[candidate.RunID]` and durable examination ownership active in the loop so the loop does not treat the drain as idle or dispatch a duplicate examination while this goroutine waits.
  5. While in `retaining-candidate`, the persisted row has `retention_state = 'retaining-candidate'`, legacy `state = 'idle'`, `run_id = candidate.RunID`, and `leased_until IS NULL`. It therefore holds no examining lease in `lanes`, is excluded from `CollectActiveAgentPools`, is excluded from `examining[]` in `tools/tillr-view/running.go` and `D-EGO1`, and is protected from idle reclamation (`ReclaimIdleLane` only transitions `free --> reclaiming`).
- **On `OnAcquired` (immediately after `c.slot` is granted, before running the replay command):**
  1. If `OnWait` did not downgrade (uncontended), return `("", nil, nil)` (keep original `dir`).
  2. In one `store.WriteTx`, enforce the **restore guard**:
     - `ctx.Err() == nil`;
     - durable examination ownership still belongs to this loop owner (`examinationOwnedBy`);
     - `lanelease.ReadTxSnapshot(tx, candidate.LaneID, "")` shows canonical state `retaining-candidate` with `run_id == candidate.RunID` and `lease_epoch == retainedEpoch` (or canonical `examining` already owned by `candidate.RunID`).
  3. If the guard holds and the state is `retaining-candidate`, transition `retaining-candidate --> examining` via `lane_lease` event `claim_examination` (`CanClaimExamination` -> `AcquireExaminationLease`, advancing `LeaseEpoch > prev`, restoring `state = 'leased'`, `run_id = candidate.RunID`, `leased_until IS NULL`), and return `("", nil, nil)` so execution proceeds in `candidate.Worktree`.
  4. If the guard fails (for example, an in-place item edit cancelled the run, a replacement loop took over examination ownership, or the lane was reclaimed/reassigned while queued), return a typed sentinel error (e.g., `errExaminationLeaseLost`). `acquireRollingGateSlot` immediately releases `c.slot` without running the heavy check.
- **Retry and cancellation behavior (`D-PHRL3`):**
  - Returning `errExaminationLeaseLost` (or `ctx.Err()`) from `JudgeRequired` aborts `judgeRequired` / `settleGatePassedRedHeavy` (and must be excluded alongside `context.Canceled` in `(*Loop).holdSettleFailure` in `tools/tillr-drain/drain/pass.go`) **without** recording a check failure, refusal, or `ReasonSettleFailed` (`settle-failed`) item fault. Examination exits cleanly and leaves the candidate pinned so the next pass re-evaluates the item's live state (re-examining if still pending, or retiring if superseded/cancelled).
  - If examination finishes or is cancelled while the lane is still in `retaining-candidate`, `(*Loop).claimCandidateRelease` and `candidateReleaseOwned` (`tools/tillr-drain/drain/held_lane.go`) must be updated to accept `retaining-candidate` rows held by `candidate.RunID` (claiming `retaining-candidate --> examining` via `claim_examination` on restart recovery rather than requiring legacy `state = 'leased'` or `idle` with `run_id IS NULL`), and `(*Loop).releaseExamination` (`tools/tillr-drain/drain/pass.go`, via `run.ReleaseLaneByRun`) and `clearCandidateRelease` (`tools/tillr-drain/drain/held_lane.go`, via `lanelease.EventRelease`) must remain covered by regression tests so a crash or shutdown while queued never strands the lane row.

### 3.3 Pool-lane release and detached replay (`D-PHRL4`)

In pool-lane mode, numbered checkouts are shared across items, so a candidate waiting on `rollingGateCoordinator.slot` must free its checkout for waiting ordinary workers without introducing a slot-vs-lane deadlock:

- **On `OnWait` (before blocking on `rollingGateCoordinator.slot`):**
  1. Call `candidate.ReleaseLaneBeforeReplay(ctx)`, which invokes `(*Loop).releaseCandidateForReplay` -> `releaseCandidateMode(ctx, work, "", true, true)` (`examining = true, keepExaminer = true` in `tools/tillr-drain/drain/held_lane.go`).
  2. That existing path pins `candidate.HeadSHA` (`pinRef` + item pin), saves fence and staging inputs, resets the checkout, and transitions `examining --> free` (`release`, advancing `LeaseEpoch > prev`) while preserving examination ownership and all worker run/session records.
  3. Waiting ordinary workers can claim the freed pool lane immediately.
- **On `OnAcquired` (after `c.slot` is acquired — deadlock-free execution):**
  1. Do **not** attempt to re-acquire a pool lane while holding `c.slot` (doing so would deadlock when every pool lane is occupied by workers waiting on `c.slot`).
  2. When `candidate.LaneReleasedForReplay()` is true, verify `ctx.Err() == nil` and durable examiner ownership, acquire a detached Git worktree checked out at the pinned `candidate.HeadSHA` (reusing `(*Loop).acquireDetachedWorktree` in `tools/tillr-drain/drain/heavy_loop.go`, whose release callback returns the checkout to the loop's detached pool `l.heavyState.DetachedPool`), and return `(detachedDir, releaseDetachedWorktree, nil)` from `OnAcquired`.
  3. `acquireRollingGateSlot` returns `detachedDir` as `execDir` and binds `releaseDetachedWorktree` into its `release` callback; `JudgeHeavyGo` rebinds `dir` and `root` to `execDir` and declaration-suite `judgeHeavy` binds `--worktree` and `cmd.Dir` to `execDir` (`D-PHRL2`), leaving the released pool lane's `candidate.Worktree` untouched.
  4. **Pre-call detached checkout whenever `candidate.LaneReleasedForReplay()` is already true.** Before **any** `JudgeRequired` call entered while `candidate.LaneReleasedForReplay()` is already true — whether a later iteration in the same loop **or** the first check of a subsequent replay phase such as `settleGatePassedRedHeavy` after `judgeRequired` released the lane — acquire and pass a detached Git worktree checked out at pinned `candidate.HeadSHA` (via `(*Loop).acquireDetachedWorktree`) as `dir` (reusing it across checks within the phase or verification and releasing it on exit, and using it for any fallback `changedPaths` calculation in `settleGatePassedRedHeavy`), so an uncontended slot acquisition that skips `OnAcquired` never touches the released `candidate.Worktree`.
- **Post-replay settlement and retry (`D-PHRL4`):**
  1. If a required check or touched active red check fails, route through the existing refusal / `acquitRedWithPaths` path with the candidate pinned and `work.LaneReleased == true`.
  2. If all checks pass, `(*Loop).postGateReview` (`tools/tillr-drain/drain/judge_landing.go`) already skips readers when `c.LaneReleasedForReplay()` is true, `(*Loop).verifyStepOnce` (`tools/tillr-drain/drain/loop.go`) records `candidateGatedKind`, and returns `errCandidateLaneReleased` so the next pass assigns the already-gated pinned candidate to a free pool lane (`assignPinnedCandidate` / `stagePinnedCandidate`) and lands it directly without re-gating.

### 3.4 Statemap reference and generated Markdown (`D-PHRL5`)

No new states or transitions are added to `tools/tillr-drain/internal/lanelease/lane-lease.sm`. All required edges (`examining --> retaining-candidate`, `retaining-candidate --> examining`, `examining --> free`, `retaining-candidate --> free`) already exist in `lane-lease.sm` and [lane_lease](../reference/lane-lease-transitions.md). If the build change updates any code-anchor or rationale text in `tools/tillr-drain/internal/lanelease/lane-lease.sm`, the same commit must regenerate `docs/reference/lane-lease-transitions.md` so the `statemap` gate check (`go run -C tools/statemap ./cmd/statemap-repo-check --liveness`) stays byte-identical.

---

## 4. Invariants, failure modes, and what stays out

### 4.1 Invariants

1. **Zero examining leases held while queued on `rollingGateCoordinator.slot`.** Whenever a candidate goroutine is blocked waiting for `c.active[key]` or `c.slot` in `acquireRollingGateSlot`, its `lanes` row is `retaining-candidate` (`state = 'idle'`, item-worktree mode) or `free` (pool-lane mode), never `examining` (`state = 'leased', leased_until IS NULL`).
2. **Candidate and session preservation.** Downgrading to `retaining-candidate` or releasing via `releaseCandidateForReplay` never deletes the pinned `candidate.HeadSHA` ref, pending candidate history, `runs` rows, or worker session state.
3. **No slot-vs-lane lock-order inversion.** A goroutine holding `rollingGateCoordinator.slot` never blocks waiting for a pool lane; pool-lane candidates that released their lane execute in a temporary detached worktree at the pinned `candidate.HeadSHA`.
4. **Epoch-guarded restore.** Restoring `retaining-candidate --> examining` in item-worktree mode verifies both durable examiner ownership and exact `lease_epoch` equality before running any command in `candidate.Worktree`; a lost lease immediately releases `c.slot` without recording a false test failure or `settle-failed` hold.
5. **No arbitrary wait timeouts.** Queued candidates wait until `c.slot` is free or `ctx` is cancelled (`R-GTC4`, [Operating rulings: no arbitrary short timeouts](../reference/operating-rulings.md#04-no-arbitrary-short-timeouts)).

### 4.2 Failure modes and recovery

| Failure mode | Behavior under this contract |
| :--- | :--- |
| Drain restarts or crashes while candidate is queued in `retaining-candidate` | Candidate commit is pinned and `lanes` row is `retaining-candidate` (`state = 'idle'`). On restart, examination recovery claims `retaining-candidate --> examining` (`claim_examination`) without stranding a leased row. |
| Item is edited in place or withdrawn while queued on `c.slot` | `EditTracker` / loop cancellation cancels `ctx`; `acquireRollingGateSlot` exits without calling `OnAcquired`, and `releaseExamination` releases `retaining-candidate --> free`. |
| Examiner ownership changes or lane epoch advances before `OnAcquired` | Restore guard fails with `errExaminationLeaseLost`; `acquireRollingGateSlot` immediately releases `c.slot`; no subprocess runs and no false refusal/fault is recorded. |
| Pool lane is reassigned to a new ordinary worker while original candidate is queued | Original candidate was pinned and reset before release; once `c.slot` is granted, replay runs in a temporary detached checkout of `candidate.HeadSHA`, and on pass `candidateGatedKind` + `errCandidateLaneReleased` re-stages onto a free lane for landing. |
| `OnWait` fails (e.g., store busy or pin error) | `acquireRollingGateSlot` returns the error without blocking on `c.slot`; caller handles it without leaking the slot token. |

### 4.3 Out of scope for this build item

- **Diagnosing the historical unstarted-claim retraction loop on remaining berths.** Source inspection confirms that `(*Loop).cancelStaging` (`tools/tillr-drain/drain/item_fault.go`) and package-level `retractClaim` (`tools/tillr-drain/drain/unlaunched_claim.go`), triggered from `(*Loop).stageAssignedRun` (`tools/tillr-drain/drain/start_stage.go`) and bounded same-pass replanning (`tools/tillr-drain/drain/pass.go`, documented in [Judge and lifecycle](../reference/tillr-judge-and-lifecycle.md#47-offered-commits-own-candidate-lanes-unlaunched-claims-and-named-hold-movers-d-jl14)), form an independent staging/launch cleanup mechanism, not a mechanical consequence of examining-lease saturation (`laneSaturatedExcept` waits on a trigger and does not call `retractClaim`). Identifying which staging refusal or cancellation branch fired in the observed incident requires cross-run store/log inspection by the `mechanic` seat (`F1`, `F2`).
- **Changing `rollingGateCoordinator`'s concurrency policy or `JudgeHeavyGo` coalescing keys.** Keeping `rollingGateCoordinator.slot` at capacity 1 protects heavy-tree execution isolation; this design fixes lease retention while queued rather than expanding heavy-check concurrency.

---

## 5. Build scope and verification (`D-PHRL6`)

### 5.1 Files to touch during build

- `tools/tillr-drain/internal/gatespans/rolling_gate.go`: add context-carried `OnWait` / `OnAcquired` hooks (with `OnAcquired` returning `(execDir string, cleanup func(), err error)`), extend `acquireRollingGateSlot` / `(*rollingGateCoordinator).acquire` to return `(runCtx, execDir, release, err)` with an uncontended non-blocking fast path, release `c.slot` immediately if `OnAcquired` fails, and run `cleanup` in `release`. Update direct `c.acquire` / `acquireRollingGateSlot` calls in `tools/tillr-drain/internal/gatespans/heavy_slot_test.go`, `tools/tillr-drain/internal/gatespans/heavy_go_slot_test.go`, and `tools/tillr-drain/internal/gatespans/rolling_gate_test.go`.
- `tools/tillr-drain/internal/gatespans/heavy_go.go` and `tools/tillr-drain/internal/gatespans/heavy_steps.go`: honor the returned `execDir` after `acquireRollingGateSlot` — rebinding `dir` and `root = filepath.Join(execDir, module)` in `JudgeHeavyGo` before `privateGoReplayGitConfig`, `cmd.Dir`, scratch-parent fallback, and `LegacyLogPath`, and building/rebinding `--worktree` and `cmd.Dir` from `execDir` in declaration-suite `judgeHeavy`.
- `tools/tillr-drain/drain/trunk.go`, `tools/tillr-drain/drain/heavy_revert.go`, and `tools/tillr-drain/drain/heavy_loop.go`: wire the hooks in `(*Loop).settleGatePassedRedHeavy` and `(*Loop).judgeRequired` (preserving `selectors[id]`), supply the detached worktree checkout at pinned `candidate.HeadSHA` via `(*Loop).acquireDetachedWorktree` from `OnAcquired` when `OnWait` released the pool lane **and** pre-call before any `JudgeRequired` (or fallback `changedPaths` lookup) entered when `candidate.LaneReleasedForReplay()` is already true (including the first check of `settleGatePassedRedHeavy` after `judgeRequired` released the lane), handle `errExaminationLeaseLost` without recording a fake failure or `ReasonSettleFailed` (`settle-failed`) fault, and cover the `ReplayStep.Replay` fallback branch.
- `tools/tillr-drain/drain/held_lane.go` and `tools/tillr-drain/drain/pass.go`: implement the item-worktree `examining --> retaining-candidate` downgrade and epoch-guarded `retaining-candidate --> examining` restore helpers using `lanelease` (`RetainCandidateLease` / `AcquireExaminationLease`), exclude `errExaminationLeaseLost` from `(*Loop).holdSettleFailure`, update `(*Loop).claimCandidateRelease` and `candidateReleaseOwned` to accept `retaining-candidate`, and add regression tests confirming `(*Loop).releaseExamination` and `clearCandidateRelease` clean up `retaining-candidate` rows on cancellation and restart recovery.
- `tools/tillr-drain/drain/gatespans_bridge.go`: bridge any new `gatespans` hook option type/helper into `drain`.
- `tools/tillr-drain/internal/lanelease/lane-lease.sm` and `docs/reference/lane-lease-transitions.md` (only if code anchors or rationale text are updated; otherwise unchanged).

### 5.2 Required tests (in the build commit)

1. **Item-worktree contended wait releases examining lease and restores with epoch CAS:** hold `rollingGateCoordinator.slot`, start a post-gate red-check replay (`settleGatePassedRedHeavy` and `judgeRequired`), assert the `lanes` row transitions to `retaining-candidate` (`state = 'idle'`, `run_id = candidate.RunID`, `leased_until IS NULL`) while queued, assert candidate pin and run/session rows remain intact, release `c.slot`, assert `retaining-candidate --> examining` restores with `lease_epoch > retainedEpoch` before the replay executes, and assert the candidate lands cleanly.
2. **Uncontended fast path avoids redundant transitions:** when `c.slot` is free, `OnWait` / `OnAcquired` do not fire and `lease_epoch` is unchanged.
3. **Restore-guard mismatch aborts without running subprocess or holding slot:** mutate `lanes.lease_epoch` or clear examiner ownership while the candidate is queued; release `c.slot`; assert the replay command never executes, `c.slot` is released immediately for the next waiter, and no test failure or `settle-failed` fault is recorded.
4. **Cancellation while queued cleans up `retaining-candidate` cleanly:** cancel `ctx` while queued and verify `releaseExamination` / restart recovery does not strand the lane row.
5. **Pool-lane contended wait frees lane for ordinary worker and replays without deadlock (including cross-phase handoff):** hold `c.slot` with a pool-lane candidate, verify the pool lane transitions `examining --> free` while queued so another ordinary worker can claim it, release `c.slot`, verify replay runs in a detached checkout of `candidate.HeadSHA` without clobbering the pool lane or deadlocking, verify that when `judgeRequired` releases the pool lane a subsequent uncontended first check in `settleGatePassedRedHeavy` also runs in a detached checkout at `candidate.HeadSHA` rather than `candidate.Worktree`, and verify `candidateGatedKind` + `errCandidateLaneReleased` re-stages and lands cleanly.
6. **Targeted Go verification:** `go test` on `tools/tillr-drain/internal/gatespans`, `tools/tillr-drain/internal/lanelease`, and `tools/tillr-drain/drain`, plus `go run -C tools/statemap ./cmd/statemap-repo-check --liveness`.

### 5.3 Sequential build slices

To keep each build run focused and keep trunk green after every landing, the implementation lands in three sequential slices:

1. **`gatespans` (`D-PHRL2`):** hook API, four-value `acquireRollingGateSlot` / `(*rollingGateCoordinator).acquire`, `execDir` rebinding in `JudgeHeavyGo` and declaration-suite `judgeHeavy`, `drain/gatespans_bridge.go` re-exports, updated direct-acquisition test call sites, and `internal/gatespans` unit tests. With no hooks installed on `ctx`, behavior is unchanged.
2. **`item-worktree` (`D-PHRL3`, follows `gatespans`):** item-worktree mode `examining <-> retaining-candidate` downgrade and epoch/owner-guarded restore in `judgeRequired`, `settleGatePassedRedHeavy`, and the `ReplayStep.Replay` fallback, `errExaminationLeaseLost` clean abort (including `holdSettleFailure`), `retaining-candidate` handling in `claimCandidateRelease` and `candidateReleaseOwned` (with regression coverage for `releaseExamination` and `clearCandidateRelease`), and required tests 1–4. Pool-lane mode stays on its existing safe behavior until slice 3 lands.
3. **`pool-lane` (`D-PHRL4`, follows `item-worktree`):** pool-lane mode `ReleaseLaneBeforeReplay` on contended wait, `(*Loop).acquireDetachedWorktree` handoff in `OnAcquired` and pre-call detached checkout whenever `candidate.LaneReleasedForReplay()` is already true (including cross-phase `judgeRequired` to `settleGatePassedRedHeavy` and fallback `changedPaths`), `candidateGatedKind` + `errCandidateLaneReleased` settlement, and required test 5.

---

## 6. Decision ledger

Every `D-PHRL*` entry is a **designer decision** (not an owner ruling) that the owner may overturn.

| ID | Authority | Decision |
| :--- | :--- | :--- |
| `D-PHRL1` | Designer (from operator request; applies owner rulings [`OQ-UD2`](./unattended-drain.md#14-decision-ledger), `R-GTC4`, Operating rulings 0.3 and 0.4) | Reject bounded-wait retry timeouts and a new `lane_lease` state; reuse existing `retaining-candidate` in item-worktree mode and existing `releaseCandidateForReplay` (`free`) in pool-lane mode. |
| `D-PHRL2` | Designer | Coordinate lease release, restore, and optional replacement-checkout handoff via context-carried contended-only `OnWait` / `OnAcquired` hooks in `(*rollingGateCoordinator).acquire`, extending `acquireRollingGateSlot` to return `(runCtx, execDir, release, err)` and updating `JudgeHeavyGo` and declaration-suite `judgeHeavy` to bind execution paths (`root`, `--worktree`, `cmd.Dir`, `LegacyLogPath`) to `execDir` after slot acquisition while keeping a zero-write fast path when uncontended. |
| `D-PHRL3` | Designer | In item-worktree mode (`ItemWorktrees == true`, `LaneID == ItemID`), pin `candidate.HeadSHA` and transition `examining --> retaining-candidate` (`retain_candidate`) before blocking on `c.slot`, then restore `retaining-candidate --> examining` (`claim_examination`) with an examiner-ownership and `lease_epoch` CAS guard before executing in `candidate.Worktree`; handle `retaining-candidate` in `releaseExamination`, `claimCandidateRelease`, and `clearCandidateRelease` for cancellation and restart recovery. |
| `D-PHRL4` | Designer | In pool-lane mode (`ItemWorktrees == false`), call `candidate.ReleaseLaneBeforeReplay` (`examining --> free`, `keepExaminer = true`) before blocking on `c.slot`, return a temporary detached Git worktree at pinned `candidate.HeadSHA` as `execDir` from `OnAcquired` (avoiding slot-vs-lane deadlock), pass a pre-call detached checkout at `candidate.HeadSHA` into any `JudgeRequired` call or fallback `changedPaths` read entered with `candidate.LaneReleasedForReplay()` already true (including the first check of `settleGatePassedRedHeavy` after `judgeRequired` released the lane), and settle passed replays via the existing `candidateGatedKind` + `errCandidateLaneReleased` re-stage path. |
| `D-PHRL5` | Designer | Keep `tools/tillr-drain/internal/lanelease/lane-lease.sm` state and transition topology unchanged; regenerate `docs/reference/lane-lease-transitions.md` in the build commit only if `.sm` anchors or rationale text change. |
| `D-PHRL6` | Designer | Scope the build item to post-gate heavy-replay lease release and its regression tests; route diagnosis of the historical unstarted-claim retraction loop (`cancelStaging` / `retractClaim`) to the `mechanic` seat (`F1`, `F2`). |
