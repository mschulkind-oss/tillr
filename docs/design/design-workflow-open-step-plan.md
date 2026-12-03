---
title: "Removing the design workflow's upfront open step — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-03
planning-actions: none
depends-on:
  - design-workflow-open-step.md
  - tillr-designer-scouts.md#OQ-RD1
  - tillr-designer-scouts-plan.md
summary: "Surveyed at commit c2b861baaf04: RequestDefaultWorkflow[\"design\"] in tools/tillr-item/item/request.go is still \"scouted-design@v1\" and Tasks rs1 through rs3 of tillr-designer-scouts-plan.md are built on HEAD, while OQ-RD1 settled as Option A under the open-question gate, unblocking item-tillr-designer-scouts-rs4. Task dwo1 waits only on item-tillr-designer-scouts-rs4 to verify the shipped default and settle design-workflow-open-step.md without filing a duplicate build item."
vantage:
  status-chip: true
---

# Removing the design workflow's upfront `open` step — implementation plan

**Design:** [`design-workflow-open-step.md`](./design-workflow-open-step.md)
**Design stamped at:** `81e43c38aa27fbe6a9a7f5fa7fdb953164543329`
**Tree surveyed at:** `c2b861baaf04` (2026-12-03)

Decision [`D-DWO1`](./design-workflow-open-step.md#D-DWO1), [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) Option A (pruned under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)), and this plan's task cut are the designer's decisions (`[designer]`), which the owner may overturn. Because the implementation slice is already owned by [Task `rs4`](./tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology) (`item-tillr-designer-scouts-rs4`) in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md), this companion plan declares no duplicate build task and holds close-out behind `item-tillr-designer-scouts-rs4` with zero open questions.

## Ground truth on HEAD

- **`RequestDefaultWorkflow["design"]` is still `"scouted-design@v1"` ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)):** `RequestDefaultWorkflow["build"]` is `SingleWorkerWorkflow`, while `"design"` still maps to `"scouted-design@v1"`.
- **Workflow templates and proposal-only report forwarding are intact:** [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`config/tillr/workflows/design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), `replaceProposalGraph` ([`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go)), and `workflowProposalOnlyPredecessors` / `proposalPredecessorReport` ([`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go)) remain live on `HEAD`.
- **Prerequisites `rs1`–`rs3` are built (`6237e76a`, `f998e4cf`, `a29ecca3`) and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) is settled as Option A:** [Task `rs4`](./tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology) (`item-tillr-designer-scouts-rs4`) in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) waits on zero open questions.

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
