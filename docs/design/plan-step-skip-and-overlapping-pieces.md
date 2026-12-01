---
title: "When the plan step is skipped, and what a split proposal with overlapping write pieces does"
status: accepted
stage: DECIDED
updated: 2026-12-01
tags:
  - tillr
  - drain
  - planning
  - workflows
  - split
  - design
summary: "Settles three workflow-planning decisions from the 2026-12-01 measurement of 48 plan-step runs, checked against landing principles and shared-path serialization: (1) every split part (`item-part-*`) goes straight to `build` (`single-worker@v1`), skipping `planned-build@v1` and also skipping `classify` when `SplitPart.Paths` already names exact files with no fork ambiguity (`D-PS1`); (2) an `item-design-*` item whose document is at `DECIDED` with no companion plan is NOT held without a model run — `needs-companion-plan-slice` is retired so the item writes `<stem>-plan.md` (or stamps `BUILT`), while `companionPlanCurrent` in `plan.go` holds zero-question `DECIDED` designs on `waits-on-pieces` without a model run once `<stem>-plan.md` exists and is current (`D-PS2`); and (3) a `build-pieces@v1` proposal whose writing pieces share write paths is refused as a graph replacement (`proposal-overlapping-write-scope` in `settleProposal`) so `planned-build@v1` runs `work` as one `build` without re-running `plan` (`D-PS3`)."
next: "Build three slices: pin `item-part-*` to `single-worker@v1` with exact-file static claims (D-PS1), retire `needs-companion-plan-slice` and extend `companionPlanCurrent` to zero-question `DECIDED` designs (D-PS2), and add `proposal-overlapping-write-scope` fallback in `settleProposal` (D-PS3). D-PS1 through D-PS3 in the Decision Ledger are designer's decisions from an operator request that the owner may overturn."
depends-on:
  - landing-principles.md
  - tillr-shared-path-serialization.md
  - tillr-plan-step-and-seat-selection.md
  - tillr-design-to-planning-transition.md
  - tillr-queue-mirrors-designs.md
  - tillr-item-split.md
vantage:
  status-chip: true
---

# When the plan step is skipped, and what a split proposal with overlapping write pieces does

**Status:** 2026-12-01, verified at `19ecd049`. Partly addressed by prior commits on `HEAD` (`fdb11592` defaulted `RequestDefaultWorkflow["build"]` to `single-worker@v1`, and `fa315f5b` replaced the `needs-companion-plan-slice` prompt instruction in [`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json) with writing `<stem>-plan.md`), while the three drain- and filing-side guards specified here (`D-PS1` through `D-PS3`) are not yet built. Every decision in the [Decision Ledger](#decision-ledger) is a designer's decision from the 2026-12-01 operator request, which the owner may overturn; quoted owner rulings are inherited from their owning documents.

> **In short.** Split parts (`item-part-*`) skip `planned-build@v1` and go straight to `build`; a `DECIDED` design with no companion plan is **not** held without a model run (because holding it creates a moverless hold), and instead dispatches to write `<stem>-plan.md` while `companionPlanCurrent` holds it mechanically on `waits-on-pieces` once that plan exists; and a `build-pieces@v1` proposal whose writing pieces share write paths collapses to one `build` by refusing the graph replacement in `settleProposal` without re-running `plan`.

**Why it matters.** Measured on 2026-12-01 over 48 previously unanalyzed plan-step runs of document and split items: 12 ended blocked as `needs-companion-plan-slice` within a minute each on a one-line task over a `DECIDED` document with no companion plan; all 13 parts carved from an earlier split chose to build at once because the task already named the files; and 6 of 7 `build-pieces@v1` proposals scoped every piece to the same directories so the pieces would have waited on each other.

**The shape.** Three narrow mechanical rules across [`split.go`](../../tools/tillr-item/item/split.go), [`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go), [`plan.go`](../../tools/tillr-drain/drain/plan.go), [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go), and [`graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go) — no new seat, no new workflow file, and no directory-prefix inter-item lock.

**Cost.** A planner that wants parallel or split pieces inside one directory must name exact files in `write_scope` rather than the directory prefix, or the proposal runs as one `build`. Legacy `needs-companion-plan-slice` fault holds are cleared automatically once retired.

**Start at [§2](#2-split-parts-go-straight-to-build-d-ps1)**, then [§3](#3-decided-designs-without-a-companion-plan-are-not-held-without-a-model-run-d-ps2) and [§4](#4-a-split-proposal-with-overlapping-write-pieces-runs-as-one-build-d-ps3).

**Needs your ruling:** None. [`D-PS1`](#D-PS1) through [`D-PS3`](#D-PS3) in the [Decision Ledger](#decision-ledger) are designer's decisions from the 2026-12-01 operator request that the owner may overturn.

**Reads with:** [Landing principles](./landing-principles.md) ([§1](./landing-principles.md#1-a-refusal-must-be-a-verdict), [§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§4](./landing-principles.md#4-every-outcome-is-state-changing), [§5](./landing-principles.md#5-only-verdicts-charge), [§13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act), [§15](./landing-principles.md#15-land-the-smallest-functional-change), [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)), [Shared-path serialization](./tillr-shared-path-serialization.md) (`D-SPS1`–`D-SPS3`, `D-SPS5`), [Plan step and seat selection](./tillr-plan-step-and-seat-selection.md) ([`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2)), [Design-to-planning transition](./tillr-design-to-planning-transition.md) (`R-DT1`), [Queue mirrors designs](./tillr-queue-mirrors-designs.md) ([`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3)), and [Item split](./tillr-item-split.md) (`R-SP1`, [`OQ-SP1`](./tillr-item-split.md#OQ-SP1)).

---

## 1. Grounding on `HEAD` and inherited boundaries

### 1.1 The 2026-12-01 measurement

Over 48 plan-step runs of document and split items not analyzed before:

1. **12 of 48** ended blocked as `needs-companion-plan-slice` within a minute each: the task was a single line on a `DECIDED`-stage document with no companion plan (`<stem>-plan.md`).
2. **13 of 13** parts carved from an earlier split (`item-part-*`) chose to build at once; the part's task already named the files.
3. **6 of 7** `build-pieces@v1` proposals scoped every piece to the same directories, so the pieces would have waited on each other; only 1 of 7 had independent pieces.

### 1.2 What `HEAD` (`19ecd049`) already changed and what remains open

| Area | Built on `HEAD` (`19ecd049`) | Remaining gap |
| :--- | :--- | :--- |
| **Split parts (`item-part-*`)** | `fdb11592` changed `RequestDefaultWorkflow["build"]` in [`request.go`](../../tools/tillr-item/item/request.go) to `single-worker@v1`. | `FileSplit` and `ExtendSplit` in [`split.go`](../../tools/tillr-item/item/split.go) leave `Workflow`, `Seat`, and `SeatExplicit` unset; `selectWorkflowFromStored` in [`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go) does not short-circuit `item-part-*`; and `PlanDelivery` in [`delivery.go`](../../tools/tillr-drain/internal/boundary/delivery.go) still prepends `classify` even when `SplitPart.Paths` already names exact files. |
| **`DECIDED` design with no companion plan** | `fa315f5b` updated [`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json) and [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) to instruct `item-design-*` to write `<stem>-plan.md` through `work` rather than emit `needs-companion-plan-slice`. | `needsCompanionPlanSliceHold` in [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go) and `ReasonNeedsCompanionPlanSlice` in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) still park an item on `"needs you"`; and `planner.questionState` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) only runs `companionPlanCurrent` / `openDesignState` when `firstUnanswered` is non-empty, leaving zero-question `DECIDED` designs with no mechanical `waits-on-pieces` hold once `<stem>-plan.md` exists. |
| **Overlapping `build-pieces@v1` proposals** | `settleProposal` in [`graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go) refuses invalid proposals in `graph_revisions` and leaves `d.Workflow` unchanged; `joinmerge` resolves derived mirror-only conflicts via `FilterMirrorConflictReports`. | Neither `ParseWorkflowPiece` ([`workflow_arguments.go`](../../tools/tillr-drain/workflow/workflow_arguments.go)) nor `settleProposal` ([`graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go)) checks whether two writing pieces share write paths, so overlapping pieces either serialize across cold sessions (omitted `after`) or collide at `work/join` and trigger `SpliceReconcileStage` (`after: []`). |

### 1.3 Inherited owner rulings and principles

Every decision below stays inside settled owner rulings and principles:

- **Retire `planned-build@v1` for build requests; keep lightweight `classify`** ([`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2), 2026-11-20, in [Plan step and seat selection](./tillr-plan-step-and-seat-selection.md#2-retiring-planned-buildv1-on-build-requests-while-keeping-companion-plan-planning-oq-pss2)).
- **A design with zero open questions moves straight to planning on its own** (`R-DT1`, 2026-11-22, in [Design-to-planning transition](./tillr-design-to-planning-transition.md#11-the-2026-11-22-ruling): *"once a design has no more open questions, it should immediately move to the planning stage ... and it shouldn't be a you decision"*), paired with [`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3) (2026-11-27, in [Queue mirrors designs](./tillr-queue-mirrors-designs.md#decision-ledger)), where `needs-companion-plan-slice` was explicitly a Slice 1 stopgap until Slice 2's companion-plan reader shipped.
- **A held state names a live mover, and operator-solvable work stays inside tillr** ([Landing principles §13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) and [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)).
- **Refusals must be verdicts, outcomes must change state, and costs must not rise with trunk activity** ([Landing principles §1](./landing-principles.md#1-a-refusal-must-be-a-verdict), [§2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§4](./landing-principles.md#4-every-outcome-is-state-changing), [§5](./landing-principles.md#5-only-verdicts-charge)).
- **Exact-file inter-item path claims, never directory prefixes** (`D-SPS1`, `D-SPS2`, `D-SPS3`, `D-SPS5` in [Shared-path serialization](./tillr-shared-path-serialization.md#31-exact-file-granularity-and-1-to-1-mirror-expansion-d-sps2)).
- **Queue and workflow mechanics are engineering detail** ([`OQ-PR4`](../tillr/decision-provenance-review.md#decision-ledger) and [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger) in [Decision provenance review](../tillr/decision-provenance-review.md#decision-ledger)).

---

## 2. Split parts go straight to `build` (`D-PS1`)

**Decision (`D-PS1`, designer's decision; the owner may overturn this):** **Yes — every part carved from an earlier split (`item-part-*`) goes straight to `build` (`single-worker@v1`), never `planned-build@v1`.** When the part's `SplitPart` record already names exact repository-relative files and delivery is unambiguous, it also skips `classify` and enters `work` with zero pre-build model runs.

### 2.1 Why

A split part was already decomposed by the `design` seat in `FileSplit` or `ExtendSplit` ([`split.go`](../../tools/tillr-item/item/split.go)): its share, criteria, `follows` edges, donor ref, and paths are already cut to a single commit ([Item split](./tillr-item-split.md#4-the-rules-a-split-keeps), rule P2). Running `planned-build@v1`'s `plan` step on it asks a second model to decompose a commit that was just carved — which is why all 13 of 13 measured split parts chose to build at once.

### 2.2 Specification

1. **At filing (`FileSplit` and `ExtendSplit` in [`split.go`](../../tools/tillr-item/item/split.go)).**
   - Set `Workflow: SingleWorkerWorkflow` (`"single-worker@v1"`) on every part's `RequestFiling`.
   - Set `SeatExplicit: true` and `Seat: "build"` (or inherit the parent's `Seat` when the parent's seat is `"design"` or `"docs"`, so a design-only split part stays on `design`).
2. **At workflow selection (`selectWorkflowFromStored` in [`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)).**
   - When `strings.HasPrefix(row.ItemID, "item-part-")` and no `workflow_selections` row is recorded yet, return `(nil, singleWorkerWorkflow, "split-part", nil)` — matching `IsGeneratedRepair` and `isForkRebaseItem`.
   - Even if a repository configures `workflows.default.build = "planned-build@v1"` or an older `item-part-*` row was filed before `fdb11592` with `workflow = "planned-build@v1"`, an unstarted `item-part-*` never enters `plan`.
3. **Static write-path claims and `classify` skip (`plan.go` and `delivery.go`, aligned with `D-SPS2` / `D-SPS3`).**
   - For an `item-part-*` item, `planner.staticClaims` reads the part's `SplitPart` record from `item_splits` (`SplitPart.Paths` union `SplitPart.SharedFiles`).
   - **Exact-file fast path:** if that union is non-empty and every entry passes `NormalizeWritePaths` (exact repository-relative file path: no directories, no globs, no `..`, no paths outside the repository), expand it via `ClaimCompanionPaths` and treat it as a Source 3 static write-path claim. In a repository with no fork catalog (`known == nil`), or when the split parent already recorded `delivery.Kind == "repo"`, `PlanDelivery` skips `classify` and dispatches `work` directly on `build` with those paths claimed before lane allocation.
   - **Fallback to lightweight `classify` (never `planned-build@v1`):** if `SplitPart.Paths` ∪ `SplitPart.SharedFiles` is empty (for example `takes: "nothing"` with no file list), if any entry is a directory prefix (which `D-SPS2` forbids as an inter-item claim), or if the repository declares forks (`known != nil`) and the parent has no recorded `repo` delivery, `unanchored` stays `true` and `PlanDelivery` prepends `classify -> work` on `single-worker@v1`.

### 2.3 Degenerate inputs, existing state, and failure modes

- **Part with `takes: "whole"` and empty `paths`:** falls back to `classify -> work` on `single-worker@v1`; never runs `plan`.
- **Part already mid-attempt on a stored `workflow_selections` row:** keeps its recorded `workflow_selections` graph (`source != ""`) so an in-flight run is never disrupted mid-attempt.
- **Undeclared incidental edit by the part's builder:** governed unchanged by [Shared-path serialization §3.3](./tillr-shared-path-serialization.md#33-undeclared-incidental-edits-degenerate-inputs-and-failure-paths-d-sps6) — never a candidate refusal; once committed, Source 1 replaces the claim with the committed diff.

---

## 3. `DECIDED` designs without a companion plan are NOT held without a model run (`D-PS2`)

**Decision (`D-PS2`, designer's decision; the owner may overturn this):** **No — an item whose document is at a `DECIDED` stage with no companion plan (`<stem>-plan.md`) is NOT held without a model run.** Instead:

1. `item-design-<slug>` **dispatches** to write `<stem>-plan.md` (or build a single-commit design and stamp `stage: BUILT`, or verify `no_change` and stamp `stage: BUILT`), and `needs-companion-plan-slice` is **retired**.
2. The named mechanical file check — **`companionPlanCurrent`** in [`plan.go`](../../tools/tillr-drain/drain/plan.go) — holds `item-design-<slug>` **without a model run** on `ReasonWaitsOnPieces` (`waits-on-pieces`) in the opposite direction: **once `<stem>-plan.md` exists, is `stage: DECIDED`, and is stamped at `<stem>.md`'s current git blob SHA**, while any non-closed companion task (`item-<slug>-*`) is unfinished.

### 3.1 Why the rejected file-check hold (`companionPlanMissing`) breaks settled principles

The 2026-12-01 measurement observed 12 mirrored `DECIDED` designs with no companion plan ending blocked as `needs-companion-plan-slice` in under a minute each. A natural first hypothesis is to replace those 12 model runs with a pre-dispatch file check (`companionPlanMissing`: `index.StageRole(design) == StageRoleReady` and `os.Stat("<stem>-plan.md")` returns `os.ErrNotExist` → hold on `needs-companion-plan-slice` with zero model runs).

That hypothesis fails three settled rules:

| Check against settled rules | Holding `item-design-*` via `companionPlanMissing` (rejected) | Retiring `needs-companion-plan-slice` and holding via `companionPlanCurrent` once planned (chosen, `D-PS2`) |
| :--- | :--- | :--- |
| **Owner ruling `R-DT1` (2026-11-22)** | Violates `R-DT1`: parks every `DECIDED` design waiting for a human/operator to write `<stem>-plan.md` by hand. | Enforces `R-DT1`: a zero-question `DECIDED` design moves straight to planning on its own. |
| **[Landing principles §13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) (live mover) & [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)** | Violates both principles: `holdrules.go` names `"needs you"` (the owner/operator) as mover; no automated process writes `<stem>-plan.md` while `item-design-*` is held. | Every hold names a live automated mover (`waits-on-pieces` waits on the queued companion tasks `item-<slug>-*`). |
| **Why the 12 runs happened on 2026-12-01** | Treats the Slice 1 stopgap ([`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3)) as permanent even though Slice 2's companion-plan reader (`companion_sync.go`) and `fa315f5b` already replaced it. | Removes the dead `needs-companion-plan-slice` path completely and stops wasting `plan` runs on already-planned `DECIDED` designs. |

### 3.2 Specification: the named check (`companionPlanCurrent`) and retirement of `needs-companion-plan-slice`

```mermaid
flowchart TD
    S["Planner evaluates item-design-<slug> (zero unanswered questions, stage: DECIDED)"] --> C{"companionPlanCurrent(design_doc)?"}
    C -- "No (absent, not DECIDED, or blob SHA stale)" --> D["Dispatch item-design-<slug> (writes <stem>-plan.md, builds 1-commit design, or stamps BUILT)"]
    C -- "Yes (<stem>-plan.md exists, DECIDED, blob SHA matches)" --> T{"Any non-closed item-<slug>-* task unfinished?"}
    T -- "Yes" --> H["Hold mechanically: ReasonWaitsOnPieces (waits-on-pieces), zero model runs"]
    T -- "No (all tasks finished or none remaining)" --> B["Dispatch completion pass (verify and stamp stage: BUILT)"]
```

1. **Extend `companionPlanCurrent` in `planner.questionState` ([`plan.go`](../../tools/tillr-drain/drain/plan.go)) to zero-question `DECIDED` designs.**
   - Today, `planner.questionState` calls `openDesignState` (which checks `companionPlanCurrent(item.DesignDoc)`) only when `firstUnanswered` is non-empty, and returns `questionState{}` (always dispatch) when `designUnanswered` is empty.
   - Change the zero-question branch for `item-design-*` to run the same mechanical check:
     - **Named check:** `companionPlanCurrent(design string) bool` in [`plan.go`](../../tools/tillr-drain/drain/plan.go), which reads `<stem>-plan.md` and `<stem>.md` from `p.documentRoot`, verifies `<stem>-plan.md` exists, carries frontmatter `stage: DECIDED`, and carries `**Design stamped at:** <40-hex-sha>` equal to the git blob SHA-1 of `<stem>.md`'s current bytes.
     - When `companionPlanCurrent(item.DesignDoc)` is **true** and at least one companion task (`row.DesignDoc == item.DesignDoc`, `strings.HasPrefix(row.ItemID, "item-"+companionSlug(item.DesignDoc)+"-")`, not finished in `p.rules().Finished`) exists, return `questionState{reason: ReasonWaitsOnPieces}` — **zero model runs**.
     - When `companionPlanCurrent(item.DesignDoc)` is **false** (no `<stem>-plan.md`, plan not `DECIDED`, or design blob SHA changed since the plan was stamped), return `questionState{}` so `item-design-<slug>` dispatches to write or reconcile `<stem>-plan.md` (or build a 1-commit design / verify `no_change` and stamp `stage: BUILT`).
     - When `companionPlanCurrent(item.DesignDoc)` is **true** and every companion task is finished, return `questionState{}` so the completion pass verifies HEAD and stamps `stage: BUILT`.
2. **Retire `needs-companion-plan-slice` as an active hold path.**
   - Remove the `needsCompanionPlanSliceHold` branch from [`workflow.go`](../../tools/tillr-drain/drain/workflow.go) and [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go). If a misbehaving run still emits `OBSTACLE: definition` with `EVIDENCE: needs-companion-plan-slice: ...`, it routes through the ordinary `definition` obstacle / refusal path instead of creating a moverless `"needs you"` hold.
   - Keep `ReasonNeedsCompanionPlanSlice` in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) only for reading historical events, and add a startup release pass (mirroring `releaseStampGateSettleFaults` in [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go)) that clears any existing `needs-companion-plan-slice` fault holds in `item_faults` so those 12 parked items immediately re-enter the planner and dispatch to write their companion plans without operator intervention.
3. **Non-`item-design-*` items (filed requests and companion tasks) are unaffected.**
   - A filed request or companion task whose `design_doc` is at `DECIDED` with no companion plan never emitted `needs-companion-plan-slice` and is never held on a missing companion plan.

### 3.3 Degenerate inputs and edge cases

- **Single-commit `DECIDED` design with no `<stem>-plan.md`:** `companionPlanCurrent` returns `false`; `item-design-<slug>` dispatches, `plan` finishes with `RESULT: done`, `work` builds the change and stamps `stage: BUILT` in one commit, and sync resolves `item-design-<slug>`.
- **Already-implemented `DECIDED` design with no `<stem>-plan.md`:** `companionPlanCurrent` returns `false`; `item-design-<slug>` dispatches, `plan` finishes with `RESULT: no_change`, `verify` confirms it, and `stampMirroredDesignBuiltOnNoChange` stamps `stage: BUILT`.
- **Unreadable `<stem>-plan.md` or `<stem>.md`:** `companionPlanCurrent` returns `false` (fails open to dispatch rather than silently parking); if `<stem>.md` itself is missing, `planner.questionState` already returned `ReasonDesignDocMissing` earlier in the function.
- **Design parked under `## Icebox`:** `planDesignMirror` already keeps the item `blocked` (`WaitingOn{Waiter: "owner", Reason: "icebox"}`), which takes precedence before `questionState` dispatches anything.

---

## 4. A split proposal with overlapping write pieces runs as one `build` (`D-PS3`)

**Decision (`D-PS3`, designer's decision; the owner may overturn this):** **Run it as one `build`** — implemented by refusing the `build-pieces@v1` graph replacement in `settleProposal` ([`graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go)) with rule `proposal-overlapping-write-scope`, leaving `planned-build@v1`'s single `work` stage intact so the loop executes it as one warm `build` session without re-running `plan`.

### 4.1 Why "run as one `build`" beats "refuse and re-plan"

When `plan` proposes `build-pieces@v1` and its writing pieces share write paths, there are two ways a loop can respond:

| Option | What happens next | Cost and alignment with principles | Verdict |
| :--- | :--- | :--- | :--- |
| **A. Refuse `plan` and re-run `plan` (or block the item)** | Marks `plan` refused, sends findings back to `plan` for a second cold planning run (or parks the item). | Pays a second `plan` run just to tell the planner not to split what it already surveyed; violates [Landing principles §1](./landing-principles.md#1-a-refusal-must-be-a-verdict) if it blocks, and wastes model spend on granularity ([§5](./landing-principles.md#5-only-verdicts-charge)). | **Rejected** |
| **B. Refuse the `build-pieces@v1` replacement in `settleProposal` and run `work` as one `build`** | Records `rule = "proposal-overlapping-write-scope"` and the overlapping pair/paths in `graph_revisions`, leaves `d.Workflow` unchanged (`work` remains one `build` stage), and passes `plan`'s report to `work` via `PreviousReportText`. | Zero extra `plan` runs, zero `work/join` conflicts, zero serialized cold piece sessions, full observability in `graph_revisions`, and uses `settleProposal`'s existing contract (*"A refused proposal leaves the graph unchanged"*). | **Chosen (`D-PS3`)** |

This directly matches the 2026-12-01 measurement: in 6 of 7 proposals, every piece was scoped to the same directories. Running `work` as one warm `build` session (which can still use in-session `scout` / `worker` subagents under [Plan step and seat selection §3](./tillr-plan-step-and-seat-selection.md#3-builder-subagents-and-three-tier-worker-escalation-d-pss3-d-pss4-d-pss7-oq-pss3)) eliminates both serialized cold piece startups and parallel `work/join` conflict-reconcile loops while preserving `plan`'s findings in `### Previous stage report`.

### 4.2 Exact overlap predicate (`hasOverlappingWritePieces`)

`settleProposal` runs `hasOverlappingWritePieces(root, inner)` after `expandWorkflow` succeeds for a `build-pieces@v1` replacement (before `replaceProposalGraph`):

1. **Which stages are compared.** Collect all stages in `inner.Stages` with `Access == "write"` (read-only stages such as `scout` or `test-run` have no `write_scope` and are ignored).
2. **Zero or one writing piece passes.** If fewer than 2 stages have `Access == "write"` (for example, a mirrored-design single-piece proposal naming `<stem>-plan.md`, or one writing piece paired with read-only `test-run` pieces), there are zero pairs to overlap and the proposal is **accepted**.
3. **Scope normalization and derived-mirror handling (aligned with `D-SPS2` and `joinmerge`).** For each writing piece `s`, compute its effective comparison paths from `s.WriteScope.Paths`:
   - Normalize every entry with `filepath.ToSlash(path.Clean(p))`.
   - Identify purely derived pack-mirror entries (`p == "yolo-packs/tillr"` or `strings.HasPrefix(p, "yolo-packs/tillr/files/local/share/tillr/")`).
   - If the piece declares at least one **non-mirror** path, drop its derived pack-mirror entries from the overlap comparison (because [`plan-guidance.md`](../../config/tillr/plan-guidance.md) instructs every `tools/tillr*` piece to include `yolo-packs/tillr/`, and [`joinmerge.go`](../../tools/tillr-drain/internal/joinmerge/joinmerge.go) already reconciles derived pack-mirror conflicts mechanically via `FilterMirrorConflictReports`). If a piece declares **only** paths under `yolo-packs/tillr/` (a pack-only or skill edit), keep them.
   - For any exact-file entry (not a directory prefix), also include its 1-to-1 companion mirror from `ClaimCompanionPaths` only when comparing against a pack-only piece; two source pieces touching `tools/tillr-item/a.go` and `tools/tillr-drain/b.go` stay disjoint.
   - If any writing piece has an inherited/empty scope (`s.WriteScope.Paths == nil`), treat it as overlapping with every other writing piece (unscoped writes can touch anything).
4. **Symmetric containment across every pair, regardless of `after` edges.** For every pair of distinct writing pieces `(A, B)` — whether `after` leaves them parallel (`after: []`) or orders them sequentially (omitted `after` or `B` after `A`) — they **overlap** if any normalized path `a` of `A` and `b` of `B` satisfy:
   - `a == b`, OR
   - `workflow.InsideFence(a, []string{b})`, OR
   - `workflow.InsideFence(b, []string{a})`.
   - **Why directory prefixes overlap while distinct exact files do not:**
     - `["tools/tillr-drain/drain/"]` vs `["tools/tillr-drain/drain/"]` → **overlap** (refused → runs as one `build`).
     - `["tools/tillr-drain/drain/"]` vs `["tools/tillr-drain/drain/plan.go"]` → **overlap** (refused → runs as one `build`).
     - `["tools/tillr-drain/drain/a.go"]` vs `["tools/tillr-drain/drain/b.go"]` → **disjoint** (accepted → pieces run).
   - **Why both sequential and parallel pairs are checked:** parallel overlapping pieces collide at `work/join` and pay a `join-reconcile` run; sequential overlapping pieces wait on each other on the same lane while paying N cold model sessions to re-read the same files. Either way, one warm `build` session is strictly better.

### 4.3 Refusal record, brief handoff, and guidance update

- **Recorded rule:** `settleProposal` refuses the replacement with `rule = "proposal-overlapping-write-scope"` and `detail = "pieces <idA> and <idB> share write paths (<pathA> overlaps <pathB>); running work as one build"`.
- **State after settlement:** `graph_revisions` records the refused proposal (`after_graph = before_graph`), `d.Workflow` is unchanged (`work` stays a single `build` stage), `plan`'s `node_runs` outcome is `'passed'`, and `proposalPredecessorReport` passes `plan`'s report into `work`'s brief under `### Previous stage report`.
- **Shared-path claims preserved:** `work` inherits the item's `delivery.write_paths` claim from `plan` (or Source 3 static claims), so inter-item serialization under [Shared-path serialization](./tillr-shared-path-serialization.md) is unchanged.
- **Prompt guidance alignment:** update [`plan-guidance.md`](../../config/tillr/plan-guidance.md) and [`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json) (`plan` prompt) to state that `build-pieces@v1` requires pairwise-disjoint `write_scope` across writing pieces (naming exact files when two independent pieces sit in one directory), and that any proposal with overlapping write pieces is collapsed to one `build`.

### 4.4 Degenerate inputs and edge cases

- **Three pieces where A and B overlap and C is disjoint:** all-or-nothing refusal of the replacement (`proposal-overlapping-write-scope`); the drain never synthesizes a partial merged piece graph, and `work` runs the whole item as one `build`.
- **Piece with `write_scope: ["."]` alongside any second write piece:** `InsideFence` matches every repository path against `"."`, so the proposal collapses to one `build`.
- **Non-`planned-build@v1` workflow targeting a stage with `build-pieces@v1`:** `settleProposal` applies the same check and leaves the target stage unexpanded per its enclosing workflow's contract.

---

## 5. What done looks like (observable outcomes)

An operator or reviewer can verify the finished build without reading internal tests:

1. **Split parts (`D-PS1`):** Filing a split via `tillr drain split` produces `item-part-*` rows with `workflow = "single-worker@v1"` and `seat_explicit = 1`. When `SplitPart.Paths` names exact files in a repo with no unresolved fork delivery, `tillr drain why` shows the part claiming those exact paths and dispatching straight to `work` with zero `plan` or `classify` runs.
2. **`DECIDED` designs (`D-PS2`):** No new `needs-companion-plan-slice` hold is recorded; any pre-existing `needs-companion-plan-slice` fault hold is cleared on startup; an `item-design-*` item with no `<stem>-plan.md` dispatches to write `<stem>-plan.md` (or build/stamp `BUILT`); and once `<stem>-plan.md` lands at `stage: DECIDED` stamped to `<stem>.md`'s current blob SHA with unfinished companion tasks, `tillr drain why` reports `waits-on-pieces` with zero model runs.
3. **Overlapping piece proposals (`D-PS3`):** When `plan` writes a `build-pieces@v1` proposal whose writing pieces share a file or directory prefix, `graph_revisions` records `rule = "proposal-overlapping-write-scope"` with `after_nodes = before_nodes`, `plan` settles as `passed`, and `work` dispatches as one `build` stage carrying `### Previous stage report`. When two writing pieces name disjoint exact files in the same directory (or disjoint modules sharing only `yolo-packs/tillr/`), the proposal expands normally.

---

## Decision Ledger

All three decisions below are **designer's decisions from the 2026-12-01 operator request**, which the owner may overturn. Inherited owner rulings (`R-DT1`, [`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3), [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2), `R-SP1`, [`OQ-SP1`](./tillr-item-split.md#OQ-SP1), [`OQ-PR4`](../tillr/decision-provenance-review.md#decision-ledger), [`OQ-PR21`](../tillr/decision-provenance-review.md#decision-ledger)) remain owned by their source documents.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-PS1"></a>[`D-PS1`](#D-PS1) | **Designer's decision (operator request, overturnable by owner):** Every split part (`item-part-*`) goes straight to `build` (`single-worker@v1`), pinned at filing (`FileSplit` / `ExtendSplit`) and at workflow selection (`selectWorkflowFromStored`). When `SplitPart.Paths` ∪ `SplitPart.SharedFiles` names only exact normalized files and delivery is unambiguous (`repo`), those paths act as Source 3 static write-path claims and `PlanDelivery` skips `classify`; otherwise `single-worker@v1` runs `classify -> work` (never `planned-build@v1`). | 2026-12-01 | [§2](#2-split-parts-go-straight-to-build-d-ps1) | Partly (`fdb11592` set `RequestDefaultWorkflow["build"] = "single-worker@v1"`; filing pin, `selectWorkflowFromStored` short-circuit, and exact-file static claim not yet built) |
| <a id="D-PS2"></a>[`D-PS2`](#D-PS2) | **Designer's decision (operator request, overturnable by owner):** An `item-design-*` item whose document is at `DECIDED` with no companion plan is **not** held without a model run (rejecting a `companionPlanMissing` hold as a moverless violation of `R-DT1` and [Landing principles §13](./landing-principles.md#13-a-held-state-names-a-mover-that-can-still-act) / [§16](./landing-principles.md#16-what-the-operator-can-settle-is-settled-inside-tillr)). Retire `needs-companion-plan-slice`, release legacy holds on startup, and extend the named mechanical check `companionPlanCurrent` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) to zero-question `DECIDED` designs so `item-design-*` holds on `waits-on-pieces` without a model run once `<stem>-plan.md` exists, is `DECIDED`, and matches `<stem>.md`'s current git blob SHA while companion tasks remain unfinished. | 2026-12-01 | [§3](#3-decided-designs-without-a-companion-plan-are-not-held-without-a-model-run-d-ps2) | Partly (`fa315f5b` updated prompts to write `<stem>-plan.md`; `needs-companion-plan-slice` retirement, legacy hold release, and zero-question `companionPlanCurrent` hold in `plan.go` not yet built) |
| <a id="D-PS3"></a>[`D-PS3`](#D-PS3) | **Designer's decision (operator request, overturnable by owner):** A `build-pieces@v1` proposal whose writing pieces (2 or more `access: "write"` stages, whether sequential or parallel) share write paths under symmetric `InsideFence` (ignoring purely derived `yolo-packs/tillr/` mirror entries on pieces that also declare non-mirror source paths) is refused as a graph replacement in `settleProposal` with rule `proposal-overlapping-write-scope`, leaving `d.Workflow` unchanged so `planned-build@v1` runs `work` as one `build` carrying `plan`'s report without re-running `plan`. | 2026-12-01 | [§4](#4-a-split-proposal-with-overlapping-write-pieces-runs-as-one-build-d-ps3) | Not built |
