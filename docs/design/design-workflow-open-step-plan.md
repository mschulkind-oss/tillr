---
title: "Removing the design workflow's upfront open step — implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-05
planning-actions: none
depends-on:
  - design-workflow-open-step.md
  - tillr-designer-scouts.md#OQ-RD1
  - tillr-designer-scouts-plan.md
summary: "Built in f2d0dda7 (2026-12-03) and verified on 01fbb11837ba (2026-12-05) after Task rs4 landed in ba3da96a: RequestDefaultWorkflow[\"design\"] in tools/tillr-item/item/request.go is SingleWorkerWorkflow (\"single-worker@v1\"), while scouted-design@v1.json, design-from-scouts@v1.json, and workflowProposalOnlyPredecessors remain intact for in-flight and opt-in graphs; design-workflow-open-step.md and this companion plan are settled as BUILT."
vantage:
  status-chip: true
---

# Removing the design workflow's upfront `open` step — implementation plan

**Design:** [`design-workflow-open-step.md`](./design-workflow-open-step.md)
**Tree surveyed at:** `01fbb11837ba` (2026-12-05)

Decision [`D-DWO1`](./design-workflow-open-step.md#D-DWO1) and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) Option A (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)) are the designer's decisions (`[designer]`), which the owner may overturn. `D-DWO1` landed in `f2d0dda7` (`RequestDefaultWorkflow["design"] = SingleWorkerWorkflow` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)), and [Task `rs4`](./tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology) in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) landed the remaining design-session briefing and skill updates in `ba3da96a`.

## Ground truth on HEAD

- **`RequestDefaultWorkflow["design"]` is `SingleWorkerWorkflow` (`"single-worker@v1"`) ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)):** landed in `f2d0dda7` and confirmed on `01fbb11837ba`; both `"build"` and `"design"` map to `SingleWorkerWorkflow`, matching [`D-DWO1`](./design-workflow-open-step.md#D-DWO1) and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) Option A.
- **Workflow templates and proposal-only report forwarding are intact:** [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`config/tillr/workflows/design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), `replaceProposalGraph` ([`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go)), and `workflowProposalOnlyPredecessors` / `proposalPredecessorReport` ([`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go)) remain live on `01fbb11837ba`.
- **Prerequisites `rs1`–`rs4` are built (`6237e76a`, `f998e4cf`, `a29ecca3`, `ba3da96a`) and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) is settled as Option A:** `D-DWO1` (`f2d0dda7`) and Task `rs4` (`ba3da96a`) are verified on `01fbb11837ba` (`go -C tools/tillr-item test -timeout 60s . ./item -run 'Request|Workflow'`, `uvx vantage-check`, `tools/gate/repo-gate documents`, and `tools/gate/repo-gate design-citations`).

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
