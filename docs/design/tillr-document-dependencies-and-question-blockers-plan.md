---
title: "Acting on document dependencies and question blockers — companion build plan"
status: accepted
stage: DECIDED
created: 2026-12-01
updated: 2026-12-02
tags: [design, tillr, vantage, drain, item, view, questions, dependencies, plan]
depends-on:
  - tillr-document-dependencies-and-question-blockers.md
planning-actions: none
summary: "Companion build plan for tillr-document-dependencies-and-question-blockers.md cut into six single-commit build tasks (ddq1 through ddq6). Tasks ddq1 (67293339) and ddq3 (81e0a35e) landed on trunk; ddq2, ddq4, and ddq5 wait on OQ-DDQ1 through OQ-DDQ4."
---

# Acting on document dependencies and question blockers — companion build plan

**Design:** [`tillr-document-dependencies-and-question-blockers.md`](./tillr-document-dependencies-and-question-blockers.md) | **Design stamped at:** `7095dc3967f0dd8bcf6be90f894fd3d1ed4317ae`

Companion build plan for [Acting on document dependencies and question blockers without holding on whole documents](./tillr-document-dependencies-and-question-blockers.md). Every task cut, package path, schema layout, and verification command below is a **designer's decision** implementing [`R-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#R-DDQ1) and [`D-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ1) through [`D-DDQ6`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ6), never an owner ruling, and the owner may overturn any of them. Owner open questions [`OQ-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ1) through [`OQ-DDQ4`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ4) live in the parent design: Tasks `ddq1` (`67293339`, refactored to `tools/tillr/docquestions` in `2127d3a5`) and `ddq3` (`81e0a35e`) are landed on trunk, while `ddq2`, `ddq4`, and `ddq5` name the exact questions they wait on ([per-step question holds](./tillr-per-step-question-holds.md)).

## Standing build rules

- **Drain architecture (`TestArchitecture`):** Any task touching `tools/tillr-drain` must obey `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go): add no new domain `.go` files directly in `tools/tillr-drain/drain/` (new domain packages go under `tools/tillr-drain/internal/<pkg>` with `// tillr-arch: layer=<N> imports=<csv>` in `doc.go`), keep any `*_bridge.go` or `*_aliases.go` in `drain/` to type aliases, re-exports, and forwarding wrappers of at most 10 lines, keep `struct Loop` under its field and mutex ceilings, and run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before committing.
- **Formatting and pack mirror:** For every task touching `tools/tillr*`, stage new files first, run `just format`, then run `just pack-sync` and commit the mirror in the same commit.
- **Targeted test runs:** Run the narrowest package and `-run` selection named in each task's `Verify` line; never run `go test ./...` on a whole module suite inside a lane.

## Tasks

### Task ddq1: Preserve structured `vantage.Blocker`, `AnchorIDs`, and prefix-agnostic question fragments

Implement [`D-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ1) and [`D-DDQ2`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ2) in [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go) and [`tools/tillr/vantage/questions_test.go`](../../tools/tillr/vantage/questions_test.go). Replace `Blockers []string` with structured `[]Blocker` (`Kind`, `Name`, `Raw`, `Target`, `Fragment`, and `Display()`), decode `.index.documents[].ids` into `DocumentQuestions.AnchorIDs`, extend `DesignUnansweredQuestions` to match any indexed question ID prefix in `v.documents[targetKey]` without holding on `D-*`, `R-*`, or heading anchors, and add a helper `ResolveFragment` distinguishing active questions, settled `ledgerIds`/`ids`/HTML/heading anchors, and missing targets or fragments.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./vantage -run 'TestParseVantageIndex|TestDesignUnansweredQuestions|TestResolveFragment'`
- **Criteria:**
  - **c1:** `vantage.Blockers` decodes `kind: "target"` (with cleaned `Target`, `Raw`, `Fragment`), `kind: "external"` (`Name`), legacy bare strings (as `external` with `Name`), and unrecognized object shapes (as `unknown` with compact JSON in `Name`), with `Blocker.Display()` returning a stable human-readable string; proved by `TestParseVantageIndexPreservesStructuredBlockersAndLegacyStrings`.
  - **c2:** `parseVantageIndex` records `.index.documents[].ids` on `VantageIndex` and exposes it as `DocumentQuestions.AnchorIDs`, and `DesignUnansweredQuestions` matches any unanswered question in `v.documents[targetKey]` regardless of ID prefix (`OQ-*`, `Q-*`, `RFC-*`) while never holding on `D-*`, `R-*`, heading slugs, `ledgerIds`, or `ids`; proved by `TestDesignUnansweredQuestionsMatchesAnyQuestionPrefixAndIgnoresSettledFragments`.
  - **c3:** `VantageIndex.ResolveFragment` (with Markdown HTML/heading fallback) classifies each `dependsOn` and `blockedOn` target into active question, settled ledger/anchor/heading, missing document, or missing fragment; proved by `TestResolveFragmentDistinguishesQuestionsSettledAnchorsAndMissingTargets`.
  - **c4:** All existing callers of `Question.BlockedOn` across `tools/tillr*` compile cleanly against `[]Blocker`, `just format` and `just pack-sync` pass.

### Task ddq2: Add transitive `blockedOn` resolution, DFS cycle detection, and missing-target holds in `tillr-drain`

Implement [`D-DDQ4`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ4) and [`D-DDQ6`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ6) in a new internal package `tools/tillr-drain/internal/depgraph` (with `doc.go` declaring `// tillr-arch: layer=1 imports=openquestions`) and wire it into `planner.questionState` in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) and `tools/tillr-drain/internal/drainmodel/constants.go` while obeying `TestArchitecture` (no new domain `.go` files in `drain/`, `struct Loop` within ceilings). Honor the owner's rulings on [`OQ-DDQ2`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ2), [`OQ-DDQ3`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ3), and [`OQ-DDQ4`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ4).

- **After:** ddq1
- **Seat:** build
- **Creates:** `tools/tillr-drain/internal/depgraph`
- **Waits on questions:**
  - [`docs/design/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ2`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ2) — decides whether answering a `blockedOn` target lifts only the upstream blocker (keeping the hold until the question itself is answered) or lifts the queue hold immediately
  - [`docs/design/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ3`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ3) — decides whether external blockers lift solely by editing Markdown or also through a store-level owner command
  - [`docs/design/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ4`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ4) — decides whether a missing target routes a `design`-seat repair turn or holds directly for the owner
- **Verify:** `go -C tools/tillr-drain test ./internal/depgraph ./drain -run 'TestResolveBlockedOn|TestDetectQuestionDependencyCycle|TestMissingTarget|TestArchitecture' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** `internal/depgraph` resolves `blockedOn` `kind: "target"` chains transitively (including multi-hop chains ending in an external blocker such as `Q1 -> Q2 -> external`) and emits `ReasonQuestionBlocked` / `ReasonQuestionBlockedExternal` according to [`OQ-DDQ2`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ2) and [`OQ-DDQ3`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ3), with zero timers, retry counts, or expiry fallbacks; proved by `TestResolveBlockedOnTargetChainAndExternalRoot`.
  - **c2:** `internal/depgraph` detects question-level cycles via bounded DFS (`O(V + E)`), halts without looping, and holds every item waiting on a cycle node with `ReasonDependencyCycle` naming the exact cycle path and `mover: owner`; proved by `TestDetectQuestionDependencyCycleWithoutLooping`.
  - **c3:** Missing target documents and unresolved fragments in `depends-on` or `blockedOn` hold with `ReasonDependencyTargetMissing` (naming source doc and missing target/fragment) and route according to [`OQ-DDQ4`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ4) instead of silently skipping; proved by `TestMissingTargetAndMissingFragmentHoldWithDiagnostic`.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, `just format`, and `just pack-sync` pass.

### Task ddq3: Project whole-document dependencies and change-notice tables in `tillr-item`

Implement [`R-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#R-DDQ1) and the store layer of [`D-DDQ3`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ3) in `tools/tillr-item/item/` (`tools/tillr-item/item/schema.go` and `tools/tillr-item/item/dependency_notices.go`, landed in `81e0a35e`). Add additive SQLite tables `document_dependencies` and `document_change_notices`, project whole-document `depends-on` edges during `tillr item sync` without creating any hold, and provide idempotent notice write/read/acknowledge helpers plus a whitespace- and stamp-only diff filter. Also widen companion-plan `Waits on questions:` parsing in `companion_plan.go` to accept any Vantage question ID prefix present in the target document's `questions[]` ([`D-DDQ2`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ2)).

- **After:** ddq1
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'TestSyncProjectsWholeDocumentDependencies|TestDocumentChangeNotices|TestCompanionPlanAcceptsAnyQuestionPrefix'`
- **Criteria:**
  - **c1:** `tillr item sync` projects every whole-document `depends-on` entry into `document_dependencies(dependent_doc, dependency_doc, last_seen_blob)` initialized from `git ls-tree HEAD` (zero backfill notices on first sync) and never adds a hold row or blocks any item on whole-document dependencies, including across mutual cycles; proved by `TestSyncProjectsWholeDocumentDependenciesWithoutHolding`.
  - **c2:** `document_change_notices` deduplicates on `UNIQUE(dependent_doc, dependency_doc, new_blob)`, appends an `item.dependency-notice` event on insert, records `delivered_run_id` and `acknowledged_at`, and filters out pure whitespace diffs (`git diff -w` empty) and frontmatter `updated:`/date-only stamp edits; proved by `TestDocumentChangeNoticesDeduplicateByBlobAndFilterWhitespace`.
  - **c3:** Companion-plan `- **Waits on questions:**` parsing accepts any question ID prefix present in the target document's Vantage `questions[]` list (not only `OQ-*`) while still rejecting malformed bullets; proved by `TestCompanionPlanAcceptsAnyQuestionPrefix`.
  - **c4:** `just format` and `just pack-sync` pass.

### Task ddq4: Detect trunk dependency changes via `git diff-tree` and inject designer brief notices in `tillr-drain`

Implement the runtime half of [`D-DDQ3`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ3) in a new internal package `tools/tillr-drain/internal/depnotice` (with `doc.go` declaring its `tillr-arch` layer) and wire it into `Loop.refreshTrunk` and `LaneStager` in `tools/tillr-drain/drain/` while obeying `TestArchitecture`. Honor the owner's ruling on [`OQ-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ1) for whether a substantive change wakes resting or `DECIDED` dependent designs.

- **After:** ddq3
- **Seat:** build
- **Creates:** `tools/tillr-drain/internal/depnotice`
- **Waits on questions:**
  - [`docs/design/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ1) — decides whether a substantive change to a whole-document dependency only delivers notices on the next active design run or wakes resting / `DECIDED` dependent designs
- **Verify:** `go -C tools/tillr-drain test ./internal/depnotice ./drain -run 'TestTrunkDiffEmitsNotices|TestDesignerBriefInjects|TestWholeDocumentDependencyNeverHolds|TestArchitecture' && go -C tools/tillr-drain test . -run '^TestArchitecture$'`
- **Criteria:**
  - **c1:** When trunk advances from `trunkBefore` to `trunkAfter`, `internal/depnotice` runs one `git diff-tree -r --name-only` (`O(changed files)`), inspects only paths present in `document_dependencies.dependency_doc`, advances `last_seen_blob`, and inserts deduplicated `document_change_notices` rows only for substantive changes; proved by `TestTrunkDiffEmitsNoticesOnlyForChangedDependencyDocs`.
  - **c2:** When `item-design-<dependent>` is staged on the `design` or `plan` seat, the brief stager appends `## Dependency documents changed on trunk` listing unacknowledged notices (with `trunk_sha`, diffstat, and changed headings/IDs), stamps `delivered_run_id` on launch, and sets `acknowledged_at` on clean run completion; proved by `TestDesignerBriefInjectsAndAcknowledgesDependencyNotices`.
  - **c3:** Whole-document dependencies and unacknowledged notices never hold an item or add `waiting_on`, and wake behavior matches [`OQ-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ1); proved by `TestWholeDocumentDependencyNeverHoldsItem`.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, `just format`, and `just pack-sync` pass.

### Task ddq5: Surface structured blockers, cycles, missing targets, and advisory notices in CLI and HTTP APIs

Implement [`D-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ1) and [`D-DDQ5`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ5) across `tools/tillr-drain/internal/questionwhy`, `tools/tillr-drain/drain/why.go`, `tools/tillr-item/item/show.go`, and `tools/tillr-view` (`questions.go`, `waiting.go`, `status.go`, `why.go`) so every CLI and JSON face reports structured `blocked_on` objects, transitive target chains, external condition names, cycle paths, missing targets, and non-blocking dependency notices.

- **After:** ddq2, ddq4
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ2`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ2) — shapes the `why` and `mover` text when a `blockedOn` target is answered
  - [`docs/design/tillr-document-dependencies-and-question-blockers.md#OQ-DDQ3`](./tillr-document-dependencies-and-question-blockers.md#OQ-DDQ3) — shapes the `mover` text for external blockers
- **Verify:** `go -C tools/tillr-drain test ./internal/questionwhy ./drain -run 'TestWhyNamesTargetChain|TestArchitecture' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-item test ./item -run 'TestShowReturnsStructuredBlockedOn' && go -C tools/tillr-view test . -run 'TestWaitingAndQuestionsCarryStructuredBlockersAndNotices'`
- **Criteria:**
  - **c1:** `tillr drain why` (plain and `--json`) renders `question-blocked` target chains (including downstream external roots), `question-blocked-external`, `dependency-cycle`, `dependency-target-missing`, and non-blocking `dependency_notices` with the exact `why` and `mover` strings from [Section 6](./tillr-document-dependencies-and-question-blockers.md#6-what-the-owner-sees-d-ddq5); proved by `TestWhyNamesTargetChainExternalBlockerCycleAndMissingTarget`.
  - **c2:** `tillr item show --json` emits structured `blocked_on` objects (`kind`, `target`, `fragment`, `name`, `display`) on each question while plain output prints `Display()`; proved by `TestShowReturnsStructuredBlockedOn`.
  - **c3:** `tillr view questions`, `tillr view waiting`, `tillr view status`, and `/api/v1/{questions,waiting,why}` carry structured `blocked_on`, cycle/missing diagnostics, and advisory `dependency_notices`; proved by `TestWaitingAndQuestionsCarryStructuredBlockersAndNotices`.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, `just format`, and `just pack-sync` pass.

### Task ddq6: Render structured blockers and advisory notices in the observatory UI

Implement the frontend half of [`D-DDQ1`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ1) and [`D-DDQ5`](./tillr-document-dependencies-and-question-blockers.md#D-DDQ5) in `tools/tillr-view/web/src/` (`models/types.ts`, `QuestionsView.tsx`, `ItemDetailPane.tsx`, `DesignRollup.tsx`, `Home.tsx`, `ItemsPasses.tsx`).

- **After:** ddq5
- **Seat:** build
- **Creates:** `tools/tillr-view/web/tests/question-blockers.test.tsx`
- **Waits on questions:** none
- **Verify:** `npm --prefix tools/tillr-view/web exec -- vitest run tests/question-blockers.test.tsx`
- **Criteria:**
  - **c1:** `models/types.ts` defines structured `Blocker` (`kind`, `target`, `fragment`, `name`, `display`) and `DependencyNotice` wire types while gracefully rendering legacy bare-string `blocked_on` entries during rolling deploys.
  - **c2:** `QuestionsView.tsx` displays `blocked_on` badges (clickable target links for `kind: "target"`, distinct external-condition chips for `kind: "external"`), closing today's omission, and `ItemDetailPane.tsx` renders structured target links and external chips instead of raw joined strings.
  - **c3:** `Home.tsx`, `ItemsPasses.tsx`, and `DesignRollup.tsx` display target chains, external blockers, cycle paths, missing-target diagnostics, and non-blocking advisory notices on waiting rows; proved by `tools/tillr-view/web/tests/question-blockers.test.tsx` passing under Vitest.
  - **c4:** `just format` and `just pack-sync` pass cleanly with no TypeScript build errors.
