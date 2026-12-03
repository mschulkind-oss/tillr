---
title: "Turn an idea into a provisional design doc in minutes, then work the design later"
status: in-review
stage: DESIGN
updated: 2026-12-03
tags:
  - tillr
  - design
  - intake
  - latency
  - vantage
summary: "Grounded against HEAD (4e08b1eb81f5) with stamped companion plan provisional-design-docs-plan.md: splits design authoring into Step 1 provisional capture (verbatim owner prompt, bounded verified context, initial open questions, and a roadmap link landed within two to three minutes with zero upfront tree research) and Step 2 worked design promotion, integrates with roadmap mirroring and per-step question holds via ReasonDesignProvisional, and asks the owner who writes provisional documents, how they are marked, when Step 2 runs, and whether the design-doc skill adopts them."
next: "The owner rules on OQ-PD1 through OQ-PD4 and may overturn D-PD1 through D-PD5; tasks pd1 through pd4 in provisional-design-docs-plan.md wait on those rulings."
depends-on:
  - tillr-idea-pipeline.md
  - tillr-intake-paths.md
  - tillr-early-design-landing.md
  - tillr-designer-scouts.md
  - tillr-queue-mirrors-designs.md
  - ../reference/tillr-per-step-question-holds.md
  - tillr-design-to-planning-transition.md
vantage:
  status-chip: true
---

# Turn an idea into a provisional design doc in minutes, then work the design later

**Status:** Worked design pass refreshed against `4e08b1eb81f5` (2026-12-03), with stamped companion implementation plan in [`provisional-design-docs-plan.md`](./provisional-design-docs-plan.md). Nothing in `tools/` or `config/` is built yet (`rg -i '\bprovisional\b' tools/tillr-item tools/tillr-view tools/tillr-drain config/tillr -g '*.go' -g '*.json'` returns nothing). [`R-PD1`](#R-PD1) records the owner's 2026-11-20 prompt verbatim; [`D-PD1`](#D-PD1) through [`D-PD5`](#D-PD5) in [the Decision Ledger](#decision-ledger) are the designer's decisions that the owner may overturn; tasks `pd1` through `pd4` in [`provisional-design-docs-plan.md`](./provisional-design-docs-plan.md) wait on the owner's rulings on [`OQ-PD1`](#OQ-PD1) through [`OQ-PD4`](#OQ-PD4).

> **In short.** A design thought reaches `.tillr/state.db` in seconds, then stays invisible to Vantage and to other agents until a `design` run finishes researching the tree and writing a full file. Splitting design into **Step 1, provisional capture** (quoting the owner's prompt, bounded context links already in hand, initial `OQ-*` questions, and an unranked roadmap link, with zero new tree research) and **Step 2, the worked design pass** puts a real, marked planning document on `main` within two to three minutes while keeping premature planning and build runs safely held.

**Why it matters.** Until `docs/design/<topic>.md` exists on `main`, the owner cannot read it, comment on it, or answer its initial questions in Vantage, and sibling designs cannot link to it.

**The shape.** Five parts:
- **Step 1 contract and mechanical check ([`D-PD1`](#D-PD1)):** a single-pass capture writes `docs/design/<topic>.md` with `## Owner prompt`, verified context links, initial `OQ-*` questions, and an unparked unordered link on a mirrored roadmap, checked mechanically (`documents`, `design-citations`, `citations`, `scratch`, plus a Step 1 contract check) with no LLM `review` turn;
- **Explicit provisional marker ([`OQ-PD2`](#OQ-PD2)):** either `stage: PROVISIONAL` (`PROVISIONAL = "open"` in [`.vantage.toml`](../../.vantage.toml) and `docquestions.DefaultStages`) or a `PROVISIONAL` status-line marker under `stage: DESIGN`, read consistently by [`docquestions.go`](../../tools/tillr/docquestions/docquestions.go) (aliased by [`vantage.go`](../../tools/tillr/vantage/vantage.go)), [`frontmatter.go`](../../tools/tillr-view/internal/frontmatter/frontmatter.go), [`sync_design.go`](../../tools/tillr-item/item/sync_design.go), and [`plan.go`](../../tools/tillr-drain/drain/plan.go);
- **Writer path ([`OQ-PD1`](#OQ-PD1)):** an express one-node `design` workflow (`provisional-design@v1`), a dedicated mid-tier `provisional` seat, or a foreground CLI capture helper serialized through [`tillr-land`](../../tools/tillr-land/);
- **Step 2 promotion and `design-provisional` hold ([`OQ-PD3`](#OQ-PD3), [`D-PD2`](#D-PD2)–[`D-PD4`](#D-PD4)):** `tillr item sync` mirrors `<topic>.md` onto `item-design-<slug>` (`seat = "design"`, `Express: false`), blocks companion-plan task import and dependent builds on `ReasonDesignProvisional` (`design-provisional`) while `<topic>.md` is provisional, and promotes `<topic>.md` in place during Step 2 while keeping `## Owner prompt` verbatim until graduation;
- **Desk-session and skill alignment ([`D-PD5`](#D-PD5), [`OQ-PD4`](#OQ-PD4)):** owner review comments arriving before Step 2 serialize cleanly via `design-under-comment` without binding `last_designers` to a mid-tier model, and [`OQ-PD4`](#OQ-PD4) settles whether the external `design-doc` skill adopts provisional capture across repositories.

**Cost.** Every provisional-first design lands twice on `main` (Step 1 capture, then Step 2 worked design and `<topic>-plan.md`), adds one hold reason (`design-provisional`) to [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), and waives the `design-doc` completeness floor until Step 2 promotes the file.

**Start at [Section 1](#1-the-provisional-state-and-its-contract).**

**Needs your ruling:** [`OQ-PD1`](#OQ-PD1), [`OQ-PD2`](#OQ-PD2), [`OQ-PD3`](#OQ-PD3), [`OQ-PD4`](#OQ-PD4). Five designer decisions ([`D-PD1`](#D-PD1) through [`D-PD5`](#D-PD5) in [the Decision Ledger](#decision-ledger)) may be overturned by the owner.

**Reads with:** [the idea pipeline](./tillr-idea-pipeline.md) and [intake paths](./tillr-intake-paths.md) (saved ideas and `tillr item request`), [the queue mirrors the roadmap's designs](./tillr-queue-mirrors-designs.md) (`item-design-<slug>` and `<topic>-plan.md`), [per-step question holds](../reference/tillr-per-step-question-holds.md) (`openDesignState` and `Waits on questions`), [the design-to-planning transition](./tillr-design-to-planning-transition.md) (`design-zero-oq-stage-mismatch` and review-comment settlement), [early design landing](./tillr-early-design-landing.md) (mid-build `early` document cuts), and [designer scouts](./tillr-designer-scouts.md) (measured `design`-seat search spend and cold workflow starts).

---

## Owner prompt

The owner's words, 2026-11-20 ([`R-PD1`](#R-PD1)):

> "we want that gap to be as short as possible, even if we don't want it to interrupt other
> work. So maybe we need the concept of ... a provisional design doc ... it should be like the
> quickest lightweight way of turning an idea into a design doc so that we can capture it in
> the right form without spending time up front. ... you would hand the idea with just a
> little context about the project to an agent and tell them write the design doc right now.
> Don't delay. Don't do more research. We will come back to it and be able to mark that as the
> state."

> "if we know that an item will be attached to a design doc, we need to get it to that state
> as soon as possible, even if we're not ready to do the follow-up work immediately."

---

## 1. The provisional state and its contract

A **provisional design document** *(coined here)* is a valid Vantage planning file at its final `docs/design/<topic>.md` path that captures an owner's prompt and immediate choices on `main` before codebase research, completeness checks, or task cutting have run. Unlike `stage: SKETCH` when parked in `## Icebox` (which asks nobody to act), a provisional document is active intake: it owes a worked design pass (Step 2) and exposes initial questions for the owner right away.

*The contract and pre-gate validator in [`D-PD1`](#D-PD1) and promotion rules in [`D-PD2`](#D-PD2) are designer decisions; the owner may overturn them.*

| Contract aspect | Rule |
| :--- | :--- |
| **Must contain (`D-PD1`)** | 1. **Verbatim owner prompt:** an opening `## Owner prompt` section quoting the owner's dated words verbatim (matched against `.tillr/intake/<id>.txt`, `request_words.words`, or the supplied prompt bytes).<br>2. **Bounded verified context:** two to five links to documents or code files already in hand, verified on `HEAD` by `design-citations`, and a concise problem statement — **zero new tree-wide searching**.<br>3. **Initial open questions (`OQ-*`) when choices are visible:** Vantage `question` directives with concrete options and a leaning.<br>4. **Roadmap routing link:** an unranked link added in the same commit to an unparked intake section of a mirrored roadmap ([`docs/tillr/roadmap.md`](../tillr/roadmap.md)), satisfying `"planning/unrouted" = "error"` in [`.vantage.toml`](../../.vantage.toml). |
| **Must not claim (`D-PD1`)** | No settled rulings or `## Decision Ledger` `D-*` rows; no `stage: DECIDED` or `stage: BUILT`; no unverified assertions about unread code; no companion `<topic>-plan.md` file (so `companion_sync.go` cannot import premature build tasks). The `design-doc` skill's completeness floor is waived while provisional. |
| **How it is marked ([`OQ-PD2`](#OQ-PD2))** | Under Option B, frontmatter sets `status: draft` and `stage: PROVISIONAL` (`PROVISIONAL = "open"` in [`.vantage.toml`](../../.vantage.toml) and `docquestions.DefaultStages`), which `ParseFrontmatter` in [`frontmatter.go`](../../tools/tillr-view/internal/frontmatter/frontmatter.go) and `docquestions.Index` in [`docquestions.go`](../../tools/tillr/docquestions/docquestions.go) (aliased as `VantageIndex` in [`vantage.go`](../../tools/tillr/vantage/vantage.go)) read from frontmatter/index JSON without scanning body prose. Under Option A (or Option C), frontmatter keeps `stage: DESIGN` (or `SKETCH`) with `status: draft`, and a dedicated status-line reader scans the opening `**Status:**` paragraph after `# Title` for `PROVISIONAL` (`ParseFrontmatter` stops at the closing `---` fence today and never reads body prose). |
| **Promotion (`D-PD2`)** | Step 2 edits `docs/design/<topic>.md` in place on the `design` seat: it researches the tree (using cheap scouts per [designer scouts](./tillr-designer-scouts.md)), walks edge and failure modes, adds `## Decision Ledger` (labeling `D-*` rows as designer decisions), refines `OQ-*` questions, removes the provisional marker, moves frontmatter to `status: in-review` and `stage: DESIGN` (when `>= 1` `OQ-*` remains) or `status: accepted` and `stage: DECIDED` (when zero `OQ-*` remain per [`tillr-design-to-planning-transition.md`](./tillr-design-to-planning-transition.md) `D-DT1`), and cuts `<topic>-plan.md` when open questions still hold only specific slices ([per-step question holds](../reference/tillr-per-step-question-holds.md)). **`## Owner prompt` is exempt from compaction** through `DESIGN` and `DECIDED` until a `BUILT` design graduates to `docs/reference/`. |

---

## 2. Why the gap still exists on `HEAD`, and who writes Step 1

### 2.1 Ground truth on `HEAD` (`4e08b1eb81f5`)

Since fast-tier gating landed in `aaea453e` ([the gate reference](../reference/gate.md)), pre-merge landing checks are **no longer** what delays a `docs/`-only commit: a `docs/`-only candidate runs only fast checks whose `reads` cover `docs/` (`documents`, `design-citations`, `citations`, `scratch`, `tracked-tillr`, `file-size`, `elapsed-time`, `no-python`, and `commit-identity` in [`tools/gate/checks/`](../../tools/gate/checks/)) and skips every `tier: "heavy"` Go suite before landing. Single-pass Markdown generation itself takes **31.6 to 39.7 seconds**.

Three remaining mechanisms in `tools/` still turn a 35-second capture into a 10-to-28-minute wait before any file appears in `docs/design/`:

1. **Two-node cold start on `design` requests:** `RequestDefaultWorkflow` in [`request.go`](../../tools/tillr-item/item/request.go) maps `seat = "design"` to [`scouted-design@v1.json`](../../config/tillr/workflows/scouted-design@v1.json). On two measured express items, `scouted-design@v1`'s read-only `open` stage alone ran **229 s** and **285 s** before a Drain pass handoff even started `write`.
2. **Unbounded upfront research and item-block requirements on saved ideas:** `Idea` in [`idea.go`](../../tools/tillr-item/item/idea.go) (called by `tillr item idea` and `ideaHandler` in [`serveidea.go`](../../tools/tillr-view/serveidea.go), which accepts only `words` and `place`) creates `item-idea-<hash>` on `Seat: "design"` with `Workflow: ""`, and `readItems` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) marks `item-idea-*` express (`row.Express = true`, staged in `<lane-root>/<item-id>/worktree` outside `activeOrdinaryAgents`). However, `ideaTask` and `validateIdea` in [`internal/docintake/idea.go`](../../tools/tillr-drain/internal/docintake/idea.go) instruct that turn to survey the codebase, draft a full design, and write `from=` item comments — producing the **4,548 shell calls (76% search) and 3,787 file reads** measured across 178 `design` runs in [designer scouts](./tillr-designer-scouts.md).
3. **Post-worker LLM verifier turn:** When `judge_mode` defaults to `"agent"`, `ActionJudge` in [`settle_judge.go`](../../tools/tillr-drain/drain/settle_judge.go) dispatches a second model run on the `review` seat before gating a 120-line capture file.

### 2.2 The capture directive, mechanical judge, and target latency

Every Step 1 capture run receives bounded context (the owner's verbatim words plus two to five named doc/code paths) and one directive:

> *Write the provisional design doc at `docs/design/<topic>.md` right now from the owner's words and the supplied context, and add an unranked link to it in `docs/tillr/roadmap.md`. Do not delay. Do not search the codebase. Mark the document provisional, quote the owner's prompt verbatim under `## Owner prompt`, link only verified paths, write no Decision Ledger and no `-plan.md`, and file an `OQ-*` question directive for every unsettled choice.*

Under **`D-PD1`** (*designer's decision; the owner may overturn this*), Step 1 uses `JudgeMode: "mechanical"` rather than an LLM `review` run: a deterministic pre-gate check in `tools/tillr-drain` verifies the Step 1 contract (verbatim prompt match, provisional marker present, no `D-*` ledger rows, no `DECIDED`/`BUILT` stage, no `*-plan.md` touched, and roadmap link present), and the fast `documents` and `design-citations` checks verify Vantage validity and link targets in seconds.

**Target wall time**, from filing to landed file on `main`: **two to three minutes** through an express item worktree (`item.Express == true`, bypassing `activeOrdinaryAgents` in [`running_agents.go`](../../tools/tillr-drain/drain/running_agents.go)), or **60 to 90 seconds** if written in the foreground ([`OQ-PD1`](#OQ-PD1)).

### 2.3 Writer paths ([`OQ-PD1`](#OQ-PD1))

`DesignDocumentRule` in [`stage.go`](../../tools/tillr-drain/drain/stage.go) (`TestBriefDesignDocumentRuleBySeat` in [`brief_seats_test.go`](../../tools/tillr-drain/drain/brief_seats_test.go)) enforces the standing boundary: *"Only an item's designer changes a design document"*. Three writer paths trade latency and quota against that boundary ([`OQ-PD1`](#OQ-PD1)):

| Path | Who writes Step 1 | Effect on `DesignDocumentRule` and `last_designers` | Expected wall time |
| :--- | :--- | :--- | :--- |
| **A: one-node `provisional-design@v1` workflow on `design`** | One `design`-seat node (`Express: true`, `JudgeMode: "mechanical"`, search/subagent tools off) in `<lane-root>/<item-id>/worktree` | Unchanged: `design` stays the sole writer of `docs/design/*.md`, and `last_designers` records a `design`-seat session from the start. | 2 to 3 min; zero ordinary-slot wait |
| **B: a dedicated mid-tier `provisional` seat** | A fast mid-tier seat permitted only to create *new* provisional files under `docs/design/` + one roadmap link | Narrow exception in `carriesDesignDocumentRule` and fence checks: `provisional` may create new provisional docs; editing any existing design stays `design`-only, and `provisional` never writes `last_designers` ([`D-PD5`](#D-PD5)). | 1.5 to 2.5 min; spends zero frontier `design` quota |
| **C: foreground capture helper + `tillr-land`** | Interactive session agent writes `<topic>.md` + roadmap link in a temporary worktree and gates/lands via `tillr-land` | Explicit exception for foreground creation of new provisional docs, serialized through `tillr-land` so `main` is never committed directly. | 60 to 90 s; zero Drain dispatch overhead |

---

## 3. Queue lifecycle, roadmap sync, and interaction with per-step holds

### 3.1 How intake enters Step 1 and hands off to Step 2 (`D-PD3`)

*Designer's decision; the owner may overturn this.*

Two intake cases produce provisional design documents, and their landing semantics differ cleanly:

1. **Dedicated intake items (`tillr item request --seat design --provisional`, or a saved `tillr item idea` turn once [`tillr-intake-paths.md` Section 3.2](./tillr-intake-paths.md#32-what-a-saved-ideas-turn-produces) `D-IN5` replaces item comments with routed designs):** Step 1's commit (`docs/design/<topic>.md` plus the unranked link in [`docs/tillr/roadmap.md`](../tillr/roadmap.md), and `<intake.dir>/<id>.txt` for a saved idea) is that intake item's **final deliverable commit** (`kind = 'final'` in `landings`). When it lands, `tillr item sync` (`planDesignMirror` in [`sync_design.go`](../../tools/tillr-item/item/sync_design.go), built in `f9f5129a`) sees `<topic>.md` routed on the roadmap and materializes `item-design-<slug>` (`design_doc = docs/design/<topic>.md`, `body_ref = docs/design/<topic>.md`, `seat = "design"`, `Express: false` — ordinary priority) as Step 2.
2. **Mid-build `conflict-design` turns that need a new design document:** When a build item escalates an architectural gap to `conflict-design` and the designer captures a new provisional design document on the item branch, that file reaches `main` ahead of the build item via an asynchronous `early` cut (`kind = 'early'`) under [early design landing](./tillr-early-design-landing.md), after which `tillr item sync` materializes `item-design-<slug>` for Step 2.

**Where Step 1 links `<topic>.md` on the roadmap:** Under [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md) (`sync_design.go`), linking `<topic>.md` only under `## Icebox` parks `item-design-<slug>` in `blocked` (`reason: icebox`), hiding its open questions from `"needs you"` and preventing Step 2 from running. Step 1 therefore appends its link to an unparked unordered intake section of [`docs/tillr/roadmap.md`](../tillr/roadmap.md) (outside `## Icebox`, without inventing priority among numbered roadmap entries).

### 3.2 Preventing premature planning and builds before Step 2 (`D-PD4`)

*Designer's decision; the owner may overturn this.*

On `HEAD` (`c3aa9b2a`), `openDesignState` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) dispatches `item-design-<slug>` whenever `<topic>-plan.md` is absent, undecided, or stale (`!p.companionPlanCurrent(item.DesignDoc)`), so that an open-question design can cut per-step holds ([per-step question holds](../reference/tillr-per-step-question-holds.md)). Without an explicit provisional guard, a provisional capture would collide with three newer rules:
- a zero-question provisional capture would fail `design-zero-oq-stage-mismatch` ([`tillr-design-to-planning-transition.md`](./tillr-design-to-planning-transition.md) `D-DT2`) or be assigned `seat = "plan"` in `sync_design.go`, skipping Step 2's tree research;
- a companion `<topic>-plan.md` written prematurely against unresearched provisional prose would import build pieces in [`companion_sync.go`](../../tools/tillr-item/item/companion_sync.go) under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8);
- under [`OQ-PD3`](#OQ-PD3) Option B (or `--provisional-only`), `openDesignState` would dispatch Step 2 immediately instead of waiting for the owner.

Four small rules in `tillr-item` and `tillr-drain` keep Step 1 and Step 2 airtight (`D-PD4`):

1. **Sync keeps `seat = "design"` and skips companion plans while provisional:** In `planDesignMirror` ([`sync_design.go`](../../tools/tillr-item/item/sync_design.go)), a provisional `<topic>.md` always gets `seat = "design"` (never `"plan"`), even if it carries zero `OQ-*` questions. In `planCompanionPlans` ([`companion_sync.go`](../../tools/tillr-item/item/companion_sync.go)), any `<topic>-plan.md` paired with a provisional `<topic>.md` is skipped (and `tillr item sync --check-plan` refuses a `DECIDED` plan whose parent design is still provisional).
2. **`design-zero-oq-stage-mismatch` exempts provisional captures:** Step 1 commits that create a marked provisional document at `status: draft` with zero `OQ-*` questions are allowed to land so Step 2 can survey the tree first; Step 2's promotion commit removes the provisional marker and must satisfy `design-zero-oq-stage-mismatch` (either `status: in-review`, `stage: DESIGN` with `>= 1` `OQ-*` question, or `status: accepted`, `stage: DECIDED` with zero `OQ-*` questions).
3. **`ReasonDesignProvisional` (`"design-provisional"`) holds dependent items:** Any non-comment item other than `item-design-<slug>` whose `design_doc` names a provisional document is held in `planner.questionState` (`plan.go`) with `ReasonDesignProvisional = "design-provisional"` (registered in [`holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) as class `"waits on work"`, where `"queue"`, mover `"the worked design pass on item-design-<slug>"`).
4. **Step 2 scheduling on `item-design-<slug>` follows [`OQ-PD3`](#OQ-PD3):**
   - When Step 2 is auto-queued ([`OQ-PD3`](#OQ-PD3) Option A default), `item-design-<slug>` (`seat = "design"`, `Express: false`) dispatches on an ordinary slot when free, researches the tree, promotes `<topic>.md` out of provisional, and writes stamped `<topic>-plan.md` (releasing independent build tasks under [`OQ-PR8`](../tillr/decision-provenance-review.md#OQ-PR8) and resting on `question-open` once only question-held tasks remain).
   - When Step 2 waits on the owner ([`OQ-PD3`](#OQ-PD3) Option B, or a `--provisional-only` hold recorded on `item-design-<slug>`), `openDesignState` holds `item-design-<slug>` on `question-open` (when `>= 1` `OQ-*` question is open) or `design-provisional` (`needs you`, mover `"the owner; comment on <topic>.md or release Step 2"`) until an owner review comment settles or the owner releases Step 2.

### 3.3 Queue and Observatory visibility

Reading the provisional state alongside `ReasonDesignDocMissing` and `ReasonQuestionOpen` gives `tillr drain why`, `tillr view waiting`, `tillr view status`, `/api/v1/items/{id}`, and the Observatory item/queue views four distinct document states:

| Queue / badge state | What is true on `main` | Class & mover |
| :--- | :--- | :--- |
| **`design-doc-missing`** | `items.design_doc` names a path absent from `HEAD` | `needs you` (`owner`, or in-flight Step 1 capture) |
| **`provisional` (`draining`)** | `<topic>.md` is on `main` and readable in Vantage; Step 2 (`item-design-<slug>`) is queued or running at ordinary priority; dependent builds hold on `design-provisional` | `waits on work` (`drain` on `item-design-<slug>`) |
| **`provisional` (`needs you`)** | `<topic>.md` is on `main` and held after Step 1 under [`OQ-PD3`](#OQ-PD3) Option B / `--provisional-only` | `needs you` (`owner`; answer initial `OQ-*` or release Step 2) |
| **`question-open` (worked `DESIGN`)** | Step 2 promoted `<topic>.md` and stamped `<topic>-plan.md`; independent slices build while dependent slices name exact `OQ-*` waits | `needs you` (`owner` on `<doc>#OQ-*`) |

### 3.4 What would change in the `design-doc` skill ([`OQ-PD4`](#OQ-PD4))

The `design-doc` skill lives outside this repository. Adopting provisional capture officially there ([`OQ-PD4`](#OQ-PD4) Option A) adds three rules:

1. **A provisional-capture operation** alongside drafting, review iteration, compacting, and auditing, waiving the completeness floor while provisional and requiring it upon Step 2 promotion.
2. **The header/stage marker convention** settled in [`OQ-PD2`](#OQ-PD2).
3. **A permanent compaction exemption for `## Owner prompt`** through `DESIGN` and `DECIDED`, removed only when a `BUILT` design graduates to a `system-doc` reference under `docs/reference/`.

---

## 4. Edge and failure modes

| Failure or edge case | How the contract handles it |
| :--- | :--- |
| **Step 1 alters the owner's prompt, cites a nonexistent file/anchor, or sneaks in `D-*` rulings** | Pre-gate Step 1 validation (`D-PD1`) checks byte-for-byte containment of the saved prompt under `## Owner prompt`, rejects `## Decision Ledger` / `stage: DECIDED` / `*-plan.md`, and fast checks `documents` and `design-citations` reject broken links or anchors, returning the candidate uncounted to the capture session. |
| **Owner leaves a Vantage review comment while `<topic>.md` is still provisional (`D-PD5`)** | `ReasonDesignUnderComment` (`design-under-comment` in [`definition.go`](../../tools/tillr-drain/drain/definition.go)) holds `item-design-<slug>` so Step 2 and the desk turn (`desk-<doc>`) never edit `<topic>.md` concurrently. If [`OQ-PD1`](#OQ-PD1) chooses Option B (`provisional` seat), Step 1 never writes `last_designers` ([`comments.go`](../../tools/tillr-drain/drain/comments.go)), so the comment opens a frontier `design`-seat desk session rather than resuming a mid-tier capture model. |
| **Two express Step 1 runs append to `docs/tillr/roadmap.md` at the same time** | The first lands; the second hits a one-line 3-way merge conflict in `Trunk.Squash` ([`trunk.go`](../../tools/tillr-land/land/trunk.go)) and uses the existing single warm conflict-fix pass (`1b85946c`) on the moved trunk without re-running generation from scratch. |
| **Step 2 is interrupted mid-run or removes `PROVISIONAL` while leaving `status: draft`** | Step 2 runs in `<lane-root>/item-design-<slug>/worktree`, leaving the provisional file on `main` intact on interruption; pre-gate settlement refuses a non-provisional `design` commit left at `status: draft` or violating `design-zero-oq-stage-mismatch` and returns it to the warm `design` session. |
| **Vantage index command fails or times out (`questions-unknown`)** | `planner.questionState` ([`plan.go`](../../tools/tillr-drain/drain/plan.go)) evaluates index readability ahead of `design-provisional`, holding `questions-unknown` (`needs a cause`) and failing closed in `tillr item sync`. |
| **Ordinary non-design code requests (`tillr item request --seat build`)** | Untouched: requests that need no design document keep `planned-build@v1` or `single-worker@v1` ([intake paths](./tillr-intake-paths.md)). |

---

## Decision Ledger

`R-PD1` quotes the owner's dated 2026-11-20 words verbatim. `D-PD1` through `D-PD5` are the designer's engineering decisions grounded against `6b61333819e5` on 2026-11-29; none is an owner ruling, and the owner may overturn any of them. Owner choices [`OQ-PD1`](#OQ-PD1) through [`OQ-PD4`](#OQ-PD4) remain open below.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="R-PD1"></a>`R-PD1` | **Owner ruling (prompt direction).** *"we want that gap to be as short as possible, even if we don't want it to interrupt other work. So maybe we need the concept of ... a provisional design doc ... it should be like the quickest lightweight way of turning an idea into a design doc so that we can capture it in the right form without spending time up front. ... you would hand the idea with just a little context about the project to an agent and tell them write the design doc right now. Don't delay. Don't do more research. We will come back to it and be able to mark that as the state."* And: *"if we know that an item will be attached to a design doc, we need to get it to that state as soon as possible, even if we're not ready to do the follow-up work immediately."* | 2026-11-20, owner | [Owner prompt](#owner-prompt) | No (Tasks `pd1`–`pd4` wait on [`OQ-PD1`](#OQ-PD1)–[`OQ-PD4`](#OQ-PD4)) |
| <a id="D-PD1"></a>`D-PD1` | **Designer's decision; the owner may overturn this.** Step 1 capture writes `docs/design/<topic>.md` plus an unparked unordered link in a mirrored roadmap in one commit under `JudgeMode: "mechanical"` (no LLM `review` run), enforced before landing by a deterministic contract check: verbatim prompt under `## Owner prompt`, provisional marker present, zero `## Decision Ledger` `D-*` rows, stage not `DECIDED`/`BUILT`, zero `*-plan.md` edits, and fast `documents` + `design-citations` checks green. **Rejected:** running `scouted-design@v1` or an agent `review` turn on Step 1; linking Step 1 under `## Icebox` (which parks `item-design-<slug>` and hides its questions). | 2026-11-29, designer | [Section 1](#1-the-provisional-state-and-its-contract), [Section 2.2](#22-the-capture-directive-mechanical-judge-and-target-latency) | No (Task `pd3`) |
| <a id="D-PD2"></a>`D-PD2` | **Designer's decision; the owner may overturn this.** Step 2 edits `docs/design/<topic>.md` in place on the `design` seat, removes the provisional marker, promotes frontmatter to `status: in-review` + `stage: DESIGN` (when `>= 1` `OQ-*` remains) or `status: accepted` + `stage: DECIDED` (when zero `OQ-*` remain), writes stamped `<topic>-plan.md` when open questions hold only subset tasks, and preserves `## Owner prompt` verbatim until graduation to `docs/reference/`. **Rejected:** writing Step 2 to a second file path or compacting `## Owner prompt` during `DESIGN`/`DECIDED`. | 2026-11-29, designer | [Section 1](#1-the-provisional-state-and-its-contract) | No (Tasks `pd2`, `pd3`) |
| <a id="D-PD3"></a>`D-PD3` | **Designer's decision; the owner may overturn this.** Dedicated Step 1 intake items land their provisional document + roadmap link as their `final` deliverable commit so `tillr item sync` materializes `item-design-<slug>` (`seat = "design"`, `Express: false`) for Step 2, whereas mid-build `conflict-design` runs that create a new provisional design cut it onto `main` via `early` landing ([early design landing](./tillr-early-design-landing.md)). **Rejected:** keeping a single intake item open across both express Step 1 and ordinary-priority Step 2. | 2026-11-29, designer | [Section 3.1](#31-how-intake-enters-step-1-and-hands-off-to-step-2-d-pd3) | No (Task `pd3`) |
| <a id="D-PD4"></a>`D-PD4` | **Designer's decision; the owner may overturn this.** While `<topic>.md` is provisional, `planDesignMirror` keeps `seat = "design"` (never `"plan"`), `planCompanionPlans` imports zero tasks from `<topic>-plan.md` (`--check-plan` refuses a `DECIDED` plan for a provisional parent), `design-zero-oq-stage-mismatch` exempts Step 1 provisional captures, and `planner.questionState` holds any dependent item naming `design_doc = <topic>.md` on `ReasonDesignProvisional = "design-provisional"` (`holdrules.go`). **Rejected:** letting `openDesignState` or `companion_sync.go` cut and run build tasks against unresearched Step 1 prose. | 2026-11-29, designer | [Section 3.2](#32-preventing-premature-planning-and-builds-before-step-2-d-pd4) | No (Tasks `pd1`, `pd2`) |
| <a id="D-PD5"></a>`D-PD5` | **Designer's decision; the owner may overturn this.** Owner review comments on a provisional document serialize ahead of Step 2 via `ReasonDesignUnderComment` (`design-under-comment`), and if a non-`design` seat writes Step 1 ([`OQ-PD1`](#OQ-PD1) Option B), it never records `last_designers` so review comments always open a frontier `design`-seat desk session. **Rejected:** letting a mid-tier capture session become the sticky desk session for owner review comments. | 2026-11-29, designer | [Section 4](#4-edge-and-failure-modes) | No (Tasks `pd2`, `pd3`) |

---

## Open Questions

1. 💬 **OQ-PD1: Who writes Step 1, and does the design-seat writer rule change?**

   `DesignDocumentRule` in [`stage.go`](../../tools/tillr-drain/drain/stage.go) restricts `docs/design/*.md` edits to the `design` seat, and `RequestDefaultWorkflow["design"]` in [`request.go`](../../tools/tillr-item/item/request.go) runs the two-node `scouted-design@v1` workflow.

   - **A: a one-node `provisional-design@v1` workflow on the `design` seat.** Keeps the `design`-only writer rule intact and seeds a `design`-seat `last_designers` session; lands in two to three minutes as an express item (`Express: true`, `JudgeMode: "mechanical"`) with search tools off.
   - **B: a dedicated mid-tier `provisional` seat.** Carves out creation of new provisional files (+ one roadmap link) so Step 1 never waits on frontier `design` quota; existing design edits and `last_designers` desk sessions stay `design`-only.
   - **C: a foreground CLI helper (`tillr item provisional` / session agent) serialized through `tillr-land`.** Fastest (60 to 90 seconds, zero Drain pass wait), at the cost of an explicit foreground creation exception.

   <!-- vantage: question id=OQ-PD1 leaning="A first (or C when dictated live in an interactive session) — a one-node express design workflow with mechanical verification hits ~2 minutes with zero writer-rule erosion, and an optional foreground helper can later shave the remaining minute." -->

   _Leaning:_ A first (or C when dictated live in an interactive session) — a one-node express design workflow with mechanical verification hits ~2 minutes with zero writer-rule erosion, and an optional foreground helper can later shave the remaining minute.

   **Answer:**

   > _(empty — fill in when decided)_

2. 💬 **OQ-PD2: Is `PROVISIONAL` a status-line marker under `stage: DESIGN`, or a new stage in `.vantage.toml`?**

   [`.vantage.toml`](../../.vantage.toml) declares seven stages; `ParseFrontmatter` in [`frontmatter.go`](../../tools/tillr-view/internal/frontmatter/frontmatter.go) reads only YAML frontmatter scalars, and [`docquestions.go`](../../tools/tillr/docquestions/docquestions.go) (aliased by [`vantage.go`](../../tools/tillr/vantage/vantage.go)) reads `stage` from frontmatter or `vantage-check index --format json` without body prose.

   - **A: keep `stage: DESIGN` and `status: draft`, and mark the opening `**Status:**` line `PROVISIONAL`.** Zero change to `.vantage.toml`; `tillr-view`, `tillr-item`, and `tillr-drain` detect `PROVISIONAL` by reading the opening status paragraph from the tracked file.
   - **B: add `PROVISIONAL = "open"` to `[planning.stages]` in `.vantage.toml`.** `stage: PROVISIONAL` becomes first-class in Vantage badges, `ParseFrontmatter`, and `VantageIndex.Stage(path)` with zero prose-body parsing.
   - **C: reuse `stage: SKETCH` with the `PROVISIONAL` status-line marker.** Uses an existing word, though `SKETCH` in `.vantage.toml` signals early notes rather than active intake owing Step 2.

   <!-- vantage: question id=OQ-PD2 leaning="B if the design-doc skill adopts provisional docs officially (else A locally first) — stage answers 'what does this doc owe someone?', 'owes a worked design pass' is distinct from both SKETCH and worked DESIGN, and frontmatter/index detection avoids prose parsing." -->

   _Leaning:_ B if the design-doc skill adopts provisional docs officially (else A locally first) — stage answers 'what does this doc owe someone?', 'owes a worked design pass' is distinct from both SKETCH and worked DESIGN, and frontmatter/index detection avoids prose parsing.

   **Answer:**

   > _(empty — fill in when decided)_

3. 💬 **OQ-PD3: Once Step 1 has landed, when does Step 2 run?**

   When Step 1 lands `<topic>.md` with a link in [`docs/tillr/roadmap.md`](../tillr/roadmap.md), `tillr item sync` creates `item-design-<slug>` (`seat = "design"`, `Express: false`), and `openDesignState` in [`plan.go`](../../tools/tillr-drain/drain/plan.go) can either dispatch Step 2 at ordinary priority or hold it for the owner.

   - **A: queue Step 2 automatically at ordinary priority unless the intake filing sets `--provisional-only` (or the owner parks the entry in `## Icebox`).** Step 1 gives instant trunk visibility; Step 2 later researches the tree on idle ordinary capacity, promotes `<topic>.md`, and cuts `<topic>-plan.md` before resting on `question-open`.
   - **B: hold `item-design-<slug>` after Step 1 until the owner answers/comments on the initial questions or explicitly releases Step 2.** Saves frontier `design` spend on rough thoughts the owner wants to steer or drop before any tree research runs.

   <!-- vantage: question id=OQ-PD3 leaning="A by default, with an intake flag (--provisional-only) for B — most dictated ideas want both instant trunk capture now and a worked design + companion plan when idle ordinary capacity frees up." -->

   _Leaning:_ A by default, with an intake flag (--provisional-only) for B — most dictated ideas want both instant trunk capture now and a worked design + companion plan when idle ordinary capacity frees up.

   **Answer:**

   > _(empty — fill in when decided)_

4. 💬 **OQ-PD4: Does the `design-doc` skill adopt provisional capture as an official operation?**

   The external `design-doc` skill requires its completeness checklist on every drafted design document and compacts deliberation history across revisions.

   - **A: add provisional capture to the `design-doc` skill.** Officially waives completeness while provisional, standardizes the marker across repositories, and exempts `## Owner prompt` from compaction until graduation.
   - **B: keep provisional documents a tillr-local convention.** Leaves the external `design-doc` skill untouched and scopes the completeness waiver and `## Owner prompt` rule to tillr's brief instructions and gate checks.

   <!-- vantage: question id=OQ-PD4 leaning="A — the gap between dumping a raw design thought and having a clean, marked doc on the trunk happens in interactive non-tillr repos too, and preserving the verbatim owner prompt helps every design doc." -->

   _Leaning:_ A — the gap between dumping a raw design thought and having a clean, marked doc on the trunk happens in interactive non-tillr repos too, and preserving the verbatim owner prompt helps every design doc.

   **Answer:**

   > _(empty — fill in when decided)_
