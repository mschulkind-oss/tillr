---
title: "Review rules: which rulebooks apply, which projects get landing review, and when plans and designs are checked"
status: accepted
stage: DECIDED
updated: 2026-12-20
tags:
  - tillr
  - review
  - judge
  - compliance
  - design
summary: "Add companion-plan, evergreen-reference and repository pack checkers. One compliance run checks several rulebooks, built into tillr or supplied by its repository. Limit landing review to tillr and its pi backend and extensions; review plans once at dispatch readiness and audit design facts and ledger conflicts on the review seat. Slices rj1 through rj5 and sibling reconciliation are built; OQ-RJ5 is settled to Option A (6b4b896e), while implementation-plan-style registration (rj6) and D-RJ7 rebase carry-over remain unbuilt."
next: "Implement rj6 (built-in implementation-plan-style.toml with optional repository override; OQ-RJ5 is settled to Option A) and the separately filed D-RJ7 conflict-answer rebase carry-over. Sibling status and HEAD-fact reconciliation is complete in rj5-design."
depends-on:
  - tillr-diff-review.md
  - tillr-design-document-check.md
---

# Review rules: which rulebooks apply, which projects get landing review, and when plans and designs are checked

**Status:** 2026-12-22. Partly built on `8ca275e8c41ffed70b4f298a27dea4381dadb1e1` (`7324c8b2`, `6c788339`, `850ea0dd`, `ff8c177d`, `ef348779`, `eaed7ad8`, `51083321`, `f37d2236`): `[review] in_scope`, `out_of_scope`, and `compliance_dir` in `tools/tillr/settings/review.go` and `.tillr.toml`, `SeatCompliance` (`tools/tillr-item/item/seat.go`), layered rulebook loading and candidate classification (`tools/tillr/reviewrules/`), and `tillr doctor` validation (`tools/tillr-cli/doctor.go`) landed in `7324c8b2`; embedded `design-document-style.toml` and `reference-document-style.toml` (`tools/tillr/reviewrules/rules/`), repository-owned `config/tillr/compliance/repo-pack-and-scope-rules.toml`, `compliance` seat mapping (`config/tillr/backend-policy.json`), and standing specimens (`tools/tillr/reviewrules/testdata/`) landed in `6c788339`; multi-policy compliance, landing-review (`D-RJ3`), `DECIDED` companion-plan readiness ([`OQ-RJ3`](#OQ-RJ3), [`D-RJ5`](#D-RJ5)), and live-design fact-and-ledger audit ([`OQ-RJ4`](#OQ-RJ4)) briefs, validators, repeat keys, and combined return formatting (`tools/tillr-drain/internal/reviewcheck/`) landed in `850ea0dd`; parallel post-gate execution, [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) deduplication (`51f6fa8a`, `D-RJ6`), combined return / designer-staged repair, and identical-repeat owner stops (`tools/tillr-drain/internal/postgatereview/` and `postGateReview` in `tools/tillr-drain/drain/judge_landing.go`) landed in `ff8c177d` (refined in `51083321` and `f37d2236` with 3-tuple `(policy, heading, file)` compliance repeat matching via `reviewcheck.ComplianceRepeats` and non-blocking `Advisory` downgrade for prose-only compliance findings on already-landed design docs in build-phase items via `postgatereview.DecideWithOptions`); the initial [Section 10](#10-amendments-owed) sibling design amendments landed in `ef348779`; and the `tools/tillr-drain/README.md` and `tools/tillr-cli/README.md` updates (`rj5`) landed in `eaed7ad8`. Not built yet: `implementation-plan-style.toml` and its specimens (`rg -n 'implementation-plan-style\.toml' tools config` returns nothing on `8ca275e8c41ffed70b4f298a27dea4381dadb1e1`), unblocked in `rj6` of [`tillr-review-rules-plan.md`](./tillr-review-rules-plan.md) now that [OQ-RJ5](#OQ-RJ5) is settled to Option A (`6b4b896e`, open-question gate; the owner may overturn this), and drain-owned pre-land rebase carry-over for passing [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) `check` artifacts ([`D-RJ7`](#D-RJ7), tracked by a filed request). The owner's four rulings of 2026-11-20 (`c92f06c1`), [OQ-RJ5](#OQ-RJ5) (settled 2026-12-02 under the open-question gate; owner may overturn), and seven designer decisions (`D-RJ1` through `D-RJ7`, which the owner may overturn) are recorded in the [Decision Ledger](#decision-ledger).

> **In short.** Two readers run after the gate: [the compliance officer](./tillr-design-document-check.md), which checks written rules on the cheapest model, and [the landing review](./tillr-diff-review.md), which reviews the diff and the criteria on the `review` seat. Those two designs draw one line, `docs/` versus everything else, and specify one compliance policy. Here, file type determines which rulebooks apply, and project scope determines whether a final merge needs landing review. Two further checks protect the handoffs to people and workers: a design's facts are audited before the owner reads it, and a companion plan is reviewed against its accepted design before dispatch.

**Why it matters.** In a nine-day sample of 1,227 commits, 519 touched only `docs/**/*.md` and 708 touched paths outside `docs/`. Inside those two buckets sit companion implementation plans that no human reads, evergreen references that neither reader checks, and 54 commits outside `docs/` that touched no program or test source ([Section 1](#1-why-one-boundary-is-not-enough)).

**The shape.** One tracked routing table maps each changed file's artifact class to zero or more compliance policies, at both early cuts and final merges; project scope, document type and plan readiness select the substantive checks ([Section 3](#3-the-routing-matrix-by-kind-of-change)).

**Cost.** One cheap `compliance` run can check several rulebooks. Landing review runs at most once per in-scope candidate on the `review` seat. The design audit uses the `review` seat, not the `design` seat ([Section 6](#6-do-design-documents-want-a-review-agent)).

**Start at [Section 3](#3-the-routing-matrix-by-kind-of-change)** for the routing table, [Section 4](#4-extending-the-compliance-officers-policies) for the new compliance policies, and [Section 6](#6-do-design-documents-want-a-review-agent) for the limits of the design audit.

**Needs your ruling:** None; [OQ-RJ5](#OQ-RJ5) is settled in the [Decision Ledger](#decision-ledger), and designer's decisions `D-RJ1` through `D-RJ7` remain overturnable by the owner.

**Reads with:** [the companion implementation plan](./tillr-review-rules-plan.md) (slices `rj1` through `rj6`), [the landing review](./tillr-diff-review.md) (the substantive `review`-seat check on code landings), [the compliance officer](./tillr-design-document-check.md) (the `compliance`-seat policy checker), [the queue mirrors designs](./tillr-queue-mirrors-designs.md) and [per-step question holds](../reference/tillr-per-step-question-holds.md) (companion `<topic>-plan.md` files and `Waits on questions` holds that drive worker dispatch), [conflict-answer checking](../reference/tillr-conflict-answer-check.md) (`conflict-answer@v1`, which audits `conflict-design` answers on `review`), and [designer sessions](../reference/tillr-designer-sessions.md) (how the owner's review comments return to a document's designer).

---

## 1. Why one boundary is not enough

Four owner rulings across [the landing review](./tillr-diff-review.md#decision-ledger) and [the compliance officer](./tillr-design-document-check.md#decision-ledger) set the baseline:

1. **Every code landing gets a fresh landing review after the gate** (`D-DR1`), on the `review` seat ([OQ-DR1](./tillr-diff-review.md#OQ-DR1)).
2. **Documents-only landings get no landing review** (`D-DR2`).
3. **One general compliance officer runs on the cheapest model at both commit points**, a designer's early cut and an item's final merge, checking whole files and their diffs against written policies (`D-DP1`, [OQ-DP3](./tillr-design-document-check.md#OQ-DP3), [OQ-DP4](./tillr-design-document-check.md#OQ-DP4)).
4. **A repeated identical objection stops and waits for the owner**, with no dismissal mechanism ([OQ-DR2](./tillr-diff-review.md#OQ-DR2)).

Those designs partition the repository with one path rule and specify one compliance policy, `design-document-style`. The commit mix has eight kinds of change:

| Kind of change | What runs under the two designs alone |
| :--- | :--- |
| Program and test source (`tools/`, `tests/`, `bin/`, the pack's code mirror) | Landing review; no compliance policy |
| Configuration, recipes, and pack manifests | Landing review; no compliance policy |
| Agent instructions, skills, and briefings | Landing review; no compliance policy |
| Module and pack `README.md` files outside `docs/` | Landing review; no compliance policy |
| Live-proposal design documents (`docs/design/<topic>.md`) | `design-document-style` compliance; no landing review |
| Companion implementation plans (`docs/design/<topic>-plan.md`) | `design-document-style`, which is the wrong rulebook; no landing review |
| Evergreen references, research, and triage documents under `docs/` | Neither |
| Roadmaps (`docs/**/roadmap.md`) | Neither |

Four seams appear in that table:

- **Companion plans get the wrong compliance check and no substantive review.** Under [the queue mirrors designs](./tillr-queue-mirrors-designs.md#decision-ledger) ([OQ-QM1](./tillr-queue-mirrors-designs.md#OQ-QM1)) and [per-step question holds](../reference/tillr-per-step-question-holds.md) (`1a233b0d`, `c3aa9b2a`), no human reads `<topic>-plan.md`, and workers are dispatched straight from its `DECIDED` tasks, `Waits on questions` holds, and criteria. Yet the file sits under `docs/` with a live-proposal stage: it is exempt from landing review as documents-only, and it is held to `design-doc`, which wants walkthrough questions for a human and no per-file tasks, in place of `implementation-plan`.
- **Written rulebooks outside design documents have no compliance policy.** System references (`system-doc`), companion plans (`implementation-plan` and `tillr-prose-style`), and repository configuration and packs (`AGENTS.md`) have written rules that authors load, and [the compliance officer](./tillr-design-document-check.md#10-what-this-does-not-cover) specifies only `design-document-style`.
- **Some changes outside `docs/` change no behavior.** Of the 54 such commits in the sample, 44 changed only configuration or pack manifests. Landing review's `missing-test` category assumes a behavior change carries a test; a pure configuration or documentation change has no behavior for a new test to exercise.
- **Design documents get style checking and human reading, and no check of their claims about the tree.** A stale tree claim, such as calling built machinery unbuilt, or a collision with a ruling in a sibling Decision Ledger ([the decision-provenance review](../tillr/decision-provenance-review.md)), is invisible to `vantage-check` and to the compliance officer, because neither opens the codebase.

## 2. The words

Node, seat, ending, objection, chain, evidence key, and identical repeat keep the meanings of [the graph design](./tillr-graph-is-the-path.md#2-the-words). Candidate, gate, lander, and trunk keep those of [the vocabulary](./tillr-vocabulary.md#54-checking-and-landing). Landing review, reviewer, code landing, documents-only landing, and finding keep those of [the landing review](./tillr-diff-review.md#2-the-words). Commit point, compliance officer, compliance policy, and live proposal keep those of [the compliance officer](./tillr-design-document-check.md#2-the-words). Companion plan keeps that of [the queue mirrors designs](./tillr-queue-mirrors-designs.md#2-the-words). These are added.

| Term | Meaning | What it is not |
| :--- | :--- | :--- |
| **Artifact class** *(coined here)* | The category a repository path, with its optional frontmatter `stage`, belongs to for review routing: for example a live-proposal design document, a companion plan, a reference document, a configuration or pack file, or program source | Not a git attribute and not a workflow name; one commit can touch files of several artifact classes |
| **Review routing table** *(coined here)* | The tracked declaration that selects compliance policies by artifact class and substantive checks by project scope, document type and plan readiness | Not code per policy; the loop evaluates paths and frontmatter mechanically after a passed gate |
| **Substantive review** *(coined here)* | A fresh read-only agent run that may open the tree to check whether a candidate's content is true, complete, and faithful to what was claimed, such as [the landing review](./tillr-diff-review.md) | Never the compliance officer, which reads only the changed file, its diff, and the applicable rulebooks |
| **Design review** *(coined here)* | A fact-and-ledger audit of a live-proposal design document, distinct from style compliance and from the owner's own reading ([Section 6](#6-do-design-documents-want-a-review-agent)) | Not `vantage-check` and not `design-document-style` |

## 3. The routing matrix by kind of change

Two independent questions govern every candidate after the mechanical gate passes:

- **P1. Compliance follows written file rules.** Whenever an artifact class has a written rulebook whose violations can be quoted, line and rule, from the file, its diff, and the rulebook alone, with no tree search, a compliance policy checks it at both commit points.
- **P2. Landing review follows project scope, not file type.** At final merge, a change to tillr or its pi backend, extensions included ([`tools/tillr-run/backends/pi/`](../../tools/tillr-run/backends/pi/README.md)), triggers one landing review. Everything else skips it. Independently, the `review` seat checks a companion plan once when it becomes ready for dispatch, and audits the facts and ledger claims of live designs.

### 3.1 Proposed map across this repository's artifact classes

| Artifact class | Path or frontmatter match | Mechanical gate (runs first) | Compliance policy (both commit points) | Substantive review (`review` seat) | Human reader in normal flow |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **Program and test code** | `tools/**`, `tests/**`, `bin/**`, the pack's code mirror | Unit, integration, pack-sync, identity checks | None ([Section 4.2](#42-what-stays-out-of-compliance-policies)) | Landing review for in-scope projects | None before merge |
| **Agent instructions, skills, and briefings** | `AGENTS.md`, `.agents/skills/**`, `yolo-packs/*/skills/**`, `yolo-packs/*/files/**`, `yolo-packs/*/briefing/**` | `vantage-check` where Markdown, `documents`, `citations`, `scratch` | `repo-pack-and-scope-rules` when under `yolo-packs/` or root instructions ([OQ-RJ1](#OQ-RJ1)) | Landing review for in-scope projects | None before merge |
| **Configuration, recipes, and pack manifests** | `config/**`, `.justfile`, `.tillr.toml`, `.vantage.toml`, `yolo-packs/*/pack.*` | `workflows`, `pack-sync`, `format` | `repo-pack-and-scope-rules` ([OQ-RJ1](#OQ-RJ1)) | Landing review for in-scope projects | None before merge |
| **Module and pack `README.md` files** | `**/README.md` outside `docs/` | `vantage-check`, `documents`, `citations`, `scratch` | None beyond `vantage-check` | Landing review for in-scope projects, even when only the README changes | Optional |
| **Companion implementation plans** | `docs/design/*-plan.md` | `vantage-check`, `design-citations`, the sync grammar check | `implementation-plan-style` ([`D-RJ1`](#D-RJ1), [OQ-RJ1](#OQ-RJ1)); excluded from `design-document-style` | One review against `<topic>.md` when entering `DECIDED` or changing `## Tasks` at `DECIDED` ([OQ-RJ3](#OQ-RJ3), [`D-RJ5`](#D-RJ5)) | **None** ([OQ-QM1](./tillr-queue-mirrors-designs.md#OQ-QM1)) |
| **Live-proposal design documents** | `docs/**/*.md` excluding `*-plan.md` and `**/roadmap.md`, with an open, ready, or built `stage` | `vantage-check`, `design-citations`, `citations`, `scratch` | `design-document-style` | Fact-and-ledger audit before owner review, satisfied when [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) already yields a passing `check` artifact on `head_sha` ([`D-RJ6`](#D-RJ6)) or across a drain-owned rebase from its pre-rebase audited head qualifying under `joinmerge.RebasePreservesTree` ([`D-RJ7`](#D-RJ7), unbuilt); no design critique ([OQ-RJ4](#OQ-RJ4)) | **The owner** |
| **Evergreen reference, research, and triage documents** | `docs/reference/**/*.md`, and `docs/**/*.md` with `stage: CURRENT` or no live-proposal stage, excluding roadmaps | `vantage-check`, `citations`, `scratch` | `reference-document-style` on `docs/reference/**` and `stage: CURRENT` ([OQ-RJ1](#OQ-RJ1)) | Landing review for in-scope projects | Reader on demand |
| **Roadmaps** | `docs/**/roadmap.md` | `vantage-check` roadmap rules | None | Landing review for in-scope projects | The owner |
| **Automatic reverts** | A loop-generated inverse commit | Its own revert checks | **None** (`D-DP4`) | **None** (`D-DR8`) | Reported on the item page |

### 3.2 How mixed commits compose

One commit often touches more than one artifact class: code with a design document, or code with a module `README.md`. Three deterministic rules compose the table (`D-RJ2`):

1. **First specific match per file.** A path matches at most one artifact class, in precedence order (`*-plan.md` and `**/roadmap.md` before general `docs/**/*.md`), so a companion plan never falls through into `design-document-style`.
2. **Collect the matched rulebooks.** If a candidate changes tillr Go code, `yolo-packs/tillr/pack.json`, and a live design document, one compliance run checks both the pack rules and the design-document rules. A second rulebook does not require a second job.
3. **At most one landing review on the whole candidate, in parallel with compliance.** In that example the tillr change triggers one landing review of the whole diff, and the design change also gets its narrow audit. A candidate wholly out of scope skips landing review. The merge proceeds only when every triggered reader passes.

```mermaid
flowchart LR
    G["passed gate run"] --> M["classify changed paths + frontmatter"]
    M -->|"matched compliance policies"| C["compliance officer (one run can check several rulebooks)"]
    M -->|"in-scope landing, plan promotion or live design"| R["applicable checks on review seat"]
    M -->|"neither triggered"| L["land attempt"]
    C -->|"all pass"| J["join verdicts"]
    R -->|"pass"| J
    J --> L
    C -->|"objection"| W["return to writer / repairer (stop for owner on repeat)"]
    R -->|"objection"| W
```

## 4. Extending the compliance officer's policies

[The compliance officer](./tillr-design-document-check.md#32-what-a-compliance-policy-supplies) defines a compliance policy as five tracked facts with no custom code: a name, the files it applies to, the authors' own policy text, who repairs an objection, and two specimens, one clean and one with a planted fault. A new policy obeys the boundary of `D-DP7`: **every violation can be proved by quoting one rule in the policy text and one line in the changed file, without opening the rest of the tree.**

### 4.1 Policies that fit the contract

| Policy name | Files matched | Rulebook loaded at dispatch | Examples of faults caught before merge | Repairer |
| :--- | :--- | :--- | :--- | :--- |
| `design-document-style` *(existing design)* | `docs/**/*.md` with a live-proposal `stage`, **excluding** `docs/design/*-plan.md` and `**/roadmap.md` (`D-RJ1`) | The `design-doc` and `vantage-docs` skills | Bare-label options, decision codes inside a question's story, missing header slots, track-changes prose | The item's designer ([OQ-DP5](./tillr-design-document-check.md#OQ-DP5) for build items) |
| `implementation-plan-style` *(new)* | `docs/design/*-plan.md` | The `implementation-plan` and `tillr-prose-style` skills, and [the tasks grammar](./tillr-queue-mirrors-designs.md#72-canonical--tasks-grammar-in-topic-planmd) | Question directives for a human in an agent-only plan, prose checklists outside `## Tasks`, undefined abbreviations, full function bodies pasted as tasks | The session that wrote the plan |
| `reference-document-style` *(new)* | `docs/reference/**/*.md`, and `docs/**/*.md` with `stage: CURRENT`, excluding roadmaps | The `system-doc` and `vantage-docs` skills | Bare line-number citations, missing verification stamps, leftover Open Questions or Decision Ledger scaffolding | The session that last wrote the file |
| `repo-pack-and-scope-rules` *(new, repository-owned)* | `yolo-packs/**`, `AGENTS.md`, `.tillr.toml`, `config/tillr/**`, `.agents/skills/**` | `AGENTS.md`, the repository agent guide | A change that breaks a written rule of the agent guide which no gate check enforces | The session that last wrote the file |

All three new checkers are required ([OQ-RJ1](#OQ-RJ1)); two are built and `implementation-plan-style` remains `rj6`. One compliance run checks several rulebooks, so the number of jobs does not multiply. A rulebook is either built into tillr or owned by the repository tillr runs in: the pack and scope rulebook belongs to that repository, which supplies its policy. Under [OQ-RJ5](#OQ-RJ5) (settled 2026-12-02 under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) to Option A; the owner may overturn this), a generic `implementation-plan-style.toml` default ships built into tillr with an optional repository override in `config/tillr/compliance/`.

**Owner ruling on rulebook coverage and ownership, 2026-11-20** (recorded verbatim in `c92f06c1`):

> Yes, I want to add checkers for all of these things. And ideally, these compliance officers can check multiple things at a time. So we're not like multiplying the number of jobs that run everywhere by some crazy amount. But this now also shows me that we need to be able to split what are built in rulebooks for compliance officers built into Tiller and ones in the personal repository because most of these like are. Some of these split because like my implementation plans are my implementation plans. So I guess we need and maybe not everybody. I mean, I guess you're going to need to have an implementation plan. Maybe they're not my implementation plan. Maybe they're actually getting it taken over by Tiller. I don't know. Better example is my repository packs are mine. I may have rules for those, but those are mine. So that policy needs to live. with the.files repo, not the Tiller project. We will be eventually splitting Tiller off to its own thing.

**Designer's layering mechanism ([`D-RJ6`](#D-RJ6); the owner may overturn this):** Built-in rulebooks (`design-document-style`, `reference-document-style`, and `implementation-plan-style` under [OQ-RJ5](#OQ-RJ5) Option A) embed in `tools/tillr/reviewrules/rules/*.toml` just as shipped watch rules embed in `tools/tillr-watch/shipped_rules.go`, and layer at load time with optional repository-owned rulebooks in `<root>/config/tillr/compliance/*.toml` (overridable via `[review] compliance_dir` in `.tillr.toml`). This standalone `tillr` repository keeps its own `config/tillr/compliance/repo-pack-and-scope-rules.toml` for `yolo-packs/tillr/` and `AGENTS.md`, while external consuming repositories supply theirs without editing tillr's binary.

### 4.2 What stays out of compliance policies

Two temptations fail `D-DP7` and belong elsewhere:

- **Program-code style and architecture policies.** Telling whether a helper is dead, whether a boundary validates untrusted input, or whether a test exercises real behavior requires reading callers and tests across the tree. A compliance officer given only the changed file and a prose rulebook either invents context or objects to variable names, which [the landing review's brief](./tillr-diff-review.md#6-the-brief) forbids. Mechanical code style stays in linters inside the gate; behavioral defects stay in landing review.
- **Rules a gate program already enforces completely.** Unlanded commit shas (`citations`), scratch citations (`scratch`), broken links and directives (`vantage-check`), commit identity, and a drifted pack mirror (`pack-sync`) fail in seconds, at no token cost, before any agent runs.

## 5. Substantive review outside program source

### 5.1 Config-only, pack-only, skill, and README-only commits

The boundary for landing review is the project, not `docs/` ([OQ-RJ2](#OQ-RJ2)): tillr and its pi backend, extensions included, are in scope. Everything else in the repository tillr runs in is out of scope and skips landing review, so that an ordinary configuration edit through tillr is as close as possible to asking an agent to make it directly. A README-only change to tillr gets landing review; an ordinary repository configuration edit does not. Both still go through the mechanical gate and any matching compliance checks. For in-scope changes, [`D-RJ3`](#D-RJ3) (designer's decision; the owner may overturn this) limits `missing-test` to behavior changes and to tests an item criterion requires.

**Owner ruling on project scope, 2026-11-20** (recorded verbatim in `c92f06c1`):

> We can have an in-scope and an out-of-scope. Let's keep the PyFork stuff and PyExtensions in scope. Tiller is in scope. Everything else is out of scope. Out-of-scope stuff can skip whatever landing review. In general, I would be comfortable with having an agent just ad hoc run five tool commands and edit of my configs when I ask. I want to have something as close to that as possible with Tiller just remembering the queue here. And I think what that means is that we basically skip all landing review.

**Designer's `.tillr.toml` scope declaration ([`D-RJ6`](#D-RJ6); the owner may overturn this):** Now that tillr lives in its own repository while also running in multi-project repositories, `.tillr.toml` carries `[review] in_scope` and optional `out_of_scope` path globs. In a multi-project repository (such as the dotfiles repository holding tillr, the pi fork, and pi extensions alongside personal configurations), `[review] in_scope` lists those three trees so everything else skips landing review; when `[review] in_scope` is omitted (as in a standalone single-project repository like this `tillr` repo), non-exempt repository paths default to in-scope unless matched by `out_of_scope`.

### 5.2 Companion implementation plans (`docs/design/<topic>-plan.md`)

- While a plan is at `stage: SKETCH`, sync ignores its tasks (`D-QM7` in [the queue mirrors designs](./tillr-queue-mirrors-designs.md#41-how-one-design-item-relates-to-the-work-in-its-companion-plan)). Nothing executes from it, so substantive review at `SKETCH` would pay to check rough notes.
- When `<topic>-plan.md` enters `stage: DECIDED` - including when a designer cuts it alongside an open-question `<topic>.md` under [per-step question holds](../reference/tillr-per-step-question-holds.md) (`1a233b0d`, `c3aa9b2a`) - `tillr item sync` turns its `## Tasks` into runnable work items (holding only tasks whose `Waits on questions` name open `OQ-*` items), and no human reads the plan ([OQ-QM1](./tillr-queue-mirrors-designs.md#OQ-QM1)). Item path fences were retired in `7d6b63fd`, so each task's dispatch contract is its `Seat`, `Workflow`, `After` edges, `Waits on questions` holds, `Verify` commands, and `Criteria`.
- Without a check, creating or reconciling a `DECIDED` plan is a documents-only commit that lands with no substantive review. A task that drops a settled requirement of `<topic>.md`, omits a `Waits on questions` hold for an open `OQ-*` whose answer changes its contract, or writes a weak criterion is discovered only after workers run - or never, if the weak criterion passes each worker's own landing review.

**Owner option selection on companion-plan review, 2026-11-20** (`c92f06c1`, [OQ-RJ3](#OQ-RJ3)):

> A - Review the companion plan once on the review seat when it becomes ready to dispatch.

Under the designer's grounding for per-step question holds ([`D-RJ5`](#D-RJ5); the owner may overturn this), that readiness review runs when `docs/design/<topic>-plan.md` first enters `stage: DECIDED` or when a reconciliation commit modifies `## Tasks` at `stage: DECIDED` (for example releasing or reshaping tasks after an owner answer). The `review` seat checks that the tasks cover the settled parts of `<topic>.md`, `After` and `Waits on questions` edges hold any task whose contract depends on an open `OQ-*` question, `Verify` commands are targeted and hermetic, and criteria can be tested. Neither a `SKETCH` draft nor a mechanical `**Design stamped at:**`-only refresh (`postgatereview.StampRefreshOnly` in `tools/tillr-drain/internal/postgatereview/classify.go`) triggers it.

## 6. Do design documents want a review agent?

A narrow one, for facts only ([OQ-RJ4](#OQ-RJ4)). The design process already catches design choices; what it does not catch is a false statement about the tree.

### 6.1 What the design process covers

A live-proposal design document passes through five layers:

| Layer | Seat or actor | What it catches | What it cannot catch |
| :--- | :--- | :--- | :--- |
| **1. Scouts and authoring** | `scout` and `design` | Codebase reconnaissance and architectural synthesis | The author's own blind spots, misread scout notes, drift from sibling designs |
| **2. Mechanical gate** | Gate programs | Broken links, dead anchors, invalid directives, unlanded commit shas, scratch paths | False prose claims about code, missing failure modes, unasked questions |
| **3. Compliance officer** | `compliance` | Unreadable question options, missing header slots, walls of prose, missing provenance | Anything that requires opening the tree or another design's ledger |
| **4. Owner review, with the document's warm designer session** ([designer sessions](../reference/tillr-designer-sessions.md)) | The owner | Wrong product direction, rejected trade-offs, over-engineering | Factual claims about the codebase that look plausible on the page |
| **5. Planner's tree read** | `plan`, after acceptance | Claims in an accepted design that fail when mapped onto concrete files | It runs after the owner has already ruled on a design built on false premises |

### 6.2 What reaches the owner unchecked

Two kinds of defect get past layers 1 to 3:

- **Stale or false claims about what is built,** such as a status that says nothing is built when the code exists, or a `Built` column that lags the tree.
- **Collisions with settled rulings in sibling Decision Ledgers, and designer choices presented as settled.** [The decision-provenance review](../tillr/decision-provenance-review.md#1-what-the-review-found) counts them.

### 6.3 Why the audit checks facts rather than design choices

A general "critique this architecture" agent before a design cut lands has three structural flaws:

1. **It argues about taste before the decider has spoken.** Open trade-offs in a design are questions addressed to the owner. A second model asked whether the design is good objects to leanings and scope choices that are the owner's to settle.
2. **It slows early design landing.** [Early design landing](./tillr-early-design-landing.md#1-the-ruling-and-what-it-leaves-open) exists so a designer's question reaches the owner at once; a multi-turn critique and a returned designer turn before every cut stand in front of every question.
3. **The `design` seat is already the strongest model.** Having the same tier second-guess its own taste adds far less signal than checking falsifiable facts against the repository.

| Option | What runs on a design commit | What it checks | Verdict |
| :--- | :--- | :--- | :--- |
| **A - No design-review agent** | The gate and `design-document-style` | Style, structure, links, and provenance formatting | Rejected: the owner still meets plausible false tree claims |
| **B - A narrow fact-and-ledger audit on `review`** | The gate, the compliance officer, and one read-only `review`-seat check with a fact-only brief, in parallel with compliance | **Only falsifiable claims:** cited paths and symbols exist, negative claims hold when their search is re-run, the `Built` column matches the tree, and a new decision row does not silently contradict a settled owner ruling in a ledger the document depends on or reads with. It may not object to trade-offs, leanings, or scope | **Chosen** ([OQ-RJ4](#OQ-RJ4)) |
| **C - A full independent design review on `design`** | The gate, the compliance officer, and a fresh `design`-seat reviewer | Facts, plus missing failure modes, concurrency holes, and unasked questions | Rejected: roughly ten times the cost of B per commit by [the landing review's cost table](./tillr-diff-review.md#8-cost), plus `design`-seat repair turns, and the slowest cuts |

**Owner option selection on design fact auditing, 2026-11-20** (`c92f06c1`, [OQ-RJ4](#OQ-RJ4)):

> B - Add a narrow fact-and-ledger audit on the review seat.

For `conflict-design` answers, [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) (`config/tillr/workflows/conflict-answer@v1.json` and `tools/tillr-drain/internal/conflictcheck/`, landed in `51f6fa8a`) already runs a post-commit `check` stage on `review` against the tree at `head_sha`. Under the designer's deduplication rule ([`D-RJ6`](#D-RJ6); the owner may overturn this), a candidate carrying a passing `conflict-answer@v1` `check` artifact on `head_sha` satisfies the post-gate fact-and-ledger audit of [OQ-RJ4](#OQ-RJ4) without running `review` a second time.

**Carry-over across drain-owned pre-land rebases ([`D-RJ7`](#D-RJ7); designer's decision, from an operator-filed request; the owner may overturn this; unbuilt on `HEAD`).** Extending [`D-RJ6`](#D-RJ6) along the same rebase boundary as [Landing principles Section 18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree) ([`D-VJR1`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR1), [`D-VJR2`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR2)), a passing `conflict-answer@v1` `check` artifact - whether from `verdict == "pass"` on `checkHead` or from a qualifying mechanical-corrections fixup commit whose parent is `checkHead` after `verdict == "contradiction"` with non-empty `corrections` - survives any number of drain-owned pre-land rebases without non-mirror hunk conflicts - explicitly including repaired mirror-only conflicts (`preRebaseRepairedTrunk`, `rebaseCandidateOntoTip`, `replayOffBaseCandidate`, `repairMirrorOnlyConflict`, or `mechanicalRebaseFromTree` / `finishMechanicalRebase`) - onto a newer trunk tip `c.BaseSHA` whenever two conditions hold:

1. `c.RebasedFromHead` names the audited head `H_0` (`checkHead` from the latest `conflict-answer@v1` `check` dispatch's `decision.node_base_sha` when `verdict == "pass"`, or the mechanical-corrections fixup commit whose parent `H_0^ == checkHead` when `verdict == "contradiction"` carries non-empty `corrections`), and
2. `joinmerge.RebasePreservesTree` (`tools/tillr-drain/internal/joinmerge/rebase_preserves.go`), given `B_0` from the `check` event's `base_sha` (or `joinmerge.InferPreUpgradeJudgedBase` when `base_sha` is empty), returns `true` under its existing [`D-VJR2`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR2) contract against immutable Git objects: forward-rebase ancestry (`B_0` ancestor of `H_0` and `c.BaseSHA`, `c.BaseSHA` ancestor of `c.HeadSHA`) and three-way `git merge-tree --write-tree` equivalence via `treesMatchModuloPackMirror` (allowing differences or conflicts only on `boundary.PackMirrorModule` paths whose entries in `c.HeadSHA` match `c.BaseSHA`, so repaired mirror-only conflicts qualify), with commit-by-commit fallback via `multiCommitRebasePreservesTree` when `B_0..H_0` spans multiple first-parent commits (such as an answer commit followed by a mechanical-corrections fixup commit).

When both hold (or, without rebase, when `verdict == "pass"` on `c.HeadSHA == checkHead` or `verdict == "contradiction"` with non-empty `corrections` on direct child `c.HeadSHA^ == checkHead`), `conflictAnswerArtifacts` in `tools/tillr-drain/drain/judge_landing.go` binds `CheckArtifact{Workflow: "conflict-answer@v1", HeadSHA: c.HeadSHA, Passed: true}` so `reviewrules.ClassifyCandidate` (`tools/tillr/reviewrules/classify.go`) skips the post-gate full-document `DesignAudit` reader while the fast gate still verifies `(c.BaseSHA, c.HeadSHA)`. Otherwise `conflictAnswerArtifacts` keeps `HeadSHA: checkHead` so `DesignAudit` runs when `c.HeadSHA != checkHead`: with `Passed: true` when `verdict == "pass"` fails the `c.RebasedFromHead == checkHead` or `RebasePreservesTree` check (including after a non-mirror conflict routed to `conflictFix`), and with `Passed: false` for any non-`pass` verdict that does not qualify as a direct-child (`c.HeadSHA^ == checkHead`) or rebased (`c.RebasedFromHead^ == checkHead` with `RebasePreservesTree == true`) mechanical-corrections fixup. Four alternatives are rejected: comparing `git patch-id` breaks on adjacent context edits in a shared design document ([Landing principles Section 2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [`D-VJR2`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR2)); trusting `RebasedFromHead` without a Git tree check accepts modified or tampered heads ([`D-VJR2`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR2)); writing a stricter single-shot tree check that rejects `treesMatchModuloPackMirror` or `multiCommitRebasePreservesTree` would break `repairMirrorOnlyConflict` and multi-commit mechanical-corrections rebases while duplicating `joinmerge.RebasePreservesTree`; and invalidating carry-over on `read_paths` overlap re-triggers the full-document `DesignAudit` reader whenever a sibling commit touches another hunk of the same design document (which is a primary trigger of `preRebaseRepairedTrunk`), even though post-gate `Trunk.Squash` already merges `conflict-answer@v1` commits onto a moved trunk without re-running `DesignAudit`. *(Unbuilt on `HEAD`: `conflictAnswerArtifacts` currently returns `HeadSHA: checkHead` on `verdict == "pass"` and only binds `c.HeadSHA` on a direct `corrections` child commit `c.HeadSHA^ == checkHead`.)*

## 7. Ordering, concurrency, and failure behavior

Every reader in [Section 3](#3-the-routing-matrix-by-kind-of-change) reuses the mechanics of [the landing review](./tillr-diff-review.md#5-the-three-outcomes) and [the compliance officer](./tillr-design-document-check.md#5-the-outcomes):

- **Trigger and position.** Classification runs deterministically in the loop immediately after a gate run ends `pass`, at both commit points. Matched compliance policies apply at either point, as does the fact-and-ledger audit for a live design (unless `conflict-answer@v1` already yields a passing `check` artifact on `head_sha` under [`D-RJ6`](#D-RJ6), or across a drain-owned rebase from its pre-rebase audited head qualifying under `joinmerge.RebasePreservesTree` under [`D-RJ7`](#D-RJ7)). Landing review runs only at final merge and only for an in-scope change. The plan review runs when a companion plan enters `stage: DECIDED` or changes `## Tasks` at `stage: DECIDED` ([`D-RJ5`](#D-RJ5)), and skips mechanical stamp-only refreshes.
- **Degenerate inputs.** An empty diff is refused before review. An automatic revert triggers neither reader. A file that matches no compliance policy and no substantive review, such as a README of an out-of-scope project, lands directly after the green gate.
- **Parallel execution and one writer.** The compliance officer and any triggered `review`-seat checks are read-only against the same gated candidate head, so they start together (`D-DP9`). If a reader changes the worktree, its changes are stripped and its verdict discarded. Only the loop writes review events to the store.
- **Objections and identical repeats.** If compliance and substantive review both object to one candidate, the loop delivers their objections together in one returned turn when the same session repairs both, or stages the designer's repair before the worker's return when [OQ-DP5](./tillr-design-document-check.md#OQ-DP5) assigns document repair to a designer (`D-RJ4`). An identical repeat - by the encoded compliance key `(policy, heading, file, place)` (`reviewcheck.ComplianceKey`) plus 3-tuple `(policy, heading, file)` repeat matching ignoring `place` (`reviewcheck.ComplianceRepeats` in `postgatereview.DecideWithOptions`, `f37d2236`), or by the landing-review key `(unmet criteria, finding category and path)` - follows [OQ-DR2](./tillr-diff-review.md#OQ-DR2): **no dismissal runs; the item stops under "needs you" with the objection and the writer's reason shown.**
- **Existing state.** Items and documents landed before these rules exist are not blocked after the fact; under [OQ-DP2](./tillr-design-document-check.md#OQ-DP2), an old design document is brought up to its matched policy when a design item or early cut touches it, while on `HEAD` (`51083321`, `f37d2236`) `postgatereview.DecideWithOptions` downgrades prose-only compliance objections (`reviewcheck.IsProseOnlyCompliance`, including `design-document-style`) on already-landed design documents (`f.Before != ""`) touched by build-phase items (`IsBuildPhase == true`) to non-blocking `Advisory` notes (`ActionAdvance`), leaving blocking designer-staged repair for newly created design documents in build items.

## 8. Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| Keep the `docs/`-versus-everything-else rule with the single `design-document-style` policy | Rejected. Companion plans stay checked against the wrong skill and unreviewed when `DECIDED`, and `docs/reference/` stays unchecked |
| Register a code-style compliance policy on the `compliance` seat for all code commits | Rejected (`D-DP7`). Modularity and test adequacy require reading callers and tests across the tree, which turns a cheap file check into a noisy second code reviewer |
| Run landing review after the compliance officer passes | Rejected (`D-DP9`). Both are read-only on the gated head; running them in series doubles latency on clean mixed commits |
| Let a workflow opt into or out of compliance policies or substantive review | Rejected (`D-DR4`, `D-DP4`). A workflow file that omits a reader silently reopens the unreviewed landing |
| Have a design-review agent rewrite weak sections itself | Rejected. It breaks the read-only reviewer rule and overwrites the warm designer session's context |

## 9. What this does not cover

- **Which mechanical checks run inside the gate,** or acquitting failures the trunk already had.
- **Which backend the `review` seat or the `compliance` seat uses** ([OQ-DR1](./tillr-diff-review.md#OQ-DR1), [OQ-DP4](./tillr-design-document-check.md#OQ-DP4)).
- **Settling a repeated disagreement automatically** ([OQ-DR2](./tillr-diff-review.md#OQ-DR2), [OQ-DR3](./tillr-diff-review.md#OQ-DR3)).
- **Editing the `design-doc`, `implementation-plan`, `system-doc`, or `vantage-docs` skills.** They are maintained outside this repository and loaded as they are at dispatch (`D-DP5`).
- **Manual commits made outside tillr.**

## 10. Amendments owed

Initial amendments landed across the five sibling documents in `ef348779` (with `tillr-per-step-question-holds` later graduated to [`docs/reference/tillr-per-step-question-holds.md`](../reference/tillr-per-step-question-holds.md) in `e69e0097`); `rj5-design` completed the post-`6b4b896e` [OQ-RJ5](#OQ-RJ5) and `HEAD`-fact reconciliation in [`tillr-design-document-check.md`](./tillr-design-document-check.md), [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md), and [`docs/tillr/design-status.md`](../tillr/design-status.md):

- **[The compliance officer](./tillr-design-document-check.md):** excludes companion plans (`docs/design/*-plan.md`) from `design-document-style` ([`D-RJ1`](#D-RJ1)), registers the layered built-in and repository-owned compliance policies ([OQ-RJ1](#OQ-RJ1), [`D-RJ6`](#D-RJ6)), bundles matched rulebooks into one `compliance` run ([OQ-RJ1](#OQ-RJ1), [`D-RJ2`](#D-RJ2)), and aligns [its repeated-objection rule](./tillr-design-document-check.md#53-when-the-officer-and-the-repairer-disagree) with [OQ-DR2](./tillr-diff-review.md#OQ-DR2) ([`D-RJ4`](#D-RJ4)).
- **[The landing review](./tillr-diff-review.md):** replaces the ad-hoc documents-only exemption with `[review]` project scope ([OQ-RJ2](#OQ-RJ2)) and [`D-RJ3`](#D-RJ3)'s config-and-prose `missing-test` exemption.
- **[The queue mirrors designs](./tillr-queue-mirrors-designs.md) and [per-step question holds](../reference/tillr-per-step-question-holds.md):** include companion-plan style compliance ([OQ-RJ1](#OQ-RJ1), [OQ-RJ5](#OQ-RJ5)) and the `review`-seat readiness check when `<topic>-plan.md` enters `DECIDED` or updates `## Tasks` at `DECIDED` ([OQ-RJ3](#OQ-RJ3), [`D-RJ5`](#D-RJ5)).
- **[Early design landing](./tillr-early-design-landing.md):** includes post-gate compliance and the `review`-seat live-design fact-and-ledger audit ([OQ-RJ4](#OQ-RJ4), [`D-RJ6`](#D-RJ6)) before the owner reads an early-landed live design.

## 11. Risks

| Risk | Mitigation |
| :--- | :--- |
| `design-document-style` is built first without excluding `*-plan.md`, and rejects companion plans for lacking questions for a human | `D-RJ1` excludes `docs/design/*-plan.md` from `design-document-style` from the start, whether or not `implementation-plan-style` is built in the same step |
| `repo-pack-and-scope-rules` leads the cheap model to misread nuanced prose in `AGENTS.md` | Every finding quotes a rule and an offending line word for word (`D-DP6`), backed by two standing specimens; a noisy rule is tightened in `AGENTS.md` or moved to a gate check |
| Landing review raises `missing-test` on valid configuration edits | `D-RJ3` adds one line to the landing-review brief exempting pure configuration and prose files unless a criterion asks for a test |
| The fact-and-ledger audit drifts into design critique | Its brief restricts findings to closed, locatable categories (missing path or symbol, falsified search claim, wrong `Built` cell, unacknowledged ledger contradiction) and discards free-form opinions |
| Combined compliance and substantive objections overwhelm a worker turn | They are joined into one structured return sorted by file, and any identical repeat stops for the owner ([OQ-DR2](./tillr-diff-review.md#OQ-DR2)) |

## Decision Ledger

This design inherits the owner's rulings in [the landing review](./tillr-diff-review.md#decision-ledger) (`D-DR1`, `D-DR2`, [OQ-DR1](./tillr-diff-review.md#OQ-DR1), [OQ-DR2](./tillr-diff-review.md#OQ-DR2)) and [the compliance officer](./tillr-design-document-check.md#decision-ledger) (`D-DP1`, `D-DP2`, `D-DP13`, [OQ-DP1](./tillr-design-document-check.md#OQ-DP1) to [OQ-DP5](./tillr-design-document-check.md#OQ-DP5)). Rows [OQ-RJ1](#OQ-RJ1) to [OQ-RJ4](#OQ-RJ4) record the owner's 2026-11-20 rulings (`c92f06c1`); [OQ-RJ5](#OQ-RJ5) was settled to Option A on 2026-12-02 under the open-question gate (`6b4b896e`; owner may overturn); rows [`D-RJ1`](#D-RJ1) to [`D-RJ7`](#D-RJ7) are the designer's decisions, and the owner may overturn any of them. Slices `rj1` through `rj4` (`7324c8b2`, `6c788339`, `850ea0dd`, `ff8c177d`, alongside `conflict-answer@v1` in `51f6fa8a` and compliance repeat/advisory refinements in `51083321`, `f37d2236`), the initial sibling design amendments (`ef348779`), and tool README documentation (`rj5`, `eaed7ad8`) are built; `rj5-design` sibling status and `HEAD`-fact reconciliation is complete, and `rj6` (`implementation-plan-style.toml` and specimens) is unblocked. [`D-RJ7`](#D-RJ7) is unbuilt because it was added later by an operator-filed request and is tracked separately; it is therefore not a prerequisite for completing `rj1`–`rj6` or promoting this accepted design's implementation plan to `BUILT`.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-RJ1"></a>`D-RJ1` | **Designer's decision (the owner may overturn this).** Exclude companion implementation plans (`docs/design/*-plan.md`) from `design-document-style`, so an agent-only plan is never judged against `design-doc`'s rules for human questions and headers. **Rejected:** holding every `SKETCH` or `DECIDED` file under `docs/design/` to `design-document-style`. | 2026-11-19, designer | [Section 4.1](#41-policies-that-fit-the-contract) | Built (`7324c8b2`, `6c788339`) |
| <a id="D-RJ2"></a>`D-RJ2` | **Designer's decision (the owner may overturn this).** Classify each changed file by the most specific path and frontmatter rule; after a passed gate, run compliance in parallel with at most one landing review of the whole candidate when in scope. One compliance run can cover several policies ([OQ-RJ1](#OQ-RJ1)). Merge only when all triggered readers pass. **Rejected:** per-workflow opt-ins; compliance, then review, in series. | 2026-11-19, designer | [Section 3.2](#32-how-mixed-commits-compose) | Built (`7324c8b2`, `850ea0dd`, `ff8c177d`) |
| <a id="D-RJ3"></a>`D-RJ3` | **Designer's decision (the owner may overturn this).** When landing review runs on configuration, pack, or documentation paths, `missing-test` applies only to a program behavior change or when an item criterion requires a test. **Rejected:** forcing workers to write tautological configuration-parsing tests. | 2026-11-19, designer | [Section 5.1](#51-config-only-pack-only-skill-and-readme-only-commits) | Built (`850ea0dd`: `reviewcheck.ExemptFromMissingTest`) |
| <a id="D-RJ4"></a>`D-RJ4` | **Designer's decision (the owner may overturn this).** Join simultaneous compliance and substantive objections into one returned turn when the same session repairs both, and apply [OQ-DR2](./tillr-diff-review.md#OQ-DR2) to every reader here: stop and wait for the owner on an identical repeat. **Rejected:** separate return turns in series for the same writer; a dismissal override per reader. | 2026-11-19, designer | [Section 7](#7-ordering-concurrency-and-failure-behavior) | Built (`850ea0dd`, `ff8c177d`, `f37d2236`: `CombineReturn`, `ComplianceRepeats`, `ActionOwnerStop`) |
| <a id="D-RJ5"></a>`D-RJ5` | **Designer's decision (the owner may overturn this).** Under [per-step question holds](../reference/tillr-per-step-question-holds.md) (`1a233b0d`, `c3aa9b2a`) and item-fence retirement (`7d6b63fd`), trigger the [OQ-RJ3](#OQ-RJ3) companion-plan readiness review when `docs/design/<topic>-plan.md` enters `stage: DECIDED` or modifies `## Tasks` at `stage: DECIDED` (checking task coverage of settled sections, `After` ordering, `Waits on questions` holds for open `OQ-*` items, `Verify` commands, and criterion testability), skipping `SKETCH` drafts and mechanical `**Design stamped at:**`-only refreshes. **Rejected:** waiting for every `OQ-*` in `<topic>.md` to close before reviewing tasks that already dispatch; re-reviewing unchanged tasks on a mechanical blob-stamp refresh. | 2026-11-29, designer | [Section 5.2](#52-companion-implementation-plans-docsdesigntopic-planmd) | Built (`850ea0dd`, `ff8c177d`: `PlanBrief`, `StampRefreshOnly`) |
| <a id="D-RJ6"></a>`D-RJ6` | **Designer's decision (the owner may overturn this).** Embed shipped compliance rulebooks in `tools/tillr/reviewrules/rules/*.toml` layered with `<root>/config/tillr/compliance/*.toml` (`[review] compliance_dir` in `.tillr.toml`), configure project landing-review scope via `[review] in_scope` and `out_of_scope` in `.tillr.toml` (defaulting to in-scope when `in_scope` is omitted), and treat a passing [`conflict-answer@v1`](../reference/tillr-conflict-answer-check.md) `check` artifact on `head_sha` as satisfying [OQ-RJ4](#OQ-RJ4)'s post-gate design fact audit without running `review` twice. **Rejected:** hardcoding repository-specific project prefixes in Go; running a duplicate post-gate `review` audit after `conflict-answer@v1` already checked `head_sha`. | 2026-11-29, designer | [Section 4.1](#41-policies-that-fit-the-contract), [Section 5.1](#51-config-only-pack-only-skill-and-readme-only-commits), [Section 6.3](#63-why-the-audit-checks-facts-rather-than-design-choices) | Built (`51f6fa8a`, `7324c8b2`, `6c788339`, `ff8c177d`) |
| <a id="D-RJ7"></a>`D-RJ7` | **Designer's decision, from an operator-filed request (the owner may overturn this).** Extend [`D-RJ6`](#D-RJ6) along [Landing principles Section 18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree) ([`D-VJR1`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR1), [`D-VJR2`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR2)): in `conflictAnswerArtifacts` (`tools/tillr-drain/drain/judge_landing.go`), bind `CheckArtifact{Workflow: "conflict-answer@v1", HeadSHA: c.HeadSHA, Passed: true}` across drain-owned pre-land rebases without non-mirror conflicts (explicitly including repaired mirror-only conflicts) onto `c.BaseSHA` when `c.RebasedFromHead` names the audited head `H_0` (`checkHead` for `verdict == "pass"`, or the `corrections` fixup commit with `H_0^ == checkHead` for `verdict == "contradiction"` with non-empty `corrections`) and `joinmerge.RebasePreservesTree` (`tools/tillr-drain/internal/joinmerge/rebase_preserves.go`, using the `check` event's `base_sha` or `joinmerge.InferPreUpgradeJudgedBase`) returns `true` under its existing [`D-VJR2`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR2) contract (`treesMatchModuloPackMirror`, allowing differences or conflicts only on `boundary.PackMirrorModule` paths matching `c.BaseSHA`, plus `multiCommitRebasePreservesTree` fallback for multi-commit ranges `B_0..H_0`), while preserving direct non-rebased binding for `verdict == "pass"` on `c.HeadSHA == checkHead` and direct-child mechanical corrections (`c.HeadSHA^ == checkHead`); leave `reviewrules.ClassifyCandidate` matching `a.HeadSHA == c.HeadSHA`, keep `HeadSHA: checkHead, Passed: true` when `verdict == "pass"` fails the rebase check, and keep `HeadSHA: checkHead, Passed: false` for any non-`pass` verdict that does not qualify as a direct-child (`c.HeadSHA^ == checkHead`) or rebased (`c.RebasedFromHead^ == checkHead` with `RebasePreservesTree == true`) mechanical-corrections fixup. **Rejected:** comparing `git patch-id` ([Landing principles Section 2](./landing-principles.md#2-re-application-preserves-the-change-not-the-patch), [`D-VJR2`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR2)); trusting `RebasedFromHead` without checking Git tree equivalence ([`D-VJR2`](../reference/tillr-verifier-judgment-across-rebase.md#D-VJR2)); adding a stricter single-shot merge check that drops `treesMatchModuloPackMirror` or `multiCommitRebasePreservesTree`; invalidating carry-over on `read_paths` overlap (which re-runs full-document `DesignAudit` on disjoint-hunk sibling edits even though `Trunk.Squash` lands without it). | 2026-12-20, designer, from an operator-filed request | [Section 6.3](#63-why-the-audit-checks-facts-rather-than-design-choices), [Section 7](#7-ordering-concurrency-and-failure-behavior) | Unbuilt |
| OQ-RJ1 | **Owner ruling** (`c92f06c1`). `"Yes, I want to add checkers for all of these things. And ideally, these compliance officers can check multiple things at a time... Better example is my repository packs are mine. I may have rules for those, but those are mine."` Add companion-plan, evergreen-reference, and repository pack/scope checkers; bundle multiple rulebooks into one compliance run; split built-in tillr rulebooks from repository-owned rulebooks. | 2026-11-20, owner | [Section 4](#4-extending-the-compliance-officers-policies) | Partly built (`7324c8b2`, `6c788339`, `850ea0dd`, `ff8c177d`; `implementation-plan-style` unbuilt in `rj6`, [OQ-RJ5](#OQ-RJ5) settled to Option A in `6b4b896e`) |
| OQ-RJ2 | **Owner ruling** (`c92f06c1`). `"We can have an in-scope and an out-of-scope. Let's keep the PyFork stuff and PyExtensions in scope. Tiller is in scope. Everything else is out of scope. Out-of-scope stuff can skip whatever landing review."` Landing review covers in-scope project paths and skips everything else. | 2026-11-20, owner | [Section 5.1](#51-config-only-pack-only-skill-and-readme-only-commits) | Built (`7324c8b2`, `850ea0dd`, `ff8c177d`) |
| OQ-RJ3 | **Owner ruling** (`c92f06c1`, selected Option A). `"A - Review the companion plan once on the review seat when it becomes ready to dispatch."` | 2026-11-20, owner | [Section 5.2](#52-companion-implementation-plans-docsdesigntopic-planmd) | Built (`850ea0dd`, `ff8c177d`) |
| OQ-RJ4 | **Owner ruling** (`c92f06c1`, selected Option B). `"B - Add a narrow fact-and-ledger audit on the review seat."` | 2026-11-20, owner | [Section 6.3](#63-why-the-audit-checks-facts-rather-than-design-choices) | Built (`51f6fa8a`, `850ea0dd`, `ff8c177d`) |
| <a id="OQ-RJ5"></a>[`OQ-RJ5`](#OQ-RJ5) | **Settled under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) by generic-core / convention-over-configuration (Option A; owner may overturn).** Ship a generic `implementation-plan-style.toml` default built into tillr (matching tillr's own plan parser), with optional repository override in `config/tillr/compliance/`. | 2026-12-02, open-question gate | [Section 4.1](#41-policies-that-fit-the-contract) | Unbuilt (`rj6` unblocked) |
