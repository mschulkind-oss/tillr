---
title: "Evict largest idle lane scratch and worktree dirs when worktree disk budget overshoots"
status: accepted
stage: DECIDED
stage-since: 2026-12-09
updated: 2026-12-09
tags:
  - tillr
  - drain
  - worktrees
  - disk-budget
  - design
summary: "Changes idle-worktree disk-budget collection in tools/tillr-drain/drain/worktree_collect.go to evict eligible idle scratch and worktree entries largest-first (with LRU tie-breaking) until usage drops below budget in a single pass, includes settled non-pool/split-closing lane scratch, avoids double-counting freed bytes, and keeps preserved, locked, and active-run worktrees and scratch untouched."
depends-on:
  - tillr-vocabulary.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Evict largest idle lane scratch and worktree dirs when worktree disk budget overshoots

**Status:** 2026-12-09. Decided; implementation has not started. Evidence verified at `9ddbc54153dd`. Decisions [`D-WBE1`](#D-WBE1) through [`D-WBE4`](#D-WBE4) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed `drain-worktree-budget-overshoot` alert request and code inspection), not owner rulings; the owner may overturn any of them. The single implementation task `wbe1` lives in [`worktree-budget-largest-eviction-plan.md`](./worktree-budget-largest-eviction-plan.md).

> **In short.** Under disk-budget overshoot, pure-LRU ordering in `collectIdleWorktrees` nibbles sub-MiB entries before reaching hundreds-of-MiB idle scratch directories, skips settled `lane_closing-*` scratch directories because `items` has no row for them, and can under-collect in a single pass when whole-lane and child-scratch byte counts overlap or concurrent writers grow disk usage. Ordering Phase 3 candidates largest-first (with LRU tie-breaking), including settled non-item-row lane scratch, preventing double-subtracted byte counts with a bounded re-measure continuation pass, and explicitly protecting preserved, locked, and active-run worktrees and scratch clears overshoots in one pass.

**Why it matters.** In live drain operation (`drain-worktree-budget-overshoot`), lane-root usage stayed at `24.1–24.3 GiB > 24.0 GiB` across multiple ticks even though hundreds of MiB of idle scratch directories existed (including `item-request-8dd0cb07a1/scratch/...` at `574.7 MiB` idle and `lane_closing-item-request-2518dd0331-3/scratch/...` at `424.1 MiB` idle). Each pass freed only a few `100–900 KiB` entries under `lru-bound` while leaving the loop in sustained overshoot and triggering repeated alerts.

**The shape.** Keep all changes inside `tools/tillr-drain/drain/worktree_collect.go` and its unit tests in `tools/tillr-drain/drain/worktree_collect_test.go`: sort Phase 3 over-budget candidates by measured `bytes` descending with existing LRU ordering as tie-breaker, discover ended collectable scratch under settled non-pool lanes that have no `items` row (such as `lane_closing-*`), track per-lane collected state and already-freed scratch bytes with at most one post-eviction re-measure continuation pass when usage stays over budget, and separate `preservedLanes` from `inUse` while enforcing non-blocking stage-lock checks on non-pool per-run scratch collection.

**Cost.** Zero store schema changes, zero new config knobs, zero new binaries, and zero new domain `.go` files under `tools/tillr-drain/drain/` (keeping `TestArchitecture` green). Under disk pressure, a larger recently idle scratch directory is now evicted before a smaller older one; when disk usage is at or below budget, Phase 3 still evicts nothing.

**Start at [Section 2](#2-overshoot-eviction-and-protection-contract)** — the ordering, discovery, single-pass clearance, and protection invariants.

**Needs your ruling:** None. Standing ruling [`OQ-VO2`](./tillr-vocabulary.md#OQ-VO2) and [`D-VO10`](./tillr-vocabulary.md#34-the-bound-and-what-happens-at-it) already establish disk-bounded worktree/scratch collection, and the eviction ordering, settled `lane_closing-*` scratch eligibility, accurate byte accounting, and preserved/locked/active-run protections are pure engineering correctness decisions under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-WBE1`](#D-WBE1)–[`D-WBE4`](#D-WBE4) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./worktree-budget-largest-eviction-plan.md) (`wbe1` implementation slice) and [tillr vocabulary](./tillr-vocabulary.md#34-the-bound-and-what-happens-at-it) (`D-VO10` worktree disk bound).

---

## 1. Diagnosis on HEAD

Verified at `9ddbc54153dd` across [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go), [`tools/tillr-drain/drain/ended_item_lane.go`](../../tools/tillr-drain/drain/ended_item_lane.go), [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/internal/splitclosing/split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go), and [`tools/tillr-drain/internal/worktreebudget/budget.go`](../../tools/tillr-drain/internal/worktreebudget/budget.go):

1. **Pure-LRU Phase 3 sort nibbles sub-MiB entries first.** In `collectIdleWorktrees` (`tools/tillr-drain/drain/worktree_collect.go`), `lruCands` is sorted solely by `lastActiveAt` ascending, then `modTime` ascending, then `laneID` / `poolSub` / `latestRunID`, ignoring `bytes`. When usage exceeds `diskBudgetBytes`, Phase 3 evicts older `100–900 KiB` scratch entries ahead of newer `400–600 MiB` idle scratch directories. If subtracting small entries drops the in-memory `snap.TotalBytes` estimate just below `diskBudgetBytes`, the loop breaks while hundreds of MiB of idle scratch remain on disk, leaving the loop one small write away from immediate overshoot on the next tick.
2. **Settled `lane_closing-*` (and other non-pool lanes without an `items` row) are invisible to `collectIdleWorktrees`.** `drainmodel.IsPoolLaneName` matches only `lane-*`, `express-*`, and `desk-*`. A split-closing lane (`lane_closing-<item>-<n>`) therefore enters `itemLanes`, where `SELECT state, ... FROM items WHERE item_id = ?` returns `sql.ErrNoRows` and `collectIdleWorktrees` returns `nil` early (`// ended/removed item: handled by reclaimEndedItemLanes`). Neither the lane nor its `itemScratchByLane[laneID]` entries are added to `poolScratchMeta`, even though `worktreebudget.MeasureLaneRoot` counts them toward `snap.TotalBytes` and reports them in `LargestScratch` as `idle`. Meanwhile, `reclaimEndedItemLanes` skips `lane_closing-*` whenever the parent item recorded on its `runs` row is still non-terminal (`exists && !isTerminalItemState(...)`), stranding hundreds of MiB of idle scratch. In addition, `collectIdleWorktrees` does not currently consult `l.splitClosing.active`, `l.splitClosing.results`, or `splitclosing.RunningLanes(r)` when building `inUse`.
3. **Overlapping whole-lane and child-scratch byte subtraction plus single-shot estimation can exit Phase 3 still over budget.** For an idle item lane with `waitReason == ""`, `collectIdleWorktrees` adds both the whole-lane entry (`bytes = usage.TotalBytes`, which already includes all `usage.ScratchDirs`) to `idleMeta` and every older ended run scratch dir (`ps.runID != latestRunID`) to `poolScratchMeta`. If a child scratch entry is collected before its parent whole-lane entry in the same pass, `snap.TotalBytes -= c.bytes` double-subtracts the child scratch bytes. Separately, if concurrent active runs grow disk usage during Phase 3, the in-memory estimate can cross below `diskBudgetBytes` and `break` before the post-loop `worktreebudget.MeasureLaneRoot` reveals that `snap.TotalBytes` is still above budget.
4. **Preserved items and locked item lanes have a scratch-collection gap.** In `collectIdleWorktrees`, items with an active `lanepool.IsPreserveHoldReason(f.Reason)` fault are added only to `inUse[laneID]`. In the `if inUse[laneID]` branch of `itemLanes`, every ended run scratch directory in `itemScratchByLane[laneID]` is still appended to `poolScratchMeta` and becomes eligible for `lru-bound` eviction — even for preserved items. Similarly, `collectOnePoolRunScratch` does not check `stagelaunch.AcquireStageLock` for non-pool item lanes, so a lane whose stage lock is held by another staging operation can still have its scratch directory mutated concurrently.

---

## 2. Overshoot eviction and protection contract

### 2.1 Largest-first eviction under disk-budget overshoot with LRU tie-breaking (`D-WBE1`)

- Pure planning decision: sort `lruCands` in Phase 3 by:
  1. `bytes` **descending** (largest eligible idle worktree/scratch entry first),
  2. `lastActiveAt` **ascending** (least recently active first on equal size),
  3. `modTime` **ascending** (oldest modification time first),
  4. deterministic tie-breakers `laneID`, `poolSub`, `latestRunID` ascending.
- Phase 2 (`waitCands`: `wait-owner`, `wait-item`, `orphaned-pool-scratch`, `ended-item`) continues to run unconditionally before Phase 3, unchanged.
- When `diskBudgetBytes <= 0` or `snap.TotalBytes <= diskBudgetBytes`, Phase 3 performs zero evictions.
- Degenerate candidates: zero-byte entries (`bytes == 0`) naturally sort last and subtract `0`, so they never prematurely end the loop; candidates that vanish before collection (`os.IsNotExist`) return `false` without decrementing `snap.TotalBytes`.
- **Rejected alternative:** Pure LRU ordering with a minimum-size filter (skipping entries below e.g. `1 MiB`). Rejected because if all remaining idle entries are sub-MiB, a hard size floor would refuse to collect them and leave an avoidable overshoot; sorting largest-first naturally evicts multi-hundred-MiB entries first while still falling back to smaller entries only if needed to get below budget.

### 2.2 Single-pass overshoot clearance without double-counting (`D-WBE2`)

- Effectful eviction loop in Phase 3 maintains two per-pass tracking maps:
  - `collectedLanes := map[string]bool{}`: set when a whole-lane entry (`c.poolSub == ""`) succeeds, so any subsequent per-run scratch candidate (`c.poolSub != ""`) for the same `c.laneID` is skipped cleanly without redundant `os.Stat` or double subtraction.
  - `freedByLane := map[string]int64{}`: accumulates `c.bytes` whenever a per-run scratch entry (`c.poolSub != ""`) succeeds; if the parent whole-lane entry (`c.poolSub == ""`) for `c.laneID` is later collected in the same pass, subtract `max(0, c.bytes - freedByLane[c.laneID])` from `snap.TotalBytes` instead of the full `c.bytes`.
- Failed or skipped collections (`collectOneIdleWorktree` returning `false` because of a held stage lock, re-checked `inUse`, unremovable directory, or git pin failure) do NOT decrement `snap.TotalBytes`; Phase 3 continues to the next candidate in the same pass.
- **Bounded re-measure continuation:** after the Phase 3 loop finishes (either because the in-memory `snap.TotalBytes <= diskBudgetBytes` or because all candidates were tried), run `worktreebudget.MeasureLaneRoot(l.cfg.LaneRoot, inUse)`. If `diskBudgetBytes > 0 && snap.TotalBytes > diskBudgetBytes` AND unattempted candidates remain in `lruCands` (for example because a concurrent active run wrote bytes while Phase 3 was running), continue Phase 3 over the remaining unattempted candidates using the refreshed `snap.TotalBytes`, then re-measure once more (at most `1` continuation pass, i.e. at most `2` Phase-3 sweep rounds per `collectIdleWorktrees` call, so a fast concurrent writer can never trap the GC actor in an unbounded loop).
- **Rejected alternative:** Re-walking the entire `LaneRoot` with `MeasureLaneRoot` after *every* single candidate deletion. Rejected because `MeasureLaneRoot` walks every worktree and scratch directory on disk (`O(files)`), which would make clearing dozens of entries excessively slow under `l.endedLaneMu`.

### 2.3 Discover idle scratch under settled `lane_closing-*` and other non-item-row lanes (`D-WBE3`)

- Mark active split-closing lanes in `inUse` during `collectIdleWorktrees` using both in-memory state (`l.splitClosing.active` and `l.splitClosing.results`, adding both `runID` to `activeRunIDs` and `splitclosing.LaneID(runID)` to `inUse`) and store state (`splitclosing.RunningLanes(r)` inside the initial `ReadTx`), matching `reclaimEndedItemLanes`.
- When iterating `itemLanes` for a lane with `!inUse[laneID]` and `!preservedLanes[laneID]` and `SELECT ... FROM items WHERE item_id = ?` returns `sql.ErrNoRows` (covering settled `lane_closing-*` lanes and removed-item lane directories):
  - Do not discard `itemScratchByLane[laneID]`. For each entry `ps` in `itemScratchByLane[laneID]`, check `isEndedRunScratchCollectable(r, ps.runID, leasedRunIDs, activeRunIDs)`.
  - If collectable, append an `idleWorktreeCandidate` to `poolScratchMeta` (using `waitReason: "orphaned-pool-scratch"` when `orphaned == true`, else `waitReason: ""` so it participates in Phase 3 budget eviction; `itemID` and `lastActiveAt` come from `isEndedRunScratchCollectable`).
  - Whole-lane worktree/branch disposal for ended or removed items remains owned by `reclaimEndedItemLanes`.
- **Rejected alternative:** Teaching `drainmodel.IsPoolLaneName` to return `true` for `lane_closing-*`. Rejected because `IsPoolLaneName` is shared across planner, stager, and `running_agents` accounting where pool lanes (`lane-*`, `express-*`, `desk-*`) have distinct lease and migration semantics; scoping settled no-item-row scratch discovery to `collectIdleWorktrees` avoids unintended side effects across the planner.

### 2.4 Strict protection for preserved, locked, and active-run worktrees and scratch (`D-WBE4`)

- **Preserved items (`preservedLanes`):** track a dedicated `preservedLanes := map[string]bool{}` map populated from `faults` where `lanepool.IsPreserveHoldReason(f.Reason)` (recording both `itemID` and `f.LaneID` when non-empty) and from any item whose latest `drain.decision` hold carries `lanepool.IsPreserveHoldReason(dec.Reason)`. When `preservedLanes[laneID]` is `true`:
  - Mark `inUse[laneID] = true` (so its worktree is never collected and `MeasureLaneRoot` reports it in use), AND
  - Skip enqueueing `itemScratchByLane[laneID]` into `poolScratchMeta` (so neither its worktree nor any of its scratch directories are ever evicted).
- **Locked lanes:**
  - Whole-lane eviction (`collectOneIdleWorktree`) already acquires non-blocking `stagelaunch.AcquireStageLock(l.lanePath(c.laneID))` and returns `false` without deleting anything when `!acquired`.
  - Per-run scratch eviction (`collectOnePoolRunScratch`) for non-pool lanes (`!drainmodel.IsPoolLaneName(c.laneID)`) must also acquire non-blocking `stagelaunch.AcquireStageLock(l.lanePath(c.laneID))` before preserving/deleting `runScratchPath` and return `false` without deleting anything when `!acquired` (releasing the lock via `defer unlockStage()`).
- **Active-run and between-node protection:**
  - Active/in-use lanes (`stagingLanes`, `activeItems`, `stageLaunch`, `examiningItems`, `gateLand`, leased `lanes`, pending `works`, unsettled `read_only_runs`, non-terminal `quota_pauses`, `ReasonLaneChildren`, `dirHasLiveChildProcess`, `itemHasLiveOrInterruptedNode`, `hasPendingBetweenNodeWork`, and active split-closing lanes) never have their worktrees collected.
  - Active, leased, running, interrupted/paused (on non-terminal items), resumable, or live-child-process run scratch directories (`isEndedRunScratchCollectable == false` or `dirHasLiveChildProcess(runScratchPath)`) are never collected.
  - Drain-reader files continue to be preserved into `RunDir` via `preserveRunScratchFiles` / `preserveLaneScratchFiles` before deletion.
- **Unit tests:** add deterministic unit tests in [`tools/tillr-drain/drain/worktree_collect_test.go`](../../tools/tillr-drain/drain/worktree_collect_test.go) verifying:
  1. Single-pass largest-first eviction under overshoot: with many older sub-MiB idle entries plus large newer idle scratch/worktree entries (including both an idle item lane and a settled `lane_closing-*` lane's scratch), a single `collectIdleWorktrees` call evicts the large idle entries first and drops `snap.TotalBytes <= diskBudgetBytes` without needing multiple ticks or nibbling every tiny entry first.
  2. Double-count protection: an idle item lane with both large older ended-run scratch and a worktree does not double-subtract bytes and still finishes `<= diskBudgetBytes` in one pass.
  3. Protection invariants under tight overshoot: preserved-hold items (`IsPreserveHoldReason`), stage-locked item lanes (`stagelaunch.AcquireStageLock` held), active/leased runs, paused/interrupted non-terminal runs, and active split-closing lanes all keep both their worktrees and scratch untouched while eligible idle entries are evicted around them.
- **Rejected alternative:** Relying only on `inUse[laneID]` to protect preserved lanes. Rejected because `inUse[laneID]` intentionally allows ended prior-run scratch cleanup on *running* items (tested by `TestWorktreeCollectInUseItemEndedRunScratchOverBudget`), whereas preserved-hold items must keep both their worktree and their scratch intact for inspection and recovery.

---

## 3. State ownership, invariants, and architecture constraints

- **One writer:** `collectIdleWorktrees` and `reclaimEndedItemLanes` are serialized under `l.endedLaneMu`, and per-lane filesystem mutations coordinate with Step 1 staging via `<worktree>.stage.lock` (`stagelaunch.AcquireStageLock`).
- **Observable outcome:** When disk usage overshoots `diskBudgetBytes` while eligible large idle scratch or worktree directories exist, a single GC pass emits `drain.worktree-collected` (`reason: "lru-bound"`) for the largest eligible entries until `snap.TotalBytes <= diskBudgetBytes`, clears any prior overshoot with `drain.worktree-budget-overshoot-cleared`, and leaves preserved, locked, and active-run worktrees and scratch intact.
- **`TestArchitecture` and pack mirror:** All edits live in existing [`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go) and [`tools/tillr-drain/drain/worktree_collect_test.go`](../../tools/tillr-drain/drain/worktree_collect_test.go) with zero new domain `.go` files in `drain/` and zero new fields or mutexes on `struct Loop`. Because files under `tools/tillr-drain/` change, the implementation commit runs `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (2026-12-09, synthesized from the filed `drain-worktree-budget-overshoot` alert request and code inspection at `9ddbc54153dd`), not owner rulings; the owner may overturn any entry.

| ID | Decision | Provenance | Basis | Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-WBE1"></a>`D-WBE1` | **Sort Phase 3 over-budget candidates (`lruCands`) by measured `bytes` descending, breaking ties by LRU (`lastActiveAt` ascending, `modTime` ascending, then `laneID` / `poolSub` / `latestRunID`).** | Designer (from filed alert request), 2026-12-09 | Clears `24.1–24.3 GiB > 24.0 GiB` overshoots by evicting hundreds-of-MiB idle scratch/worktree entries first instead of nibbling older `100–900 KiB` entries; preserves zero-eviction behavior when under budget. | Pure-LRU sort with a hard minimum-size floor (would refuse to clear overshoot when only sub-MiB idle entries remain). |
| <a id="D-WBE2"></a>`D-WBE2` | **Track `collectedLanes` and `freedByLane` during Phase 3 to prevent double-subtracting child scratch bytes from parent whole-lane candidates, skip subtracting failed collections, and run at most one re-measure continuation pass if `MeasureLaneRoot` still reports `TotalBytes > DiskBudgetBytes` while unattempted candidates remain.** | Designer (from filed alert request), 2026-12-09 | Guarantees a single `collectIdleWorktrees` pass drops below budget when enough eligible idle bytes exist, even if whole-lane/child-scratch entries overlap or concurrent writers add bytes mid-pass, without risking an unbounded loop. | Re-running `MeasureLaneRoot` after every individual candidate deletion (too slow under `l.endedLaneMu`). |
| <a id="D-WBE3"></a>`D-WBE3` | **Mark active split-closing lanes (`l.splitClosing.active`, `l.splitClosing.results`, `splitclosing.RunningLanes`) as `inUse`, and allow ended collectable scratch under settled non-pool lanes with no `items` row (such as `lane_closing-*`) into `poolScratchMeta`.** | Designer (from filed alert request), 2026-12-09 | Recovers hundreds-of-MiB idle scratch directories under settled `lane_closing-*` lanes (like the `424.1 MiB` directory in the alert) that neither `collectIdleWorktrees` nor `reclaimEndedItemLanes` collected when the parent item stayed non-terminal, while protecting active split-closing runs. | Changing `drainmodel.IsPoolLaneName` to match `lane_closing-*` (leaks split-closing lanes into unrelated pool-lane planner/stager semantics). |
| <a id="D-WBE4"></a>`D-WBE4` | **Track `preservedLanes` separately from `inUse` so preserved-hold items keep both worktree and scratch untouched, acquire non-blocking `stagelaunch.AcquireStageLock` in `collectOnePoolRunScratch` for non-pool lanes, keep active/leased/paused/resumable runs untouched, and lock all cases with deterministic unit tests in `worktree_collect_test.go`.** | Designer (from filed alert request), 2026-12-09 | Closes the preserved-item scratch leak and locked-lane scratch race while preserving existing ended-run scratch cleanup on active non-preserved items. | Reusing `inUse` alone for preserved items (leaves preserved items' ended scratch open to `lru-bound` eviction). |
