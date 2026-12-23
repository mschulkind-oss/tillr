---
title: "Implementation plan: a review before every code landing"
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - tillr-diff-review.md
---

# Implementation plan: a review before every code landing

**Design stamped at:** `6070ac159b3415387d87ec5c1155dc2d9aa5bdbe`

Companion implementation plan for [`docs/design/tillr-diff-review.md`](./tillr-diff-review.md). Each task under `## Tasks` mirrors into a child item (`item-tillr-diff-review-<id>`) when `tillr item sync` reads the repository.

## Decision provenance and scope

Only [`D-DR1`](./tillr-diff-review.md#D-DR1), [`D-DR2`](./tillr-diff-review.md#D-DR2), [`OQ-DR1`](./tillr-diff-review.md#OQ-DR1), [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2), and the 2026-11-21 exclusion of the worker's report from judgment (`d48f778501a7`) are owner rulings (together with parent rulings [`OQ-JL2`](../reference/tillr-judge-and-lifecycle.md#decision-ledger) on session independence and [rule R1](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules) against retry counts). [`D-DR3`](./tillr-diff-review.md#D-DR3) through [`D-DR13`](./tillr-diff-review.md#D-DR13) (`D-DR6` superseded) and the task cuts, package boundaries, verdict fields, and store column below are the designer's engineering decisions, which the owner may overturn.

[`OQ-DR3`](./tillr-diff-review.md#OQ-DR3) remains blocked on live operation of tasks `dr1` through `dr4` hitting a repeated objection; until ruled, [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2) governs repeated objections (retain both sides and route the repeat breaker to the whale), so zero open questions hold tasks `dr1` through `dr6`. Step 5 of [Section 11](./tillr-diff-review.md#11-build-order) (turning the loop's review step into a policy-function node) waits on the graph executor in [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md) and is outside this plan.

## Standing architecture constraints

Every task touching `tools/tillr-drain` or mirrored `tools/tillr*` packages must preserve:

1. **Drain architecture check (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** add zero new domain `.go` files directly in `tools/tillr-drain/drain/` (place new pure diff-review helpers in `tools/tillr-drain/internal/diffreview/`), keep `*_bridge.go` and `*_aliases.go` to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and add zero fields and zero mutexes to `drain.Loop` (`maxLoopFields` and `maxLoopMutexes`). Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before finishing any `tools/tillr-drain` task.
2. **Pack mirror parity:** after staging edits under `tools/tillr*`, run `just format` and `just pack-sync` so `yolo-packs/tillr/` stays byte-identical in the same commit.
3. **Shared `document_paths` field shape:** `DocumentPaths []string` (`json:"document_paths,omitempty"`) on `definition.Definition` in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) shares one schema with [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md) (`el1`). Built-in `git-lean` declares no static paths in [`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json); `Loop.withSyncDocumentPaths` supplies configured design and roadmap patterns at runtime. Any task extending this feature reuses the landed field and pattern validation rather than duplicating it.

## Tasks

### Task dr1: Landing-review verdict schema, document-path definition, and diff-review helpers

Deliver the data structures and pure leaf helpers for [Section 3](./tillr-diff-review.md#3-what-the-reviewer-reads-and-which-landings), [Section 5](./tillr-diff-review.md#5-the-three-outcomes), and [Section 6](./tillr-diff-review.md#6-the-brief) without changing live loop routing yet (`D-DR2`, `D-DR5`, `D-DR7`, `D-DR10`, `D-DR11`).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Paths:** `tools/tillr/definition/`, `tools/tillr-item/item/`, `tools/tillr-drain/internal/diffreview/`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** Built (`ee9aa561`, with the later `65e0e34e` `git-lean` migration): `definition.Definition` in `tools/tillr/definition/definition.go` parses and validates `document_paths` (`DocumentPaths []string`, rejecting empty entries, leading `/`, `..`, or backslashes), covered by targeted tests in `tools/tillr/definition`; the retired static `landing.json` pattern is now supplied for built-in `git-lean` from configured sync paths by `Loop.withSyncDocumentPaths`.
  - **c2:** `JudgeOutput` and `CheckJudge` in `tools/tillr-item/item/verdict.go` and `tools/tillr-item/item/judge.go` accept zero criterion entries when the judged item has zero criteria, validate top-level diff findings against the closed seven-category set (`accidental`, `removed-check`, `secret`, `bug`, `missing-test`, `message-mismatch`, `unrelated`) with required non-empty `category`, `path`, positive `line` number, `what`, and `why` fields where `path` belongs to the candidate's changed paths, and refuse a passing landing-review verdict when any criterion is not `done`, any diff finding is present, or `examined` leaves changed paths unread (`!examined.whole` or non-empty `unexamined_paths`).
  - **c3:** `checkEvaluator` in `tools/tillr-item/item/evaluator.go` permits a default post-gate landing review to retire `verification-only` criteria when `workflow_selections` declares no explicit `evaluator_slot`, while continuing to enforce workflow-declared `judge_classes` when present and refusing `owner-only` agent retirement (`D-DR5`).
  - **c4:** New leaf package `tools/tillr-drain/internal/diffreview` implements and unit-tests `IsCodeLanding(changedPaths, documentPatterns)` (`false` when empty or when every path matches `documentPatterns`, `true` when any path does not match, including `README.md` outside `docs/`), two-part `candidate.diff` formatting (`BaseSHA..WorkerHeadSHA` author diff plus labelled `WorkerHeadSHA..HeadSHA` automation maintenance diff when `WorkerHeadSHA` differs from `HeadSHA`), the [Section 6](./tillr-diff-review.md#6-the-brief) brief builder (with commit message, passed gate check IDs, earlier review objections, and optional workflow evaluator instructions), and the wording-independent `EvidenceKey` (`sorted unmet criterion_ids` plus `sorted (category, path)` pairs; `D-DR10`).
  - **c5:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `just pack-sync` pass with clean mirror parity.

### Task dr2: Run landing review on the review seat after a green gate for every code landing

Wire the post-gate landing review into the drain loop (`D-DR1` through `D-DR5`, `D-DR7`, `D-DR8`, `D-DR12`, [`OQ-DR1`](./tillr-diff-review.md#OQ-DR1)), deferring commit-producing workflow evaluators into that single post-gate review while preserving `no_change` in-graph verification and `drain.Loop` field/mutex ceilings.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr1`
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/drain/`, `config/tillr/backend-policy.json`, `config/tillr/workflows/planned-build@v1.json`, `tools/tillr-drain/README.md`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** `config/tillr/backend-policy.json` maps `seats.review` to `pi-build` alongside `seats.build` ([`OQ-DR1`](./tillr-diff-review.md#OQ-DR1)), and loop startup for definitions with `completes == "landing"` refuses to start naming `seats.review` when the active policy maps no backend to `review` ([Section 5.5](./tillr-diff-review.md#55-failure-cases)).
  - **c2:** For commit-producing workflow runs (`head != base`), `finishWorkflow` and candidate examination (`tools/tillr-drain/drain/workflow_exit.go`, `workflow_evaluator.go`, `loop.go`) defer `planned-build@v1`'s `verify` evaluator out of pre-gate node execution into the post-gate landing review (updating `config/tillr/workflows/planned-build@v1.json` per [Section 12](./tillr-diff-review.md#12-amendments-owed)), while `no_change` runs (`head == base`) keep in-graph `verify` before `completeGraphWithoutCommit`; a red gate returns to the writer without starting any review run (`D-DR4`, `D-DR12`).
  - **c3:** After the fast gate passes (`GatePassed` or `GatePassedInherited`) and before `landWithActions`, the loop runs `judgeCandidate` on the `review` seat whenever `diffreview.IsCodeLanding` is `true` (`tools/tillr-drain/drain/loop.go`, `judge.go`, `judge_landing.go`): staging the two-part `candidate.diff`, commit message, and passed gate checks, holding the gated candidate without landing when the `review` backend is closed, reusing an already-recorded passing review for the same `(item_id, base_sha, gated_tree)` on a second land attempt, and resuming an interrupted review run under its own run ID on restart ([Section 5.5](./tillr-diff-review.md#55-failure-cases)).
  - **c4:** Documents-only candidates (every changed path matching `def.DocumentPaths`) and automatic reverts (`heavy_revert.go`) land without starting a review run (`D-DR2`, `D-DR7`, `D-DR8`), whereas agent-written trunk-fixer, tooling-defect, conflict-fix, and mixed code-plus-`docs/` candidates are reviewed (`D-DR7`, `D-DR8`); on a passing code-landing review, `verification-only` (and any workflow-declared) criteria are retired by the reviewer's verdict at landing without writing the mechanical verdict stamp ([Section 7](./tillr-diff-review.md#7-the-record-and-what-finished-means)).
  - **c5:** Targeted drain tests assert that a planted debug line is held from landing by an `accidental` diff finding, an unmet criterion is held naming its `criterion_id`, a clean code candidate lands with agent verdicts, documents-only and automatic-revert landings run zero reviews, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` plus `just pack-sync` pass.

### Task dr3: Return objections to the writer's session and route an identical repeat breaker to the whale

Replace `eval-failed` holds and text-matched verifier triage with uncounted writer-session returns (`D-DR9`), per-path writer routing on multi-writer workflows ([Section 5.2](./tillr-diff-review.md#52-an-objection)), and the wording-independent, whale-routed repeat breaker ([`OQ-DR2`](./tillr-diff-review.md#OQ-DR2), `D-DR10`).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr2`
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/drain/`, `tools/tillr-drain/faults/`, `tools/tillr-drain/holdrules/`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** In `settleJudgeFailure`, `returned.go`, `worker_session.go`, and `landing_call.go`, every landing-review objection (unmet criteria, diff findings, or both) returns uncounted to the writer's retained session under a new run ID (`returned-with-evidence`, or `landing-answer.json` with `kind: "refused"` and `stage: "judge"` on `call-suspends` adapters) instead of holding under `eval-failed`, while preserving `plan-wrong:` return-to-`plan` on `planned-build@v1` (`D-DR9`).
  - **c2:** On a multi-writer workflow (`build-pieces@v1`), an objection carrying only diff findings whose paths belong to a single writing node routes to that node's retained session, and routes to the last writing node's session when findings span writers or a criterion is unmet ([Section 5.2](./tillr-diff-review.md#52-an-objection)).
  - **c3:** Subsequent fresh reviews on the same item receive the prior review objections and the writer's intervening commit message/response as claims to check ([Section 3.1](./tillr-diff-review.md#31-what-the-reviewer-is-given), [Section 6](./tillr-diff-review.md#6-the-brief)).
  - **c4:** `verify_triage.go` computes `diffreview.EvidenceKey` on each landing-review objection in the active chain (reset by `AuthorizeRetry` or a design retry): an objection with a new key returns to the writer regardless of how many earlier objections ran ([rule R1](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules)), while an objection whose `EvidenceKey` matches any earlier objection in the chain - even with different wording or modified file blobs - trips the repeat breaker and routes directly to the whale (`conflict-whale` through `verify-triage` in `faults` and `holdrules`; never `needs you`, `conflict-owner`, or an owner wait, and with zero dismissal mechanism; [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2), `D-DR10`). The breaker record retains the repeated objection and writer's response together so the whale can overrule, land, retry, or split and retry without asking the owner.
  - **c5:** Targeted drain tests cover single-writer and multi-writer session resume, unlimited non-repeating objection chains, and wording-varied identical-repeat routing directly to the whale without an owner hold, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` plus `just pack-sync` pass.

### Task dr4: Route every cannot-judge outcome to an explicit mover

Implement all five rows of [Section 5.3](./tillr-diff-review.md#53-cannot-judge) (`D-DR11`) so no landing review ends in a dead hold or closes an item on an agent's `defective` opinion.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr3`
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/drain/`, `tools/tillr-drain/holdrules/`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** When a valid review verdict reports unread changed paths (`!examined.whole` with `unexamined_paths`), the loop dispatches a follow-up fresh `review` run scoped to `unexamined_paths` with the earlier partial verdict attached, joining criterion entries and diff findings across passes until every changed path is read (`pass` only when all changed paths are read and zero objections remain; any joined objection takes the `dr3` return route).
  - **c2:** When a reviewer marks a criterion undecidable / `defective`, `settleJudgeFailure` never calls `Steps.Close`; instead it opens a `design`-seat conflict (`ReasonConflictDesign`) carrying the criterion ID and the reviewer's evidence, with a dedicated test proving the conflict has a non-empty mover. The `design` seat amends the criterion or records a contextualized `OQ-*`; if it opens a question, the item waits only on `question-open`, with no direct owner conflict or hold (`D-DR11`).
  - **c3:** When a reviewer marks work `blocked` waiting on another item or a genuine owner product choice, the loop records either the named `item:<id>` dependency or a `design`-seat conflict carrying the concrete product `question`; a questionless owner wait is invalid. The design seat records the contextualized `OQ-*`, after which the item waits on `question-open`; the path must never emit `conflict-owner` or `obstacle-owner`.
  - **c4:** When the verdict file is missing or invalid, the loop resumes the reviewer's own session once naming what failed validation; if the resumed turn still produces no valid verdict, the loop files a tooling-defect item and holds the candidate under `ReasonToolingDefect` on that item through a tested executable transition, with the defect ID visible to the mover ([Section 5.3](./tillr-diff-review.md#53-cannot-judge)).
  - **c5:** When a reviewer dirties the worktree, the loop saves `worktree-change.patch`, restores the worktree to the judged head, discards the verdict, and runs one fresh review session. If the fresh review also dirties the worktree, the loop files a tooling-defect item and waits under `ReasonToolingDefect` on that visible defect ID through a tested executable transition. Every row of [Section 5.3](./tillr-diff-review.md#53-cannot-judge) has a dedicated test asserting a non-empty named mover and its executable transition; no row may rely on prose-only `drain` handling, and `go -C tools/tillr-drain test . -run '^TestArchitecture$'` plus `just pack-sync` pass.

### Task dr5: Require passing review for code landings in the store and surface review state in why and Observatory

Enforce [Section 7](./tillr-diff-review.md#7-the-record-and-what-finished-means) (`D-DR13`) at the store boundary and expose landing-review state, daily counts, diff findings, and repeated-objection writer responses in `tillr drain why` and `tillr-view`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr4`
- **Waits on questions:** none
- **Paths:** `tools/tillr/store/`, `tools/tillr-land/land/`, `tools/tillr-item/item/`, `tools/tillr-drain/drain/`, `tools/tillr-view/`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** Store migration (`tools/tillr/store/`) and `tools/tillr-land/land/` record `code_landing` (`INTEGER NOT NULL DEFAULT 0`, computed from `base_sha..head_sha` against `definition.DocumentPaths`) on `landings`; in `tools/tillr-item/item/terminal_evidence.go` (`checkTerminalEvidence`), when `landings` carries `code_landing = 1` on the item's current landing, transitioning to `landed` is refused (`review-missing`) unless a passing `drain.judge.landed` / `drain.judge.completed` review record binds that candidate's `(item_id, base_sha, gated_tree)`, and a zero-criteria code item with that passing review receipt is allowed to transition to `landed` (`D-DR13`). Legacy/minimal test schemas without `code_landing` remain compatible.
  - **c2:** `tillr drain why` (`tools/tillr-drain/drain/why.go`) reports when a post-gate landing review is running, when a review objected and the writer holds it, when an identical-repeat breaker is routed to the whale (naming `conflict-whale`, never an owner wait), and when a gated candidate waits on a closed `review` backend, and includes today's landing-review counts by outcome plus objections after which the candidate tree changed ([Section 7](./tillr-diff-review.md#7-the-record-and-what-finished-means)).
  - **c3:** `tools/tillr-view` (`item_history.go` and `tools/tillr-view/web/src/components/`) renders each landing review in sequence on the Item page - including top-level diff findings (`category`, `path`, `line`, `what`, `why`), passing notes, and, on an identical repeat ([`OQ-DR2`](./tillr-diff-review.md#OQ-DR2)), the repeated objection alongside the writer's intervening commit message/response - covered by Go and web component tests.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `just pack-sync` pass.

### Task dr6: Record live review-seat spend and land cross-design ledger amendments

Complete the live review measurement of [Section 8](./tillr-diff-review.md#8-cost) and land the cross-design amendments of [Section 12](./tillr-diff-review.md#12-amendments-owed) once `dr1` through `dr5` are on the trunk.

- **Seat:** `docs`
- **Workflow:** `single-worker@v1`
- **After:** `dr5`
- **Waits on questions:** none
- **Paths:** `docs/design/tillr-diff-review.md`, `docs/reference/tillr-judge-and-lifecycle.md`, `docs/design/tillr-graph-is-the-path.md`, `docs/design/tillr-planning-node-model-tiering.md`, `docs/tillr/design-status.md`
- **Criteria:**
  - **c1:** Run at least one live post-gate review on the `review` seat (plus a standing planted-defect fixture check) and record its measured input/output tokens, cost, and latency in [`docs/design/tillr-diff-review.md`](./tillr-diff-review.md) [Section 8](./tillr-diff-review.md#8-cost), updating the `Built` column of `D-DR1` through `D-DR13` (keeping `stage: DESIGN` while [`OQ-DR3`](./tillr-diff-review.md#OQ-DR3) remains blocked).
  - **c2:** Land the [Section 12](./tillr-diff-review.md#12-amendments-owed) amendments in [`docs/reference/tillr-judge-and-lifecycle.md`](../reference/tillr-judge-and-lifecycle.md) ([`OQ-JL1`](../reference/tillr-judge-and-lifecycle.md#decision-ledger), `D-JL1`, `D-JL2`, `D-JL8`, and judge outcome routes), [`docs/design/tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md) (post-gate code-landing judge rule, `cannot-judge` ending, and finding `(category, path)` in the evidence key), [`docs/design/tillr-planning-node-model-tiering.md`](./tillr-planning-node-model-tiering.md), and [`docs/tillr/design-status.md`](../tillr/design-status.md), passing `uvx vantage-check` across all edited documents.
