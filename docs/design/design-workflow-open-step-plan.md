---
title: "Removing the design workflow's upfront open step — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - design-workflow-open-step.md
  - tillr-designer-scouts.md#OQ-RD1
  - tillr-designer-scouts-plan.md
summary: "Surveyed at commit 2127d3a570d1: RequestDefaultWorkflow[\"design\"] in tools/tillr-item/item/request.go is still \"scouted-design@v1\" and Tasks rs1 through rs3 of tillr-designer-scouts-plan.md are built on HEAD, so the code change is already tracked by item-tillr-designer-scouts-rs4 (waiting only on OQ-RD1). Task dwo1 holds behind item-tillr-designer-scouts-rs4 and OQ-RD1 to verify the shipped default and settle design-workflow-open-step.md without filing a duplicate build item."
vantage:
  status-chip: true
---

# Removing the design workflow's upfront `open` step — implementation plan

**Design:** [`design-workflow-open-step.md`](./design-workflow-open-step.md)
**Design stamped at:** `602060857e7a3264f8eb0ee7b128fe243972ac97`
**Tree surveyed at:** `2127d3a570d1` (2026-12-02)

Decision [`D-DWO1`](./design-workflow-open-step.md#D-DWO1) and this plan's task cut are the designer's decisions (`[designer]`), which the owner may overturn via [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) in [`tillr-designer-scouts.md`](./tillr-designer-scouts.md). Because the implementation slice is already owned by [Task `rs4`](./tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology) (`item-tillr-designer-scouts-rs4`) in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md), this companion plan declares no duplicate build task and holds close-out behind `item-tillr-designer-scouts-rs4` and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) ([per-step question holds](./tillr-per-step-question-holds.md)).

## Ground truth on HEAD

- **`RequestDefaultWorkflow["design"]` is still `"scouted-design@v1"` ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)):** `RequestDefaultWorkflow["build"]` is `SingleWorkerWorkflow`, while `"design"` still maps to `"scouted-design@v1"`.
- **Workflow templates and proposal-only report forwarding are intact:** [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`config/tillr/workflows/design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), `replaceProposalGraph` ([`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go)), and `workflowProposalOnlyPredecessors` / `proposalPredecessorReport` ([`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go)) remain live on `HEAD`.
- **Prerequisites `rs1`–`rs3` are built (`6237e76a`, `f998e4cf`, `a29ecca3`):** [Task `rs4`](./tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology) (`item-tillr-designer-scouts-rs4`) in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) now waits only on [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1).

## Tasks

### Task dwo1: Verify shipped design-workflow default after Task rs4 and settle the open-step design

After `item-tillr-designer-scouts-rs4` lands the owner's ruling on [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1), inspect `HEAD` (`tools/tillr-item/item/request.go`, `config/tillr/workflows/scouted-design@v1.json`, `config/tillr/workflows/design-from-scouts@v1.json`, and `tools/tillr-drain/drain/node_outputs.go`) and settle [`docs/design/design-workflow-open-step.md`](./design-workflow-open-step.md), this companion plan, and the corresponding entry in [`docs/tillr/roadmap.md`](../tillr/roadmap.md).

- **Seat:** `design`
- **Workflow:** `single-worker@v1`
- **After:** item-tillr-designer-scouts-rs4
- **Waits on questions:**
  - [`docs/design/tillr-designer-scouts.md#OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) — chooses whether a design item starts directly in one warm writing designer session (Option A, matching `D-DWO1`) or keeps the separate upfront `open` step (Option B, overturning `D-DWO1`)
- **Verify:** `uvx vantage-check docs/design/design-workflow-open-step.md docs/design/design-workflow-open-step-plan.md docs/tillr/roadmap.md && tools/gate/repo-gate documents && tools/gate/repo-gate design-citations`
- **Criteria:**
  - **c1:** Confirm on `HEAD` after `item-tillr-designer-scouts-rs4` lands whether `RequestDefaultWorkflow["design"]` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) switched to `single-worker@v1` (Option A of [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1), matching [`D-DWO1`](./design-workflow-open-step.md#D-DWO1)) or kept `scouted-design@v1` (Option B, overturning [`D-DWO1`](./design-workflow-open-step.md#D-DWO1)), and that [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`config/tillr/workflows/design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), and `workflowProposalOnlyPredecessors` in [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) remain intact.
  - **c2:** Update [`docs/design/design-workflow-open-step.md`](./design-workflow-open-step.md) (including [`D-DWO1`](./design-workflow-open-step.md#D-DWO1)'s `Built` column and status stamp) and [`docs/design/design-workflow-open-step-plan.md`](./design-workflow-open-step-plan.md) to `stage: BUILT` (under Option A, recording the landing commit and verification evidence) or `stage: SUPERSEDED` (under Option B, citing the [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) ruling), and update [`docs/tillr/roadmap.md`](../tillr/roadmap.md) if needed so `uvx vantage-check`, `documents`, and `design-citations` pass.
