---
title: "Removing the design workflow's upfront open step — implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-03
planning-actions: none
depends-on:
  - design-workflow-open-step.md
  - tillr-designer-scouts.md#OQ-RD1
  - tillr-designer-scouts-plan.md
summary: "Built on 2026-12-03: RequestDefaultWorkflow[\"design\"] in tools/tillr-item/item/request.go is now SingleWorkerWorkflow (\"single-worker@v1\"), while scouted-design@v1.json, design-from-scouts@v1.json, and workflowProposalOnlyPredecessors remain intact for in-flight and opt-in graphs; design-workflow-open-step.md and this companion plan are stamped BUILT."
vantage:
  status-chip: true
---

# Removing the design workflow's upfront `open` step — implementation plan

**Design:** [`design-workflow-open-step.md`](./design-workflow-open-step.md)
**Design stamped at:** `758d77fe5ddf39c29d810fac2259de1880431d1f`
**Tree surveyed at:** `a3c1d252e68f` (2026-12-03)

Decision [`D-DWO1`](./design-workflow-open-step.md#D-DWO1) and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) Option A (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)) are the designer's decisions (`[designer]`), which the owner may overturn. `D-DWO1` is now built (`RequestDefaultWorkflow["design"] = SingleWorkerWorkflow` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)); [Task `rs4`](./tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology) in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) retains the remaining design-session briefing updates.

## Ground truth on HEAD

- **`RequestDefaultWorkflow["design"]` is `SingleWorkerWorkflow` (`"single-worker@v1"`) ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)):** both `"build"` and `"design"` map to `SingleWorkerWorkflow`, matching [`D-DWO1`](./design-workflow-open-step.md#D-DWO1) and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) Option A.
- **Workflow templates and proposal-only report forwarding are intact:** [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`config/tillr/workflows/design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), `replaceProposalGraph` ([`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go)), and `workflowProposalOnlyPredecessors` / `proposalPredecessorReport` ([`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go)) remain live on `HEAD`.
- **Prerequisites `rs1`–`rs3` are built (`6237e76a`, `f998e4cf`, `a29ecca3`) and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) is settled as Option A:** `D-DWO1` is built and verified (`go -C tools/tillr-item test . ./item -run 'Request|Workflow'`, `go -C tools/tillr test ./installprefix -run '^TestInstalledPrefixRunsOutsideTheCheckout$'`, `go -C tools/tillr-drain test ./drain -run 'ScoutedDesign|ProposalOnly'`).

## Tasks

### Task dwo1: Verify shipped design-workflow default after Task rs4 and settle the open-step design

After `item-tillr-designer-scouts-rs4` lands [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) Option A (matching [`D-DWO1`](./design-workflow-open-step.md#D-DWO1)), inspect `HEAD` (`tools/tillr-item/item/request.go`, `config/tillr/workflows/scouted-design@v1.json`, `config/tillr/workflows/design-from-scouts@v1.json`, and `tools/tillr-drain/drain/node_outputs.go`) and settle [`docs/design/design-workflow-open-step.md`](./design-workflow-open-step.md), this companion plan, and the corresponding entry in [`docs/tillr/roadmap.md`](../tillr/roadmap.md).

- **Seat:** `design`
- **Workflow:** `single-worker@v1`
- **After:** item-tillr-designer-scouts-rs4
- **Waits on questions:** none
- **Verify:** `uvx vantage-check docs/design/design-workflow-open-step.md docs/design/design-workflow-open-step-plan.md docs/tillr/roadmap.md && tools/gate/repo-gate documents HEAD~1 HEAD && tools/gate/repo-gate design-citations`
- **Criteria:**
  - **c1:** Confirm on `HEAD` after `item-tillr-designer-scouts-rs4` lands that `RequestDefaultWorkflow["design"]` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) switched to `single-worker@v1` ([`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) Option A, matching [`D-DWO1`](./design-workflow-open-step.md#D-DWO1)), and that [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`config/tillr/workflows/design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), and `workflowProposalOnlyPredecessors` in [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) remain intact.
  - **c2:** Update [`docs/design/design-workflow-open-step.md`](./design-workflow-open-step.md) (including [`D-DWO1`](./design-workflow-open-step.md#D-DWO1)'s `Built` column and status stamp) and [`docs/design/design-workflow-open-step-plan.md`](./design-workflow-open-step-plan.md) to `stage: BUILT` (recording the landing commit and verification evidence), and update [`docs/tillr/roadmap.md`](../tillr/roadmap.md) if needed so `uvx vantage-check`, `documents`, and `design-citations` pass.
