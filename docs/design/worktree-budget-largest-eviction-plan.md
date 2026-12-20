---
title: "Evict largest idle lane scratch and worktree dirs when worktree disk budget overshoots - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-17
planning-actions: none
depends-on:
  - worktree-budget-largest-eviction.md
summary: "Surveyed at commit 9ddbc54153dd (wbe1 landed at f34f64c6abe2) and 6e0c0d43342d (wbe2 pending): wbe1 updates collectIdleWorktrees and collectOnePoolRunScratch in tools/tillr-drain/drain/worktree_collect.go for largest-first overshoot eviction and protections; wbe2 shares one store-backed inUse helper with tools/tillr-drain/why.go (measureWhyWorktrees), ignores stale preserve holds on terminal or removed items, adds unit and CLI tests, and syncs yolo-packs/tillr."
---

# Evict largest idle lane scratch and worktree dirs when worktree disk budget overshoots - implementation plan

**Design:** [`worktree-budget-largest-eviction.md`](./worktree-budget-largest-eviction.md)
**Tree surveyed at:** `9ddbc54153dd` (2026-12-09; `wbe1` landed at `f34f64c6abe2`; `wbe2` surveyed at `6e0c0d43342d` on 2026-12-17)

Decisions [`D-WBE1`](./worktree-budget-largest-eviction.md#D-WBE1)–[`D-WBE5`](./worktree-budget-largest-eviction.md#D-WBE5) are designer's decisions (synthesized from filed alert and consumer requests and code inspection), which the owner may overturn. Tasks `wbe1` (built at `f34f64c6abe2`) and `wbe2` (pending build) wait on zero open questions.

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

## Map and traps

- **Preserve `TestWorktreeCollectLRUOnDiskBoundNotCount` semantics:** In that test, `item-2-middle` has a `64 KiB` scratch file (largest), while `item-1-oldest` and `item-3-newest` have equal-sized small worktrees with `item-1-oldest` older than `item-3-newest`, and budget is `32 KiB`. Largest-first with LRU tie-breaking evicts `item-2-middle` first and then `item-1-oldest` (tie-broken by `lastActiveAt`), leaving `item-3-newest` intact.
- **Preserve `TestWorktreeCollectInUseItemEndedRunScratchOverBudget` semantics:** Active, *non-preserved* items still allow their ended prior-run scratch directories (`isEndedRunScratchCollectable == true`, no live child process, stage lock not held) to be evicted under budget. Only `preservedLanes` skip enqueueing `itemScratchByLane[laneID]`.
- **Stage lock only on non-pool lanes in `collectOnePoolRunScratch`:** Pool lanes (`lane-*`, `express-*`, `desk-*`) isolate per-run scratch by `runID` and do not lock an item worktree; apply `stagelaunch.AcquireStageLock(l.lanePath(c.laneID))` in `collectOnePoolRunScratch` when `!drainmodel.IsPoolLaneName(c.laneID)`.
- **Drain-reader preservation:** Keep `preserveRunScratchFiles` / `preserveLaneScratchFiles` intact before removing any scratch directory.
- **`TestArchitecture` in `tools/tillr-drain`:** Keep all `drain/` edits in existing `tools/tillr-drain/drain/worktree_collect.go` and `tools/tillr-drain/drain/worktree_collect_test.go` (plus `tools/tillr-drain/why.go` and `tools/tillr-drain/why_worktree_status_test.go` in `package main` for `wbe2`); do not add a new domain `.go` file in `drain/` or add fields/mutexes to `struct Loop`.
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
