---
title: "Per-step question holds"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: 146588975e6f6da99602b05b36e6639d15fa4c37
covers:
  - tools/tillr/settings/settings.go
  - tools/tillr-item/item/question_waits.go
  - tools/tillr-item/item/companion_plan.go
  - tools/tillr-item/item/companion_sync.go
  - tools/tillr-item/item/sync_design.go
  - tools/tillr-item/item/sync_roadmap.go
  - tools/tillr-item/rollup/rollup.go
  - tools/tillr-item/main.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-drain/drain/why.go
  - tools/tillr-drain/drain/stage.go
  - tools/tillr-drain/drain/obstacle_hold.go
  - tools/tillr-drain/internal/openquestions/
  - tools/tillr-drain/internal/questionwhy/
  - tools/tillr-drain/internal/drainmodel/constants.go
  - tools/tillr-view/recorded_waits.go
  - tools/tillr-view/question_rollup.go
  - tools/tillr-view/servequestionwait.go
  - tools/tillr-view/roadmap_payload.go
  - tools/tillr-view/waiting.go
  - tools/tillr-view/internal/roadmaporder/roadmap_order.go
  - tools/tillr-view/web/src/components/DesignRollup.tsx
tags:
  - tillr
  - drain
  - item
  - view
  - questions
  - planning
  - reference
summary: "How an unanswered question in a design document holds only the companion-plan tasks that depend on its answer — with zero new markup in design documents, skill-free Markdown discovery and reference-only roadmap exclusions, unmarked prose question waits, operator overrides, worker-brief guards, post-answer reconciliation, and partly-built progress views."
vantage:
  status-chip: true
---

# Per-step question holds

**Status:** Verified 2026-12-03 against `5c9283c17e6e050bb3d946cf93faf3c819c9e321`. Owner rulings [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8), [`OQ-PSH1`](#OQ-PSH1), and [`OQ-PSH2`](#OQ-PSH2), together with request constraints [`R-PSH1`](#R-PSH1) and designer decisions `D-PSH1`–`D-PSH8` (open to owner overturn), are preserved in [Why it's this way](#7-why-its-this-way).

An unanswered question in a design document holds only the build tasks that depend on its answer. Independent tasks build immediately, dependent tasks sit held in the queue naming the exact question(s) they wait on, and human-written design documents gain zero new tags, frontmatter keys, or table columns. Task-to-question links live in the agent-only companion plan (`<topic>-plan.md`) and are projected into `.tillr/state.db` without copying question state.

| Component | Lives in |
| :--- | :--- |
| `[sync] design_dirs` configuration (`DefaultDesignDirs = ["docs/design/"]`) | `tools/tillr/settings/settings.go` (`Sync`, `EffectiveDesignDirs`) |
| Roadmap routing, design-directory filter, `"reference"` link title, and `excludedSections` | `tools/tillr-item/item/sync_design.go` (`collectRoutedDesigns`, `effectiveDesignDirs`), `sync_roadmap.go` (`excludedSections`) |
| Companion-plan `## Tasks` parser, validation (`plan-has-question`, `plan-task-invalid`), and sync projection | `tools/tillr-item/item/companion_plan.go`, `companion_sync.go` (`planCompanionPlans`) |
| Question-wait tables, `ReadQuestionWaits`, `SectionSHA256`, `WorkerObstacleSource`, and `wait-question` CLI | `tools/tillr-item/item/question_waits.go`, `tools/tillr-item/main.go` (`wait-question`) |
| Pure design progress roll-up (`Up`, `CompanionSlug`, `IsCompanionTask`) | `tools/tillr-item/rollup/rollup.go` |
| Live per-item `questionState`, `openDesignState`, `Decision.QuestionRefs`, `waits-on-pieces`, and `awaiting-replan` | `tools/tillr-drain/drain/plan.go`, `tools/tillr-drain/internal/drainmodel/constants.go` |
| Worker-brief open-question guard and `OBSTACLE: owner` auto-hold | `tools/tillr-drain/internal/openquestions/openquestions.go`, `tools/tillr-drain/drain/stage.go`, `obstacle_hold.go` |
| `tillr drain why` per-task holds and parent design roll-up formatting | `tools/tillr-drain/internal/questionwhy/questionwhy.go`, `tools/tillr-drain/drain/why.go` |
| View-side wait decoding, roll-ups, live roadmap projection, `--write` HTTP handler, and Observatory UI | `tools/tillr-view/` (`recorded_waits.go`, `question_rollup.go`, `servequestionwait.go`, `roadmap_payload.go`, `waiting.go`, `internal/roadmaporder/roadmap_order.go`, `web/src/components/DesignRollup.tsx`) |

**Reads with:** [The queue mirrors the roadmap's outstanding designs](../design/tillr-queue-mirrors-designs.md) (companion-plan pairing and `## Tasks` grammar), [Design-to-planning transition](../design/tillr-design-to-planning-transition.md) (zero-question `DECIDED` transition), [Document dependencies and question blockers](../design/tillr-document-dependencies-and-question-blockers.md) (inter-document `depends-on` and `blockedOn` blockers), [Review rules](../design/tillr-review-rules.md) (`DECIDED` companion-plan readiness review including `missing-question-hold`), [Operating rulings](./operating-rulings.md#24-companion-plans-are-general-advice--no-design-blob-restamping) (2026-12-03 ruling to treat companion plans as advisory and remove `Design stamped at` restamping), and [`tools/tillr-view/README.md`](../../tools/tillr-view/README.md).

**Terms:**

- **Companion plan (`<dir>/<stem>-plan.md`):** an agent-only Markdown file paired with a routed design `<dir>/<stem>.md` (by filename or frontmatter `depends-on`), carrying `planning-actions: none`, zero open questions, and concrete single-commit tasks under `## Tasks`.
- **Effective wait list:** an item's recorded `item_question_waits` rows plus `add` overrides minus `drop` overrides in `item_question_overrides` (where `ref_key = '*'` drops all waits).
- **Marked question wait:** a wait referencing a Vantage open-question directive (`<doc>#<OQ-id>`), evaluated live against Vantage's question index (`vantage.QuestionSource`).
- **Unmarked prose wait:** a wait referencing a plain-prose question in a design with no `OQ-*` directive, keyed by `<doc>#<heading-slug>`, the quoted question, and the target section's SHA-256 digest (`SectionSHA256`).
- **Legacy item:** an item with no row in either `item_question_waits` or `item_question_overrides` (absent from `ReadQuestionWaits`), which keeps the whole-document hold until planned or overridden.

---

## 1. Where the task-to-question link lives and how it is evaluated

### 1.1 Companion-plan syntax, validation, and sync projection

For every unparked routed design (`item-design-<slug>`), regardless of its `stage` or `status` ([`OQ-PSH2`](#OQ-PSH2): `## Icebox` on the roadmap is the only whole-design hold, and tillr ignores `SKETCH` and `draft`), the `plan` seat reads `<topic>.md` read-only and writes buildable tasks into `<topic>-plan.md` (`stage: DECIDED`, `planning-actions: none`). Because `vantage-check` evaluates `planning/stage-disagrees` per file and companion plans carry zero questions, `<topic>-plan.md` is valid at `stage: DECIDED` while `<topic>.md` remains at `stage: DESIGN` or unstaged with open questions.

Each `### Task <local_id>: <Title>` entry declares its question dependencies via `- **Waits on questions:**`:

- **Independent task:** omits `Waits on questions:` or writes `- **Waits on questions:** none`.
- **Marked question wait:** `` - `<doc>#<OQ-id>` — <one-clause reason> ``.
- **Unmarked prose wait:** `` - `<doc>#<heading-slug>` ("<quoted question>") — <one-clause reason> `` (an optional `[section-sha256: <hex>]` token is accepted and ignored; sync computes the digest from `<doc>`'s synced bytes).
- **Cancelled by ruling:** `- **Cancelled by ruling:** `<doc>#<id>` — <reason>` on a task entry causes sync to close that task's unfinished item with reason `cancelled by ruling <ref>: <reason>`, never creating a new item, never touching a `landed` item, and dropping `After` edges onto it. A cancelled task needs no criteria; a cancellation marker without a `<doc>#<id>` reference is refused as `plan-task-invalid`.

During `tillr item sync` (both write and `--dry-run`), `planCompanionPlans` (`tools/tillr-item/item/companion_sync.go`) reads every `DECIDED` (`StageRoleReady`) companion plan whose parent design is outstanding (`open`, `ready`, or unstaged):

- **`plan-has-question`:** refuses any paired `*-plan.md` (at any stage, including `SKETCH`) carrying an unfenced `<!-- vantage: question … -->` or `oq` directive (`planHasQuestionDirective`).
- **`plan-task-invalid`:** refuses a `DECIDED` companion plan of an outstanding design if it lacks `planning-actions: none` or `depends-on` naming `<stem>.md`, or if any task has an invalid or duplicate `<local_id>`, empty title, seat rejected by `ValidSeatName`, unknown `After:` reference or dependency cycle, invalid `Claims:`/`Judge:`/`Express:`, zero or more than eight `- **c<N>:**` criteria (unless cancelled by ruling), or a malformed `- **Waits on questions:**` bullet (including missing documents or heading anchors). A plan with any finding writes zero pieces.
- **Materialization and parking:** valid tasks materialize as `item-<plan-slug>-<local_id>` (or explicit `- **ID:** item-...`) with `design_doc = <dir>/<stem>.md`, `body_ref = <dir>/<stem>-plan.md#<heading-slug>`, `from = item-design-<slug>`, and `Seat` defaulting to `build`. Tasks park on `blocked` (`WaitingOn{Waiter: "owner", Reason: "icebox"}`) when `<dir>/<stem>.md` is parked-only on the roadmap and unpark to `in-queue` when it moves onto the spine. Already-`landed` tasks are left untouched.
- **Atomic wait projection:** sync replaces `source = 'plan'` rows in `item_question_waits` for the plan's tasks without touching `source = 'worker-obstacle'` rows or `item_question_overrides`. A task with no waits (or `none`) receives a `source = 'plan'` sentinel row with `ref_key = ""` (`planWaitSentinel`) so `ReadQuestionWaits` returns it as present with empty `Refs`, releasing it from legacy whole-document holds.

### 1.2 Store tables and live planner evaluation

`tools/tillr-item/item/question_waits.go` registers two event-logged tables in `.tillr/state.db` that store only the dependency edge `item -> question reference`, never whether a question is open or answered:

- `item_question_waits(item_id, ref_key, doc_path, question_id, heading_slug, quoted_question, section_sha256, reason, source)` with `PRIMARY KEY (item_id, ref_key)` (`source` is `'plan'` or `'worker-obstacle'`).
- `item_question_overrides(item_id, ref_key, op CHECK (op IN ('add', 'drop')), doc_path, question_id, heading_slug, quoted_question, section_sha256, reason, actor, created_at)` with `PRIMARY KEY (item_id, ref_key)`.

`ReadQuestionWaits` computes each item's effective wait list by taking `item_question_waits` (excluding `planWaitSentinel`), removing `drop` overrides (where `WaitAllKey = "*"` drops all waits), and adding `add` overrides.

In `tools/tillr-drain/drain/plan.go`, `planner.questionState` (`recordedQuestionState`) evaluates each item live against `QuestionSource` (`tools/tillr/vantage/vantage.go`):

- **Missing design doc:** if `item.DesignDoc != ""` and the file is missing on disk, hold `design-doc-missing`.
- **Empty effective wait list (present in `ReadQuestionWaits` with `len(Refs) == 0`):** no `question-open` hold, even when `item.DesignDoc` has unanswered questions. Unstarted tasks still pause on `ReasonDesignUnderComment` during an open Vantage review-comment turn and park on `icebox` when the roadmap parks `item.DesignDoc`.
- **Non-empty effective wait list:**
  - If `QuestionSource` cannot be read, hold `questions-unknown`.
  - For each marked ref `<doc>#<OQ-id>`: keep it open when `state != "answered"`; treat it as satisfied when `state == "answered"` or present in `LedgerIDs` (subject to `awaiting-replan` in [Section 5](#5-post-answer-reconciliation-and-rework)); hold `question-removed` naming `<doc>#<OQ-id>` when present in neither.
  - For each unmarked prose ref: compare `SectionSHA256` against the current hash of `<doc>#<heading-slug>` ([Section 2.3](#23-unmarked-prose-questions)).
  - When one or more refs remain open, hold `question-open` with `Decision.QuestionRefs` listing every still-open canonical ref in task order (and `Decision.QuestionID` set to the first for legacy readers).
- **Parent design item (`item-design-<slug>`):** while at least one unheld companion task is unfinished, `openDesignState` holds the design item on `ReasonWaitsOnPieces` (`waits-on-pieces`, `class: "waits on work"`). When `<topic>-plan.md` is current and every remaining unfinished task is question-held (or none exist while questions remain open), `item-design-<slug>` rests on `question-open` (`needs you`).

### 1.3 Legacy items without recorded waits

An item absent from `ReadQuestionWaits` (neither a synced companion-plan task nor an item with explicit `wait-question` overrides) keeps the legacy whole-document check until planned or overridden via `tillr item wait-question <id> --none` or `--add`.

---

## 2. Skill-independent design discovery and unmarked prose questions

### 2.1 Roadmap discovery, design directories, and reference-only links

`collectRoutedDesigns` (`tools/tillr-item/item/sync_design.go`) and `roadmaporder.RoadmapDesignOrderWithDirs` (`tools/tillr-view/internal/roadmaporder/roadmap_order.go`) walk each mirrored roadmap outside code fences and excluded sections. A linked tracked Markdown file `target` under `docs/` (excluding other roadmaps and paired `*-plan.md` files) is routed as a design **if and only if** the link is not marked reference-only **and** at least one of these holds:

1. `target` declares a YAML frontmatter `stage:` key (non-terminal role), **or**
2. `target` lives under a configured design directory (`[sync] design_dirs` in `.tillr.toml` via `settings.Sync.EffectiveDesignDirs()`, defaulting to `["docs/design/"]`).

Bare roadmap links to unstaged files outside those directories (such as bug records, packet pages, packet indexes, root-level summaries, or `docs/reference/` pages) never enter the queue. A design's title is taken from frontmatter `title:` when present, else its first `#` heading, else its filename (`designTitle`).

To cite a file that would otherwise qualify without queueing it:

- **Per-link:** give the CommonMark link the title `"reference"` (case-insensitive, double- or single-quoted, e.g. `[background](design/bg.md "reference")`). That suppresses routing for that link alone; another bare non-excluded link to the same target still routes it.
- **Per-section:** place links under a heading starting with `"What this page does not cover"`, `"What this file does not cover"`, or `"Reference"` (`excludedSections` in `tools/tillr-item/item/sync_roadmap.go`).

### 2.2 Frontmatter-free completion

When a plain Markdown design has no YAML frontmatter or no `stage:` key, tillr never injects frontmatter into `<topic>.md`. Instead, `stage: BUILT` and `**Design stamped at:** <git-blob-sha>` are recorded on `<topic>-plan.md` alone. `tillr item sync` treats an unstaged `<topic>.md` paired with a `BUILT` `<topic>-plan.md` whose stamped SHA matches `<topic>.md`'s git blob SHA-1 as finished (`role = built`), and treats it as outstanding again if `<topic>.md`'s bytes change.

### 2.3 Unmarked prose questions

When a skill-free design asks an owner-level question in plain prose without `<!-- vantage: question … -->` markers ([`OQ-PSH1`](#OQ-PSH1)):

- Tasks independent of that prose question carry `Waits on questions: none` and build immediately.
- Dependent tasks record the heading anchor and quoted prose question in `<topic>-plan.md`, and sync computes `SectionSHA256` from `<doc>`'s current bytes and stores `(doc_path, heading_slug, quoted_question, section_sha256)` in `item_question_waits` (`question_id = ""`).
- While `SectionSHA256` matches the current section hash of `<doc>#<heading-slug>`, the task holds on `question-open`. When a human edits that section so the hash changes, the task holds on `awaiting-replan` so a reconciliation `plan` pass can either release it (if answered) or refresh the wait (if still open).

---

## 3. Correcting over-holds and catching under-holds

### 3.1 Over-holds and overrides

Every waiting surface displays each task's question ref, title, and the planner's one-clause dependency reason so a misjudged hold is visible in one line. Operators or owners correct an over-hold without editing `<topic>.md`:

- **CLI:** `tillr item wait-question <item-id> --drop <doc>#<id> --reason "..."` (or `--none --reason "..."` to drop all waits, or `--add <doc>#<id> [--quote "..."] --reason "..."` to add one). Every write appends `item.question-wait` and records an override row in `item_question_overrides` that survives `tillr item sync`.
- **Observatory (`--write`):** `POST /api/v1/items/{id}/question-wait` (`tools/tillr-view/servequestionwait.go`, `parseQuestionWaitRequest`) accepts `{"op": "add" | "drop" | "none", "ref": "...", "reason": "...", "quote": "..."}`, requires a non-empty `reason`, and invokes `tillr-item wait-question --by owner`. The UI (`DesignRollup.tsx`) exposes **Release `<OQ-id>`**, **Release all** (when waiting on multiple questions), and **Hold** (with a `<doc>#<id>` field) directly on the task row and on its line inside an expanded design bar.
- **Tracked edit:** removing the bullet in `<topic>-plan.md` and running `tillr item sync` clears the hold in Git.

### 3.2 Under-holds: worker brief guard, review, mid-run pause, and rework

Four layers catch or recover from a missed dependency (in addition to the pre-landing `review`-seat readiness check on `DECIDED` companion plans, `missing-question-hold` in `tools/tillr-drain/internal/reviewcheck/plan.go`):

1. **Worker brief guard + `OBSTACLE: owner` auto-hold:** `openquestions.Brief` (`tools/tillr-drain/internal/openquestions/openquestions.go`), wired via `LaneStager.Questions` in `tools/tillr-drain/drain/stage.go`, injects `## Open questions in <design_doc> — do not guess` listing every live open question's ID, title, and leaning (plus the item's recorded unmarked prose refs), or an explicit `index unreadable` notice if the index fails. It is omitted for `item-design-*` plan runs, block-conflict, and split-call runs. When a worker stops with `OBSTACLE: owner` whose `QUESTION:` cites `<doc>#<question-id>` matching a currently open question in the item's `design_doc` (`openquestions.OpenCited`), `tools/tillr-drain/drain/obstacle_hold.go` records a `source = 'worker-obstacle'` wait in `item_question_waits` (surviving sync) and holds the task directly on `question-open`. Any other owner obstacle follows the ordinary path.
2. **Pre-landing review and compliance:** diff and compliance reviewers see `<topic>.md`'s open questions alongside the candidate diff.
3. **Mid-run hold:** `tillr item wait-question <id> --add <doc>#<id> --reason "..."` records an `add` override and pauses/holds the task.
4. **Post-landing rework:** if a landed task assumed an option later contradicted by an owner ruling, post-answer reconciliation ([Section 5](#5-post-answer-reconciliation-and-rework)) appends a rework task on `HEAD`.

---

## 4. Queue, drain why, and operational roadmap views

### 4.1 Queue and Observatory surfaces

- **`rollup.Up` (`tools/tillr-item/rollup/rollup.go`):** identifies a design's companion tasks by `DesignDoc == design`, `item-<CompanionSlug(design)>-` prefix, and non-design kind (`IsCompanionTask`), excluding `closed` and `resolved-elsewhere` tasks from the total, and computes `Total`, `Landed`, `Draining`, `Waiting`, and per-task open `Questions`.
- **`tillr view waiting`, `tillr view status`, and `GET /api/v1/waiting`:** decode `item_question_waits` and `item_question_overrides` directly (`tools/tillr-view/recorded_waits.go`, `question_rollup.go`) without importing `tillr-item`'s store DDL, attaching `question_refs` to held tasks and `rollup` to parent design rows.
- **Observatory Home and Items pages:** read their rows through `fetchWaiting` (`GET /api/v1/why`, where task questions are named `question_holds`), rendering compact segmented progress bars (`DesignRollup.tsx`) with inline expandable tasks and `--write` override controls.

### 4.2 Drain why

`questionwhy.Holds`, `questionwhy.Task`, and `questionwhy.Parent` (`tools/tillr-drain/internal/questionwhy/questionwhy.go`, called from `tools/tillr-drain/drain/why.go`) format:

- **Waiting task:** every open canonical ref in `waiting_on`, each with its Vantage title and planner dependency reason in `why`, and `mover: "owner; answer <ref1>, <ref2>"`.
- **Parent design item:** `partly built (<landed>/<total> tasks landed...)` with every remaining `task -> <doc>#<id>` pair when held on `question-open`, or `waits-on-pieces` with `mover: "drain; ..."` while unheld tasks remain.

### 4.3 Live roadmap projection

Tracked `docs/tillr/roadmap.md` and `<topic>.md` receive zero per-landing churn commits as tasks finish. Live per-entry progress is projected on demand by `tillr view waiting --by-roadmap` and `GET /api/v1/roadmap` (`tools/tillr-view/roadmap_payload.go`, `internal/roadmaporder/roadmap_order.go`), joining the mirrored roadmap's ordered design list (using the same `[sync] design_dirs`, `"reference"`, and `excludedSections` rules as `tillr item sync`) with `questionRollups` to report each entry's `status` (`partly built`, `built`, or `not planned`), `rollup`, and `waiting` tasks.

---

## 5. Post-answer reconciliation and rework

When an open question in `<topic>.md` is answered (or an unmarked prose wait's section hash changes) after `<topic>-plan.md`'s `**Design stamped at:** <blob-sha>`, `planner.questionState` holds companion tasks declared by that plan (recognized by `design_doc` + `item-<slug>-` prefix) on `ReasonAwaitingReplan` (`awaiting-replan`, `class: "waits on work"`). Standalone requests not declared by a plan release immediately on the answer.

The design item's reconciliation `plan` run reads the ruling, `<topic>-plan.md`, landed tasks, and `HEAD`, and updates `<topic>-plan.md` directly:

- Updates newly released task criteria and clears satisfied `Waits on questions:` bullets, or marks a task `- **Cancelled by ruling:** <doc>#<id> — <reason>` so sync closes it.
- Leaves `landed` task rows immutable in history; if the ruling contradicts already-landed code on `HEAD`, appends a new `### Task t<K>: Rework …` task (adding `After: t<K>` to dependent tasks where needed).
- Re-stamps `**Design stamped at:** <new-blob-sha>` so sync clears `awaiting-replan` and drains rework and newly released tasks to `BUILT`.

> [!NOTE]
> On 2026-12-03, the owner ruled that companion plans are advisory and that `Design stamped at` blob-SHA restamping machinery is to be removed ([Operating rulings §2.4](./operating-rulings.md#24-companion-plans-are-general-advice--no-design-blob-restamping)). At `5c9283c17e6e050bb3d946cf93faf3c819c9e321`, the blob-stamp check and `awaiting-replan` barrier described above are still active in `tools/tillr-drain` and `tools/tillr-item` until that removal lands.

---

## 6. Current values

Verified at `5c9283c17e6e050bb3d946cf93faf3c819c9e321`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Default design directories | `["docs/design/"]` (overridden by `[sync] design_dirs` in `.tillr.toml`) | `tools/tillr/settings/settings.go` (`DefaultDesignDirs`) |
| Excluded roadmap headings | `"What this page does not cover"`, `"What this file does not cover"`, `"Reference"` | `tools/tillr-item/item/sync_roadmap.go` (`excludedSections`) |
| Per-link reference-only title | `"reference"` (case-insensitive CommonMark link title) | `tools/tillr-item/item/sync_design.go`, `tools/tillr-view/internal/roadmaporder/roadmap_order.go` |
| Store tables | `item_question_waits`, `item_question_overrides` | `tools/tillr-item/item/question_waits.go` |
| Wait-all drop key / zero-wait sentinel | `WaitAllKey = "*"`, `planWaitSentinel = ""` | `tools/tillr-item/item/question_waits.go` |
| Wait sources | `"plan"`, `"worker-obstacle"` (`WorkerObstacleSource`) | `tools/tillr-item/item/question_waits.go` |
| Event / record kind | `"item.question-wait"` (`QuestionWaitKind`, `QuestionWaitRecordKind`) | `tools/tillr-item/item/question_waits.go` |
| Companion-plan sync findings | `"plan-has-question"` (`ruleHasQuestion`), `"plan-task-invalid"` (`ruleTaskInvalid`) | `tools/tillr-item/item/companion_plan.go` |
| Drain hold reasons | `"waits-on-pieces"` (`ReasonWaitsOnPieces`), `"awaiting-replan"` (`ReasonAwaitingReplan`) | `tools/tillr-drain/internal/drainmodel/constants.go` |
| CLI subcommand | `tillr item wait-question <id> (--add <ref> \| --drop <ref> \| --none) --reason <text> [--quote <text>]` | `tools/tillr-item/main.go` |
| HTTP endpoints | `POST /api/v1/items/{id}/question-wait` (`--write`), `GET /api/v1/roadmap`, `GET /api/v1/waiting`, `GET /api/v1/why` | `tools/tillr-view/` (`servequestionwait.go`, `roadmap_payload.go`, `waiting.go`) |

---

## 7. Why it's this way

[`R-PSH1`](#R-PSH1), [`OQ-PSH1`](#OQ-PSH1), and [`OQ-PSH2`](#OQ-PSH2) record the owner's dated constraints and rulings (implementing [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) Option B); `D-PSH1`–`D-PSH8` are designer decisions that the owner may overturn.

| ID | Ruling / rationale | Date |
| :--- | :--- | :--- |
| <a id="R-PSH1"></a>[`R-PSH1`](#R-PSH1) | **Request constraints implementing [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) Option B:** (1) zero new tags, frontmatter keys, or table columns in human-written design documents; (2) skill-independent handling of any Markdown design document; (3) use existing open-question markers where present, with defined behavior where absent. | 2026-11-27 |
| <a id="OQ-PSH1"></a>[`OQ-PSH1`](#OQ-PSH1) | **Owner ruling (Option A):** When a design asks an owner-level question in plain prose with no open-question marker, *"hold only the dependent tasks in `<topic>-plan.md`, by section anchor and quoted prose question, without editing `<topic>.md`."* | 2026-11-28, owner |
| <a id="OQ-PSH2"></a>[`OQ-PSH2`](#OQ-PSH2) | **Owner ruling (Option B):** *"sketch nad draft will be removed from matt-craft, so just ignore them for now. that's one of the choices , right?"* Plan and build the unblocked steps of every unparked routed design regardless of `stage` or `status`; `## Icebox` on the roadmap is the only whole-design hold, and tillr ignores `SKETCH` and `draft`. | 2026-11-28, owner |
| `D-PSH1` | **Designer's decision (owner may overturn):** Keep task-to-question links in agent-only `<topic>-plan.md` (`stage: DECIDED`, `planning-actions: none`) written by `plan` while `<topic>.md` stays read-only, rather than adding markup to `<topic>.md` or storing links only in `.tillr/state.db`. | 2026-11-27, designer |
| `D-PSH2` | **Designer's decision (owner may overturn):** Project waits into `item_question_waits` without storing question state (`open`/`answered`), layer receipted `item_question_overrides` so sync never clobbers operator corrections, register zero-wait tasks with a sentinel so they do not fall back to whole-document holds, and keep legacy unmigrated items on whole-document holds. | 2026-11-27, designer |
| `D-PSH3` | **Designer's decision (amended 2026-12-01 from a 2026-11-28 consumer report; owner may overturn):** Route linked Markdown under `docs/` only when not marked reference-only (`"reference"` link title or under `excludedSections`) and either carrying a YAML `stage:` key or living under `[sync] design_dirs` (default `docs/design/`), preventing bare links to bug records, packets, or summaries from entering the `design` seat while keeping plain Markdown designs frontmatter-free. | 2026-11-27 (amended 2026-12-01), designer |
| `D-PSH4` | **Designer's decision (owner may overturn):** Guard against missed dependencies and unmarked prose waits with four layers: `SectionSHA256` prose-wait tracking, worker-brief live open-question injection with `OBSTACLE: owner` auto-hold (`worker-obstacle`), pre-landing reviewer visibility, and mid-run `wait-question --add` holds. | 2026-11-27, designer |
| `D-PSH5` | **Designer's decision (owner may overturn):** Surface partly-built design counts and exact `(task -> <doc>#<id>)` waits in `tillr drain why`, `tillr view waiting`/`status`, `--by-roadmap`, and Observatory without per-landing commits to `roadmap.md` or `<topic>.md`. | 2026-11-27, designer |
| `D-PSH6` | **Designer's decision (owner may overturn):** Hold newly unblocked companion tasks on `awaiting-replan` when a design advances past its plan's stamp, letting a reconciliation `plan` pass update criteria, cancel ruled-out tasks, and append rework tasks without reopening landed items. (Affected by [Operating rulings §2.4](./operating-rulings.md#24-companion-plans-are-general-advice--no-design-blob-restamping).) | 2026-11-27, designer |
| `D-PSH7` / `D-PSH8` | **Designer's sequencing decisions (owner may overturn):** Delivered in four slices (`bc481231`, `c3aa9b2a`, `d1d56756`, `99bdb8cb`, `5c9283c1`), folding `tillr-item`'s companion-plan `## Tasks` sync reader into Slice 2 so per-step holds shipped without waiting on a separate `tillr-queue-mirrors-designs` slice. | 2026-11-27 / 2026-11-28, designer |
