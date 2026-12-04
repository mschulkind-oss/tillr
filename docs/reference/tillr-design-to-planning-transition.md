---
title: "Design-to-Planning Transition and Binary Review-Comment Settlement"
status: accepted
stage: CURRENT
verified: 2026-12-04
verified_commit: 7badd96407b7c09bb3078b6c22ccb19313f441c8
covers:
  - tools/tillr/vantage/vantage.go
  - tools/gate/change_common.go
  - tools/tillr-item/item/sync_design.go
  - tools/tillr-item/item/companion_plan.go
  - tools/tillr-item/item/companion_sync.go
  - tools/tillr-item/item/state.go
  - tools/tillr-item/item/withdraw.go
  - tools/tillr-drain/internal/designsettle/zero_oq.go
  - tools/tillr-drain/internal/designsettle/check_plan.go
  - tools/tillr-drain/internal/designsettle/comment_settle.go
  - tools/tillr-drain/internal/designsettle/comment_inflight.go
  - tools/tillr-drain/drain/designsettle_bridge.go
  - tools/tillr-drain/drain/sync.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/drain/comments.go
  - tools/tillr-drain/drain/workflow_defaults.go
  - tools/tillr-drain/drain/node_brief.go
  - tools/tillr-drain/drain/workflow_exit_record.go
  - tools/tillr-drain/drain/loop.go
tags:
  - tillr
  - drain
  - design
  - planning
  - comments
  - workflows
  - reference
summary: "How a design document with zero unanswered question directives transitions automatically to status: accepted / stage: DECIDED and dispatches planning without operator intervention, how companion plans validate and file build tasks on landing while holding item-design-<slug> on waits-on-pieces until the BUILT completion pass, and how owner review comments settle in a binary exit (open questions with a named mover, or straight to planning) while handling in-flight pieces."
related:
  - ./tillr-per-step-question-holds.md
  - ./tillr-review-comments.md
  - ./tillr-conflict-answer-check.md
  - ./tillr-shared-path-serialization.md
  - ./gate.md
  - ./tillr-judge-and-lifecycle.md
  - ./operating-rulings.md
  - ../design/operator-decisions-inside-tillr.md
  - ../design/tillr-queue-mirrors-designs.md
  - ../design/tillr-plan-step-and-seat-selection.md
  - ../design/tillr-designer-scouts.md
  - ../design/tillr-review-rules.md
  - ../design/tillr-design-document-check.md
  - ../design/landing-principles.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# Design-to-Planning Transition and Binary Review-Comment Settlement

**Status:** Verified 2026-12-04 against `7badd96407b7c09bb3078b6c22ccb19313f441c8` (built across `f9f5129a`, `7aa1b377`, `bc481231`, `c3aa9b2a`, `d1d56756`, `99bdb8cb`, `6d91530c`, `5c2a724e`, `2fd67b4e`, `e9604b8e`, `8cb47e54`, `98155657`, `7f5aea34`, and `b1f7faa8`). Owner rulings [`R-DT1`](#R-DT1), [`OQ-DT1`](#OQ-DT1), and [`OQ-DT2`](#OQ-DT2) and designer decisions [`D-DT1`](#D-DT1)–[`D-DT8`](#D-DT8) (open to owner overturn) are preserved in [Why it's this way](#5-why-its-this-way).

One mechanical test decides whether a live design document waits on the owner: whether it carries an unanswered `question` directive (in itself or in any `#OQ-*` fragment listed in its `depends-on`). With none, the designer stamps `status: accepted` and `stage: DECIDED`, landing synchronously registers or reopens `item-design-<slug>` on the `plan` seat, and landing the validated companion `<topic>-plan.md` files its build tasks into the store while holding `item-design-<slug>` on `waits-on-pieces` until the completion `plan` pass stamps `stage: BUILT`. Owner review comments go to the document's designer at `desk-<doc>`, whose turn ends in exactly one of two outcomes: questions remain open (naming the mover), or zero open questions remain and the design moves straight to planning.

| Component | Lives in |
| :--- | :--- |
| Shared stage, status, `depends-on`, and unanswered-question reader (`StageRole`, `DesignUnansweredQuestions`) | [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go) |
| Zero-OQ stage mismatch candidate check (`ValidateZeroOQStage`, `design-zero-oq-stage-mismatch`) | [`tools/tillr-drain/internal/designsettle/zero_oq.go`](../../tools/tillr-drain/internal/designsettle/zero_oq.go), [`tools/tillr-drain/drain/designsettle_bridge.go`](../../tools/tillr-drain/drain/designsettle_bridge.go) |
| Fast `documents` gate check refusing `DECIDED` prose-only owner holds without a directive | [`tools/gate/change_common.go`](../../tools/gate/change_common.go) |
| Roadmap mirroring, finished `item-design-*` reopening (`WithdrawVerdicts`), and standalone design-landing sync (`SyncDesignLanding`) | [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go), [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go), [`tools/tillr-item/item/withdraw.go`](../../tools/tillr-item/item/withdraw.go) |
| Companion-plan parser, `--check-plan` validator (`CheckCompanionPlanWithOptions`), and pre-landing / `landCandidate` validation (`ValidateCompanionPlans`) | [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go), [`tools/tillr-item/item/companion_sync.go`](../../tools/tillr-item/item/companion_sync.go), [`tools/tillr-drain/internal/designsettle/check_plan.go`](../../tools/tillr-drain/internal/designsettle/check_plan.go), [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) |
| Synchronous post-landing design/plan sync (`syncPostLanding`), zero-question `ReasonWaitsOnPieces`, `planned-build@v1` dispatch, and `BUILT` completion pass | [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go), [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go), [`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go), [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go), [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go) |
| Binary comment-batch settlement (`ValidateCommentSettlement`, `needs_help.json` movers, Outcome 2 re-plan / fast-release) | [`tools/tillr-drain/internal/designsettle/comment_settle.go`](../../tools/tillr-drain/internal/designsettle/comment_settle.go), [`tools/tillr-drain/drain/comments.go`](../../tools/tillr-drain/drain/comments.go) |
| In-flight piece handling under a late review comment (`PieceActionFor`, `LandingVerdict`, `ForwardNote`, `FollowupItemID`) | [`tools/tillr-drain/internal/designsettle/comment_inflight.go`](../../tools/tillr-drain/internal/designsettle/comment_inflight.go), [`tools/tillr-drain/drain/comments.go`](../../tools/tillr-drain/drain/comments.go) |

**Reads with:** [owner review comments](./tillr-review-comments.md) (the FIFO comment track and post-save reply delivery), [per-step question holds](./tillr-per-step-question-holds.md) (independent slices planned in `<topic>-plan.md` while open questions hold only dependent tasks), [the queue mirrors the designs](../design/tillr-queue-mirrors-designs.md) (`item-design-<slug>` and `<topic>-plan.md`), [operator decisions inside tillr](../design/operator-decisions-inside-tillr.md) (`R-OD1`), [the conflict-answer check](./tillr-conflict-answer-check.md), [shared-path serialization](./tillr-shared-path-serialization.md), [judge and lifecycle](./tillr-judge-and-lifecycle.md), [plan step and seat selection](../design/tillr-plan-step-and-seat-selection.md), and [the decision provenance review](../tillr/decision-provenance-review.md) ([`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8), [`OQ-PR12`](../tillr/decision-provenance-review.md#OQ-PR12), [`OQ-PR21`](../tillr/decision-provenance-review.md#OQ-PR21), [`OQ-PR22`](../tillr/decision-provenance-review.md#OQ-PR22)).

---

## 1. Mechanical owner-hold test and automatic transition

```mermaid
flowchart TD
    D["Design run or comment turn on <topic>.md (seat: design)"] --> Q{"Unanswered question directives?"}
    Q -- "at least one" --> H["Outcome 1: in-review, DESIGN<br/>design item holds on question-open"]
    Q -- "none" --> A["Outcome 2: accepted, DECIDED<br/>land, register or refresh the design item"]
    A --> P["Dispatch the plan run (seat: plan)"]
    P -- "obstacle: definition or owner" --> D
    P -- "nothing unbuilt" --> B["Stamp BUILT, finish the design item"]
    P -- "writes <topic>-plan.md" --> L["Validate ## Tasks, land the plan"]
    L --> S["Landing files the task items and blocked_by edges"]
    S --> W["Design item waits on its pieces; ready tasks take lanes"]
    W -- "all pieces finished" --> P
```

### 1.1. One mechanical test for owner holds (`D-DT1`, `D-DT2`)

1. **No hold without a question (`D-DT1`).** Engineering decisions made by the designer are recorded in the Decision Ledger as overturnable and named in the header; they never hold a design out of planning. A live design (not `BUILT` or retired) with zero unanswered `question` directives — in itself and in every `#OQ-*` fragment listed in its `depends-on` — carries `status: accepted` and `stage: DECIDED`.
2. **Front matter, prose, and directives must agree (`D-DT2`).** Two mechanical checks enforce both directions:
   - **Candidate verification (`ValidateZeroOQStage` in [`zero_oq.go`](../../tools/tillr-drain/internal/designsettle/zero_oq.go)):** On any `design`-seat or comment-item candidate that creates or modifies a tracked non-plan design (`!strings.HasSuffix(path, "-plan.md")`), if `DesignUnansweredQuestions` ([`vantage.go`](../../tools/tillr/vantage/vantage.go)) is empty while frontmatter `StageRole` is `open` (`SKETCH` or `DESIGN`) or `status` is `draft` or `in-review`, settlement refuses the candidate with `design-zero-oq-stage-mismatch` and returns it uncounted to the warm design session. The opposite case (`DECIDED` over an unanswered question) is enforced by `planning/stage-disagrees` in `vantage-check`.
   - **Fast `documents` gate check ([`change_common.go`](../../tools/gate/change_common.go)):** On added unfenced lines of a `stage: DECIDED` document with zero unanswered `question` / `oq` directives, a `**Needs your ruling:**` line naming anything other than `none` (case-insensitive `none` prefix) or a Decision Ledger row containing `"for the owner to rule on"` fails with the remedy to convert the proposal into a `question` directive and set `stage: DESIGN`.

---

## 2. Design registration, planning dispatch, and companion-plan filing

### 2.1. Dual design registration and reopening (`D-DT3`)

A design enters or re-enters the queue through two paths:

- **Mirrored roadmaps (`planDesignMirror` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go)):** Creates and updates `item-design-<slug>` for every outstanding design linked from a configured roadmap in roadmap order (`blocked: icebox` when parked-only). When `<topic>.md` remains outstanding (`""`, `open`, or `ready`), sync reopens finished (`landed`, `closed`, `resolved-elsewhere`) `item-design-<slug>` rows via [`state.go`](../../tools/tillr-item/item/state.go) and `item.WithdrawVerdicts` ([`withdraw.go`](../../tools/tillr-item/item/withdraw.go)) on `c1`, updating `seat` (`"plan"` when `DECIDED` with zero unanswered questions, else `"design"`).
- **Standalone design landings (`SyncDesignLanding` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go)):** When a `design`-seat run lands a commit creating or updating an unrouted non-plan design under `docs/design/` whose stage role is `open` or `ready`, synchronous post-landing sync (`syncPostLanding` in [`sync.go`](../../tools/tillr-drain/drain/sync.go)) registers or refreshes `item-design-<slug>` at the originating request's queue rank with that item as its `from` origin. Stored `item-design-*` targets are included in `companionCandidates` ([`companion_sync.go`](../../tools/tillr-item/item/companion_sync.go)) so standalone `<topic>-plan.md` files sync identically to roadmap-routed ones.

### 2.2. Immediate `plan` dispatch, pre-landing validation, and `BUILT` completion (`D-DT4`, `D-DT5`)

Once `item-design-<slug>` is `DECIDED` with zero unanswered questions, unparked, and has no unfinished pieces:

1. **Dispatch on the landing's pass (`D-DT4`).** `syncPostLanding` ([`sync.go`](../../tools/tillr-drain/drain/sync.go)) runs synchronously before the next planner pass (`signalPassWake`) whenever a landing touches a design document, companion `*-plan.md`, or configured roadmap. The planner dispatches `item-design-<slug>` on `seat = "plan"` using `planned-build@v1` ([`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go), [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)) with write access to `<topic>.md` and `<topic>-plan.md`.
   - When work remains, the `plan` run writes `<topic>-plan.md` (`status: accepted`, `stage: DECIDED`, `planning-actions: none`, `depends-on` naming `<topic>.md`) with ordered single-commit tasks under `## Tasks` (`After:`, `Seat:`, `Verify:`, `Waits on questions:`, `Criteria:`) — or builds a single-commit design directly under [`OQ-QM3`](../design/tillr-queue-mirrors-designs.md#OQ-QM3).
   - When `HEAD` already satisfies the design, the run ends `no_change` (or updates the design's `Built` column) and `stampMirroredDesignBuiltOnNoChange` ([`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go)) stamps `stage: BUILT` on `<topic>.md` and `<topic>-plan.md`, resolving `item-design-<slug>` on sync with no tasks filed.
2. **Pre-landing companion-plan validation (`D-DT5`, [`D-QM24`](../design/tillr-queue-mirrors-designs.md#74-pre-landing-task-path-validation-d-qm24)).** `tillr item sync --check-plan <plan.md>` (`CheckCompanionPlan` / `CheckCompanionPlanWithOptions` in [`companion_plan.go`](../../tools/tillr-item/item/companion_plan.go)) and `ValidateCompanionPlans` ([`check_plan.go`](../../tools/tillr-drain/internal/designsettle/check_plan.go)) validate any candidate creating or modifying a `*-plan.md` file both before the gate and in `landCandidate` ([`loop.go`](../../tools/tillr-drain/drain/loop.go)) against `observeTrunk`'s live trunk tip without opening `.tillr/state.db`. Findings (`plan-has-question`, `plan-task-invalid`, and trunk-tip `plan-task-missing-path` for existing paths absent from the trunk tip and not declared created by the task or a transitive `After:` predecessor) refuse the candidate via `RefusalFence` and return uncounted to the warm `plan` session.
3. **Synchronous filing and `waits-on-pieces` hold (`D-DT5`).** Landing a `DECIDED` companion plan runs `planCompanionPlans` ([`companion_sync.go`](../../tools/tillr-item/item/companion_sync.go)) in one transaction, filing one `in-queue` item (`item-<slug>-<local_id>`) per unlanded task with `design_doc = <topic>.md`, `body_ref = <topic>-plan.md#<heading-slug>`, `from = item-design-<slug>`, `blocked_by` edges from `After:`, and contiguous ranks at the design item's place. `item-design-<slug>` holds on `ReasonWaitsOnPieces` (`waits-on-pieces` in [`plan.go`](../../tools/tillr-drain/drain/plan.go)) while any companion task is unfinished, and ready tasks take free lanes on the next pass.
4. **Completion pass.** When all companion tasks reach terminal states (`landed`, `closed`, `resolved-elsewhere`), `waits-on-pieces` clears and `item-design-<slug>` dispatches its completion `plan` pass, which audits `HEAD` against `<topic>.md` and stamps `stage: BUILT` on `<topic>.md` and `<topic>-plan.md` (or appends follow-up tasks).

---

## 3. Owner review comments: binary exit and in-flight piece handling

### 3.1. Routing and binary settlement (`D-DT6`, `D-DT7`, `D-DT8`)

Every owner review comment on a tracked design runs on the `design` seat at `desk-<doc>` while unstarted pieces of `<doc>` hold on `ReasonDesignUnderComment` ([owner review comments](./tillr-review-comments.md)). At settlement of a comment batch on a non-built, non-retired design (both committing candidates and zero-diff `answerCommentWithoutCommit` runs), `ValidateCommentSettlement` ([`comment_settle.go`](../../tools/tillr-drain/internal/designsettle/comment_settle.go)) and [`comments.go`](../../tools/tillr-drain/drain/comments.go) accept exactly two outcomes:

#### Outcome 1 — More help needed (open questions remain)

`<doc>` carries `>= 1` unanswered question (on `<doc>` or its `#OQ-*` `depends-on` targets) with `status: in-review` and `stage: DESIGN`. Reply summaries name the open IDs and state nothing is built. The mover is recorded and never points at the operating session (`D-DT7`):

| Why it remains open | How it is recorded | Mover | What happens next |
| :--- | :--- | :--- | :--- |
| An owner decision or follow-up | 💬 `question` directive with a leaning | `owner` | `item-design-<slug>` holds on `question-open`; the next comment batch resumes `desk-<doc>`. |
| Another design's open owner question | 🔒 `question` directive with `depends-on` naming `<other-doc>#OQ-*` | `owner`, on `<other-doc>` | `item-design-<slug>` holds until the upstream question closes, then wakes on `design`. |
| Out-of-scope investigation or tool defect | 🔒 `question` directive plus `<lane-dir>/scratch/<run-id>/needs_help.json` (`kind` in `{"investigation", "defect"}`, `question_id`, `title`, `prompt`, optional `allowed_paths`) | `drain`, via filed prerequisite item | Landing files one deduplicated prerequisite request (`comment_needs_help`) blocking `item-design-<slug>`; its completion report stages into the resumed design brief. |

#### Outcome 2 — Zero open questions remain (straight to planning)

Every comment is resolved, answered questions are compacted into the Decision Ledger quoting the owner's dated words ([`OQ-PR22`](../tillr/decision-provenance-review.md#OQ-PR22)), and `<doc>` is `status: accepted` and `stage: DECIDED` (`D-DT6`, `D-DT8`). Reply summaries state what changed, that zero open questions remain, that the design moved to planning, and that the code is not built yet.

- **Requirement change or `D-*` overturn:** The designer demotes `<topic>-plan.md` to `stage: SKETCH` (or leaves its plan stamp stale). On landing, `design-under-comment` clears, unstarted pieces of a demoted `SKETCH` plan close with reason `"superseded by comment re-plan"` (while stale `DECIDED` plan tasks reconcile via `awaiting-replan` per [per-step question holds](./tillr-per-step-question-holds.md#5-post-answer-reconciliation-and-rework)), landed pieces stay immutable, and `item-design-<slug>` dispatches `plan` on the same pass.
- **Prose-only clarification (no task change):** `<topic>-plan.md` remains `DECIDED` and current; waiting pieces release immediately with zero `plan` run spent.

When an Outcome 2 commit prescribes concrete code symbols, types, flags, or tracked configuration claims, the review seat's fact-and-ledger audit ([review rules](../design/tillr-review-rules.md)), the `check` stage of [the conflict-answer check](./tillr-conflict-answer-check.md), or [the compliance officer](../design/tillr-design-document-check.md) checks it before the trunk advances.

### 3.2. In-flight pieces under a late review comment ([`OQ-DT1`](#OQ-DT1))

[`comment_inflight.go`](../../tools/tillr-drain/internal/designsettle/comment_inflight.go) (`PieceActionFor`, `LandingVerdict`, `ForwardNote`, `FollowupItemID`), wired through [`comments.go`](../../tools/tillr-drain/drain/comments.go), governs pieces of `<doc>` that are already active when a review comment batch arrives:

| Piece state when comment batch is live | Action |
| :--- | :--- |
| **Worker still running** | Forward the review comments directly to the running worker (`owner_review_comments.md` in its scratch directory) so it incorporates them in place. |
| **Candidate waiting to land / in the gate** | Hold landing while the comment batch is live; after settlement, send the candidate back to its worker with the comments for rework if the comment changed a requirement (plan demoted to `SKETCH` or left unstamped), or land it if the comment only clarified prose. |
| **Already landed on `main`** | Never revert `main`; file one deduplicated follow-up item (`FollowupItemID`) for the change. |

---

## 4. Workflow composition and edge cases

The transition adds no new seat or second state machine:

- **Design-level `plan` vs task `build`:** `item-design-<slug>` runs one `plan`-seat stage (`planned-build@v1`) fenced to `<topic>.md` and `<topic>-plan.md` to decompose multi-commit work once; each filed task item runs directly on `build` (`single-worker@v1`).
- **Conflict return:** A `plan` run that finds `<topic>.md` contradicting the tree or missing an owner choice ends with a `definition` or `owner` obstacle through the standard conflict path (`blocked.go`). If `design` answers from standing rulings, `<topic>.md` stays `DECIDED` and `plan` resumes; if only the owner can decide, `design` adds a `question` directive, returns `<topic>.md` to `DESIGN`, and holds `item-design-<slug>` on `question-open`.

| Case | Behavior |
| :--- | :--- |
| Commit leaves a zero-question design at `DESIGN` / `SKETCH` or `in-review` / `draft` | Refused at candidate verification (`design-zero-oq-stage-mismatch`) and returned uncounted to the warm design session (`D-DT2`). |
| Commit stamps `DECIDED` over an unanswered question or prose-only owner hold | Refused by `planning/stage-disagrees` or the fast `documents` gate check (`D-DT2`). |
| `plan` run writes invalid task metadata, a question, or a missing trunk-tip path | Refused before landing by `--check-plan` / `ValidateCompanionPlans` (`plan-task-invalid`, `plan-has-question`, `plan-task-missing-path`) and returned uncounted to the warm `plan` session (`D-DT5`, `D-QM24`). |
| Everything the design specifies is already on `HEAD` | Completion `plan` pass stamps `stage: BUILT` on `<topic>.md` and `<topic>-plan.md`; no tasks are filed (`D-DT4`). |
| Second comment arrives during a comment turn or `plan` run | A queued batch absorbs it; a running batch is followed by a second batch; a plan written during a comment turn holds until the batch settles (`D-DT8`). |
| Design moved under roadmap `## Icebox` | Next sync parks `item-design-<slug>` and its unstarted pieces until unparked. |
| One part of a `DECIDED` design gains an owner question | Written as a directive; tasks not naming it keep building, while `item-design-<slug>` and dependent tasks wait ([per-step question holds](./tillr-per-step-question-holds.md)). |

---

## 5. Why it's this way

[`R-DT1`](#R-DT1), [`OQ-DT1`](#OQ-DT1), and [`OQ-DT2`](#OQ-DT2) record the owner's dated rulings. [`D-DT1`](#D-DT1) through [`D-DT8`](#D-DT8) are the designer's decisions (which the owner may overturn). The design also rests on inherited owner rulings `R-OD1` ([operator decisions inside tillr](../design/operator-decisions-inside-tillr.md#1-the-ruling)), [`OQ-QM2`](../design/tillr-queue-mirrors-designs.md#OQ-QM2), [`OQ-QM3`](../design/tillr-queue-mirrors-designs.md#OQ-QM3), [`OQ-PSH2`](./tillr-per-step-question-holds.md#OQ-PSH2), [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8), [`OQ-PR12`](../tillr/decision-provenance-review.md#OQ-PR12), [`OQ-PR21`](../tillr/decision-provenance-review.md#OQ-PR21), and [`OQ-PR22`](../tillr/decision-provenance-review.md#OQ-PR22).

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="R-DT1"></a>[`R-DT1`](#R-DT1) | **Owner ruling.** *"Design should absolutely transition on their own. Like once a design has no more open questions, it should immediately move to the planning stage ... So like I dump in review comments, they go to the designer, the designer handles them, and then the designer can either say this needs more help because there's still open questions or it should go right to planning and it shouldn't be a you decision."* | 2026-11-22, owner | [Section 1](#1-mechanical-owner-hold-test-and-automatic-transition) | Yes (`f9f5129a`..`98155657`, `7f5aea34`, `b1f7faa8`) |
| <a id="OQ-DT1"></a>[`OQ-DT1`](#OQ-DT1) | **Owner ruling.** When an owner review comment arrives on a design with active slices: if the worker is still running, send it the comments; if the slice is in the gate, send it back with the comments for rework; if it is already done/landed, file a new follow-up item (never revert `main`). | 2026-12-03, owner | [Section 3.2](#32-in-flight-pieces-under-a-late-review-comment-oq-dt1) | Yes (`7f5aea34`) |
| <a id="OQ-DT2"></a>[`OQ-DT2`](#OQ-DT2) | **Owner ruling (Option A).** Convert any remaining prose owner holds into `OQ-*` question directives and fix unlinked child/deprecated metadata first, then auto-promote all unparked zero-OQ designs on [`docs/tillr/roadmap.md`](../tillr/roadmap.md) in roadmap order while leaving unrouted drafts out of the queue. | 2026-12-03, owner | [Backlog cutover](../tillr/roadmap.md) | Yes (`b1f7faa8`) |
| <a id="D-DT1"></a>[`D-DT1`](#D-DT1) | **Designer's decision; the owner may overturn it.** Designer `D-*` decisions are labeled overturnable and never hold a design out of planning; a live design with zero unanswered `question` directives, its `depends-on` `#OQ-*` fragments included, is `accepted` and `DECIDED`. **Rejected:** holding zero-question designs in review. | 2026-11-22, designer | [Section 1.1](#11-one-mechanical-test-for-owner-holds-d-dt1-d-dt2) | Yes (`f9f5129a`, `6d91530c`) |
| <a id="D-DT2"></a>[`D-DT2`](#D-DT2) | **Designer's decision; the owner may overturn it.** Directives, front matter, and prose must agree: settlement (`tools/tillr-drain/internal/designsettle/`) refuses a changed design with no unanswered question left at role `open` (`SKETCH`, `DESIGN`) or `status: draft` / `in-review` (`design-zero-oq-stage-mismatch`), and the `documents` check (`tools/gate/change_common.go`) refuses a `DECIDED` design that reserves a choice to the owner without a directive. | 2026-11-22 (updated 2026-11-28), designer | [Section 1.1](#11-one-mechanical-test-for-owner-holds-d-dt1-d-dt2) | Yes (`6d91530c`) |
| <a id="D-DT3"></a>[`D-DT3`](#D-DT3) | **Designer's decision; the owner may overturn it.** The design item is registered both by roadmap sync (reopening finished `item-design-*` rows with `WithdrawVerdicts` while `<topic>.md` remains outstanding) and on landing of any `design`-seat run that creates or updates an unrouted design, taking the originating request's rank. **Rejected:** roadmap-only discovery. | 2026-11-22 (updated 2026-11-28), designer | [Section 2.1](#21-dual-design-registration-and-reopening-d-dt3) | Yes (`f9f5129a`, `5c2a724e`, `8cb47e54`) |
| <a id="D-DT4"></a>[`D-DT4`](#D-DT4) | **Designer's decision; the owner may overturn it.** Design and task cutting are consecutive stages on `item-design-<slug>`: a `DECIDED` design with no unanswered question and no unfinished piece dispatches a `plan` run on the landing's pass (`planned-build@v1`), which writes `<topic>-plan.md` or stamps `BUILT` on `<topic>.md` and `<topic>-plan.md`. **Rejected:** design or comment turns cutting tasks. | 2026-11-22 (updated 2026-11-28), designer | [Section 2.2](#22-immediate-plan-dispatch-pre-landing-validation-and-built-completion-d-dt4-d-dt5) | Yes (`7aa1b377`, `c3aa9b2a`, `8cb47e54`) |
| <a id="D-DT5"></a>[`D-DT5`](#D-DT5) | **Designer's decision; the owner may overturn it.** The plan is validated before landing by `tillr item sync --check-plan` (`CheckCompanionPlan` in [`companion_plan.go`](../../tools/tillr-item/item/companion_plan.go), reporting `plan-has-question`, `plan-task-invalid`, and trunk-tip `plan-task-missing-path` per [`D-QM24`](../design/tillr-queue-mirrors-designs.md#74-pre-landing-task-path-validation-d-qm24) both before the gate and in `landCandidate` against `observeTrunk`), its tasks are filed synchronously on landing as single-worker build items with `blocked_by` edges and contiguous ranks, and `item-design-<slug>` holds on `waits-on-pieces` while any companion task is unfinished (for zero-question `DECIDED` designs as well as open-question designs). | 2026-11-22 (updated 2026-11-28), designer | [Section 2.2](#22-immediate-plan-dispatch-pre-landing-validation-and-built-completion-d-dt4-d-dt5) | Yes (`c3aa9b2a`, `5c2a724e`, `2fd67b4e`, `e9604b8e`, `8cb47e54`) |
| <a id="D-DT6"></a>[`D-DT6`](#D-DT6) | **Designer's decision; the owner may overturn it.** Every owner review comment on a document runs on the `design` seat at `desk-<doc>` while its unstarted work holds on `design-under-comment`, and settlement accepts Outcome 1 or Outcome 2 only. | 2026-11-22, designer | [Section 3.1](#31-routing-and-binary-settlement-d-dt6-d-dt7-d-dt8) | Yes (`98155657`) |
| <a id="D-DT7"></a>[`D-DT7`](#D-DT7) | **Designer's decision; the owner may overturn it.** Outcome 1 records who is asked, and the operating session is never the mover: `owner` on `<doc>`, `owner` on another document via `depends-on`, or `drain` through one deduplicated prerequisite item filed from `<lane-dir>/scratch/<run-id>/needs_help.json`. | 2026-11-22 (updated 2026-11-28), designer | [Section 3.1](#31-routing-and-binary-settlement-d-dt6-d-dt7-d-dt8) | Yes (`98155657`) |
| <a id="D-DT8"></a>[`D-DT8`](#D-DT8) | **Designer's decision; the owner may overturn it.** Outcome 2 on a design with a `DECIDED` plan: a comment that changed a requirement sets `<topic>-plan.md` back to `SKETCH` (or leaves its plan stamp stale), closes unstarted superseded pieces on landing and dispatches `plan`; a prose clarification keeps `<topic>-plan.md` `DECIDED` and current and releases waiting pieces without a `plan` run. | 2026-11-22 (updated 2026-11-28), designer | [Section 3.1](#31-routing-and-binary-settlement-d-dt6-d-dt7-d-dt8) | Yes (`98155657`) |
