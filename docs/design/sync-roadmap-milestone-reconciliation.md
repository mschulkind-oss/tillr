---
title: "Reconcile roadmap_milestone and deterministic r-NNNNN ranks on cross-milestone roadmap moves"
status: accepted
stage: DECIDED
verified: 2026-12-23
tags: [tillr, design, tillr-item, sync, roadmap, milestone, cutoff]
summary: "Specifies how tillr-item sync updates roadmap_milestone and re-derives deterministic top-to-bottom r-NNNNN ranks when an existing unfinished item moves across ## milestone headings in a roadmap, staying within Operating Ruling 2.5 and OQ-QP1."
---

# Reconcile `roadmap_milestone` and deterministic `r-NNNNN` ranks on cross-milestone roadmap moves

**Status:** Decided; not built (verified against trunk `25c97e145419` on 2026-12-23).

When an author moves an existing synced item from an earlier milestone section (for example, `## v0.22: ...`) to a later milestone section (for example, `## v0.26.0/Later`) in a tracked roadmap, `tillr-item sync` must reconcile both `roadmap_milestone` (with its milestone-derived topic) and—when `[sync] roadmaps` is configured—the item's deterministic `r-NNNNN` rank so earlier milestone cutoffs (`openMilestoneBoundary` in [`tools/tillr-drain/internal/heavycadence/cutoff.go`](../../tools/tillr-drain/internal/heavycadence/cutoff.go)) exclude the deferred item.

This design resolves the definition conflict on `TILLR-461` strictly within settled owner rulings:

- [Operating Ruling 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional) *(owner ruling, settled 2026-12-03)*: when `[sync] roadmaps` is configured, every `sync` derives deterministic ranks in the `r-00010`, `r-00020`, … middle band from top-to-bottom roadmap order, `tillr-item rank` refuses manual edits on roadmap-backed items, and non-roadmap items remain freely rankable above, below, or anchored before a roadmap item; when `[sync] roadmaps` is unset, every item is store-ranked via `tillr-item rank`.
- [`OQ-QP1`](../reference/tillr-queue-persistence.md#why-its-this-way) *(owner ruling, 2026-11-16)*: without configured roadmap-governed ordering, `sync` assigns ranks only to items with no stored rank, without rank bands or re-ranking.

No per-milestone rank bands and no manual operator rank overrides on roadmap-backed items are introduced. Every `D-SMR*` decision below is a **designer's decision** that the owner may overturn; zero open questions remain under [Operating Ruling 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents).

---

## 1. Ground truth and verified defects on `25c97e145419`

The saved report (`TILLR-461`) does not establish the consumer's `[sync] roadmaps` configuration and the conflict record does not record a configured-store reproduction; the observed `r-00010..r-00900` and `r-01190` ranks match the configured-roadmap (`len(in.Roadmaps) > 0`, `planRoadmapRanks`) rank namespace, making that path a grounded build target within [Operating Ruling 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional) and [`OQ-QP1`](../reference/tillr-queue-persistence.md#why-its-this-way).

Direct inspection of `tools/tillr-item/item/` on `25c97e145419` identifies two concrete defects that leave stale `roadmap_milestone` or stale `r-NNNNN` ranks when an existing unfinished item moves across `##` milestone headings:

1. **HTML item blocks never update `roadmap_milestone` on scoped roadmap syncs (`tools/tillr-item/item/sync.go`, `planSync`).**
   At the top of `planSync`, configuring roadmaps (`len(in.Roadmaps) > 0`) sets `in.Partial = true`. In the existing-item loop, `planSync` then runs:

   ```go
   if in.Partial || (stored.State != d.Ready && !unpark) {
       desired.RoadmapMilestone = stored.RoadmapMilestone
       desired.Topics = withMilestoneTopic(b.payload.Topics, desired.RoadmapMilestone)
   }
   ```

   Because `len(in.Roadmaps) > 0` forces `in.Partial = true`, every scoped roadmap sync discards the newly extracted `b.milestone` from `roadmapBlocks` (`tools/tillr-item/item/sync_roadmap.go`) and restores `stored.RoadmapMilestone`. In addition, `(stored.State != d.Ready && !unpark)` freezes `stored.RoadmapMilestone` on non-ready unfinished blocks (such as `blocked`) even during unscoped whole syncs (`!in.Partial`). By contrast, `planCompanionPlans` (`tools/tillr-item/item/companion_sync.go`) checks `partialNoRoadmap := in.Partial && len(in.Roadmaps) == 0`, and `planExistingDesignMirrorTransition` (`tools/tillr-item/item/sync_design.go`) updates `RoadmapMilestone` on all unfinished design mirrors whenever roadmaps are present.

2. **Companion plan tasks lose `r-NNNNN` rank reconciliation when their parent design is absent from `designMirrorPlan.entries` (`tools/tillr-item/item/sync_roadmap.go`, `planRoadmapRanks`).**
   In the active (non-parked) branch of `planRoadmapRanks`, the loop over `dm.companion.tasksByParent[target]` is nested inside `if id := designByTarget[target]; id != ""`. `designByTarget` is populated solely from `dm.entries` (the `entries` field of `designMirrorPlan` returned by `planDesignMirror` in `tools/tillr-item/item/sync_design.go`), which omits `target` whenever `planDesignMirror` returns early (`len(uncovered) == 0 && !hasUnfinishedDesignItem && !needIndexForGrad`), whenever `target` is marked `covered[target]` in `designIndexNeeded` (for example, by an HTML block or another unfinished non-companion item referencing `target`), whenever the design stage reached `built`/`done`, or whenever the design row is frozen. In all of those cases `planCompanionPlans` still projects the open companion tasks into `dm.companion.tasksByParent[target]`, but `planRoadmapRanks` records neither `out.governingFile[tid]` nor `out.ranks[tid]`, leaving their old `r-00010..r-00900` ranks stale. (The parked branch of `planRoadmapRanks` already iterates `dm.companion.tasksByParent[target]` outside the `designByTarget[target]` check.)

---

## 2. Settled reconciliation contract (`D-SMR1`, `D-SMR2`, `D-SMR3`)

### 2.1 HTML item block `roadmap_milestone` guard (`D-SMR1`)

*(Designer's decision; the owner may overturn.)*

In `planSync` (`tools/tillr-item/item/sync.go`), narrow the existing-item HTML block milestone preservation guard to match `planCompanionPlans` (`tools/tillr-item/item/companion_sync.go`):

- Compute `partialNoRoadmap := in.Partial && len(in.Roadmaps) == 0`.
- Preserve `stored.RoadmapMilestone` (and its derived milestone topic) only when `partialNoRoadmap` holds, when `stored.State` is finished (`finished(stored.State)`), or when the item remains parked (`stored.State == "not-started" && !unpark`).
- For all unfinished in-order HTML item blocks (`in-queue`, `blocked`, or an item unparking on a whole sync), apply the newly extracted `b.milestone` (or `""` when parking on a whole sync) and recompute `desired.Topics` via `withMilestoneTopic`.
- Retain the existing `D-QP13` scoped parking rule (`park` / `unpark` transitions remain unchanged) and retain the existing frozen-definition routing branch so a milestone move updates `RoadmapMilestone` and milestone topics without rewriting judged criteria.

**Rejected** *(designer's decision)*: updating `roadmap_milestone` inside `setRoadmapRankAndFile` alone (would miss milestone-derived topics and would not fix unscoped whole syncs for `blocked` HTML blocks).

### 2.2 Companion plan task ranking independent of `designByTarget` (`D-SMR2`)

*(Designer's decision; the owner may overturn.)*

In `planRoadmapRanks` (`tools/tillr-item/item/sync_roadmap.go`), decouple `dm.companion.tasksByParent[target]` from `if id := designByTarget[target]; id != ""` in the active (non-parked) link loop:

- When `designByTarget[target] != ""`, claim `target`, record `out.governingFile[id] = d.Path` if unset, and append `id` to `entry`.
- Independently, when `len(dm.companion.tasksByParent[target]) > 0`, claim `target`, record `out.governingFile[tid] = d.Path` if unset, and append each `tid` to `entry`.
- Keep the deterministic top-to-bottom interleaved rank derivation (`fmt.Sprintf("r-%05d", (i+1)*10)`) over in-order non-parked items (`InOrder(state) && !parking[id]`).

**Rejected** *(designer's decision)*: introducing per-milestone rank ranges or rank bands (contradicts [Operating Ruling 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional) and [`OQ-QP1`](../reference/tillr-queue-persistence.md#why-its-this-way)).

### 2.3 Preserved invariants and non-roadmap operator ranks (`D-SMR3`)

*(Designer's decision applying Operating Ruling 2.5 and [`OQ-QP1`](../reference/tillr-queue-persistence.md#why-its-this-way); the owner may overturn.)*

- **Configured roadmaps (`len(in.Roadmaps) > 0`):** Roadmap-backed items (HTML item blocks, design mirrors, and companion plan tasks) are strictly governed by top-to-bottom roadmap order; `SetRank` and `SetRankBefore` (`tools/tillr-item/item/rank.go`) continue to reject manual rank edits with rule `roadmap-governed`. Non-roadmap items (`RoadmapFile == ""`) keep their operator-placed manual ranks across syncs, and `recomputeAnchoredRanks` (`tools/tillr-item/item/sync_roadmap.go`) continues to recompute `rank_before` anchors alongside moved roadmap items.
- **Unscoped syncs (`len(in.Roadmaps) == 0`):** Whole syncs (`!in.Partial`) update `roadmap_milestone` (and its milestone-derived topic) on unfinished synced items while preserving existing stored `items.rank` keys without re-ranking ([`OQ-QP1`](../reference/tillr-queue-persistence.md#why-its-this-way)). Document-only partial syncs (`in.Partial && len(in.Roadmaps) == 0`) continue to preserve `stored.RoadmapMilestone`.

---

## 3. Verification scope

Unit tests in `tools/tillr-item/item` (to be implemented by the `build` seat) must prove:

1. **Configured-roadmap cross-milestone move for HTML item blocks (including `blocked` state):** moving an existing HTML block from `## v0.22: ...` to `## v0.26.0/Later` past an intermediate `## v0.24: ...` section updates `roadmap_milestone` (and its milestone topic) and re-derives its `r-NNNNN` rank strictly behind the last item in `## v0.24: ...`.
2. **Configured-roadmap cross-milestone move for companion plan tasks whose parent design is absent from `designMirrorPlan.entries` (`dm.entries` in `planRoadmapRanks`):** moving the parent design link from `## v0.22: ...` to `## v0.26.0/Later` past `## v0.24: ...` updates both `roadmap_milestone` and the companion tasks' `r-NNNNN` ranks strictly behind the `v0.24` boundary.
3. **Non-roadmap operator rank preservation:** an operator-placed non-roadmap item (with `roadmap_file == ""`) retains its stored rank across the cross-milestone sync.
4. **Unscoped sync (`[sync] roadmaps` unset):** moving an existing item across milestones updates `roadmap_milestone` on whole sync while leaving existing stored ranks unchanged.

---

<a id="decision-ledger"></a>

## 4. Decision Ledger

| ID | Decision | Provenance and status |
| :--- | :--- | :--- |
| <a id="D-SMR1"></a>D-SMR1 | Narrow `planSync` (`tools/tillr-item/item/sync.go`) so existing HTML item blocks preserve `stored.RoadmapMilestone` only on document-only partial syncs (`in.Partial && len(in.Roadmaps) == 0`), finished rows, or still-parked `not-started` rows, updating `roadmap_milestone` and milestone topics on scoped `[sync] roadmaps` syncs and unfinished `blocked` blocks. **Rejected:** updating `roadmap_milestone` only inside `setRoadmapRankAndFile`. | Designer's decision (2026-12-23; the owner may overturn). Decided; not built. |
| <a id="D-SMR2"></a>D-SMR2 | In `planRoadmapRanks` (`tools/tillr-item/item/sync_roadmap.go`), record `out.governingFile` and derive `r-NNNNN` ranks for `dm.companion.tasksByParent[target]` whenever non-empty, independent of `designByTarget[target]`. **Rejected:** per-milestone rank ranges or rank bands. | Designer's decision (2026-12-23; the owner may overturn). Decided; not built. |
| <a id="D-SMR3"></a>D-SMR3 | Keep [Operating Ruling 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional) and [`OQ-QP1`](../reference/tillr-queue-persistence.md#why-its-this-way) invariants unchanged: top-to-bottom `r-NNNNN` derivation and `roadmap-governed` manual-rank refusal on configured roadmaps, preserved operator ranks (plus `recomputeAnchoredRanks`) on non-roadmap items, and no re-ranking when `[sync] roadmaps` is unset. | Designer's decision applying standing owner rulings (2026-12-23; the owner may overturn). Decided; not built. |
