---
title: "A design with no open questions moves straight to planning, and owner review comments end in open questions or planning"
status: in-review
stage: DESIGN
tags:
  - tillr
  - drain
  - design
  - planning
  - comments
  - workflows
summary: "The owner ruled that a design with no open questions moves to the planning stage without anyone deciding to release it, and that owner review comments go to the designer, who ends in one of two outcomes: questions remain open, or the design goes straight to planning. Slices 1 through 5 (Tasks s1 through s4) are built on HEAD: shared question/stage-role reads, zero-OQ stage enforcement and DECIDED prose-hold checks, --check-plan + plan-task-missing-path validation, item-design-* reopening and standalone design-landing sync, synchronous post-landing sync with zero-OQ waits-on-pieces and BUILT completion, and binary comment-batch settlement with needs_help movers and re-plan. Only Slice 6 remains: Task s5 waits on OQ-DT1 and Task s6 waits on OQ-DT2."
next: "Rule OQ-DT1 (for Task s5) and OQ-DT2 (for Task s6); Tasks s1 through s4 are built on HEAD."
depends-on:
  - operator-decisions-inside-tillr.md
  - tillr-queue-mirrors-designs.md
  - ../reference/tillr-per-step-question-holds.md
  - tillr-review-comments.md
  - ../reference/tillr-conflict-answer-check.md
  - ../reference/tillr-shared-path-serialization.md
  - ../reference/gate.md
  - ../reference/tillr-judge-and-lifecycle.md
  - tillr-plan-step-and-seat-selection.md
  - ../tillr/decision-provenance-review.md
vantage:
  status-chip: true
---

# A design with no open questions moves straight to planning, and owner review comments end in open questions or planning

**Status:** Partly built on `HEAD` (2026-12-03): Slices 1 through 5 (Tasks `s1` through `s4`) are built and live. Slice 1 (`StageRole`, `Status`, `DependsOn` and `DesignUnansweredQuestions` in [`vantage.go`](../../tools/tillr/vantage/vantage.go)), mirrored-roadmap `item-design-<slug>` registration (`planDesignMirror` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go)), companion-plan `## Tasks` and `Waits on questions:` sync (`parseCompanionPlan` in [`companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) and `planCompanionPlans` in [`companion_sync.go`](../../tools/tillr-item/item/companion_sync.go)), `planned-build@v1` dispatch and `stampMirroredDesignBuiltOnNoChange` ([`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go), [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go), [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go)), and open-question `ReasonWaitsOnPieces` / `ReasonAwaitingReplan` ([`plan.go`](../../tools/tillr-drain/drain/plan.go)) landed in `f9f5129a`, `7aa1b377`, `bc481231`, `c3aa9b2a`, `d1d56756` and `99bdb8cb`. Slice 2 / Task `s1` (`ValidateZeroOQStage` in [`zero_oq.go`](../../tools/tillr-drain/internal/designsettle/zero_oq.go) enforcing `design-zero-oq-stage-mismatch`, and the `DECIDED` prose-hold check in [`change_common.go`](../../tools/gate/change_common.go); `D-DT1`, `D-DT2`) landed in `6d91530c`. Slice 3 / Task `s2` (`CheckCompanionPlan` / `CheckCompanionPlanWithOptions` in [`companion_plan.go`](../../tools/tillr-item/item/companion_plan.go), `ValidateCompanionPlans` in [`check_plan.go`](../../tools/tillr-drain/internal/designsettle/check_plan.go), finished `item-design-*` reopening with `WithdrawVerdicts`, and standalone `SyncDesignLanding` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go); `D-DT3`, `D-DT5`) landed in `5c2a724e`, extended with trunk-tip `plan-task-missing-path` validation and `--trunk` in `2fd67b4e` and `e9604b8e`. Slice 4 / Task `s3` (`syncPostLanding` in [`sync.go`](../../tools/tillr-drain/drain/sync.go), zero-question `DECIDED` `ReasonWaitsOnPieces` in [`plan.go`](../../tools/tillr-drain/drain/plan.go), and final `BUILT` completion pass; `D-DT4`, `D-DT5`) landed in `8cb47e54`. Slice 5 / Task `s4` (binary comment-batch settlement via `ValidateCommentSettlement` in [`comment_settle.go`](../../tools/tillr-drain/internal/designsettle/comment_settle.go) and [`comments.go`](../../tools/tillr-drain/drain/comments.go), `needs_help.json` movers in `comment_needs_help`, and Outcome 2 re-plan / fast-release; `D-DT6` to `D-DT8`) landed in `98155657`. Still unbuilt: only Slice 6 — Task `s5` (in-flight piece handling under a late review comment, waiting on [`OQ-DT1`](#OQ-DT1); `rg -n 'CommentInFlightPieces' tools/tillr-drain` returns nothing) and Task `s6` (existing `docs/design/` backlog cutover, waiting on [`OQ-DT2`](#OQ-DT2)) in [`tillr-design-to-planning-transition-plan.md`](./tillr-design-to-planning-transition-plan.md). `R-DT1` (and the quoted rulings in [Section 1.2](#12-inherited-owner-rulings)) are the owner's rulings; `D-DT1` to `D-DT8` are the designer's decisions, which the owner may overturn.

> **In short.** One mechanical test decides whether a design waits on the owner: whether it
> carries an unanswered `question` directive. With none, the designer stamps
> `status: accepted` and `stage: DECIDED`, the drain dispatches the design's `plan` run on
> that landing, and landing the companion `<topic>-plan.md` files its build tasks into the
> store. Owner review comments go to the document's designer, whose run ends in exactly one
> of two outcomes: questions remain open (naming who is asked), or none remain and the design
> moves straight to planning.

**Why it matters.** Without the rule, a finished design waits for someone to notice it,
decide it is ready and file its build work by hand, and lanes stand idle meanwhile.

**The shape.** Three rules:

- **Zero open questions means ready to plan (`D-DT1`, `D-DT2`).** The designer's engineering
  decisions are labeled for the owner to overturn and never hold a design; a choice reserved
  to the owner must be a real `question` directive.
- **Design, then plan, then filed tasks, with no hand step (`D-DT3` to `D-DT5`).**
- **A two-way exit from a comment turn (`D-DT6` to `D-DT8`).**

**Cost.** One `plan`-seat run per decided design, or per re-plan after a comment, in place of
a planning run per task.

**Start at [Section 4](#4-automatic-transition-from-zero-open-questions-to-queued-slices).**

**Needs your ruling:** [OQ-DT1](#OQ-DT1) (for Task `s5`) and [OQ-DT2](#OQ-DT2) (for Task `s6`). Tasks `s1` through `s4` in [`tillr-design-to-planning-transition-plan.md`](./tillr-design-to-planning-transition-plan.md) are built on `HEAD`.

**Reads with:** [Implementation plan](./tillr-design-to-planning-transition-plan.md),
[operator decisions inside tillr](./operator-decisions-inside-tillr.md),
[the queue mirrors the designs](./tillr-queue-mirrors-designs.md) (the design item
`item-design-<slug>` and the companion plan),
[per-step question holds](../reference/tillr-per-step-question-holds.md) (independent slices planned in `<topic>-plan.md` while open questions hold only dependent tasks),
[owner review comments](./tillr-review-comments.md)
(the comment track), [the conflict-answer check](../reference/tillr-conflict-answer-check.md),
[shared-path serialization](../reference/tillr-shared-path-serialization.md),
[judge and lifecycle](../reference/tillr-judge-and-lifecycle.md),
[plan step and seat selection](./tillr-plan-step-and-seat-selection.md), and
[the decision provenance review](../tillr/decision-provenance-review.md)
([OQ-PR8](../tillr/decision-provenance-review.md#OQ-PR8),
[OQ-PR12](../tillr/decision-provenance-review.md#OQ-PR12),
[OQ-PR21](../tillr/decision-provenance-review.md#OQ-PR21),
[OQ-PR22](../tillr/decision-provenance-review.md#OQ-PR22)).

---

## 1. The ruling and inherited boundaries

### 1.1 The 2026-11-22 ruling

The owner's words (`R-DT1`):

> "Design should absolutely transition on their own. Like once a design has no more open
> questions, it should immediately move to the planning stage ... So like I dump in review
> comments, they go to the designer, the designer handles them, and then the designer can
> either say this needs more help because there's still open questions or it should go right
> to planning and it shouldn't be a you decision."

("You" is the operating session: the agent session that supervises the drain.) The words rule
three things directly:

1. A design with no open questions moves to planning on its own, with nobody deciding,
   releasing or filing anything.
2. Owner review comments go to the `design` seat, never to the operating session as a
   decision-maker.
3. After the designer handles the comments there are two exits: questions remain open and
   more help is needed, or none remain and the design goes straight to planning.

Everything the words leave open is either a designer's decision below or one of
[OQ-DT1](#OQ-DT1) and [OQ-DT2](#OQ-DT2).

### 1.2 Inherited owner rulings

- **What the operating agent could settle belongs inside tillr** (`R-OD1`, 2026-11-21, in
  [operator decisions inside tillr](./operator-decisions-inside-tillr.md#1-the-ruling): *"if
  you ever feel that you as [the operator] could solve some problem, and it wouldn't need to
  be escalated to me, then that problem should escalate to... a similarly responsible agent,
  process, ticket, whatever, within Tiller, rather than popping up to you"*). A decided design
  whose build work nobody filed is one of the cases that document names.
- **Owner questions hold dependent work; engineering detail does not**
  ([OQ-PR21](../tillr/decision-provenance-review.md#OQ-PR21), 2026-11-19: *"A: it matches what
  you said on 2026-11-18, that you decide product direction and trade-offs and the agent
  decides engineering detail"*; [OQ-PR22](../tillr/decision-provenance-review.md#OQ-PR22),
  2026-11-19: *"A: it keeps what you wanted, not being asked the same thing twice, and stops
  an agent's own leaning from counting as a principle"*; and
  [OQ-PR8](../tillr/decision-provenance-review.md#OQ-PR8), 2026-11-27: *"B: today a step waits
  on a question that is not about it"*). Under [per-step question holds](../reference/tillr-per-step-question-holds.md),
  an open-question design may already plan and build its independent tasks through
  `<topic>-plan.md` while `<topic>.md` stays at `stage: DESIGN`; zero unanswered questions
  remains the exact threshold where `<topic>.md` itself stamps `status: accepted` and
  `stage: DECIDED` and zero tasks wait on a question (`R-DT1`, `D-DT1`).
- **One queue item per outstanding design; `## Icebox` is the only whole-design hold on a
  routed design; build steps live in `<topic>-plan.md`**
  ([the queue mirrors the designs](./tillr-queue-mirrors-designs.md): `D-QM1` to `D-QM3`,
  2026-11-18; `D-QM23`, 2026-11-25; [OQ-QM2](./tillr-queue-mirrors-designs.md#OQ-QM2),
  2026-11-27: *"if I don't want to build it, it shoudl be in the icebox, otherwise, if it has
  no OQs, it's ready to build"*; and [OQ-PSH2](../reference/tillr-per-step-question-holds.md#OQ-PSH2),
  2026-11-28: *"sketch nad draft will be removed from matt-craft, so just ignore them for
  now"*).
- **Review comments go to the document's designer while unstarted steps wait**
  ([OQ-PR12](../tillr/decision-provenance-review.md#OQ-PR12), 2026-11-20: *"A: comment work
  closes quickly, and building on a design you have just objected to wastes runs"*;
  [owner review comments](./tillr-review-comments.md)).
- **A design run that commits nothing names the next actor** (2026-11-17 owner ruling in
  [`design_unanswered.go`](../../tools/tillr-drain/drain/design_unanswered.go), specified as
  designer decision `D-JL9` in [judge and lifecycle](../reference/tillr-judge-and-lifecycle.md)).
- **No planning node before every single-commit build**
  ([plan step and seat selection](./tillr-plan-step-and-seat-selection.md)): decomposing a
  multi-commit design into commits belongs at the boundary between `<topic>.md` and
  `<topic>-plan.md`.

---

## 2. What exists today, step by step, and what changes

### 2.1 What is in the tree

- **Zero-question transition, plan validation, and completion are built (`Slices 1–4`).**
  `ValidateZeroOQStage` ([`zero_oq.go`](../../tools/tillr-drain/internal/designsettle/zero_oq.go))
  enforces `design-zero-oq-stage-mismatch` on `design`-seat and comment commits, and
  [`change_common.go`](../../tools/gate/change_common.go) refuses `DECIDED` prose holds with
  zero unanswered directives (`6d91530c`). `planDesignMirror` and `SyncDesignLanding` in
  [`sync_design.go`](../../tools/tillr-item/item/sync_design.go) mirror roadmap-linked and
  standalone design landings, reopening finished `item-design-*` rows with `WithdrawVerdicts`
  when `<topic>.md` remains outstanding (`5c2a724e`). `CheckCompanionPlanWithOptions`
  ([`companion_plan.go`](../../tools/tillr-item/item/companion_plan.go)) and
  `ValidateCompanionPlans` ([`check_plan.go`](../../tools/tillr-drain/internal/designsettle/check_plan.go))
  validate `*-plan.md` candidates before the gate and in `landCandidate` (`5c2a724e`,
  `2fd67b4e`, `e9604b8e`). `syncPostLanding` ([`sync.go`](../../tools/tillr-drain/drain/sync.go)),
  zero-question `ReasonWaitsOnPieces` ([`plan.go`](../../tools/tillr-drain/drain/plan.go)), and
  the completion `plan` pass (`BUILT` stamping in [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)
  and [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go)) landed
  in `8cb47e54`.
- **Binary comment settlement is built (`Slice 5`).** Comment batches run on the `design` seat
  at `desk-<doc>`, `ReasonDesignUnderComment` holds unstarted work, and
  `ValidateCommentSettlement` ([`comment_settle.go`](../../tools/tillr-drain/internal/designsettle/comment_settle.go))
  plus [`comments.go`](../../tools/tillr-drain/drain/comments.go) enforce Outcome 1 (including
  `needs_help.json` prerequisite filing via `comment_needs_help`) vs Outcome 2 (superseded
  piece closure and re-plan, or fast release on prose clarifications) (`98155657`).
- **Remaining unbuilt work (`Slice 6`, waiting on [`OQ-DT1`](#OQ-DT1) and [`OQ-DT2`](#OQ-DT2)).** Handling of pieces
  that are already mid-run on lanes when an owner review comment arrives (`Task s5`, waiting on
  [`OQ-DT1`](#OQ-DT1)), and the existing `docs/design/` backlog metadata audit and rollout
  cutover (`Task s6`, waiting on [`OQ-DT2`](#OQ-DT2)).

### 2.2 The two mismatches the rule removes

Front matter, prose and `question` directives can disagree in two opposite ways, and each
makes a reader inspect the file by eye:

- **A hold with no question.** A design records only designer decisions, has no `question`
  directive, and still says `status: in-review`, `stage: DESIGN`, with a prose line asking
  the owner to review the decisions. Nothing mechanical holds it; it waits because a reader
  declines to file its build work.
- **A question with no directive.** A design says `status: accepted`, `stage: DECIDED`, and a
  ledger row or header line says a proposal is "for the owner to rule on". To every index it
  looks decided; it waits only because a reader saw the prose.

### 2.3 Step by step

| Step | Before this design | Under this design (built on `HEAD` except Slice 6) |
| :--- | :--- | :--- |
| **Recording a choice** | Either mismatch above could be committed (`planning/stage-disagrees` caught only an unanswered directive on `DECIDED`). | An owner-reserved choice is a `question` directive; an engineering choice is a labeled `D-*` row that holds nothing. Settlement (`6d91530c`) and the gate refuse both mismatches (`D-DT1`, `D-DT2`). |
| **A zero-question design lands** | Roadmap-routed designs mirrored on background sync, while finished `item-design-*` rows did not reopen and standalone `design`-seat landings registered no design item. | The designer stamps `accepted` and `DECIDED`; landing synchronously registers or reopens `item-design-<slug>` (`seat = "plan"`, `WithdrawVerdicts` on `c1`) and wakes the planner (`D-DT3`, `D-DT4`; built in `5c2a724e`, `8cb47e54`). |
| **Cutting and filing build work** | `companion_sync.go` imported `DECIDED` `*-plan.md` tasks on sync, without pre-landing `--check-plan` admission or zero-question `waits-on-pieces` / completion `BUILT` passes. | Pre-landing `--check-plan` validates `<topic>-plan.md` (`5c2a724e`, `2fd67b4e`, `e9604b8e`); landing files its tasks with `blocked_by` edges, holds `item-design-<slug>` on `waits-on-pieces`, and runs the completion `plan` pass when all pieces finish (`D-DT4`, `D-DT5`; built in `8cb47e54`). |
| **After a comment turn** | The batch item delivered replies and finished; neither Outcome 1 movers nor Outcome 2 re-planning were verified. | Outcome 1 or Outcome 2, verified at settlement (`D-DT6` to `D-DT8`; built in `98155657`). In-flight piece handling during a comment turn waits on [`OQ-DT1`](#OQ-DT1) (`s5`). |
| **A planner or builder hits a gap** | A document-backed item went to `conflictDecision` in [`blocked.go`](../../tools/tillr-drain/drain/blocked.go). | The design item's `plan` run uses the same obstacle path ([Section 3](#3-how-existing-workflow-definitions-and-seats-compose)). |

---

## 3. How existing workflow definitions and seats compose

The design adds no seat and no second state machine. It connects three things:

1. **A design-level `plan` run.** The `plan` node of
   [`planned-build@v1.json`](../../config/tillr/workflows/planned-build@v1.json) decomposes
   one single-commit item. Decomposing an accepted design into commits sits one level higher:
   `item-design-<slug>` runs one `plan`-seat stage with write access fenced to `<topic>.md`
   and `<topic>-plan.md`, which surveys the tree once and writes ordered single-commit tasks
   under `## Tasks`. Each task item then dispatches directly on `build`.
2. **The `design` seat.** A first draft uses the configured design workflow
   ([`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json), or a
   single session with scouts once [OQ-RD1](./tillr-designer-scouts.md#OQ-RD1) is built). A
   single-document update or a comment batch runs one worker at the document's desk, reusing
   its warm session through `chooseDesigner` in
   [`designer.go`](../../tools/tillr-drain/drain/designer.go).
3. **The conflict return.** A `plan` run that finds `<topic>.md` contradicting the tree, or
   missing a decision it needs, ends with a `definition` or `owner` obstacle exactly as a
   build worker does. If the `design` seat can answer from recorded rulings, the answer
   lands, the document stays `DECIDED` and `plan` resumes on a trunk that holds it. If only
   the owner can decide, the designer commits a `question` directive, the document returns to
   `DESIGN`, and the design item holds on `question-open`.

---

## 4. Automatic transition from zero open questions to queued slices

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

### 4.1 One mechanical test for owner holds: unanswered `question` directives (`D-DT1`, `D-DT2`)

1. **No hold without a question (`D-DT1`).** The designer's engineering decisions are
   recorded in the Decision Ledger as overturnable and named in the header; they are never a
   stop before planning. A design that is not built or retired and has zero unanswered
   `question` directives, in itself and in every `#OQ-*` fragment its `depends-on` names,
   carries `status: accepted` and `stage: DECIDED`.
2. **Front matter, prose and directives must agree (`D-DT2`).** Two checks:
   - **At candidate verification of a `design` or comment commit:** implemented in a
     `tools/tillr-drain/internal/designsettle/` package (bridged via `<= 10`-line wrappers in
     `drain/` with zero new domain `.go` files in `drain/`, keeping `TestArchitecture` in
     [`architecture_test.go`](../../tools/tillr-drain/architecture_test.go) green). For each
     tracked non-plan design (`!strings.HasSuffix(path, "-plan.md")`) the commit creates or
     changes, if `DesignUnansweredQuestions` ([`vantage.go`](../../tools/tillr/vantage/vantage.go))
     is empty while the front matter's `StageRole` is `open` (`SKETCH` or `DESIGN`) or `status`
     is `draft` or `in-review`, settlement refuses the candidate
     (`design-zero-oq-stage-mismatch`) and returns it, uncounted, to the warm design session.
     The designer adds the missing directive or advances the front matter (`status: accepted`,
     `stage: DECIDED`). The opposite case, `DECIDED` over an unanswered question, is already
     `planning/stage-disagrees` in `vantage-check`. (While planners ignore `SKETCH` and
     `draft` on untouched backlog files per [OQ-PSH2](../reference/tillr-per-step-question-holds.md#OQ-PSH2),
     a newly committed zero-question design revision must still stamp `accepted` and `DECIDED`
     so the file's own header matches its zero-question state.)
   - **In the fast `documents` check ([`change_common.go`](../../tools/gate/change_common.go)):**
     an added unfenced line in a `DECIDED` document whose `**Needs your ruling:**` line names
     something other than none, or whose Decision Ledger row says `"for the owner to rule on"`,
     fails unless the file holds an unanswered `question` directive. The finding names the
     remedy: convert the proposal to a question directive and set `stage: DESIGN`.

### 4.2 Registering designs from both mirrored roadmaps and standalone design runs (`D-DT3`)

A design reaches the queue two ways, so that none is left outside it:

- **From a mirrored roadmap (`f9f5129a`; reopening in `5c2a724e`):**
  `planDesignMirror` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go) creates
  and updates `item-design-<slug>` for every outstanding design a configured roadmap links, in
  roadmap order (`blocked: icebox` when parked-only), and reopens finished (`landed`, `closed`,
  `resolved-elsewhere`) `item-design-<slug>` rows via [`state.go`](../../tools/tillr-item/item/state.go)
  and `item.WithdrawVerdicts` ([`withdraw.go`](../../tools/tillr-item/item/withdraw.go)) on
  `c1` whenever `<topic>.md` remains outstanding (`""`, `open`, `ready`), updating `seat`
  (`"plan"` when `DECIDED` with zero unanswered questions, else `"design"`).
- **From a landing (`5c2a724e`, `8cb47e54`):** when a `design`-seat run lands a commit that
  creates or updates an unrouted non-plan design under `docs/design/` whose stage role is
  `open` or `ready`, synchronous post-landing sync (`syncPostLanding` in
  [`sync.go`](../../tools/tillr-drain/drain/sync.go)) registers or refreshes
  `item-design-<slug>` (`SyncDesignLanding` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go)),
  taking the originating request's queue rank and recording that item as its `from` origin (and
  including stored `item-design-*` targets in `companionCandidates` in
  [`companion_sync.go`](../../tools/tillr-item/item/companion_sync.go) so standalone
  `<topic>-plan.md` files sync identically to roadmap-routed ones).

A zero-question design has no question to list on the roadmap, so roadmap-only discovery
would leave a design written by a standalone request unqueued until someone edited the
roadmap.

### 4.3 Immediate transition to the `plan` stage and automatic slice filing (`D-DT4`, `D-DT5`)

Once the design item is `DECIDED` with no unanswered question, not parked, and has no
unfinished pieces:

1. **Dispatch on the landing's pass (`D-DT4`).** Synchronous post-landing sync updates the
   store before the next planner pass (`signalPassWake`), which dispatches `item-design-<slug>`'s
   `plan` run ([`workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go),
   [`node_brief.go`](../../tools/tillr-drain/drain/node_brief.go)) with write access to
   `<topic>.md` and `<topic>-plan.md` ([`static.go`](../../tools/tillr-drain/internal/pathclaims/static.go)).
   The brief carries the design, any existing plan, the finished pieces of that design, and
   read access to the tree.
   - Work remains: the run writes `<topic>-plan.md` (`status: accepted`, `stage: DECIDED`,
     `planning-actions: none`, `depends-on` naming `<topic>.md`, and
     `**Design stamped at:** <git-blob-sha>` matching `<topic>.md`) with orientation notes and
     ordered tasks under `## Tasks`, each with its `After:` predecessors, `Seat:`, `Verify:`
     command, `Waits on questions:` (`none` on a zero-question design), and `Criteria:`. One
     commit (or direct single-commit implementation under [OQ-QM3](./tillr-queue-mirrors-designs.md#OQ-QM3)).
   - Nothing remains: the run ends `no_change` (or updates the design's `Built` column and
     stamps `<topic>.md` and any `<topic>-plan.md` `stage: BUILT` via
     `stampMirroredDesignBuiltOnNoChange` in
     [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go)), and
     sync resolves `item-design-<slug>` with no tasks filed.
2. **Validation before landing (`D-DT5`, [`D-QM24`](./tillr-queue-mirrors-designs.md#74-pre-landing-task-path-validation-d-qm24)).** Candidate verification runs
   `tillr item sync --check-plan <topic>-plan.md` (`CheckCompanionPlan` /
   `CheckCompanionPlanWithOptions` in [`companion_plan.go`](../../tools/tillr-item/item/companion_plan.go),
   invoked via `ValidateCompanionPlans` in
   [`check_plan.go`](../../tools/tillr-drain/internal/designsettle/check_plan.go), composing
   `planHasQuestionDirective` and `parseCompanionPlan` with trunk-tip task path validation without
   opening `.tillr/state.db`) alongside `uvx vantage-check`. A malformed task heading, unknown seat,
   dependency cycle, missing `planning-actions: none` or `depends-on`, missing criteria
   (`plan-task-invalid`), a `question`/`oq` directive in the plan (`plan-has-question`), or an
   existing file or directory named by a task that is absent from the trunk tip — excluding
   paths the task or a transitive `After:` predecessor declares created via `- **Creates:**`,
   `(new)`/`(create)`/`(created)`, or creation wording (`plan-task-missing-path`,
   [Section 7.4 of `tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md#74-pre-landing-task-path-validation-d-qm24)) — refuses the candidate (both before the gate and in
   `landCandidate` in [`loop.go`](../../tools/tillr-drain/drain/loop.go) against `observeTrunk`
   when `## Tasks` enters or changes at `DECIDED`, without re-running the gate when paths
   remain present per [Landing Principle 3](./landing-principles.md#3-gate-what-will-be-the-tip-once)) and returns the structured findings uncounted via `RefusalFence` to the warm `plan`
   session (`5c2a724e`, `2fd67b4e`, `e9604b8e`).
3. **Filing on landing and holding on `waits-on-pieces` (`D-DT5`).** When a `DECIDED` plan
   lands, synchronous post-landing sync runs `planCompanionPlans`
   ([`companion_sync.go`](../../tools/tillr-item/item/companion_sync.go)) in one store
   transaction, creating one `in-queue` item (`item-<slug>-<local_id>`) per unlanded task with
   `design_doc = <topic>.md`, `body_ref = <topic>-plan.md#<heading-slug>`, `from = item-design-<slug>`,
   `Seat = build` by default, `blocked_by` edges from `After:`, and contiguous ranks at the
   design item's place without rewriting unrelated items' order. Reopened `item-design-<slug>`
   holds on `ReasonWaitsOnPieces` (`waits-on-pieces` in
   [`plan.go`](../../tools/tillr-drain/drain/plan.go), extended from open-question designs to
   zero-question `DECIDED` designs while any `item-<slug>-*` task is unfinished), and tasks
   with no predecessor take free lanes on the next pass.
4. **Completion.** When the last piece lands or is resolved elsewhere, `waits-on-pieces` clears
   and `item-design-<slug>` dispatches its completion `plan` pass, which verifies `HEAD`
   against `<topic>.md` and either stamps `stage: BUILT` on `<topic>.md` and `<topic>-plan.md`
   or appends follow-up tasks.

---

## 5. Owner review comments: routing to the designer and the two outcomes

### 5.1 Routing every review comment to `<doc>`'s designer (`D-DT6`)

Whether a comment answers a question, questions prose, or overturns a `D-*` decision, and
whatever state the design is in, the path is the one in
[owner review comments](./tillr-review-comments.md):

1. **Intake with no triage.** A delivered comment creates or joins a queued comment batch for
   the document and wakes the drain. The operating session never filters comments, edits the
   document or decides whether a comment affects planning.
2. **A hold on the document's downstream work.** While the batch is queued, running or
   settling, the design item and every unstarted piece of the document hold on
   `design-under-comment`. What happens to pieces already running is [OQ-DT1](#OQ-DT1).
3. **A warm `design` turn at the document's desk**, with write scope limited to the document,
   its plan if present, and roadmaps that link it, and with the open questions, the plan's
   stage and tasks, and the active and landed pieces staged in its context.

### 5.2 The binary exit: Outcome 1 (more help needed) vs Outcome 2 (straight to planning)

Settlement of a comment batch on a design that is not built or retired accepts exactly two
endings (`D-DT6`).

#### Outcome 1 — More help is needed because questions remain open (and who is asked)

At least one question cannot be closed: an earlier question the batch did not address, a
partial ruling, a `D-*` overturn that exposes a trade-off reserved to the owner, or a comment
that needs an upstream ruling or an investigation outside the comment's write scope. The
document carries at least one unanswered `question` directive and says `status: in-review`,
`stage: DESIGN`. Who is asked is recorded and decides the mover (`D-DT7`):

| Why it remains open | How it is recorded | Who is asked | What happens next |
| :--- | :--- | :--- | :--- |
| An owner decision or a follow-up to the owner | A 💬 question with a directive and a leaning | `owner` | The design item holds on `question-open`; the reply names the open ids and says nothing is built. The next comment batch resumes the desk. |
| Another design's open owner question | A 🔒 question with a directive, and `depends-on` naming the other document's question | `owner`, on the other document | The design item holds; when the other question is answered and compacted, it wakes on `design` to close the dependent question. |
| A benchmark outside the write scope, or a tool defect | A 🔒 question with a directive, plus a `<lane-dir>/scratch/<run-id>/needs_help.json` artifact naming the kind (`investigation` or `defect`), `question_id`, `title`, `prompt` and optional `allowed_paths` | `drain`, through a filed prerequisite item | The landing files one deduplicated prerequisite item that blocks the design item; when it finishes, the design item dispatches on `design` with the finding in its brief. |

The operating session is never a permitted target. Ordinary reading of the tree is done in
the comment turn by the designer's own scouts ([designer scouts](./tillr-designer-scouts.md)).

#### Outcome 2 — Zero open questions remain: straight to planning

Every comment is resolved, every answered question is compacted into the Decision Ledger
quoting the owner's dated words ([OQ-PR22](../tillr/decision-provenance-review.md#OQ-PR22)),
and no directive is unanswered (`D-DT6`, `D-DT8`):

1. **In the designer's commit.** The document is `accepted` and `DECIDED`. A comment that was
   a question answered from the tree, on an already decided design with zero unanswered
   questions, may land no diff at all (`answerCommentWithoutCommit` in
   [`comments.go`](../../tools/tillr-drain/drain/comments.go)). If the design had a `DECIDED`
   plan and the comment changed a requirement or overturned a `D-*` decision, the designer sets
   `<topic>-plan.md` back to `stage: SKETCH` in the same commit (or leaves its earlier
   `**Design stamped at:**` blob SHA unstamped so [`plan.go`](../../tools/tillr-drain/drain/plan.go)
   treats the plan as stale) and notes which sections changed, so stale tasks cannot dispatch.
   A comment that only clarified prose in `<topic>.md` without changing any task updates
   `**Design stamped at:** <new-blob-sha>` in `<topic>-plan.md` in the same commit, keeping the
   plan `DECIDED` and current.
2. **On landing.** The hold clears and the reply says what changed, that the document has no
   open questions, that it moved to planning, and that the code is not built.
   - Plan absent, `SKETCH`, or stale: unstarted pieces of a demoted `SKETCH` plan are closed
     with the reason `"superseded by comment re-plan"` (while a stale `DECIDED` plan's
     newly-answered tasks hold on `awaiting-replan` and reconcile via
     `- **Cancelled by ruling:**` or updated criteria per
     [per-step question holds](../reference/tillr-per-step-question-holds.md#5-post-answer-reconciliation-and-rework)),
     landed pieces are kept immutable, and `item-design-<slug>`'s `plan` run dispatches on the
     same pass ([Section 4.3](#43-immediate-transition-to-the-plan-stage-and-automatic-slice-filing-d-dt4-d-dt5)).
   - Plan still `DECIDED` and stamped at the landed `<topic>.md` blob: waiting pieces are
     released and no `plan` run is spent.

### 5.3 Fact-checking designer commits that prescribe concrete code symbols

When an Outcome 2 commit writes symbol names, types, flags or configuration claims into the
document, the review seat's fact-and-ledger audit ([review rules](./tillr-review-rules.md)),
the `check` stage of [the conflict-answer check](../reference/tillr-conflict-answer-check.md), or
[the compliance officer](./tillr-design-document-check.md) runs before the trunk advances and
returns a contradiction to the warm desk session before the `plan` seat wakes. A prose edit or
a compaction that asserts no new symbol pays for no code-fact review run.

---

## 6. Edge and failure cases

| Case | What happens |
| :--- | :--- |
| A commit leaves a design with no unanswered question at `DESIGN` or `in-review` | Refused at candidate verification and returned to the warm design session (`D-DT2`). |
| A commit stamps `DECIDED` over an unanswered question, or reserves a proposal to the owner in prose without a directive | Refused by `planning/stage-disagrees` or the `documents` check (`D-DT2`). |
| The `plan` run finds the design contradicts the tree or leaves an owner choice unset | It commits nothing and ends with an obstacle; the conflict return of [Section 3](#3-how-existing-workflow-definitions-and-seats-compose) applies. |
| The `plan` run writes invalid task metadata, a question, or an existing-file path absent from the trunk tip into the plan | Refused before landing by `--check-plan` and pre-landing candidate validation (`plan-task-invalid`, `plan-has-question`, `plan-task-missing-path`), and returned uncounted to the warm `plan` session (`D-DT5`, [`D-QM24`](./tillr-queue-mirrors-designs.md#74-pre-landing-task-path-validation-d-qm24)). |
| Everything the design promises is already on the trunk | The `plan` run stamps `BUILT`; no tasks are filed (`D-DT4`). |
| A second comment arrives during a comment turn or a `plan` run | A queued batch absorbs it; a running batch is followed by a second one. A plan written during a comment turn does not land until the turn settles (`D-DT8`). |
| The owner moves the design under the roadmap's Icebox | The next sync parks the design item and its unstarted pieces; planning and dispatch stop until it is unparked. |
| One part of a decided design gains an owner question | It is written as a directive. Tasks that do not name it keep building; the design item and tasks that name it wait. |

---

## 7. Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| Keep `in-review` as a pause for designer `D-*` rows | Rejected by `R-DT1` and [OQ-PR21](../tillr/decision-provenance-review.md#OQ-PR21): it needs someone to release every zero-question design by hand. |
| Have the `design` seat write `## Tasks` inside the design or comment turn | Rejected (`D-DT4`): `R-DT1` names a planning stage, and a comment turn would have to survey the tree before replying. |
| Discover designs only from roadmap links | Rejected (`D-DT3`): a standalone design request lands a design without editing a roadmap. |
| Run a planning node on every task filed from the plan | Rejected (`D-DT5`): the plan already cuts the design into single-commit tasks with verification and criteria. |

---

## 8. High-level build sequence

Slices 1 through 5 (Tasks `s1` through `s4`) are built on `HEAD` (`f9f5129a`, `7aa1b377`,
`bc481231`, `c3aa9b2a`, `d1d56756`, `99bdb8cb`, `6d91530c`, `5c2a724e`, `2fd67b4e`, `e9604b8e`,
`8cb47e54`, and `98155657`). Only Slice 6 remains unbuilt in
[`tillr-design-to-planning-transition-plan.md`](./tillr-design-to-planning-transition-plan.md):
Task `s5` waits on [OQ-DT1](#OQ-DT1), and Task `s6` waits on [OQ-DT2](#OQ-DT2).

| Slice | Companion task | What lands | Depends on |
| ---: | :--- | :--- | :--- |
| 1 | *(built in `f9f5129a`)* | The shared question reader in [`tools/tillr/vantage`](../../tools/tillr/vantage/vantage.go) exposes each document's stage role (`StageRole`), `Status`, `DependsOn` and `DesignUnansweredQuestions` | — |
| 2 | `s1` *(built in `6d91530c`)* | The candidate check `design-zero-oq-stage-mismatch` (`ValidateZeroOQStage` in [`tools/tillr-drain/internal/designsettle/zero_oq.go`](../../tools/tillr-drain/internal/designsettle/zero_oq.go)) and the `documents` check in [`change_common.go`](../../tools/gate/change_common.go) for owner holds without a directive (`D-DT1`, `D-DT2`) | 1 |
| 3 | `s2` *(built in `5c2a724e`, `2fd67b4e`, `e9604b8e`)* | `--check-plan` validator (`CheckCompanionPlanWithOptions`) and pre-landing / `landCandidate` check (`ValidateCompanionPlans`), finished `item-design-*` reopening (`WithdrawVerdicts`), and standalone design-landing registration (`SyncDesignLanding`) (`D-DT3`, `D-DT5`; roadmap mirroring and `companion_sync.go` built in `f9f5129a` / `c3aa9b2a`) | 1 |
| 4 | `s3` *(built in `8cb47e54`)* | Synchronous post-landing design/plan sync (`syncPostLanding`), zero-question `DECIDED` `waits-on-pieces` hold, and final `BUILT` completion pass (`D-DT4`, `D-DT5`; `planned-build@v1` dispatch and open-question `waits-on-pieces` built in `7aa1b377` / `c3aa9b2a`) | 2, 3 |
| 5 | `s4` *(built in `98155657`)* | The binary settlement of comment batches in [`tools/tillr-drain/internal/designsettle/comment_settle.go`](../../tools/tillr-drain/internal/designsettle/comment_settle.go) and [`comments.go`](../../tools/tillr-drain/drain/comments.go): Outcome 1 with its three movers (`needs_help.json`), Outcome 2 with re-plan (`D-DT6` to `D-DT8`) | 2, 4 |
| 6 | `s5`, `s6` *(unbuilt)* | Handling of running pieces under a late comment (`s5`), and the cutover of existing documents (`s6`) | 5, [OQ-DT1](#OQ-DT1) (`s5`), [OQ-DT2](#OQ-DT2) (`s6`) |

---

## Open Questions

1. 💬 **OQ-DT1: When an owner review comment arrives on a design whose slices are already running on lanes, what happens to those in-flight runs?**

   Unstarted pieces are held while the comment turn runs, and rewriting the trunk is reserved
   to the owner. That leaves pieces that are mid-run, possibly after earlier pieces landed.

   - **A — Let running pieces finish, hold their landing until the comment settles, never
     revert the trunk.** A prose comment wastes nothing; if the comment overturned a decision,
     the obsolete candidates are closed unlanded and the re-plan writes tasks on top of what
     already landed.
   - **B — Stop running pieces when the comment arrives.** Saves the rest of each run, and
     discards nearly finished work whenever the comment was only a question.
   - **C — Let running pieces finish and land.** Simplest, and lands a commit the owner just
     objected to.

   <!-- vantage: question id=OQ-DT1 leaning="A — hold landing during the ~60s comment turn without killing active workers or auto-reverting main: prose comments waste zero in-flight work, contradicted candidates never hit main, and already-landed commits are amended forward by the re-plan." -->

   _Leaning:_ A — hold landing during the ~60s comment turn without killing active workers or auto-reverting `main`: prose comments waste zero in-flight work, contradicted candidates never hit `main`, and already-landed commits are amended forward by the re-plan.

   **Answer:**

   > _(empty — fill in when decided)_

2. 💬 **OQ-DT2: How should rollout treat the existing backlog of zero-question `DESIGN` and `DECIDED` documents?**

   When the transition is switched on, `docs/design/` already holds documents in both
   mismatches of [Section 2.2](#22-the-two-mismatches-the-rule-removes): designs at `DESIGN`
   with no unanswered question, some linked from [`docs/tillr/roadmap.md`](../tillr/roadmap.md)
   and others unrouted (alongside [`tools/gate/unrouted-questions-backlog.json`](../../tools/gate/unrouted-questions-backlog.json)),
   and `DECIDED` documents carrying prose-only owner holds (`D-GR45` in
   [the gate reference](../reference/gate.md#OQ-GR4) was converted to
   [`OQ-GR4`](../reference/gate.md#OQ-GR4) and ruled on 2026-11-25, while legacy unrouted
   designs remain under `docs/design/`). While
   [OQ-QM2](./tillr-queue-mirrors-designs.md#OQ-QM2) and
   [OQ-PSH2](../reference/tillr-per-step-question-holds.md#OQ-PSH2) settled that unparked roadmap-routed
   designs dispatch automatically, rollout still must choose how to treat the existing unrouted
   `docs/design/` backlog and any remaining prose holds when `D-DT2` and `D-DT3` switch on.

   - **A — Fix the metadata first, then promote what the roadmap routes.** Convert any
     remaining prose hold to a question directive, add missing `depends-on` links and terminal
     stages, link the active designs from [`docs/tillr/roadmap.md`](../tillr/roadmap.md), then
     let every unparked zero-question design on the roadmap promote in roadmap order while
     leaving unrouted drafts out of the queue.
   - **B — Forward only.** Convert any remaining prose holds; apply automatic transition only
     to designs written or commented on after rollout.
   - **C — Promote every zero-question file under `docs/design/`.** Risks planning stale
     drafts and unlinked sketches.

   <!-- vantage: question id=OQ-DT2 leaning="A — convert any remaining prose owner holds into OQ-* question directives and fix unlinked child/deprecated metadata first, then auto-promote all unparked zero-OQ designs on docs/tillr/roadmap.md in roadmap order while leaving unrouted drafts out of the queue." -->

   _Leaning:_ A — convert any remaining prose owner holds into `OQ-*` question directives and fix unlinked child/deprecated metadata first, then auto-promote all unparked zero-OQ designs on [`docs/tillr/roadmap.md`](../tillr/roadmap.md) in roadmap order while leaving unrouted drafts out of the queue.

   **Answer:**

   > _(empty — fill in when decided)_

---

## Decision Ledger

`R-DT1` records the owner's dated ruling verbatim. `D-DT1` to `D-DT8` are the designer's
decisions of 2026-11-22 (grounded against `HEAD` on 2026-11-28); the owner may overturn any of
them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| R-DT1 | **Owner ruling.** *"Design should absolutely transition on their own. Like once a design has no more open questions, it should immediately move to the planning stage ... So like I dump in review comments, they go to the designer, the designer handles them, and then the designer can either say this needs more help because there's still open questions or it should go right to planning and it shouldn't be a you decision."* | 2026-11-22, owner | [Section 1.1](#11-the-2026-11-22-ruling) | Partly (Slices 1–5 built in `f9f5129a`..`98155657`; Tasks `s5`–`s6` wait on [`OQ-DT1`](#OQ-DT1) / [`OQ-DT2`](#OQ-DT2)) |
| D-DT1 | **Designer's decision; the owner may overturn it.** Designer `D-*` decisions are labeled overturnable and never hold a design out of planning; a live design with zero unanswered `question` directives, its `depends-on` `#OQ-*` fragments included, is `accepted` and `DECIDED`. **Rejected:** holding zero-question designs in review. | 2026-11-22, designer | [Section 4.1](#41-one-mechanical-test-for-owner-holds-unanswered-question-directives-d-dt1-d-dt2) | Yes (`f9f5129a`, `6d91530c`) |
| D-DT2 | **Designer's decision; the owner may overturn it.** Directives, front matter and prose must agree: settlement (`tools/tillr-drain/internal/designsettle/`) refuses a changed design with no unanswered question left at role `open` (`SKETCH`, `DESIGN`) or `status: draft` / `in-review` (`design-zero-oq-stage-mismatch`), and the `documents` check (`tools/gate/change_common.go`) refuses a `DECIDED` design that reserves a choice to the owner without a directive. | 2026-11-22 (updated 2026-11-28), designer | [Section 4.1](#41-one-mechanical-test-for-owner-holds-unanswered-question-directives-d-dt1-d-dt2) | Yes (`6d91530c`) |
| D-DT3 | **Designer's decision; the owner may overturn it.** The design item is registered both by roadmap sync (reopening finished `item-design-*` rows with `WithdrawVerdicts` while `<topic>.md` remains outstanding) and on landing of any `design`-seat run that creates or updates an unrouted design, taking the originating request's rank. **Rejected:** roadmap-only discovery. | 2026-11-22 (updated 2026-11-28), designer | [Section 4.2](#42-registering-designs-from-both-mirrored-roadmaps-and-standalone-design-runs-d-dt3) | Yes (`f9f5129a`, `5c2a724e`, `8cb47e54`) |
| D-DT4 | **Designer's decision; the owner may overturn it.** Design and task cutting are consecutive stages on `item-design-<slug>`: a `DECIDED` design with no unanswered question and no unfinished piece dispatches a `plan` run on the landing's pass (`planned-build@v1`), which writes `<topic>-plan.md` or stamps `BUILT` on `<topic>.md` and `<topic>-plan.md`. **Rejected:** design or comment turns cutting tasks. | 2026-11-22 (updated 2026-11-28), designer | [Section 4.3](#43-immediate-transition-to-the-plan-stage-and-automatic-slice-filing-d-dt4-d-dt5) | Yes (`7aa1b377`, `c3aa9b2a`, `8cb47e54`) |
| D-DT5 | **Designer's decision; the owner may overturn it.** The plan is validated before landing by `tillr item sync --check-plan` (`CheckCompanionPlan` in [`companion_plan.go`](../../tools/tillr-item/item/companion_plan.go), reporting `plan-has-question`, `plan-task-invalid`, and trunk-tip `plan-task-missing-path` per [`D-QM24`](./tillr-queue-mirrors-designs.md#74-pre-landing-task-path-validation-d-qm24) both before the gate and in `landCandidate` against `observeTrunk`), its tasks are filed synchronously on landing as single-worker build items with `blocked_by` edges and contiguous ranks, and `item-design-<slug>` holds on `waits-on-pieces` while any companion task is unfinished (for zero-question `DECIDED` designs as well as open-question designs). | 2026-11-22 (updated 2026-11-28), designer | [Section 4.3](#43-immediate-transition-to-the-plan-stage-and-automatic-slice-filing-d-dt4-d-dt5) | Yes (`c3aa9b2a`, `5c2a724e`, `2fd67b4e`, `e9604b8e`, `8cb47e54`) |
| D-DT6 | **Designer's decision; the owner may overturn it.** Every owner review comment on a document runs on the `design` seat at `desk-<doc>` while its unstarted work holds on `design-under-comment`, and settlement accepts Outcome 1 or Outcome 2 only. | 2026-11-22, designer | [Section 5.1](#51-routing-every-review-comment-to-docs-designer-d-dt6), [Section 5.2](#52-the-binary-exit-outcome-1-more-help-needed-vs-outcome-2-straight-to-planning) | Yes (`98155657`) |
| D-DT7 | **Designer's decision; the owner may overturn it.** Outcome 1 records who is asked, and the operating session is never the mover: `owner` on `<doc>`, `owner` on another document via `depends-on`, or `drain` through one deduplicated prerequisite item filed from `<lane-dir>/scratch/<run-id>/needs_help.json`. | 2026-11-22 (updated 2026-11-28), designer | [Section 5.2](#52-the-binary-exit-outcome-1-more-help-needed-vs-outcome-2-straight-to-planning) | Yes (`98155657`) |
| D-DT8 | **Designer's decision; the owner may overturn it.** Outcome 2 on a design with a `DECIDED` plan: a comment that changed a requirement sets `<topic>-plan.md` back to `SKETCH` (or leaves its `Design stamped at` stale), closes unstarted superseded pieces on landing and dispatches `plan`; a prose clarification restamps `Design stamped at` in `<topic>-plan.md` and releases waiting pieces without a `plan` run. | 2026-11-22 (updated 2026-11-28), designer | [Section 5.2](#52-the-binary-exit-outcome-1-more-help-needed-vs-outcome-2-straight-to-planning) | Yes (`98155657`) |
