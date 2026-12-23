---
title: "Evict largest idle lane scratch and worktree dirs when worktree disk budget overshoots - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-23
planning-actions: none
depends-on:
  - worktree-budget-largest-eviction.md
  - conflict-check-pass-lost-candidate.md
summary: "Surveyed at commit 9ddbc54153dd (wbe1 landed at f34f64c6abe2), 6e0c0d43342d (wbe2 pending), f82843327526 (wbe3 core landed in c982be3ed41063cd5e0be4c90635f105946e11b9, 453670130844f4fffa9e02b3b290719672a816b9, and 31dcb9a3), and 55637b0afa07 (orphaned n2 conflict-answer recovery parity reconciled with D-CCPL2, pending via filed request). wbe2 remains pending to share one store-backed inUse helper with tools/tillr-drain/why.go and ignore stale preserve holds."
---

# Evict largest idle lane scratch and worktree dirs when worktree disk budget overshoots - implementation plan

**Design:** [`worktree-budget-largest-eviction.md`](./worktree-budget-largest-eviction.md)
**Tree surveyed at:** `9ddbc54153dd` (2026-12-09; `wbe1` landed at `f34f64c6abe2`; `wbe2` surveyed at `6e0c0d43342d` on 2026-12-17; `wbe3` surveyed at `f82843327526` on 2026-12-22 and orphaned `n2` recovery parity reconciled at `55637b0afa07` on 2026-12-23)

Decisions [`D-WBE1`](./worktree-budget-largest-eviction.md#D-WBE1)–[`D-WBE7`](./worktree-budget-largest-eviction.md#D-WBE7) are designer's decisions (synthesized from filed alert and consumer requests and code inspection), which the owner may overturn. Task `wbe1` is built at `f34f64c6abe2`; `wbe3` core capture/execution and validation-first capture ordering landed in `c982be3ed41063cd5e0be4c90635f105946e11b9`, `453670130844f4fffa9e02b3b290719672a816b9`, and `31dcb9a3`, while the orphaned `n2` recovery parity (reconciled with [`D-CCPL2`](./conflict-check-pass-lost-candidate.md#D-CCPL2)) is tracked as a filed request; `wbe2` remains pending. None waits on an open question.

## Ground truth on HEAD (`9ddbc54153dd`)

- **`tools/tillr-drain/drain/worktree_collect.go`** (`collectIdleWorktrees`, `collectOneIdleWorktree`, `collectOnePoolRunScratch`):
  - Phase 3 sorts `lruCands` by `lastActiveAt` ascending, `modTime` ascending, `laneID`, `poolSub`, `latestRunID` without considering `bytes`.
  - Phase 3 runs one linear loop subtracting `c.bytes` from `snap.TotalBytes` without tracking `collectedLanes` or `freedByLane`, and without continuing if the post-loop `worktreebudget.MeasureLaneRoot` still exceeds `diskBudgetBytes` while unattempted candidates remain.
  - `itemLanes` queries `items WHERE item_id = ?` and returns `nil` on `sql.ErrNoRows` without checking `itemScratchByLane[laneID]`, skipping settled `lane_closing-*` scratch dirs.
  - `collectIdleWorktrees` does not check `l.splitClosing.active`, `l.splitClosing.results`, or `splitclosing.RunningLanes(r)`.
  - Preserved-hold items (`lanepool.IsPreserveHoldReason`) are added only to `inUse`, so the `if inUse[laneID]` branch still appends their `itemScratchByLane[laneID]` entries to `poolScratchMeta`.
  - `collectOnePoolRunScratch` does not acquire `stagelaunch.AcquireStageLock` for non-pool item lanes.
- **`tools/tillr-drain/drain/worktree_collect_test.go`**: exercises Phase 2 (`TestWorktreeCollectImmediateOnOwnerAndItemWait`), Phase 3 disk bound (`TestWorktreeCollectLRUOnDiskBoundNotCount`), in-use/paused protection (`TestWorktreeCollectProtectsInUseInterruptedAndReportsOvershoot`), pool-lane scratch (`TestWorktreeCollectPoolLaneEndedRunScratch`), and active-item ended-run scratch (`TestWorktreeCollectInUseItemEndedRunScratchOverBudget`).
- **`tools/tillr-drain/architecture_test.go`** (`TestArchitecture`): forbids new domain `.go` files in `tools/tillr-drain/drain/`, limits `*_bridge.go` / `*_aliases.go` wrappers to `<= 10` lines, and bounds `struct Loop` field/mutex counts.
- **Additional ground truth for `wbe2` (`6e0c0d43342d`):** `measureWhyWorktrees` (`tools/tillr-drain/why.go`) computes `inUse` only from `SELECT lane_id FROM lanes WHERE state = 'leased'`; `ReadItemFaults` and latest `DecisionKind` preserve-hold checks in `collectIdleWorktrees` (`tools/tillr-drain/drain/worktree_collect.go`) do not exclude terminal (`isTerminalItemState` / `isStaticTerminalState`) or removed (`sql.ErrNoRows`) items; `tools/tillr-drain/why_worktree_status_test.go` (`TestWhyWorktreeStatusReportsCountsAndBytes`) tests `tillr-drain why` worktree reporting.
- **Additional ground truth for `wbe3` (`f82843327526`):**
  - In `tools/tillr-drain/drain/worktree_collect.go`, `collectIdleWorktrees` adds `w.Decision.RunRequest.RunID` (`n2`) to `activeRunIDs` when `!w.Done` in `works`, but does not add `w.ParentRunID`, `w.Decision.AnswerRunID`, or other runs of the item's active unfinished attempt; both the `if inUse[laneID]` branch and the `if !terminal && l.hasPendingBetweenNodeWork(...)` branch therefore enqueue exited `n1` scratch into `poolScratchMeta` -> `lruCands` under `lru-bound`.
  - In `tools/tillr-drain/drain/workflow.go`, `settleConflictAnswerMechanical` and `advanceNode` do not copy `amendment-statement.json` or `split-statement.json` into durable `nodeOutputsDir(l.cfg.Root, rec.RunID)` (`<root>/.tillr/loop/<runID>/artifacts/`), and `settleConflictAnswerMechanical` validates `amendmentSettleAmended` but not `amendmentSettleSplit`.
  - In `tools/tillr-drain/drain/node_brief.go`, `LaneStager.conflictCheckInputs` reads `amendmentStatementFile` and `splitStatementFile` only from `run.DurableDir` with no `nodeOutputsDir` fallback.
  - In `tools/tillr-drain/internal/judgesettle/candidate.go`, `tools/tillr-drain/drain/loop.go`, and `tools/tillr-drain/drain/blocked.go`, `Candidate` has no `AnswerRunID` field (`RunID` on `n2` landing is `n2`'s run ID), and `recordBlockAnswerThen` discards `splitRaw` (`amendRaw, _ = l.readRewriteAnswerFiles(...)`) while `recordBlockAnswerWith` has no `item.FileSplit` branch.

## Map and traps

- **Preserve `TestWorktreeCollectLRUOnDiskBoundNotCount` semantics:** In that test, `item-2-middle` has a `64 KiB` scratch file (largest), while `item-1-oldest` and `item-3-newest` have equal-sized small worktrees with `item-1-oldest` older than `item-3-newest`, and budget is `32 KiB`. Largest-first with LRU tie-breaking evicts `item-2-middle` first and then `item-1-oldest` (tie-broken by `lastActiveAt`), leaving `item-3-newest` intact.
- **Preserve `TestWorktreeCollectInUseItemEndedRunScratchOverBudget` semantics:** Active, *non-preserved* items still allow ended scratch directories from *earlier finished attempts* (`isEndedRunScratchCollectable == true`, no live child process, stage lock not held, and not part of the item's current unfinished attempt under [`D-WBE6`](./worktree-budget-largest-eviction.md#D-WBE6)) to be evicted under budget. `preservedLanes` skip enqueueing `itemScratchByLane[laneID]` altogether, and [`D-WBE6`](./worktree-budget-largest-eviction.md#D-WBE6) protects ended predecessor-node runs of the item's current unfinished attempt.
- **Stage lock only on non-pool lanes in `collectOnePoolRunScratch`:** Pool lanes (`lane-*`, `express-*`, `desk-*`) isolate per-run scratch by `runID` and do not lock an item worktree; apply `stagelaunch.AcquireStageLock(l.lanePath(c.laneID))` in `collectOnePoolRunScratch` when `!drainmodel.IsPoolLaneName(c.laneID)`.
- **Drain-reader preservation and durable `n1` artifacts:** Keep `preserveRunScratchFiles` / `preserveLaneScratchFiles` intact before removing any scratch directory (those copy drain-reader files to `RunDir`), and capture `amendment-statement.json` / `split-statement.json` during `n1` settlement into `nodeOutputsDir(root, runID)` (`RunDir/artifacts`) so `readRewriteAnswerFiles` and `conflictCheckInputs` share one durable fallback location ([`D-WBE7`](./worktree-budget-largest-eviction.md#D-WBE7)).
- **`TestArchitecture` in `tools/tillr-drain`:** Keep all `drain/` edits in existing files (`worktree_collect.go`, `workflow.go`, `node_brief.go`, `loop.go`, `blocked.go`, and tests under `tools/tillr-drain/drain/`), `tools/tillr-drain/internal/judgesettle/candidate.go` for `Candidate.AnswerRunID`, and `tools/tillr-drain/why.go` / `why_worktree_status_test.go` in `package main` for `wbe2`; do not add a new domain `.go` file in `drain/` or add fields/mutexes to `struct Loop`.
- **Formatting and pack mirror:** Run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

## Tasks

### Task wbe1: Evict largest idle lane scratch and worktree dirs under disk budget overshoot with preserved/locked/active protections

Update [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go) so that:

1. Phase 3 (`lruCands`) sorts by `bytes` descending, breaking ties by `lastActiveAt` ascending, `modTime` ascending, `laneID`, `poolSub`, `latestRunID` ([Section 2.1](./worktree-budget-largest-eviction.md#21-largest-first-eviction-under-disk-budget-overshoot-with-lru-tie-breaking-d-wbe1), [`D-WBE1`](./worktree-budget-largest-eviction.md#D-WBE1)).
2. Phase 3 tracks `collectedLanes` and `freedByLane` to avoid double-subtracting child scratch bytes from parent whole-lane entries, skips decrementing `snap.TotalBytes` on failed/skipped collections, and performs at most one re-measure continuation pass if `worktreebudget.MeasureLaneRoot` still reports `snap.TotalBytes > diskBudgetBytes` while unattempted candidates remain ([Section 2.2](./worktree-budget-largest-eviction.md#22-single-pass-overshoot-clearance-without-double-counting-d-wbe2), [`D-WBE2`](./worktree-budget-largest-eviction.md#D-WBE2)).
3. Active split-closing lanes (`l.splitClosing.active`, `l.splitClosing.results`, and `splitclosing.RunningLanes(r)`) are marked in `inUse` (with their run IDs in `activeRunIDs`), and settled non-pool lanes with no `items` row (`sql.ErrNoRows`, such as settled `lane_closing-*` lanes) enqueue their ended collectable `itemScratchByLane[laneID]` entries into `poolScratchMeta` ([Section 2.3](./worktree-budget-largest-eviction.md#23-discover-idle-scratch-under-settled-lane_closing--and-other-non-item-row-lanes-d-wbe3), [`D-WBE3`](./worktree-budget-largest-eviction.md#D-WBE3)).
4. `preservedLanes` is tracked separately from `inUse` (from `lanepool.IsPreserveHoldReason` faults and latest `drain.decision` holds) so preserved items skip `itemScratchByLane[laneID]` enqueueing as well as worktree collection; `collectOnePoolRunScratch` acquires non-blocking `stagelaunch.AcquireStageLock(l.lanePath(c.laneID))` for non-pool lanes (`!drainmodel.IsPoolLaneName(c.laneID)`) and returns `false` if `!acquired` ([Section 2.4](./worktree-budget-largest-eviction.md#24-strict-protection-for-preserved-locked-and-active-run-worktrees-and-scratch-d-wbe4), [`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4)).
5. Add deterministic unit tests in [`tools/tillr-drain/drain/worktree_collect_test.go`](../../tools/tillr-drain/drain/worktree_collect_test.go) covering single-pass largest-first eviction over sub-MiB entries (including settled `lane_closing-*` scratch), double-count prevention, and preserved/locked/active-run/active-split-closing protections.

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^TestWorktree' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** When worktree disk usage exceeds `diskBudgetBytes`, `collectIdleWorktrees` evicts eligible idle scratch and worktree entries largest-first (with LRU tie-breaking), including settled `lane_closing-*` scratch directories, and drops `snap.TotalBytes <= diskBudgetBytes` in a single pass without nibbling sub-MiB entries ahead of large idle entries or double-subtracting overlapping lane/scratch bytes.
  - **c2:** Preserved-hold items (`IsPreserveHoldReason`), stage-locked lanes (`stagelaunch.AcquireStageLock` held), active/leased runs, paused/interrupted non-terminal runs, and active split-closing lanes keep both their worktrees and their scratch directories untouched.
  - **c3:** Deterministic unit tests in [`tools/tillr-drain/drain/worktree_collect_test.go`](../../tools/tillr-drain/drain/worktree_collect_test.go), `TestArchitecture`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` all pass cleanly.

### Task wbe2: Share store-backed inUse classification with tillr-drain why and ignore stale preserve holds on terminal items

Update [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), [`tools/tillr-drain/drain/worktree_collect_test.go`](../../tools/tillr-drain/drain/worktree_collect_test.go), [`tools/tillr-drain/why.go`](../../tools/tillr-drain/why.go), and [`tools/tillr-drain/why_worktree_status_test.go`](../../tools/tillr-drain/why_worktree_status_test.go) per [Section 2.5](./worktree-budget-largest-eviction.md#25-unify-tillr-drain-why-in_use-reporting-and-ignore-stale-preserve-holds-on-terminal-items-d-wbe5) ([`D-WBE5`](./worktree-budget-largest-eviction.md#D-WBE5)) so that:

1. One exported store-backed `inUse` helper in `tools/tillr-drain/drain/worktree_collect.go` (no new domain `.go` file in `drain/`, preserving `TestArchitecture`) computes the store-backed `inUse` set for both `collectIdleWorktrees` and `measureWhyWorktrees` (`tools/tillr-drain/why.go`).
2. `ReadItemFaults` and latest `DecisionKind` preserve-hold checks skip items whose `items` row is terminal (`isTerminalItemState` / `isStaticTerminalState`) or removed (`sql.ErrNoRows`), so stale preserve-hold records never keep terminal or removed lanes marked `in_use = true`.
3. Deterministic tests in `tools/tillr-drain/drain/worktree_collect_test.go` and `tools/tillr-drain/why_worktree_status_test.go` verify `in_use` parity between `measureWhyWorktrees` and `collectIdleWorktrees`, stale terminal/removed preserve-hold reclamation, and ordinary held/idle auto-reclaim under disk-budget overshoot while [`D-WBE3`](./worktree-budget-largest-eviction.md#D-WBE3) and [`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4) protections hold.

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** wbe1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s . ./drain -run '^Test(Worktree|WhyWorktreeStatus|Architecture)' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `measureWhyWorktrees` (`tools/tillr-drain/why.go`) and `collectIdleWorktrees` (`tools/tillr-drain/drain/worktree_collect.go`) agree on `in_use` across leased, active non-terminal preserve-hold, active split-closing, unsettled read-only, non-terminal quota-paused, live/interrupted non-terminal, pending between-node, and ordinary held/idle lanes.
  - **c2:** Terminal or removed items with stale preserve-hold faults or `DecisionKind` events report `in_use = false` and are auto-reclaimed under disk-budget overshoot while active and non-terminal preserved lanes stay untouched ([`D-WBE4`](./worktree-budget-largest-eviction.md#D-WBE4)).
  - **c3:** Unit and CLI tests (`tools/tillr-drain/drain/worktree_collect_test.go`, `tools/tillr-drain/why_worktree_status_test.go`), `TestArchitecture`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass cleanly.

### Task wbe3: Protect active-attempt scratch and capture/execute `n1` design statements on `n2` landing

**Core built; orphaned `n2` recovery parity tracked via filed request.** `c982be3ed41063cd5e0be4c90635f105946e11b9` protects unfinished-attempt scratch while retaining prior-attempt reclamation, `453670130844f4fffa9e02b3b290719672a816b9` durably captures and executes `n1` design statements through `n2` landing, and `31dcb9a3` enforces validation-before-capture ordering in `settleConflictAnswerMechanical`. Their mirrored `yolo-packs/tillr/` changes landed in the same commits, and the regression tests are present in [`tools/tillr-drain/drain/worktree_collect_test.go`](../../tools/tillr-drain/drain/worktree_collect_test.go) and [`tools/tillr-drain/drain/design_statement_capture_gc_test.go`](../../tools/tillr-drain/drain/design_statement_capture_gc_test.go). The remaining `D-WBE7` orphaned `n2` conflict-answer check recovery parity in `tools/tillr-drain/drain/blocked.go` (`orphanedConflictCheck`, `readOrphanedConflictChecks`, `reconcileOrphanedConflictCheck`, `settleOrphanedConflictCheck`, reconciled with [`D-CCPL2`](./conflict-check-pass-lost-candidate.md#D-CCPL2)) and its regression test in `tools/tillr-drain/drain/design_statement_capture_gc_test.go` are pending via a filed request (this plan task stays retired from roadmap dispatch). The settled implementation requirements are retained below as the acceptance record.

Update [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go), [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go), [`tools/tillr-drain/internal/judgesettle/candidate.go`](../../tools/tillr-drain/internal/judgesettle/candidate.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go), and tests under `tools/tillr-drain/drain/` per [Section 2.6](./worktree-budget-largest-eviction.md#26-protect-current-unfinished-attempt-scratch-from-lru-bound-gc-d-wbe6) ([`D-WBE6`](./worktree-budget-largest-eviction.md#D-WBE6)) and [Section 2.7](./worktree-budget-largest-eviction.md#27-capture-n1-design-seat-statements-into-durable-run-artifacts-and-execute-them-on-n2-landing-d-wbe7) ([`D-WBE7`](./worktree-budget-largest-eviction.md#D-WBE7)) so that:

1. `collectIdleWorktrees` (and `isItemLaneInUseNowWithChecker`) marks non-terminal items with an unfinished attempt (pending `works`, live/staged/examining/gating/landing runs, leased lanes, unsettled `read_only_runs`, live/interrupted `node_runs`, `hasPendingBetweenNodeWork`, or unsettled `drain.candidate` handoffs) in `inUse` and adds all runs belonging to that item's current unfinished attempt (`w.ParentRunID`, `w.Decision.AnswerRunID`, transitive `byRun` ancestors, `node_runs` for `(item_id, activeAttempt)`, and lane scratch entries matching `drainmodel.AttemptFromRunID(itemID, ps.runID) == activeAttempt`) to `activeRunIDs`, while keeping ended prior-attempt scratch reclaimable (`TestWorktreeCollectInUseItemEndedRunScratchOverBudget`).
2. During `conflict-answer@v1` `n1` (`answer`) settlement (`settleConflictAnswerMechanical` / `advanceNode` in `tools/tillr-drain/drain/workflow.go`), validate `split-statement.json` via `parseSplitStatement` for filed requests (refusing malformed splits via `refuseObstacleAmendment` + `abandon`), and atomically copy non-empty `amendment-statement.json` and `split-statement.json` from `run.DurableDir` into `nodeOutputsDir(l.cfg.Root, rec.RunID)` before `ensureRunReleased` / `advanceNode`.
3. `LaneStager.conflictCheckInputs` (`tools/tillr-drain/drain/node_brief.go`) falls back to `nodeOutputsDir(s.Root, spec.AnswerRunID)` when `amendmentStatementFile` or `splitStatementFile` is not present in `run.DurableDir`.
4. `judgesettle.Candidate` carries `AnswerRunID string` (`json:"answer_run_id,omitempty"`), populated from `decision.AnswerRunID` in `tools/tillr-drain/drain/loop.go`; pre-land validation (`loop.go`) and `recordBlockAnswerThen` / `recordBlockAnswerWith` (`blocked.go`) resolve `statementRunID` (`candidate.AnswerRunID`, falling back to `candidate.RunID`), validate both amendments and splits, and execute `item.FileSplit` (closing the conflict with `c.AnswerHead = candidate.HeadSHA`) when `amendmentSettleSplit` lands via `n2`.
5. Add deterministic regression tests reproducing `lru-bound` GC between design `n1` settlement and `n2` dispatch/landing and proving `split-statement.json` is protected in scratch, durably captured into `nodeOutputsDir`, staged for `n2`, and executed via `item.FileSplit` on `n2` landing.

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** wbe1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^Test(Worktree|ConflictAnswer)' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `collectIdleWorktrees` under `lru-bound` disk-budget pressure never deletes scratch directories belonging to a non-terminal item's current unfinished attempt (while `n2`/check/judge/land is pending or running), while ended scratch from earlier finished attempts remains collectable (`TestWorktreeCollectInUseItemEndedRunScratchOverBudget`).
  - **c2:** `n1` conflict-answer settlement captures non-empty `split-statement.json` and `amendment-statement.json` into durable `nodeOutputsDir`, `conflictCheckInputs` falls back to `nodeOutputsDir`, and `n2` landing resolves `Candidate.AnswerRunID` and executes `split-statement.json` (`item.FileSplit`) or `amendment-statement.json` (`recordObstacleAmendment`).
  - **c3:** Deterministic regression tests reproduce `lru-bound` GC between `n1` settlement and `n2` land and prove `split-statement.json` is preserved and executed; `TestArchitecture`, `just format`, and `go run -C tools/tillr ./cmd/pack-sync-check` pass cleanly.
