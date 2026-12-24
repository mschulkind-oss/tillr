---
title: "Implementation plan: a review before every code landing"
status: accepted
stage: DECIDED
updated: 2026-12-24
planning-actions: none
depends-on:
  - tillr-diff-review.md
---

# Implementation plan: a review before every code landing

**Design stamped at:** `6070ac159b3415387d87ec5c1155dc2d9aa5bdbe`

Companion implementation plan for [`docs/design/tillr-diff-review.md`](./tillr-diff-review.md). Each task under `## Tasks` mirrors into a child item (`item-tillr-diff-review-<id>`) when `tillr item sync` reads the repository.

## Decision provenance and scope

Only [`D-DR1`](./tillr-diff-review.md#D-DR1), [`D-DR2`](./tillr-diff-review.md#D-DR2), [`OQ-DR1`](./tillr-diff-review.md#OQ-DR1), [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2), the 2026-11-21 exclusion of the worker's report from judgment (`d48f778501a7`), and the 2026-12-17 sole-`git-lean` charter ruling ([`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter)) are owner rulings (together with parent rulings [`OQ-JL2`](../reference/tillr-judge-and-lifecycle.md#decision-ledger) on session independence and [rule R1](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules) against retry counts). [`D-DR3`](./tillr-diff-review.md#D-DR3) through [`D-DR16`](./tillr-diff-review.md#D-DR16) (`D-DR6` superseded) and the task cuts, package boundaries, verdict fields, store column, and `dr1` retirement reconciliation below are the designer's engineering decisions, which the owner may overturn.

[`OQ-DR3`](./tillr-diff-review.md#OQ-DR3) remains blocked on live operation of the landing review hitting a repeated objection; until ruled, [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2) governs repeated objections (retain both sides and route the repeat breaker to the whale), so zero open questions hold tasks `dr2` through `dr9` (`dr1` already landed in `ee9aa561` and is retired via `Cancelled by ruling` under [`D-DR14`](./tillr-diff-review.md#D-DR14)). On 2026-12-24 the original `dr2` was split into `dr2`, `dr7`, `dr8` and `dr9` ([`D-DR16`](./tillr-diff-review.md#D-DR16)), in answer to `conflict-run-item-tillr-diff-review-dr2-a1-n2`. The build order is `dr2`, `dr7`, `dr8`, `dr3`, `dr4`, `dr9`, `dr5`, `dr6`, and the tasks below are listed in that order. Step 5 of [Section 11](./tillr-diff-review.md#11-build-order) (turning the loop's review step into a policy-function node) waits on the graph executor in [`tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md) and is outside this plan.

## Standing architecture constraints

Every task touching `tools/tillr-drain` or mirrored `tools/tillr*` packages must preserve:

1. **Drain architecture check (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)):** add zero new domain `.go` files directly in `tools/tillr-drain/drain/` (place new pure diff-review helpers in `tools/tillr-drain/internal/diffreview/`), keep `*_bridge.go` and `*_aliases.go` to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and add zero fields and zero mutexes to `drain.Loop` (`maxLoopFields` and `maxLoopMutexes`). Run `go -C tools/tillr-drain test . -run '^TestArchitecture$'` before finishing any `tools/tillr-drain` task.
2. **Pack mirror parity:** after staging edits under `tools/tillr*`, run `just format` and `just pack-sync` so `yolo-packs/tillr/` stays byte-identical in the same commit.
3. **Shared `document_paths` field shape:** `DocumentPaths []string` (`json:"document_paths,omitempty"`) on `definition.Definition` in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) shares one schema with [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md) (`el1`, both already landed in `ee9aa561` and `2c03f827`). Legacy `tools/tillr/definition/landing.json` (`git-landing`, which originally declared `"document_paths": ["docs/**/*.md"]`) was retired in `65e0e34e` under the 2026-12-17 owner ruling ([`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter)) in favor of `git-lean` ([`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json) and [`config/tillr/charters/git-lean/definition.json`](../../config/tillr/charters/git-lean/definition.json), which declare empty static `document_paths`), while `Loop.withSyncDocumentPaths` in [`tools/tillr-drain/drain/owner_question.go`](../../tools/tillr-drain/drain/owner_question.go) dynamically extends built-in `git-lean` with `<dir>/**/*.md` for configured `[sync] design_dirs` and exact `[sync] roadmaps` paths. These paths bound early document cuts and owner-question commits; they do not decide which landings are reviewed ([`D-DR7`](./tillr-diff-review.md#D-DR7)). Any task extending this feature reuses the landed field and pattern validation rather than duplicating it.
4. **One landing-review trigger:** `reviewrules.ClassifyCandidate` in [`tools/tillr/reviewrules/classify.go`](../../tools/tillr/reviewrules/classify.go) decides whether a candidate is a code landing (`Landing.Triggered` at `final_merge`), from artifact class and `[review]` scope. `diffreview.IsCodeLanding`, which matches a list of document patterns, has no non-test caller on `ac8ca54c2142` (`rg -n IsCodeLanding tools`); do not wire it in as a second rule.

## Tasks

### Task dr1: Landing-review verdict schema, document-path definition, and diff-review helpers

Already built on `main` in `ee9aa561` (`feat(review): add landing-review verdict schema, document_paths definition and diff-review helpers`) and reconciled with the 2026-12-17 owner sole-`git-lean` charter ruling in [`tillr-core-and-git-landing.md`](./tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter) (where `65e0e34e` intentionally deleted legacy `tools/tillr/definition/landing.json`; verified on `552426663f1d`). Retired from active dispatch via `Cancelled by ruling` under [`D-DR14`](./tillr-diff-review.md#D-DR14) in response to `conflict-run-item-tillr-diff-review-dr1-a3-n1` so `tillr item sync` closes the open item rather than re-queuing an already-landed task whose legacy `landing.json` requirement is superseded.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Cancelled by ruling:** `docs/design/tillr-diff-review.md#D-DR14` - designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): all five criteria (`c1`–`c5`) already landed on `main` in `ee9aa561`, and `65e0e34e` subsequently retired `tools/tillr/definition/landing.json` (`git-landing`) under the 2026-12-17 owner sole-`git-lean` ruling (`docs/design/tillr-core-and-git-landing.md#86-owner-ruling-2026-12-17-git-lean-is-the-sole-charter`) in favor of `git-lean` (`tools/tillr/definition/builtin/git-lean/definition.json` and `config/tillr/charters/git-lean/definition.json`, which carry empty static `DocumentPaths`) plus `Loop.withSyncDocumentPaths` in `tools/tillr-drain/drain/owner_question.go`, leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Paths:** `tools/tillr/definition/`, `tools/tillr-item/item/`, `tools/tillr-drain/internal/diffreview/`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** Cancelled (already built in `ee9aa561` and `2c03f827`, with `tools/tillr/definition/landing.json` intentionally retired in `65e0e34e` under the 2026-12-17 owner sole-`git-lean` ruling): `Definition.DocumentPaths`, `validDocumentPath`, and `Definition.MatchesDocumentPath` live in [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go), covered by `TestDocumentPaths`, `TestMatchesDocumentPath`, and `TestGitLeanLiteralValues` in [`tools/tillr/definition/definition_test.go`](../../tools/tillr/definition/definition_test.go) and documented in [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md); built-in `git-lean` ([`tools/tillr/definition/builtin/git-lean/definition.json`](../../tools/tillr/definition/builtin/git-lean/definition.json) and [`config/tillr/charters/git-lean/definition.json`](../../config/tillr/charters/git-lean/definition.json)) declares empty static `document_paths`, and `Loop.withSyncDocumentPaths` in [`tools/tillr-drain/drain/owner_question.go`](../../tools/tillr-drain/drain/owner_question.go) dynamically supplies sync-derived `document_paths` for document cuts and owner-question commits, not for landing-review routing (matching [`tillr-early-design-landing-plan.md`](./tillr-early-design-landing-plan.md) `el1` and [`D-EL3`](./tillr-early-design-landing.md#D-EL3)).
  - **c2:** Cancelled (already built in `ee9aa561`): `JudgeOutput`, `DiffFinding`, the closed seven-category constants (`DiffAccidental`, `DiffRemovedCheck`, `DiffSecret`, `DiffBug`, `DiffMissingTest`, `DiffMessageMismatch`, `DiffUnrelated`), `validDiffCategory`, and `CheckJudge` live in [`tools/tillr-item/item/judge.go`](../../tools/tillr-item/item/judge.go) with `VerdictExamined` in [`tools/tillr-item/item/verdict.go`](../../tools/tillr-item/item/verdict.go), covered by `TestLandingReviewVerdict` in [`tools/tillr-item/item/landing_review_test.go`](../../tools/tillr-item/item/landing_review_test.go).
  - **c3:** Cancelled (already built in `ee9aa561`): `readEvaluator` and `checkEvaluator` in [`tools/tillr-item/item/evaluator.go`](../../tools/tillr-item/item/evaluator.go) permit a default post-gate landing review to retire `verification-only` criteria when `workflow_selections` declares no explicit `evaluator_slot`, enforce workflow-declared `judge_classes` when present, and refuse `owner-only` agent retirement (`D-DR5`), covered by `TestDefaultLandingReviewEvaluator` in [`tools/tillr-item/item/landing_review_test.go`](../../tools/tillr-item/item/landing_review_test.go).
  - **c4:** Cancelled (already built in `ee9aa561`): leaf package [`tools/tillr-drain/internal/diffreview/diffreview.go`](../../tools/tillr-drain/internal/diffreview/diffreview.go) (and [`diffreview_test.go`](../../tools/tillr-drain/internal/diffreview/diffreview_test.go)) implements and unit-tests `IsCodeLanding`, `Candidate`/`HasMaintenance`/`FormatDiff`, `BriefInput`/`Brief`, and `Finding`/`EvidenceKey` (`D-DR10`).
  - **c5:** Cancelled (already built in `ee9aa561` and maintained through `65e0e34e`): `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) and the synced pack mirrors under `yolo-packs/tillr/files/local/share/tillr/` are present on `main`.

### Task dr2: Run landing review on the review seat after a green gate for every code landing

First of four slices ([`D-DR16`](./tillr-diff-review.md#D-DR16)). The post-gate landing reader already runs, on charters other than `git-lean`, in `postGateReview` in [`judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go). This slice puts the `review` seat on the build seat's backend ([`OQ-DR1`](./tillr-diff-review.md#OQ-DR1)), refuses to start a landing loop that has no `review` backend, and pins which landings that reader covers (`D-DR7`, `D-DR8`). It changes no review behavior. Criterion verdicts are `dr7`, deferring the `verify` node is `dr8`, and the `git-lean` charter is `dr9`.

The three parts:

1. **Policy file.** Change `seats.review` from `pi` to `pi-build` in `config/tillr/backend-policy.json`. Leave `seats.compliance` alone.
2. **Startup refusal.** In `loopFace` ([`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go)), the policy comes from one of two branches: resolved profile references, or `*policyPath`. Check after both, next to the existing policy checks, and refuse with `failStartup(drain.Usagef(...))` when `policy.SeatList("review")` is empty. Skip the check when `nonLanding` is true.
3. **Tests.** Inject readers through the loop config's `PostGateReaders`, so no backend runs. Record a landing charter whose name is not `git-lean` in the test store: `postGateReviewEnabled` returns false on `git-lean` until `dr9`, and a test there would pass without running anything.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr1`
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/main.go`, `tools/tillr-drain/` (startup test), `tools/tillr-drain/drain/` (tests), `config/tillr/backend-policy.json`, `tools/tillr-drain/README.md`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** `config/tillr/backend-policy.json` maps `seats.review` to `pi-build`, the same backend as `seats.build` ([`OQ-DR1`](./tillr-diff-review.md#OQ-DR1)).
  - **c2:** `tillr-drain loop` on a definition with `completes == "landing"` refuses to start, naming `seats.review`, when the active policy maps no backend to `review`, whether the policy came from a profile or from `--policy`; a non-landing definition starts without one ([Section 5.5](./tillr-diff-review.md#55-failure-cases)). A test covers the refusal and the non-landing case, and `tools/tillr-drain/README.md` states the requirement.
  - **c3:** A drain test on a non-`git-lean` landing charter plants a debug line, has the injected landing reader answer with an `accidental` finding, and asserts that the candidate does not land and the finding reaches the writer; the same candidate with a passing reader lands.
  - **c4:** Drain tests on that charter assert that a documents-only candidate (every changed path a companion plan or live design document) and an automatic revert start zero landing readers, and that a trunk-fixer candidate and a mixed code-plus-`docs/` candidate each start one (`D-DR2`, `D-DR7`, `D-DR8`).
  - **c5:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `just pack-sync` pass.

### Task dr7: Make the post-gate landing review the judge step, so its verdict retires the item's criteria

Second slice ([`D-DR16`](./tillr-diff-review.md#D-DR16); `D-DR3`, `D-DR4`, `D-DR5`). The standalone landing reader returns pass or objection and retires no criterion, so `completeItem` still writes the mechanical stamp. `judgeCandidate` ([`judge.go`](../../tools/tillr-drain/drain/judge.go)) already checks criteria, but `verifyStepOnce` ([`loop.go`](../../tools/tillr-drain/drain/loop.go)) calls it before the gate and only for items that opted in. This slice runs it after the gate for every code landing.

How to build it:

1. **One predicate.** Add one method in `judge_landing.go` (proposed name `landingReviewDue`) that answers whether a candidate gets a landing review after the gate: a landing store, `postGateStage` at `final_merge`, `Landing.Triggered` from `reviewrules.ClassifyCandidate`, a mapped `review` seat, and, until `dr9`, a charter other than `git-lean`. It must not depend on the `compliance` seat, which `postGateReviewEnabled` requires. `dr8` and `dr9` reuse it. Where it answers no, every path stays as it is today, including the opted-in judge before the gate.
2. **Position.** Where it answers yes, skip both calls to `judgeCandidate` that precede the gate in `verifyStepOnce` (the fresh path and the reattached-gate path) and call it once, immediately before `postGateReview`. `verifyNoChange` keeps its own call.
3. **Trigger.** `judgeCandidate` returns early unless `judge_mode` is `agent` or an evaluator or receipt exists. Pass the predicate's answer in as an argument or a `Candidate` field; `drain.Loop` may gain no field.
4. **No second read.** `postGateReview` runs next with the returned candidate, whose `Judge` receipt lets `skipJudgedLandingReader` drop the standalone landing reader. That function compares `receipt.Options.Tree` with the landed tree, but `judgeCandidate` binds `Options.Head` and `Options.Tree` to `WorkerHeadSHA`, and `bindSavedJudge` checks that binding. Keep the binding. Record the gated head and tree the reviewer was shown as separate `JudgeReceipt` fields, and have `skipJudgedLandingReader` accept a match on the gated tree.
5. **Order.** The compliance, plan and audit readers run after this review passes. Do not try to run them beside it.

A `planned-build@v1` candidate still arrives with its `verify` receipt until `dr8`. `judgeCandidate` reuses that receipt, and the standalone reader still runs when the loop added a commit the evaluator did not see.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr2`
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/drain/`, `tools/tillr-drain/internal/diffreview/`, `tools/tillr-drain/README.md`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** After `GatePassed` or `GatePassedInherited` and before `candidateGatedKind` is recorded, a code landing whose item did not opt in to a judge gets exactly one `judgeCandidate` run on the `review` seat; a red gate starts none. A test asserts the order and the count for both an opted-out and an opted-in item.
  - **c2:** The reviewer is given `candidate.diff` in the two labelled parts of `diffreview.FormatDiff` (the writer's commits, then any commit the loop added), the commit message, the item's text and criteria, and the names of the gate checks that passed ([Section 3.1](./tillr-diff-review.md#31-what-the-reviewer-is-given), [Section 6](./tillr-diff-review.md#6-the-brief)).
  - **c3:** On a pass, each `verification-only` criterion is recorded at landing as the reviewer's verdict through `recordLandedJudge`, and the mechanical `Steps.Verdict(VerdictPassed)` stamp is not written; on a documents-only landing the mechanical stamp is unchanged ([Section 7](./tillr-diff-review.md#7-the-record-and-what-finished-means)). An unmet criterion stops the landing and names its `criterion_id`.
  - **c4:** With the `review` backend closed, the gated candidate waits on that backend and does not land. A second land attempt for the same `(item_id, base_sha, gated_tree)` reuses the recorded pass. A loop restarted during a review reattaches to the settled gate and resumes that review without gating again or starting a second one ([Section 5.5](./tillr-diff-review.md#55-failure-cases)).
  - **c5:** A code candidate whose lane was released during trunk replay (`LaneReleasedForReplay`) is not recorded as gated for landing without a review: it stays pending with its settled gate result until it has a lane, and is then reviewed. Today `postGateReview` skips the review in this case and the candidate lands.
  - **c6:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `just pack-sync` pass.

### Task dr8: Run the planned-build verify node as the landing review after the gate

Third slice ([`D-DR16`](./tillr-diff-review.md#D-DR16); `D-DR12`). `settleEvaluator` ([`workflow_evaluator.go`](../../tools/tillr-drain/drain/workflow_evaluator.go)) runs `planned-build@v1`'s `verify` node through `judgeCandidate` before the gate. This slice withholds that node when the landing review will run, and gives the landing review the node's identity and instruction.

How to build it:

1. **When to defer.** Defer only when `dr7`'s predicate answers yes for the candidate and `head != base`. A `no_change` run, a documents-only or out-of-scope candidate, and a `git-lean` store before `dr9` keep `verify` in the graph as today, so no candidate loses its only reader.
2. **The exit.** `planned-build@v1`'s exit lists `verify` in `requires_nodes`, and `finishWorkflow` ([`workflow_exit.go`](../../tools/tillr-drain/drain/workflow_exit.go)) refuses an exit whose required node has not passed (`workflowAttemptDone`). Treat a deferred `verify` as owed after the gate, not as passed: do not write a passing attempt for it.
3. **The receipt.** `attachWorkflowJudge` returns an error when `judge.json` is absent. Allow that only for a deferred evaluator.
4. **The request.** After the gate, build the evaluator request (`Candidate.Evaluator`, with its workflow, node, task and inputs) before calling `judgeCandidate`. Its binding checks need the match, and `settleJudgeFailure` uses it to choose the `verify-not-done` and `plan-wrong:` routes. `judgeCandidate` checks for a closed backend only when `Candidate.Evaluator` is nil, so check the `review` backend for this case too.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr7`
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/drain/`, `tools/tillr-drain/internal/planner/`, `config/tillr/workflows/planned-build@v1.json`, `tools/tillr-drain/README.md`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** A `planned-build@v1` code candidate with `head != base` goes from `work` to the gate with no `verify` run, and gets one review after a green gate that carries the `verify` node's instruction and identity; a red gate returns to the writer with no review run (`D-DR4`, `D-DR12`).
  - **c2:** A `no_change` run (`head == base`), and a candidate for which the landing review will not run, keep `verify` in the graph before the workflow finishes.
  - **c3:** After the gate, an unmet criterion still returns to the writer as `verify-not-done`, `plan-wrong:` still returns to `plan`, and a closed `review` backend holds the gated candidate.
  - **c4:** A candidate whose deferred `verify` has not ended in a pass never lands and never receives the mechanical stamp, including after a loop restart between the gate and the review.
  - **c5:** The `verify` text in `config/tillr/workflows/planned-build@v1.json` says the node runs after the gate for a code landing ([Section 12](./tillr-diff-review.md#12-amendments-owed)); no other file in `config/tillr/workflows/` changes; `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `just pack-sync` pass.

### Task dr3: Return objections to the writer's session and route an identical repeat breaker to the whale

Replace `eval-failed` holds and text-matched verifier triage with uncounted writer-session returns (`D-DR9`), per-path writer routing on multi-writer workflows ([Section 5.2](./tillr-diff-review.md#52-an-objection)), and the wording-independent, whale-routed repeat breaker ([`OQ-DR2`](./tillr-diff-review.md#OQ-DR2), `D-DR10`).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr8`
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/drain/`, `tools/tillr-drain/faults/`, `tools/tillr-drain/holdrules/`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** In `settleJudgeFailure`, `returned.go`, `worker_session.go`, and `landing_call.go`, every landing-review objection (unmet criteria, diff findings, or both) returns uncounted to the writer's retained session under a new run ID (`returned-with-evidence`, or `landing-answer.json` with `kind: "refused"` and `stage: "judge"` on `call-suspends` adapters) instead of holding under `eval-failed`, while preserving `plan-wrong:` return-to-`plan` on `planned-build@v1` (`D-DR9`).
  - **c2:** On a multi-writer workflow (`build-pieces@v1`), an objection carrying only diff findings whose paths belong to a single writing node routes to that node's retained session, and routes to the last writing node's session when findings span writers or a criterion is unmet ([Section 5.2](./tillr-diff-review.md#52-an-objection)).
  - **c3:** Subsequent fresh reviews on the same item receive the prior review objections and the writer's intervening commit message/response as claims to check ([Section 3.1](./tillr-diff-review.md#31-what-the-reviewer-is-given), [Section 6](./tillr-diff-review.md#6-the-brief)).
  - **c4:** `verify_triage.go` computes `diffreview.EvidenceKey` on each landing-review objection in the active chain (reset by `AuthorizeRetry` or a design retry): an objection with a new key returns to the writer regardless of how many earlier objections ran ([rule R1](./tillr-graph-is-the-path.md#1-the-direction-and-the-rules)), while an objection whose `EvidenceKey` matches any earlier objection in the chain - even with different wording or modified file blobs - trips the repeat breaker and routes directly to the whale (`conflict-whale` through `verify-triage` in `faults` and `holdrules`; never `needs you`, `conflict-owner`, or an owner wait, and with zero dismissal mechanism; [`OQ-DR2`](./tillr-diff-review.md#OQ-DR2), `D-DR10`). The breaker record retains the repeated objection and writer's response together so the whale can overrule, land, retry, or split and retry without asking the owner. A landing reader's repeat in `postGateReview` takes the same whale route in place of the owner wait that `stopPostGateForOwner` records.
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

### Task dr9: Turn the landing review on for the git-lean charter

Last slice of the original `dr2` ([`D-DR15`](./tillr-diff-review.md#D-DR15), [`D-DR16`](./tillr-diff-review.md#D-DR16)). `git-lean` is the sole Git landing charter, and `postGateReviewEnabled` turns every post-gate reader off there. Remove the charter condition from `dr7`'s predicate only. Leave `postGateReviewEnabled` as it is, so the compliance, plan and audit readers stay off on `git-lean`.

It follows `dr3` and `dr4` so that a repeated objection or a cannot-judge outcome already has a mover when the review starts running on the main charter. It precedes `dr5`, whose store check would otherwise refuse every `git-lean` code landing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr4`
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/drain/`, `config/tillr/charters/git-lean/README.md`, `docs/roadmap.md`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** On a store whose recorded charter is `git-lean`, a code candidate gets one landing review after a green gate and does not land on an objection; a pass lands with the reviewer's criterion verdicts.
  - **c2:** On that store, no compliance, plan or audit reader starts, and a documents-only candidate and an automatic revert land with no review run.
  - **c3:** On that store, a `planned-build@v1` code candidate gets one review in total, after the gate, and no `verify` run before it.
  - **c4:** `config/tillr/charters/git-lean/README.md`, the `postGateReviewEnabled` comment and the "Judge reuse for post-gate landing review" entry in `docs/roadmap.md` say that `git-lean` runs the landing review and omits the other post-gate readers.
  - **c5:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `just pack-sync` pass.

### Task dr5: Require passing review for code landings in the store and surface review state in why and Observatory

Enforce [Section 7](./tillr-diff-review.md#7-the-record-and-what-finished-means) (`D-DR13`) at the store boundary and expose landing-review state, daily counts, diff findings, and repeated-objection writer responses in `tillr drain why` and `tillr-view`.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** `dr9`
- **Waits on questions:** none
- **Paths:** `tools/tillr/store/`, `tools/tillr-land/land/`, `tools/tillr-item/item/`, `tools/tillr-drain/drain/`, `tools/tillr-view/`, `yolo-packs/tillr/`
- **Criteria:**
  - **c1:** Store migration (`tools/tillr/store/`) and `tools/tillr-land/land/` record `code_landing` (`INTEGER NOT NULL DEFAULT 0`, computed from `base_sha..head_sha` by the same `reviewrules.ClassifyCandidate` landing-review decision that `dr7` uses, `D-DR7`) on `landings`; in `tools/tillr-item/item/terminal_evidence.go` (`checkTerminalEvidence`), when `landings` carries `code_landing = 1` on the item's current landing, transitioning to `landed` is refused (`review-missing`) unless a passing `drain.judge.landed` / `drain.judge.completed` review record binds that candidate's `(item_id, base_sha, gated_tree)`, and a zero-criteria code item with that passing review receipt is allowed to transition to `landed` (`D-DR13`). Legacy/minimal test schemas without `code_landing` remain compatible.
  - **c2:** `tillr drain why` (`tools/tillr-drain/drain/why.go`) reports when a post-gate landing review is running, when a review objected and the writer holds it, when an identical-repeat breaker is routed to the whale (naming `conflict-whale`, never an owner wait), and when a gated candidate waits on a closed `review` backend, and includes today's landing-review counts by outcome plus objections after which the candidate tree changed ([Section 7](./tillr-diff-review.md#7-the-record-and-what-finished-means)).
  - **c3:** `tools/tillr-view` (`item_history.go` and `tools/tillr-view/web/src/components/`) renders each landing review in sequence on the Item page - including top-level diff findings (`category`, `path`, `line`, `what`, `why`), passing notes, and, on an identical repeat ([`OQ-DR2`](./tillr-diff-review.md#OQ-DR2)), the repeated objection alongside the writer's intervening commit message/response - covered by Go and web component tests.
  - **c4:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` and `just pack-sync` pass.

### Task dr6: Record live review-seat spend and land cross-design ledger amendments

Complete the live review measurement of [Section 8](./tillr-diff-review.md#8-cost) and land the cross-design amendments of [Section 12](./tillr-diff-review.md#12-amendments-owed) once `dr1` through `dr5` and `dr7` through `dr9` are on the trunk.

- **Seat:** `docs`
- **Workflow:** `single-worker@v1`
- **After:** `dr5`
- **Waits on questions:** none
- **Paths:** `docs/design/tillr-diff-review.md`, `docs/reference/tillr-judge-and-lifecycle.md`, `docs/design/tillr-graph-is-the-path.md`, `docs/design/tillr-planning-node-model-tiering.md`, `docs/tillr/design-status.md`
- **Criteria:**
  - **c1:** Run at least one live post-gate review on the `review` seat (plus a standing planted-defect fixture check) and record its measured input/output tokens, cost, and latency in [`docs/design/tillr-diff-review.md`](./tillr-diff-review.md) [Section 8](./tillr-diff-review.md#8-cost), updating the `Built` column of `D-DR1` through `D-DR16` (keeping `stage: DESIGN` while [`OQ-DR3`](./tillr-diff-review.md#OQ-DR3) remains blocked).
  - **c2:** Land the [Section 12](./tillr-diff-review.md#12-amendments-owed) amendments in [`docs/reference/tillr-judge-and-lifecycle.md`](../reference/tillr-judge-and-lifecycle.md) ([`OQ-JL1`](../reference/tillr-judge-and-lifecycle.md#decision-ledger), `D-JL1`, `D-JL2`, `D-JL8`, and judge outcome routes), [`docs/design/tillr-graph-is-the-path.md`](./tillr-graph-is-the-path.md) (post-gate code-landing judge rule, `cannot-judge` ending, and finding `(category, path)` in the evidence key), [`docs/design/tillr-planning-node-model-tiering.md`](./tillr-planning-node-model-tiering.md), and [`docs/tillr/design-status.md`](../tillr/design-status.md), passing `uvx vantage-check` across all edited documents.
