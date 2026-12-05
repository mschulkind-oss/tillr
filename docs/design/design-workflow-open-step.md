---
title: "Removing the design workflow's upfront open step"
status: accepted
stage: BUILT
updated: 2026-12-05
tags:
  - tillr
  - drain
  - design
  - workflows
  - scouts
summary: "Measures the scouted-design@v1 open step against the store on 2026-12-01 (0 of 96 runs produced a proposal in the primary window; 3 of 110 overall; 1,198 minutes and $124.48 spent), confirms that write reuses zero session context from open (0 of 68 pairs shared a session ID; write receives only open's narrative node-report.md via workflowProposalOnlyPredecessors when no proposal is written), decides as D-DWO1 to remove open from the default design request workflow rather than tightening it, and records D-DWO1 as built in f2d0dda7 (RequestDefaultWorkflow[\"design\"] switched to single-worker@v1 while keeping scouted-design@v1.json, design-from-scouts@v1.json, and workflowProposalOnlyPredecessors intact) and verified after Task rs4 landed in ba3da96a."
next: "None — D-DWO1 (f2d0dda7) and Task rs4 (ba3da96a) are both built and verified on HEAD."
depends-on:
  - ./tillr-designer-scouts.md
  - ./tillr-designer-scouts.md#OQ-RD1
  - ./tillr-designer-scouts-plan.md
  - ../reference/tillr-item-graphs.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# Removing the design workflow's upfront `open` step

**Status:** Built (`f2d0dda7`, 2026-12-03; verified on `01fbb11837ba`, 2026-12-05, after Task `rs4` landed in `ba3da96a`). `RequestDefaultWorkflow["design"]` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) is `SingleWorkerWorkflow` (`"single-worker@v1"`), while [`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), and `workflowProposalOnlyPredecessors` in [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) remain intact for in-flight and opt-in graphs. Prerequisite Tasks `rs1`–`rs4` in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) are built on `HEAD` (`6237e76a`, `f998e4cf`, `a29ecca3`, `ba3da96a`), and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) is settled as Option A (designer's decision under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)). Decision [`D-DWO1`](#D-DWO1) in the [Decision Ledger](#decision-ledger) and [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) are **designer's decisions, not owner rulings**, and the owner may overturn them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

> **In short.** The `open` step of [`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json) exists solely to emit an optional `graph.proposal` that fans out scouts, yet it emitted one in only 3 of 110 runs (0 of 96 in the primary measured window) while `write` reuses none of `open`'s session context. Removing `open` from the default design workflow eliminates 100% of that cold-start tax instead of paying a smaller tax on every item.

**Why it matters.** Across 110 `open` runs recorded between 2026-11-25 and 2026-12-01, `open` spent 1,198.0 minutes (median 6.35 minutes) and $124.48, and in 97.3% of runs produced neither a graph revision nor a node artifact.

**The shape.** Change the default workflow for `design`-seat requests (`RequestDefaultWorkflow` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go)) from `scouted-design@v1` to `single-worker@v1`, starting each design item directly in one warm writing session while keeping [`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), and `workflowProposalOnlyPredecessors` intact for in-flight and opt-in graphs.

**Cost.** Design requests no longer run a graph-level upfront scout-planning stage by default; items that want explicit graph-level scout fan-out must opt into `scouted-design@v1` or use in-session read-only scouts ([`tillr-designer-scouts.md`](./tillr-designer-scouts.md)).

**Start at [Section 1](#1-what-the-open-step-is-meant-to-produce-and-how-often-it-did)** for the store measurement, [Section 2](#2-what-the-write-step-reuses-from-open-today) for what `write` reuses today, and [Section 3](#3-decision-remove-open-from-the-default-design-workflow-d-dwo1) for the decision and follow-up build item.

**Needs your ruling:** None — [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) in [`tillr-designer-scouts.md`](./tillr-designer-scouts.md) is settled as Option A (matching [`D-DWO1`](#D-DWO1)) as a designer's decision under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); the owner may overturn either.

**Reads with:** [`design-workflow-open-step-plan.md`](./design-workflow-open-step-plan.md) (companion implementation plan recording close-out Task `dwo1` after `item-tillr-designer-scouts-rs4`), [`tillr-designer-scouts.md`](./tillr-designer-scouts.md) (owns [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) and the in-session Tier-1 scout split), [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) (owns [Task `rs4`](./tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology)), and [`tillr-item-graphs.md`](../reference/tillr-item-graphs.md) (documents `scouted-design@v1`, `design-from-scouts@v1`, and `RequestDefaultWorkflow`).

---

## 1. What the `open` step is meant to produce and how often it did

### 1.1 Intended output of `open`

When an operator or the whale files a `design`-seat request with `tillr item request --seat design`, `RequestDefaultWorkflow` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) assigns [`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json). That workflow has two stages:

1. **`open`** (`kind: "agent"`, `seat: "design"`, `access: "read_only"`): declares one optional output, `"proposal": "graph.proposal"`, with `"may_replace": { "write": ["design-from-scouts@v1"] }`. Its sole job is to read the item and decide whether scout work must be planned, fenced, or judged apart; if so, it writes a JSON `proposal` artifact naming `target: "write"`, `workflow: "design-from-scouts@v1"`, and `args.prompts` (up to 8 bounded scout prompts). When accepted by `replaceProposalGraph` in [`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go), the store records a `node_artifacts` row (`name = 'proposal'`, `type = 'graph.proposal'`) and an accepted `graph_revisions` row (`rule = ''`), replacing `write` with `design-from-scouts@v1` (`write/scout-1..N` emitting `findings` markdown files into `write/join`). Otherwise, `open` is meant to write no file and exit so `write` runs directly.
2. **`write`** (`kind: "agent"`, `seat: "design"`, `access: "write"`): writes, verifies, and commits the design deliverable.

### 1.2 Store measurement (2026-11-25 through 2026-12-01)

Queried read-only from the live store (`runs`, `graph_revisions`, and `node_artifacts`) on 2026-12-01 across all 439 `design`-seat runs recorded between 2026-11-25 06:03Z and 2026-12-01 16:51Z:

| Population | `open` runs | Accepted `graph_revisions` | Refused `graph_revisions` | `proposal` `node_artifacts` | Median duration | Total duration | Total cost (USD) |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Primary design backend window (2026-11-25 06:03Z – 2026-12-01 01:43Z; matches request) | 96 | 0 (0.0%) | 0 | 0 | 8.09 min | 1,178.0 min | $120.59 *(90 with cost)* |
| Secondary profile run (before 2026-12-01 13:00Z) | 1 | 0 (0.0%) | 0 | 0 | 0.40 min | 0.4 min | $0.36 |
| Recent burst (2026-12-01 13:22Z – 16:51Z) | 13 | 3 (23.1%) | 0 | 3 | 1.40 min | 19.6 min | $3.53 |
| **All `scouted-design@v1` `open` runs** *(96 distinct items)* | **110** | **3 (2.7%)** | **0** | **3** | **6.35 min** | **1,198.0 min** | **$124.48** *(104 with cost)* |

Three facts stand out:

1. **97.3% of `open` runs (107 of 110; 96 of 96 in the primary window) produced neither a graph revision nor a node artifact.** Every single one of those 107 runs exited with `state = 'exited'` and zero `graph.proposal` output, leaving the workflow graph completely unchanged.
2. **In the primary 96-run window, `open` behaved like an unbudgeted cold research pass.** Rather than exiting quickly, `open` ran for a median of 8.09 minutes (up to 103.55 minutes), burning 1,178.0 minutes and $120.59 without once proposing scouts.
3. **Even on the 3 items where `open` did propose `design-from-scouts@v1`**, the expanded `write/scout-*` nodes ran 9 times for 98.8 total minutes ($7.70), and the 3 cold `write/join` runs that followed still spent a median of 5.88 minutes ($2.85 total) making 15–17 direct file reads and 13–15 search-bash calls each.

---

## 2. What the `write` step reuses from `open` today

| Carried state | Reused by `write`? | Code and store evidence |
| :--- | :--- | :--- |
| **Backend session context** (session ID, conversation history, prompt cache) | **No** | In [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), `spec.SessionID` is populated only for `DesignContinuationFrom`, `stageWorkerSession`, `stageInfrastructureSession`, and `stageComment` — never from a workflow predecessor node. When `spec.SessionID` is empty, `sessionIDFor` ([`model_aliases.go`](../../tools/tillr-drain/drain/model_aliases.go), called from [`stage.go`](../../tools/tillr-drain/drain/stage.go)) generates a new UUID. Across all 131 `(open, write)` pairs in the store (68 with both reports on disk, 63 with at least one report absent), **0 of 68 shared a session ID** and **68 of 68 had distinct session IDs**. |
| **Lane worktree (`spec.Continue`)** | **Directory only; zero repo state** | `loop.go` sets `spec.Continue = true` for `NodeIndex > 0` (when not a fresh retry or fresh node stage), retaining the lane worktree directory. Because `open` is `read_only` (writes no repository files and creates no commits), the worktree is byte-identical to the item's base commit. |
| **`open`'s narrative `node-report.md` (`D-RD4`)** | **Yes, when `open` proposes nothing** | When `w.Revision == 0` and `open` has no accepted `graph_revisions` row, `workflowProposalOnlyPredecessors` and `proposalPredecessorReport` in [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) (called from `loop.go`) inject both `open`'s report path (`Read the previous node report: ...`) and its full text quoted verbatim under `Previous node report:` into `write`'s brief (`workflowNodeBrief` in [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)). Across 97 `open` reports on disk, the median size is 9,432 bytes (mean 10,980 bytes, max 32,467 bytes). |
| **Declared `proposal` artifact** | **Only on the 3 of 110 runs that wrote one** | When `open` writes `proposal`, `write` never runs; `replaceProposalGraph` replaces `write` with `design-from-scouts@v1` (`write/scout-*` -> `write/join`). `write/join` receives the scouts' `findings` markdown files and does **not** receive `open`'s `node-report.md` (`w.Revision > 0` and `join` declares explicit `inputs`). |

In short, `write` **never** reuses `open`'s session context or prompt cache. In the 97.3% of runs where `open` proposes nothing, the only substantive handoff is `open`'s ~10 KB narrative `node-report.md` pasted into a cold `write` brief — and that prose handoff did not prevent `write` from re-reading the tree from scratch (across the 109 `write` runs in the store, median duration was 15.42 minutes, total cost was $231.33, 0 of 109 called an in-session subagent, and the 44 runs with tool counts recorded made a median of 52.5 direct reads and 23.5 search-bash calls).

---

## 3. Decision: remove `open` from the default design workflow (`D-DWO1`)

### 3.1 Comparing the two options

| Option | Behavior | Cost on every design item | Trade-offs | Verdict |
| :--- | :--- | :--- | :--- | :--- |
| **A. Remove `open` from the default design workflow** | `RequestDefaultWorkflow["design"]` changes from `scouted-design@v1` to `single-worker@v1`. Every new design request starts directly in one warm writing `design` session that can launch read-only `scout` subagents on demand (Tier-1 scouts and authoring skills from `rs2` in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) are already built in `f998e4cf`). | Zero upfront cold-start overhead; zero extra drain-pass round-trip. | Eliminates 100% of the 1,198-minute / $124.48 `open` tax; keeps framing, reading, scout dispatch, and drafting in one warm session; aligns with Option A of [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1). | **Chosen ([`D-DWO1`](#D-DWO1)).** |
| **B. Keep `open`, tightened to produce `proposal` or exit at once** | Keep `scouted-design@v1` as default, add a hard turn/time limit or terse prompt on `open` so it either writes `proposal` or exits immediately. | One cold session start + brief load + drain pass on 100% of items (even the 13 fast runs on 2026-12-01 averaged 1.51 minutes and $0.27 each, still proposing nothing 10 of 13 times). | Still splits every item into two cold sessions (`0` session reuse); still forces scout decomposition before drafting reveals real unknowns; adds a turn/time cap that conflicts with `R1` of [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md). | **Rejected.** |

### 3.2 Specification and boundaries

Under [`D-DWO1`](#D-DWO1) (**designer's decision; the owner may overturn via [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1)**):

1. **Default workflow for `design` requests:** `RequestDefaultWorkflow` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) maps `"design"` to `SingleWorkerWorkflow` (`single-worker@v1`), matching `"build"` and every other seat.
2. **In-flight items and legacy workflow files:** [`config/tillr/workflows/scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json) and [`config/tillr/workflows/design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json) remain tracked on disk and valid so any stored item already running `scouted-design@v1` or an expanded `design-from-scouts@v1` settles cleanly with zero store migration, and an explicit opt-in still works.
3. **Report forwarding (`D-RD4`) stays intact:** `workflowProposalOnlyPredecessors` and `proposalPredecessorReport` in [`tools/tillr-drain/drain/node_outputs.go`](../../tools/tillr-drain/drain/node_outputs.go) remain unchanged so `planned-build@v1` and any explicit `scouted-design@v1` run continue to forward predecessor reports when no graph replacement is proposed.
4. **Concurrency, degenerate inputs, and failure paths:** Removing `open` introduces no new state writer, timer, or retry path. `single-worker@v1` is already the drain's built-in one-node workflow (requiring a commit on `design` requests, carrying the same request criteria and roadmap-link instructions on the `design` seat).
5. **Forbidden behavior:** Do not delete `scouted-design@v1.json` or `design-from-scouts@v1.json` while stored items may reference them; do not silently rewrite existing `items.workflow` rows in the store.
6. **What done looks like:** Filing `tillr item request --seat design ...` records `workflow = "single-worker@v1"` in `items` and dispatches one `design` writing run with zero `open` runs in `runs`; existing `scouted-design@v1` / `design-from-scouts@v1` unit tests continue to pass alongside updated `RequestDefaultWorkflow` and doc-parity tests.

---

## 4. Follow-up build item

Because the owner's topology ruling already lives in [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1) and the build plan already tracks this exact slice, no duplicate question is filed here:

1. **Primary build items:** `RequestDefaultWorkflow["design"] = SingleWorkerWorkflow` landed in `f2d0dda7` (2026-12-03), and **[Task `rs4`: Apply the ruled design-workflow session topology](./tillr-designer-scouts-plan.md#task-rs4-apply-the-ruled-design-workflow-session-topology)** (`item-tillr-designer-scouts-rs4`) in [`tillr-designer-scouts-plan.md`](./tillr-designer-scouts-plan.md) landed the remaining design-session briefing and skill updates in `ba3da96a` (2026-12-05).
2. **Close-out task:** **[Task `dwo1`](./design-workflow-open-step-plan.md#task-dwo1-verify-shipped-design-workflow-default-after-task-rs4-and-settle-the-open-step-design)** in [`design-workflow-open-step-plan.md`](./design-workflow-open-step-plan.md) verified both landings on `01fbb11837ba` (2026-12-05) and settled this design as `BUILT`.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-DWO1"></a>`D-DWO1` | **Designer's decision from an operator request; the owner may overturn this via [`OQ-RD1`](./tillr-designer-scouts.md#OQ-RD1).** Remove the upfront `open` step from the default `design`-seat request workflow by changing `RequestDefaultWorkflow["design"]` from `scouted-design@v1` to `single-worker@v1`, keeping [`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), [`design-from-scouts@v1.json`](../../config/tillr/workflows/design-from-scouts@v1.json), and `workflowProposalOnlyPredecessors` intact for in-flight and opt-in graphs. | 2026-12-01, designer | [Section 3](#3-decision-remove-open-from-the-default-design-workflow-d-dwo1), [Section 4](#4-follow-up-build-item) | Yes (`f2d0dda7`, 2026-12-03; Task `rs4` landed in `ba3da96a`, 2026-12-05; verified on `01fbb11837ba` with `RequestDefaultWorkflow["design"] = SingleWorkerWorkflow` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go), intact workflow templates and `workflowProposalOnlyPredecessors`, and `go -C tools/tillr-item test -timeout 60s . ./item -run 'Request|Workflow'`) |
