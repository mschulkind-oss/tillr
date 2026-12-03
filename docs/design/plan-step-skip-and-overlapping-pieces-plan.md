---
title: "When the plan step is skipped, and what a split proposal with overlapping write pieces does — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-03
planning-actions: none
depends-on:
  - plan-step-skip-and-overlapping-pieces.md
summary: "Implementation plan (ps1–ps3) for docs/design/plan-step-skip-and-overlapping-pieces.md: pin item-part-* split parts to single-worker@v1 with exact-file static claims (ps1), retire needs-companion-plan-slice holds and release legacy holds on startup (ps2), and refuse overlapping build-pieces@v1 proposals in settleProposal so work runs as one build (ps3)."
vantage:
  status-chip: true
---

# When the plan step is skipped, and what a split proposal with overlapping write pieces does — implementation plan

**Design:** [`plan-step-skip-and-overlapping-pieces.md`](./plan-step-skip-and-overlapping-pieces.md)
**Design stamped at:** `58b56c706ca94b4cd6226f5d5e18ccc80a892799`

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`ps1` through `ps3`), seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-PS1`](./plan-step-skip-and-overlapping-pieces.md#D-PS1)–[`D-PS3`](./plan-step-skip-and-overlapping-pieces.md#D-PS3)) translating the parent design. On `HEAD`, `decidedDesignState` and `companionPlanCurrent` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) already hold zero-question `DECIDED` designs mechanically on `waits-on-pieces`, while the remaining parts of `D-PS2` (retiring `needs-companion-plan-slice` and releasing legacy holds on startup) and all remaining parts of `D-PS1` and `D-PS3` are still to be built.

All three tasks are independent (`After: none`, `Waits on questions: none`) and touch disjoint areas across `tools/tillr-item/`, `tools/tillr-drain/`, `config/tillr/`, and `yolo-packs/tillr/`.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` (and `ps3` also touches `config/tillr/`) and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` file directly in `tools/tillr-drain/drain/` (place new helper logic in existing `internal/*` packages), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings.
2. **Module boundary (`go-edges`).** [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) imports only `tools/tillr` and must never import `tools/tillr-drain` or `tools/tillr-run`.
3. **Formatting, pack mirror, and `tillrdocs`.** Stage new Go files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md`.
4. **Companion stamp stability.** Tasks `ps1` through `ps3` must **not** edit [`plan-step-skip-and-overlapping-pieces.md`](./plan-step-skip-and-overlapping-pieces.md), keeping `**Design stamped at:**` valid while sibling tasks sync.

## Tasks

### Task ps1: Pin split parts (`item-part-*`) to `single-worker@v1` with exact-file static claims (`D-PS1`)

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item . -run 'Split' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/boundary -run 'Split|Workflow|StaticClaims|PlanDelivery' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `FileSplit` and `ExtendSplit` in [`tools/tillr-item/item/split.go`](../../tools/tillr-item/item/split.go) set `Workflow: SingleWorkerWorkflow` (`"single-worker@v1"`), `SeatExplicit: true`, and `Seat: "build"` (inheriting the parent's `Seat` when the parent seat is `"design"` or `"docs"`) on every split part's `RequestFiling` ([Section 2.2](./plan-step-skip-and-overlapping-pieces.md#22-specification), [`D-PS1`](./plan-step-skip-and-overlapping-pieces.md#D-PS1)).
  - **c2:** `selectWorkflowFromStored` in [`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go) short-circuits `strings.HasPrefix(row.ItemID, "item-part-")` with no recorded `workflow_selections` row to `(nil, singleWorkerWorkflow, "split-part", nil)` so unstarted split parts never enter `plan` even when `workflows.default.build` is `planned-build@v1`, while preserving existing `workflow_selections` rows for in-flight parts ([Section 2.2](./plan-step-skip-and-overlapping-pieces.md#22-specification), [`D-PS1`](./plan-step-skip-and-overlapping-pieces.md#D-PS1)).
  - **c3:** `planner.staticClaims` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) and `PlanDelivery` in [`tools/tillr-drain/internal/boundary/delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go) read `SplitPart.Paths` union `SplitPart.SharedFiles` from `item_splits` for `item-part-*`; when non-empty and every entry passes `NormalizeWritePaths` (exact repository-relative file paths with no directories, globs, or `..`), expand via `ClaimCompanionPaths` as Source 3 static claims and skip `classify` when `known == nil` or the split parent recorded `delivery.Kind == "repo"`. Otherwise fall back to `classify -> work` on `single-worker@v1` (never `planned-build@v1`) ([Section 2.2](./plan-step-skip-and-overlapping-pieces.md#22-specification), [Section 2.3](./plan-step-skip-and-overlapping-pieces.md#23-degenerate-inputs-existing-state-and-failure-modes), [`D-PS1`](./plan-step-skip-and-overlapping-pieces.md#D-PS1)).
  - **c4:** Targeted tests in `tools/tillr-item` and `tools/tillr-drain` cover `FileSplit` / `ExtendSplit` defaults, `selectWorkflowFromStored` short-circuiting and in-flight preservation, exact-file static claims vs directory/empty/fork fallback, `TestArchitecture`, `just format`, and `just pack-sync`.

### Task ps2: Retire `needs-companion-plan-slice` holds and release legacy holds on startup (`D-PS2`)

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./holdrules -run 'CompanionPlan|NeedsCompanionPlanSlice|SyncDesignHold|DecidedDesign' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Remove the `needsCompanionPlanSliceHold` branch from [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) and [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go) so `item-design-*` never creates a moverless `"needs you"` hold on `needs-companion-plan-slice` ([Section 3.2](./plan-step-skip-and-overlapping-pieces.md#32-specification-the-named-check-companionplancurrent-and-retirement-of-needs-companion-plan-slice), [`D-PS2`](./plan-step-skip-and-overlapping-pieces.md#D-PS2)).
  - **c2:** Retain `ReasonNeedsCompanionPlanSlice` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) for historical reads only, and add a startup release pass (mirroring `releaseStampGateSettleFaults` in [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go) and [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go)) that clears any existing `needs-companion-plan-slice` fault holds in `item_faults` ([Section 3.2](./plan-step-skip-and-overlapping-pieces.md#32-specification-the-named-check-companionplancurrent-and-retirement-of-needs-companion-plan-slice), [`D-PS2`](./plan-step-skip-and-overlapping-pieces.md#D-PS2)).
  - **c3:** Update and add targeted tests in [`tools/tillr-drain/drain/sync_design_hold_test.go`](../../tools/tillr-drain/drain/sync_design_hold_test.go) covering retired `needs-companion-plan-slice` holds, startup release of legacy `needs-companion-plan-slice` fault holds, zero-question `DECIDED` design with no companion plan dispatching, zero-question `DECIDED` design with current `<stem>-plan.md` and unfinished `item-<slug>-*` holding mechanically on `waits-on-pieces` via `decidedDesignState` / `companionPlanCurrent`, and completion pass dispatching once all companion tasks finish ([Section 3.2](./plan-step-skip-and-overlapping-pieces.md#32-specification-the-named-check-companionplancurrent-and-retirement-of-needs-companion-plan-slice), [Section 3.3](./plan-step-skip-and-overlapping-pieces.md#33-degenerate-inputs-and-edge-cases), [`D-PS2`](./plan-step-skip-and-overlapping-pieces.md#D-PS2)).
  - **c4:** Run `TestArchitecture`, `just format`, and `just pack-sync`.

### Task ps3: Refuse overlapping `build-pieces@v1` proposals in `settleProposal` and run `work` as one `build` (`D-PS3`)

- **Seat:** build
- **Workflow:** single-worker@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Proposal|Overlap|GraphProposal' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Add `hasOverlappingWritePieces` in `settleProposal` ([`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go), keeping `TestArchitecture` green) after `expandWorkflow` succeeds for `build-pieces@v1` and before `replaceProposalGraph`: collect all `Access == "write"` stages (sequential or parallel); accept when fewer than 2 writing stages exist; normalize paths with `filepath.ToSlash(path.Clean(p))`; drop purely derived `yolo-packs/tillr` / `yolo-packs/tillr/files/local/share/tillr/` entries on pieces that also declare non-mirror paths (keeping them for pack-only pieces and comparing 1-to-1 `ClaimCompanionPaths` against pack-only pieces); treat `WriteScope.Paths == nil` as overlapping; and detect symmetric overlap via `a == b || workflow.InsideFence(a, []string{b}) || workflow.InsideFence(b, []string{a})` ([Section 4.2](./plan-step-skip-and-overlapping-pieces.md#42-exact-overlap-predicate-hasoverlappingwritepieces), [`D-PS3`](./plan-step-skip-and-overlapping-pieces.md#D-PS3)).
  - **c2:** On overlap, refuse the graph replacement with `rule = "proposal-overlapping-write-scope"` and detail naming the overlapping pieces and paths, recording `after_graph = before_graph` in `graph_revisions` and leaving `d.Workflow` unchanged so `plan` settles `passed` and `work` runs as one `build` carrying `### Previous stage report` ([Section 4.3](./plan-step-skip-and-overlapping-pieces.md#43-refusal-record-brief-handoff-and-guidance-update), [`D-PS3`](./plan-step-skip-and-overlapping-pieces.md#D-PS3)).
  - **c3:** Update [`config/tillr/plan-guidance.md`](../../config/tillr/plan-guidance.md) and [`config/tillr/workflows/planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json) (`plan` prompt) to state that `build-pieces@v1` requires pairwise-disjoint `write_scope` across writing pieces (exact files when sharing a directory) and overlapping proposals collapse to one `build` ([Section 4.3](./plan-step-skip-and-overlapping-pieces.md#43-refusal-record-brief-handoff-and-guidance-update), [`D-PS3`](./plan-step-skip-and-overlapping-pieces.md#D-PS3)).
  - **c4:** Targeted tests in `tools/tillr-drain/drain` cover overlapping directories, directory-vs-file overlap, disjoint exact files in one directory, disjoint modules sharing only `yolo-packs/tillr/`, single writing piece with `test-run`, pack-only piece vs source piece, sequential vs parallel overlap, `TestArchitecture`, `just format`, and `just pack-sync`.
