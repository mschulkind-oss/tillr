---
title: "When the plan step is skipped, and what a split proposal with overlapping write pieces does"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: dc48af96388f2785a35169e5d5f2b313eb988a13
covers:
  - tools/tillr-item/item/split.go
  - tools/tillr-drain/drain/workflow_defaults.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/internal/pathclaims/static.go
  - tools/tillr-drain/internal/boundary/delivery.go
  - tools/tillr-drain/drain/workflow.go
  - tools/tillr-drain/drain/workflow_exit_record.go
  - tools/tillr-drain/drain/heavy_loop.go
  - tools/tillr-drain/holdrules/holdrules.go
  - tools/tillr-drain/internal/drainmodel/constants.go
  - tools/tillr-drain/drain/graph_proposal.go
  - config/tillr/plan-guidance.md
  - config/tillr/workflows/planned-build@v1.json
tags: [tillr, drain, planning, workflows, split, reference]
summary: "How tillr skips the plan step for split parts (with exact-file static claims skipping classify), dispatches zero-question DECIDED designs to write companion plans while holding mechanically on waits-on-pieces once current, and collapses overlapping build-pieces@v1 proposals to one build in settleProposal."
vantage:
  status-chip: true
---

# When the plan step is skipped, and what a split proposal with overlapping write pieces does

**Status:** Verified 2026-12-03 against `dc48af96388f2785a35169e5d5f2b313eb988a13`. Designer's decisions [`D-PS1`](#D-PS1)–[`D-PS3`](#D-PS3) (from a 2026-12-01 operator request; overturnable by the owner) are recorded in [Why it's this way](#5-why-its-this-way).

Three mechanical workflow-planning rules prevent redundant `plan` runs, moverless holds, and overlapping piece graphs:

1. **Split parts (`item-part-*`) skip `planned-build@v1` and go straight to `single-worker@v1`.** When a part's `SplitPart` record names exact repository-relative files and delivery is unambiguously `repo`, it also skips `classify` and enters `work` with zero pre-build model runs.
2. **Zero-question `DECIDED` designs (`item-design-*`) without a current companion plan dispatch rather than holding.** `needs-companion-plan-slice` is retired as an active hold path (and legacy holds are cleared on startup); once `<stem>-plan.md` exists, is `stage: DECIDED`, and matches `<stem>.md`'s git blob SHA while companion tasks remain unfinished, `companionPlanCurrent` holds the design mechanically on `waits-on-pieces` with zero model runs.
3. **A `build-pieces@v1` proposal whose writing pieces share write paths collapses to one `build`.** `settleProposal` refuses the graph replacement with rule `proposal-overlapping-write-scope`, leaving `planned-build@v1`'s single `work` stage intact without re-running `plan`.

| Component | Lives in |
| :--- | :--- |
| Split-part filing workflow and seat defaults | [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go) (`FileSplit`, `ExtendSplit`, `splitPartSeat`) |
| Split-part workflow selection short-circuit | [`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go) (`selectWorkflowFromStored`) |
| Split-part exact-file static claims and `classify` skip | [`tools/tillr-drain/internal/pathclaims/static.go`](../../tools/tillr-drain/internal/pathclaims/static.go) (`SplitPartPaths`), [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) (`planner.staticClaims`, `planner.splitPartSkipClassify`, `planner.parentRepoDelivery`), [`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go) (`PlanDelivery`) |
| Zero-question `DECIDED` design mechanical hold | [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) (`planner.questionState`, `planner.decidedDesignState`, `planner.companionPlanCurrent`) |
| Retirement and startup release of `needs-companion-plan-slice` | [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) (`settleNodeFormat`), [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go) (`releaseLegacyNeedsCompanionPlanSliceFaults`), [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) (`(*Loop).runTrunkProofStep`), [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) (`ReasonNeedsCompanionPlanSlice`) |
| Overlapping write-piece refusal and prompt guidance | [`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go) (`isDerivedPackMirrorPath`, `hasOverlappingWritePieces`, `(*Loop).settleProposal`), [`config/tillr/plan-guidance.md`](../../config/tillr/plan-guidance.md), [`config/tillr/workflows/planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json) |

**Reads with:** [Landing principles](../design/landing-principles.md), [Shared-path serialization](../design/tillr-shared-path-serialization.md), [Plan step and seat selection](../design/tillr-plan-step-and-seat-selection.md), [Design-to-planning transition](../design/tillr-design-to-planning-transition.md), [Queue mirrors designs](../design/tillr-queue-mirrors-designs.md), [Item split](../design/tillr-item-split.md), and [Item graphs](./tillr-item-graphs.md).

---

## 1. Split parts go straight to `build` (`D-PS1`)

A split part (`item-part-*`) was already decomposed into a single-commit share when the split was filed. Three points in the filing and planning path keep it off `planned-build@v1` and skip `classify` when its file paths are already exact:

1. **Filing defaults (`FileSplit` and `ExtendSplit` in [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go)).** Every split part's `RequestFiling` sets `Workflow: SingleWorkerWorkflow` (`"single-worker@v1"`), `SeatExplicit: true`, and `Seat: splitPartSeat(p.Seat)`. `splitPartSeat` preserves `"design"` or `"docs"` when the parent item uses one of those seats and sets `"build"` otherwise.
2. **Workflow selection (`selectWorkflowFromStored` in [`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)).** When an item's ID has prefix `"item-part-"` and no `workflow_selections` row is recorded yet, `selectWorkflowFromStored` returns `(nil, singleWorkerWorkflow, "split-part", nil)` even if the repository configures `workflows.default.build = "planned-build@v1"` or an older row stored `planned-build@v1`. A part already mid-attempt keeps its recorded `workflow_selections` graph so an in-flight run is not disrupted.
3. **Exact-file static claims and `classify` skip (`SplitPartPaths`, `planner.staticClaims`, `planner.splitPartSkipClassify`, and `PlanDelivery`).**
   - `pathclaims.SplitPartPaths(p.root, mem.Part.Paths, mem.Part.SharedFiles)` in [`tools/tillr-drain/internal/pathclaims/static.go`](../../tools/tillr-drain/internal/pathclaims/static.go) computes `Union(paths, sharedFiles)`, validates every entry with `boundary.NormalizeWritePaths` (exact repository-relative file paths; any directory, glob, `..`, or path outside `root` returns `nil`), and expands valid paths through `boundary.ClaimCompanionPaths`.
   - `planner.staticClaims` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) unions those `SplitPartPaths` with `StaticDocPaths` as Source 3 static write-path claims.
   - `planner.splitPartSkipClassify` returns `true` for an `item-part-*` item when `SplitPartPaths` is non-empty and either no fork catalog is configured (`known == nil`) or `planner.parentRepoDelivery(mem.ParentID)` sees the split parent's recorded `delivery.Kind == "repo"`.
   - `boundary.PlanDelivery` in [`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go) leaves `single-worker@v1` unexpanded (direct `work` dispatch) when `skipClassify` is `true`. When `SplitPartPaths` is empty (for example `takes: "whole"` or `takes: "nothing"` with no file list, or a directory prefix) or fork delivery is unresolved, `PlanDelivery` prepends `classify -> work` on `single-worker@v1` and never enters `planned-build@v1`.

---

## 2. Zero-question `DECIDED` designs and retirement of `needs-companion-plan-slice` (`D-PS2`)

```mermaid
flowchart TD
    S["planner.questionState evaluates item-design-<slug> (zero unanswered questions, stage: DECIDED)"] --> C{"companionPlanCurrent(design_doc)?"}
    C -- "No (absent, not DECIDED, or blob SHA stale)" --> D["Dispatch item-design-<slug> (writes <stem>-plan.md, builds 1-commit design, or stamps BUILT)"]
    C -- "Yes (<stem>-plan.md exists, DECIDED, blob SHA matches)" --> T{"Any non-finished item-<slug>-* task?"}
    T -- "Yes" --> H["Hold mechanically: ReasonWaitsOnPieces (waits-on-pieces), zero model runs"]
    T -- "No (all tasks finished or none remaining)" --> B["Dispatch completion pass (verify and stamp stage: BUILT)"]
```

### Mechanical hold via `decidedDesignState` and `companionPlanCurrent`

In [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go), `planner.questionState` delegates zero-question `item-design-*` items to `planner.decidedDesignState`:

- `planner.companionPlanCurrent(design)` reads `<stem>-plan.md` and `<stem>.md` under `p.documentRoot` and returns `true` only when `<stem>-plan.md` exists, carries frontmatter `stage: DECIDED`, and carries `**Design stamped at:** <40-hex-sha>` equal to the git blob SHA-1 of `<stem>.md`'s current bytes. If either file is unreadable or absent, `companionPlanCurrent` returns `false` (a missing `<stem>.md` is already caught earlier by `ReasonDesignDocMissing`).
- When `companionPlanCurrent` is `false`, `decidedDesignState` returns an empty `questionState{}` so `item-design-<slug>` dispatches to write or refresh `<stem>-plan.md` (or build a single-commit design and stamp `stage: BUILT`, or verify `no_change` and stamp `stage: BUILT`).
- When `companionPlanCurrent` is `true` and at least one companion task (`row.DesignDoc == item.DesignDoc`, `strings.HasPrefix(row.ItemID, "item-"+companionSlug(item.DesignDoc)+"-")`, not `item-design-*`, and `!p.finishedFor(row.Kind, row.State)`) remains unfinished, `decidedDesignState` returns `questionState{reason: ReasonWaitsOnPieces}` (`waits-on-pieces`) with zero model runs.
- Once every companion task is finished, `decidedDesignState` returns `questionState{}` so the completion pass dispatches to verify `HEAD` and stamp `stage: BUILT`.

### Retirement of `needs-companion-plan-slice`

- `needs-companion-plan-slice` is no longer created as a fault hold: `settleNodeFormat` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) has no `needsCompanionPlanSliceHold` branch (verified with `rg 'needsCompanionPlanSliceHold' tools/tillr-drain/` returning no matches). Any `OBSTACLE: definition` report routes through the ordinary obstacle path.
- `ReasonNeedsCompanionPlanSlice` (`"needs-companion-plan-slice"`) remains defined in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) and [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) for reading historical store records.
- On startup, `(*Loop).runTrunkProofStep` in [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) runs `(*Loop).releaseLegacyNeedsCompanionPlanSliceFaults` ([`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go)), which clears any pre-existing `needs-companion-plan-slice` rows in `item_faults` so previously parked `item-design-*` items re-enter the planner without operator intervention.

---

## 3. Overlapping `build-pieces@v1` proposals run as one `build` (`D-PS3`)

In [`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go), `(*Loop).settleProposal` checks `hasOverlappingWritePieces(inner)` after `expandWorkflow` succeeds for a `build-pieces@v1` replacement and before `replaceProposalGraph`:

1. **Writing stages collected.** All stages in `inner.Stages` with `Access == "write"` and `Kind != "join"` are compared pairwise, regardless of `after` edges (both parallel and sequential pieces). Read-only stages (`scout`, `test-run`) are ignored, and proposals with fewer than 2 writing stages pass immediately.
2. **Scope normalization and derived-mirror handling.** Each entry in `WriteScope.Paths` is normalized with `filepath.ToSlash(path.Clean(raw))`.
   - `isDerivedPackMirrorPath` matches `"yolo-packs/tillr"`, `"yolo-packs/tillr/files/local/share/tillr"`, and any path with prefix `"yolo-packs/tillr/files/local/share/tillr/"`.
   - If a piece declares at least one non-mirror path, its derived pack-mirror entries are dropped from the overlap comparison (so disjoint `tools/tillr*` pieces that each list `yolo-packs/tillr/` stay disjoint; `joinmerge` reconciles derived mirror conflicts mechanically). If a piece declares only mirror paths (`packOnly`), those paths are kept.
   - When comparing a non-mirror piece against a `packOnly` piece, the non-mirror piece's paths are expanded via `boundary.ClaimCompanionPaths` so a source edit and a pack-only edit touching the same mirrored file are detected as overlapping.
   - Any writing piece with `WriteScope.Paths == nil` (`nilScope`) overlaps with every other writing piece.
3. **Symmetric containment predicate.** For every pair of distinct writing pieces `(A, B)`, any normalized paths `a` and `b` satisfying `a == b || a == "." || b == "." || workflow.InsideFence(a, []string{b}) || workflow.InsideFence(b, []string{a})` fail the check. Shared directory prefixes or directory-vs-file scopes overlap; distinct exact files in the same directory stay disjoint.
4. **Refusal and fallback to one `build`.** On overlap, `settleProposal` refuses the graph replacement with `rule = "proposal-overlapping-write-scope"` and detail `"pieces <idA> and <idB> share write paths (<pathA> overlaps <pathB>); running work as one build"`. `graph_revisions` records `after_graph = before_graph`, `d.Workflow` remains unchanged (`work` stays a single `build` stage), `plan` settles as `passed`, and `work` receives `plan`'s report under `### Previous stage report` without re-running `plan`.
5. **Prompt guidance.** [`config/tillr/plan-guidance.md`](../../config/tillr/plan-guidance.md) and [`config/tillr/workflows/planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json) (`plan` prompt) state that `build-pieces@v1` requires pairwise-disjoint `write_scope` across all writing pieces (naming exact files when sharing a directory) and that overlapping proposals collapse to one `build`.

---

## 4. Verification tests

- **Split-part filing, workflow short-circuit, and `classify` skip (`D-PS1`):**
  - [`tools/tillr-item/item/split_test.go`](../../tools/tillr-item/item/split_test.go): `TestFileAndExtendSplitPartWorkflowAndSeat`.
  - [`tools/tillr-drain/drain/workflow_defaults_test.go`](../../tools/tillr-drain/drain/workflow_defaults_test.go): `TestSplitPartWorkflowShortCircuitAndPreservation`.
  - [`tools/tillr-drain/drain/path_held_test.go`](../../tools/tillr-drain/drain/path_held_test.go): `TestSplitPartStaticClaimsAndClassifySkip`.
  - [`tools/tillr-drain/internal/boundary/delivery_write_paths_test.go`](../../tools/tillr-drain/internal/boundary/delivery_write_paths_test.go): `TestPlanDeliverySplitPartSkipClassify`.
- **`DECIDED` design dispatch, mechanical `waits-on-pieces` hold, and retired hold release (`D-PS2`):**
  - [`tools/tillr-drain/drain/sync_design_hold_test.go`](../../tools/tillr-drain/drain/sync_design_hold_test.go): `TestMirroredAcceptedDesignDispatchesPlannedBuildAndRetiresNeedsCompanionPlanSlice`, `TestReleaseLegacyNeedsCompanionPlanSliceFaultsOnStartup`, `TestDecidedDesignCompanionPlanCurrentHoldsOnWaitsOnPiecesAndCompletes`.
- **Overlapping `build-pieces@v1` proposal refusal (`D-PS3`):**
  - [`tools/tillr-drain/drain/graph_proposal_test.go`](../../tools/tillr-drain/drain/graph_proposal_test.go): `TestHasOverlappingWritePieces`, `TestProposalOverlappingWriteScopeInSettleProposal`.

---

## 5. Why it's this way

All three decisions below are **designer's decisions from the 2026-12-01 operator request**, which the owner may overturn. They operate within inherited owner rulings (`R-DT1` in [Design-to-planning transition](../design/tillr-design-to-planning-transition.md#11-the-2026-11-22-ruling), [`OQ-QM3`](../design/tillr-queue-mirrors-designs.md#OQ-QM3), [`OQ-PSS2`](../design/tillr-plan-step-and-seat-selection.md#OQ-PSS2), `R-SP1` and [`OQ-SP1`](../design/tillr-item-split.md#OQ-SP1), and [`OQ-PR4`](../tillr/decision-provenance-review.md#decision-ledger) / [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)) and [Landing principles](../design/landing-principles.md) ([§1](../design/landing-principles.md#1-a-refusal-must-be-a-verdict), [§4](../design/landing-principles.md#4-every-outcome-is-state-changing), [§5](../design/landing-principles.md#5-only-verdicts-charge), [§13](../design/landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), [§16](../design/landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)).

| ID | Ruling / Decision |
| :--- | :--- |
| <a id="D-PS1"></a>`D-PS1` | **Designer's decision (2026-12-01 operator request, overturnable by owner):** Pin every split part (`item-part-*`) to `single-worker@v1` at filing (`FileSplit` / `ExtendSplit`) and at workflow selection (`selectWorkflowFromStored`), and skip `classify` when `SplitPart.Paths` ∪ `SplitPart.SharedFiles` names only exact normalized files and delivery is unambiguously `repo`; fall back to `classify -> work` on `single-worker@v1` otherwise. |
| <a id="D-PS2"></a>`D-PS2` | **Designer's decision (2026-12-01 operator request, overturnable by owner):** Do not hold a zero-question `DECIDED` design with no companion plan without a model run (a `companionPlanMissing` hold would create a moverless hold violating `R-DT1` and [Landing principles §13](../design/landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) / [§16](../design/landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)). Retire `needs-companion-plan-slice`, clear legacy holds on startup, and hold zero-question `DECIDED` designs mechanically on `waits-on-pieces` via `decidedDesignState` / `companionPlanCurrent` once `<stem>-plan.md` is current and companion tasks remain unfinished. |
| <a id="D-PS3"></a>`D-PS3` | **Designer's decision (2026-12-01 operator request, overturnable by owner):** Refuse `build-pieces@v1` proposals with overlapping writing pieces in `settleProposal` (`proposal-overlapping-write-scope`) so `planned-build@v1` runs `work` as one `build` carrying `plan`'s report rather than re-running `plan` or serializing/colliding across overlapping pieces. |
