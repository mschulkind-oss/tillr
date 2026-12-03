---
title: "Implementation plan: tillr-drain single-job internal package decomposition"
status: accepted
stage: DECIDED
updated: 2026-11-30
planning-actions: none
tags:
  - tillr
  - drain
  - gate
  - architecture
  - testing
  - plan
summary: "Materializes the remaining extractions of docs/design/tillr-drain-package-decomposition.md (E08–E20, E22, and OQ-DPD1 policy task E23; E01–E07 landed, E21 superseded in 1827b94d) into fifteen self-contained build tasks with strict integer layer=<N> headers and conflict-free wave dependencies."
next: "OQ-DPD1 is settled as Option A (all extracted internal/* packages run in pre-merge go-affected). Tasks e09, e10, and e12 are landed; dispatch e08, e11, e13–e20, e22, and e23 immediately."
depends-on:
  - tillr-drain-package-decomposition.md
---

# Implementation plan: tillr-drain single-job internal package decomposition

**Status:** 2026-12-01. Companion implementation plan for [`tillr-drain-package-decomposition.md`](./tillr-drain-package-decomposition.md). Waves 1–4 (`E01`–`E07`) and `e09`, `e10`, `e12` are built on `main`, and `E21` (`internal/startfast`) was superseded in `1827b94d`. [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) is settled as **Option A** (all extracted `tools/tillr-drain/internal/*` packages run in pre-merge `go-affected`; `DeferredProofPackages` keeps only `tillr-drain/drain`), unblocking [`e08`](#task-e08-extract-internalsteps), [`e18`](#task-e18-extract-internalheavyproof), [`e19`](#task-e19-extract-internalremotepush), [`e23`](#task-e23-apply-deferredproofpackages-policy-and-graduate-the-design), and all downstream tasks.

**Design stamped at:** `7d7ebcc00241dd31f0c4d46b4e7ed7debda91c5e`

**Owner rulings vs. designer decisions.** Inherited owner rulings live in [`tillr-drain-package-decomposition.md`](./tillr-drain-package-decomposition.md) ([`R-DPD1`](./tillr-drain-package-decomposition.md#R-DPD1), [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) Option A), [`docs/reference/gate.md`](../reference/gate.md) ([`D-GR47`](../reference/gate.md#D-GR47), [`D-GR54`](../reference/gate.md#D-GR54), [`D-FG1`](../reference/gate.md#D-FG1)), [`fast-gate-tillr-drain-options.md`](../reference/fast-gate-tillr-drain-options.md) ([`OQ-DFG1`](../reference/fast-gate-tillr-drain-options.md#OQ-DFG1) Option C), and [`landing-principles.md`](./landing-principles.md). Every concrete package boundary, integer layer assignment, file split, wave edge, and criterion in [`D-DPD1`](./tillr-drain-package-decomposition.md#D-DPD1)–[`D-DPD14`](./tillr-drain-package-decomposition.md#D-DPD14), [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)–[`D-DPD19`](./tillr-drain-package-decomposition.md#D-DPD19), and this companion plan is a **designer's decision that the owner may overturn**.

> **In short.** Fifteen single-commit `build` tasks finish decomposing `tools/tillr-drain/drain` (`197` non-test `.go` files and `159` `struct Loop` fields at `e83b81e3`) into single-job `tools/tillr-drain/internal/*` packages with strictly increasing integer `layer=<N>` headers (`3` through `13`), ratcheting `drain` down to `<= 45` coordinator `.go` files, `<= 45` `Loop` fields, and `<= 8` mutexes while preserving zero dropped tests and zero multi-lane merge collisions.

**Why it matters.** Waves 1–4 (`E01`–`E07`) proved that extracting leaf and Layer-1/Layer-2 packages behind `drain/*_bridge.go` type aliases lands cleanly alongside active queue traffic, keeps `TestArchitecture` in `< 0.2 s` pre-merge, and restores sub-second pre-merge unit testing on extracted packages (`160` `Test*` functions across `internal/*` on `e83b81e3`). Reconciling the remaining waves against `e83b81e3` ([`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) unblocks three fast extractions (`e09`, `e10`, `e12`) right away while holding subprocess-heavy package deferral cleanly on [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1).

**The shape.** Fifteen tasks under [`## Tasks`](#tasks):

| Task | Wave | Layer | After | Waits on | Deliverable |
| :--- | :---: | :---: | :--- | :--- | :--- |
| [`e09`](#task-e09-extract-internaldocintake-and-make-hold_rules_test-walk-internal-packages) | `5` | `3` | `none` | `none` | `internal/docintake` (`6` whole + `5` split prod files incl. `start_version.go`, `docintake_test.go`) + dynamic `../internal/*` walk in `drain/hold_rules_test.go`. |
| [`e10`](#task-e10-extract-internaltriage) | `6` | `4` | `e09` | `none` | `internal/triage` (`10` prod files, `1` loop-free test file, `CScan = 2`). |
| [`e12`](#task-e12-extract-internallanepool) | `6` | `4` | `e09` | `none` | `internal/lanepool` (`9` prod files, `1` loop-free test file, `0` shared files with `e10`). |
| [`e08`](#task-e08-extract-internalsteps) | `7` | `4` | `e10` | `none` | `internal/steps` (`1` whole + `11` split prod files + `GateOutcome`/`InheritedFailure` + `GateFailingChecks`, `run_output_test.go` + `steps_test.go`, `EdgeB = 0`). |
| [`e11`](#task-e11-extract-internaldesk) | `8` | `5` | `e08`, `e10`, `e12` | `none` | `internal/desk` (`11` prod files, `2` loop-free test files). |
| [`e13`](#task-e13-extract-internalstager) | `9` | `6` | `e11` | `none` | `internal/stager` (`13` prod files incl. `fork_leftover.go`, excl. already-extracted `brief_ending.go`, `2` loop-free test files (`5` `Test*` functions)). |
| [`e14`](#task-e14-extract-internalflowgraph) | `10` | `7` | `e13` | `none` | `internal/flowgraph` (`10` prod files, `4` loop-free test files). |
| [`e15`](#task-e15-extract-internaljudgesettle) | `11` | `8` | `e14` | `none` | `internal/judgesettle` (`20` prod files incl. `gate_recovery.go` + `Candidate` + `returned.go` slices, `0` shared files with `e16`). |
| [`e16`](#task-e16-extract-internalfixerloop) | `11` | `8` | `e14` | `none` | `internal/fixerloop` (`7` prod files, `CScan = 2`, `0` shared files with `e15`). |
| [`e17`](#task-e17-extract-internaltrunkland) | `12` | `9` | `e15`, `e16` | `none` | `internal/trunkland` (`15` prod files incl. `trunk_branch.go`, `8` loop-free test files, `EdgeB = 1`, `CScan = 2`, `trunk_transaction_test.go` path update). |
| [`e18`](#task-e18-extract-internalheavyproof) | `13` | `10` | `e17` | `none` | `internal/heavyproof` (`4` prod files, heavy `Loop` fields/mutexes, `10` loop-free test files incl. `heavy_disable_test.go`, `EdgeB = 2`, `CScan = 2`). |
| [`e20`](#task-e20-extract-internalplanner) | `14` | `11` | `e18` | `none` | `internal/planner` (`plan.go`, `returned_lane.go`, `Decision`, `Pass`, `pendingWork`/`readPending`/`foldPendingHistory`, deferred `E04`–`E07` planner slices, `6` loop-free test files, `CScan = 2`). |
| [`e19`](#task-e19-extract-internalremotepush) | `15` | `12` | `e20` | `none` | `internal/remotepush` (`8` prod files, push `Loop` fields, `4` loop-free test files, `EdgeB = 1`, `CScan = 1`). |
| [`e22`](#task-e22-extract-internalwhyview-and-lock-the-drain-core-ceiling) | `16a` | `13` | `e19` | `none` | `internal/whyview` (`2` prod files, `3` loop-free test files) + `architecture_test.go` ratchet (`<= 45` `drain` coordinator files, `maxLoopFields <= 45`, `maxLoopMutexes <= 8`). |
| [`e23`](#task-e23-apply-deferredproofpackages-policy-and-graduate-the-design) | `16b` | — | `e22` | `none` | Final `DeferredProofPackages` reconciliation in `tools/tillr-gate/goaffected` per [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) Option A + `stage: BUILT` graduation of parent design and plan. |

**Cost.** Fifteen focused single-commit `build` items across `tools/tillr-drain/` and `tools/tillr-gate/` (plus `tools/gate/` `classification_scan_test.go` and `go-test-edges.json` where files move), each verified with targeted subpackage and AST checks rather than whole-module test runs.

**Start at [Ground truth and shared invariants](#ground-truth-and-shared-invariants)** for already-landed waves and structural rules, then **[Tasks](#tasks)** for the synced build items.

**Reads with:** [`tillr-drain-package-decomposition.md`](./tillr-drain-package-decomposition.md) (parent design), [`fast-gate-tillr-drain-options.md`](../reference/fast-gate-tillr-drain-options.md), [`docs/reference/gate.md`](../reference/gate.md) ([`D-GR47`](../reference/gate.md#D-GR47), [`D-GR54`](../reference/gate.md#D-GR54)), and [`landing-principles.md`](./landing-principles.md).

---

## Ground truth and shared invariants

### Already-landed and superseded items at `e83b81e3`

- **Waves 1–4 built (`E01`–`E07`):** `internal/drainmodel` (`59c72862`), `internal/procguard` (`ab7bf375`), `internal/boundary` (`e60c543a`), `internal/storelog` (`c7c6a8a1`), `internal/runhistory` (`a9e77e15`), `internal/policy` (`35abb81a`), and `internal/gatespans` (`2527c9ca`) are live on `main`, alongside `CheckDrainTestParity` in [`tools/tillr-gate/goaffected/parity.go`](../../tools/tillr-gate/goaffected/parity.go), `TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go), `TestDrainSubpackageIsolation` in [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go), and seat brief enforcement in [`config/tillr/brief-template.md`](../../config/tillr/brief-template.md) ([`D-DPD15`](./tillr-drain-package-decomposition.md#D-DPD15)).
- **`E21` (`internal/startfast`) superseded in `1827b94d` ([`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)):** Commit `1827b94d` retired the 10 shadow fast-start `.go` files and 10 `*_test.go` files (recorded in [`tools/tillr-drain/retired-tests.json`](../../tools/tillr-drain/retired-tests.json)) and extracted `tools/tillr-drain/internal/bgactors/` (alongside `internal/stagelaunch/` in `345d995c`). Task `e09` folds `start_version.go` into `internal/docintake`; `start_coordinator.go` and `start_stage.go` remain in `drain`'s coordinator core.

### Invariants every extraction task (`e08`–`e22`) must preserve

1. **Upward-import ban and strict integer `layer=<N>` DAG (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Every new `tools/tillr-drain/internal/<pkg>/doc.go` must begin with `// tillr-arch: layer=<N> imports=<csv>` using the exact integer layer in [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16) (`3` through `13`). Every `internal/*` import in code or tests must appear in `imports=` and satisfy `target.layer < decl.layer`; no `internal/*` package or test may import `github.com/mschulkind-oss/tillr-drain/drain` or `github.com/mschulkind-oss/tillr-drain` ([`D-GR47`](../reference/gate.md#D-GR47)). Tasks `e08`–`e20` must **not** edit `tools/tillr-drain/architecture_test.go`.
2. **Thin `drain/<pkg>_bridge.go` files (`checkBridgeAST` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Each extraction adds `tools/tillr-drain/drain/<pkg>_bridge.go` containing only `type X = <pkg>.X` aliases, `const`/`var` re-exports, `init`, and `<= 10`-line forwarding functions. Any `*Loop`-coupled or higher-layer helper split out of a mixed file stays in its already-allowlisted `drain/*.go` filename rather than in `*_bridge.go`.
3. **Whole-file loop-free test moves and zero dropped tests (`CheckDrainTestParity` in [`tools/tillr-gate/goaffected/parity.go`](../../tools/tillr-gate/goaffected/parity.go)).** Move only whole `*_test.go` files that have zero `Loop` / `passFixture` / `loopHeld` / `applyPlan` / `package drain_test` coupling; keep `Loop`-coupled integration test files untouched in `tools/tillr-drain/drain/` ([`D-GR47`](../reference/gate.md#D-GR47)). Never delete, weaken, or rename any `Test*` function across `tools/tillr-drain/...`.
4. **Cross-module `classification_scan_test.go`, `go-test-edges.json`, and pack mirror sync.** Whenever a file listed in `classification_scan_test.go` moves to `internal/<pkg>/`, update its path and exported symbol names across all three copies ([`tools/gate/classification_scan_test.go`](../../tools/gate/classification_scan_test.go), [`tools/tillr-gate/classification_scan_test.go`](../../tools/tillr-gate/classification_scan_test.go), and [`tools/tillr-drain/drain/classification_scan_test.go`](../../tools/tillr-drain/drain/classification_scan_test.go)). Whenever a moved test file owns a `build_tests` entry in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), move that test's package key to `"github.com/mschulkind-oss/tillr-drain/internal/<pkg>"`. Run `just format` and `just pack-sync` at the end of every task, and never edit [`tillr-drain-package-decomposition.md`](./tillr-drain-package-decomposition.md) before Task `e23` so `**Design stamped at:**` stays valid.

---

## Tasks

### Task e09: Extract internal/docintake and make hold_rules_test walk internal packages

Implement `E09` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 9, [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16), and [`D-DPD17`](./tillr-drain-package-decomposition.md#D-DPD17)) by extracting `tools/tillr-drain/internal/docintake/` at `layer=3`:

- Create `tools/tillr-drain/internal/docintake/doc.go` declaring `// tillr-arch: layer=3 imports=drainmodel,procguard,boundary,storelog,runhistory,gatespans,splitclosing` (trimmed to lower-layer `0`–`2` `internal/*` imports actually referenced, alongside leaf packages `fixer` and `workflow`), and move `6` Layer-3-clean production files whole-file out of `drain/` into `tools/tillr-drain/internal/docintake/`: `questions.go` (exporting `FirstUnanswered`, `WithoutQuestions`, `NewSavedQuestions`, and `SavedVantageQuestions` with `SyncIndexHint()`), `start_version.go` (folded from superseded `E21`, exporting `VersionSchema` fields `ItemColumns`, `HasCriteria`, `HasClaimClass`, `HasEdges`, and `HasEdgeKind`, updating `schema.hasEdgeKind` to `schema.HasEdgeKind` in `drain/after_edge_test.go`), `icebox.go` (`CheckIceboxHold` and `IceboxHoldReason` taking scalar `itemID, state, designDoc string` instead of `drain`'s `itemRow`), `request.go` (`RequestTask(title string)`, `ValidateRequest`, and `BlobAt` parameterized by a `git` callback), `idea.go` (`IdeaIntake`, `IdeaIntakeResult`, `ReadIdeaIntake`, `ReadAllIdeaIntakes`, `IdeaIntakeFor`, `IdeaTask(ctx, root, storePath, id string)`, `ValidateIdea`, and `IdeaBlocksAt` parameterized by a `git` callback), and `prose_rewrite.go` (`ProseRewriteTask(ctx, root, id, bodyRef string)` and `ValidateProseRewrite` parameterized by a `git` callback).
- Split the `5` mixed files between `tools/tillr-drain/internal/docintake/` and their already-allowlisted `drain/*.go` counterparts, re-exporting types, constants, variables, and `<= 10`-line forwarding wrappers via `tools/tillr-drain/drain/docintake_bridge.go`:
  - `definition.go`: move `ReasonDesignUnderComment`..`ReasonIcebox`, `LandingHolds`, `GeneralHolds` (including `drainmodel.ReasonRunLost` and `drainmodel.ReasonObstacleAccess`), `HasPrerequisite`, `FinishedState`, `ClosedState`, `BlockerSatisfied`, `EdgeSatisfied`, `HoldEnabled`, `RequireHold`, and `DefaultDefinition` to `internal/docintake/definition.go` (adding the `31` `Reason*` and `2` `Stop*` string constants still only declared in `drain/*.go` to `internal/drainmodel/constants.go` so `LandingHolds` and `GeneralHolds` use named constants without editing `loop.go`, `plan.go`, `judge.go`, `blocked.go`, or `obstacle_hold.go`); keep `(*planner).rules()`, `(*planner).lands()`, `(*planner).finished()`, and `definitionWork` in `drain/definition.go` until `e20`.
  - `definition_already_fixed.go`: move `EvidenceClaimsAlreadyFixed`, `EvidenceCommits`, and `ClaimCheck` to `internal/docintake/definition_already_fixed.go`; keep `*Loop` closing-check and verification methods in `drain/definition_already_fixed.go`.
  - `definition_hold.go`: move `ClearCurrentFault` and `ExaminedLanding` (using `runhistory.ItemFault`, `ItemFaultKind`, `ItemFaultClearedKind`, and `ExaminationDoneKind`) to `internal/docintake/definition_hold.go`; keep `(*Loop).settleDefinitionHolds(ctx, SyncOutcome)` in `drain/definition_hold.go`.
  - `document_prerequisite.go`: move `ReasonTriageNoBlock`, `DocumentPrerequisites`, `DocumentPrerequisitesFromInputs` (accepting `isGenerated func(string) bool`, wired to `IsGeneratedItem` in `drain/docintake_bridge.go`), `RequestVersion`, `RequestVersionFromStored`, `TriageDocument`, `TriageTask(itemID, title, bodyRef, seat, workflow string)`, and `ValidateTriage` to `internal/docintake/document_prerequisite.go`; keep `(*planner).triageDecision` in `drain/document_prerequisite.go` until `e20`.
  - `split.go`: move `ReasonSplitCallDesign`, `SplitStatementFile`, `ParseSplitStatement`, `CheckSplitJSONSurrogates`, `CheckSplitJSONKeys`, `SplitClosingHoldPresentation`, `ReadItemTitles`, `ReadItemTitlesFor`, `FormatSplitCounts`, `SplitCallWhyText`, `S1Signal`, `S1Holds`, `ReadSplitCallsForPlanner`, `ReadSplitCallsForPlannerForItems`, `ReadSplitCallFindings` (decoding `storelog.RefusalKind` payloads directly), `SplitCallOutputPath`, `SplitCallBriefTask`, `SplitCallBriefCriteria`, `SplitCallBriefFacts`, `SplitCallBriefSettled`, `ParseNoSplitReport`, `ExtractFencedJSON`, and `DecodeSplitAnswerRaw` to `internal/docintake/split.go`; keep `FileSplit`, `splitWait`, `decorateSplitParents`, `reconstructSplitCallWorkerSession`, `(*planner).splitCallDecision`, `splitClosingState`, and `*Loop` split-call/split-closing methods in `drain/split.go`.
- Keep `definition_hook_parity_test.go` (`1` `Test*` function, `TestTillrLoopDefinitionHookFlagParity`, coupled to `passFixture`, `ProcessSteps`, and `Candidate`) and all other fixture-coupled `drain/*_test.go` files unchanged in `tools/tillr-drain/drain/` (`0` moved `drain/*_test.go` files), and add fast loop-free unit tests in `tools/tillr-drain/internal/docintake/docintake_test.go` covering the extracted Layer-3 rules, parsers, and readers.
- Replace the hardcoded `reasonSubpackageDirs` slice in `tools/tillr-drain/drain/hold_rules_test.go` (`allExportedReasons`) with dynamic `os.ReadDir("../internal")` discovery ordered by `// tillr-arch: layer=<N>` (skipping `testinputs` and scanning leaf packages `../workflow` and `../fixer` plus lower-layer `internal/*` packages before higher layers and `.`), and exclude `endeddispose.ReasonTrunkContains` (`"trunk-contains"`) and `endeddispose.ReasonCustodyTransferred` (`"custody-transferred"`) — non-hold `drain.ended-work-pruned` ref-prune reasons — in both `tools/tillr-drain/drain/hold_rules_test.go` and `tools/tillr-drain/drain/definition_test.go` (`nonHolds`) so no later concurrent wave (`e10` || `e12`, `e15` || `e16`) needs to edit `hold_rules_test.go`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/docintake && go -C tools/tillr-drain test ./drain -run '^Test(AllDefinedHoldReasonsAreClassified|LandingHoldsRequireLandingDefinition|PendingLandingHoldsAreDefinitionScoped|DurableLandingHoldRejectsHookDefinition|EveryReasonConstantHasAHoldRule|HoldRuleCheckFailsForAnUnlistedReason)$'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/docintake` compiles and passes loop-free unit tests (`docintake_test.go`) at `// tillr-arch: layer=3` with zero `drain` or root `tillr-drain` imports, while `definition_hook_parity_test.go` stays in `tools/tillr-drain/drain/` and `drain/docintake_bridge.go` passes `TestArchitecture` (`checkBridgeAST` and `checkDrainFiles`) without editing `tools/tillr-drain/architecture_test.go`.
  - **c2:** `tools/tillr-drain/drain/definition_test.go` (`TestAllDefinedHoldReasonsAreClassified`, `TestLandingHoldsRequireLandingDefinition`, `TestPendingLandingHoldsAreDefinitionScoped`, `TestDurableLandingHoldRejectsHookDefinition`) and `tools/tillr-drain/drain/hold_rules_test.go` (`TestEveryReasonConstantHasAHoldRule`, `TestHoldRuleCheckFailsForAnUnlistedReason`) pass with `internal/docintake/definition.go`, excluding non-hold `endeddispose` ref-prune constants and dynamically discovering `../internal/*` packages ordered by `// tillr-arch: layer=<N>` so future `internal/*` extractions need no edits to `hold_rules_test.go`.
  - **c3:** Zero `Test*` functions are dropped across `tools/tillr-drain/...`, and `just format` + `just pack-sync` leave the pack mirror clean.

### Task e10: Extract internal/triage

Implement `E10` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 10 and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/triage/` at `layer=4` (concurrent-safe with `e12`):

- Create `tools/tillr-drain/internal/triage/doc.go` declaring `// tillr-arch: layer=4 imports=drainmodel,invariants,openquestions,settleddecisions,boundary,storelog,runhistory,policy,docintake` (trimming to referenced lower-layer `0`–`3` packages) and move `blocked.go`, `blocked_repeat.go`, `defect.go`, `obstacle.go`, `answered_obstacle.go`, `obstacle_hold.go`, `obstacle_route.go`, `owner_question.go`, `owner_answer.go`, and `owner_migration.go`, keeping `*Loop`-, `Decision`-, or desk-continuation wrappers in their allowlisted `drain/*.go` files and re-exporting triage types/reasons/functions via `tools/tillr-drain/drain/triage_bridge.go` (`0` edits to `drain/loop.go`, `drain/hold_rules_test.go`, `tools/gate/go-test-edges.json`, or any file touched by `e12`).
- Move loop-free `next_actor_test.go` (`2` `Test*` functions) to `tools/tillr-drain/internal/triage/`, keeping `blocked_closed_test.go` and `obstacle_test.go` in `tools/tillr-drain/drain/`.
- Update `obstacle_hold.go` and `obstacle_route.go` path and symbol entries across `tools/gate/classification_scan_test.go`, `tools/tillr-gate/classification_scan_test.go`, and `tools/tillr-drain/drain/classification_scan_test.go`.

- **Seat:** `build`
- **After:** `e09`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/triage && go -C tools/tillr-drain test ./drain -run '^Test(Classification|EveryHoldReason|HoldReasons)' && go -C tools/tillr-gate test . -run '^TestClassification' && go -C tools/gate test . -run '^TestClassification'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/triage` compiles and passes `next_actor_test.go` at `// tillr-arch: layer=4` with zero `drain` imports and zero shared-file overlap with Task `e12`, and `drain/triage_bridge.go` passes `TestArchitecture`.
  - **c2:** All three `classification_scan_test.go` suites (`tools/gate`, `tools/tillr-gate`, and `tools/tillr-drain/drain`) and `hold_rules_test.go` pass against `internal/triage/obstacle_hold.go` and `internal/triage/obstacle_route.go`, with zero dropped `Test*` functions and clean `just format` + `just pack-sync`.

### Task e12: Extract internal/lanepool

Implement `E12` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 12 and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/lanepool/` at `layer=4` (concurrent-safe with `e10`):

- Create `tools/tillr-drain/internal/lanepool/doc.go` declaring `// tillr-arch: layer=4 imports=drainmodel,endeddispose,worktreebudget,procguard,boundary,storelog,runhistory,splitclosing,docintake` (trimming to referenced lower-layer `0`–`3` packages; inject `acquireStageLock` as a function parameter on `ended_item_lane.go` wired in `drain/lanepool_bridge.go`, or declare `stagelaunch` at Layer `3`, keeping all imports strictly `< 4`).
- Move `lane_base.go`, `lane_rotation.go`, `preserved.go`, `preserved_lane.go`, `preserve_hold.go`, `ended_item_lane.go`, `refs.go`, `dirty_hold.go`, and `stale_base.go` into `tools/tillr-drain/internal/lanepool/` (keeping any `*Loop`-bound wrappers in allowlisted `drain/` files) plus `tools/tillr-drain/drain/lanepool_bridge.go`, touching `0` gate edge tables, `0` `classification_scan_test.go` files, `0` `drain/loop.go` lines, and `0` files touched by `e10`.
- Move loop-free `preserved_lane_test.go` (`1` `Test*` function) to `tools/tillr-drain/internal/lanepool/`, keeping `preserved_conflict_test.go`, `preserved_index_test.go`, and `preserved_test.go` in `tools/tillr-drain/drain/`.

- **Seat:** `build`
- **After:** `e09`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/lanepool && go -C tools/tillr-drain test ./drain -run '^Test(EveryHoldReason|HoldReasons)'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/lanepool` compiles and passes `preserved_lane_test.go` at `// tillr-arch: layer=4` with zero `drain` imports and zero shared files with `e10`, and `drain/lanepool_bridge.go` passes `TestArchitecture`.
  - **c2:** `hold_rules_test.go` passes with `Reason*` constants in `internal/lanepool`, zero `Test*` functions are dropped across `tools/tillr-drain/...`, and `just format` + `just pack-sync` are clean.

### Task e08: Extract internal/steps

Implement `E08` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 8, [`D-DPD9`](./tillr-drain-package-decomposition.md#D-DPD9), [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16), and [`D-DPD18`](./tillr-drain-package-decomposition.md#D-DPD18)) by extracting `tools/tillr-drain/internal/steps/` at `layer=4` per the owner's ruling on [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1):

- Create `tools/tillr-drain/internal/steps/doc.go` declaring `// tillr-arch: layer=4 imports=drainmodel,procguard,boundary,storelog,runhistory,policy,gatespans` (trimmed to referenced `internal/*` packages with `layer < 4`, alongside leaf packages such as `remotesync`), and move `run_output.go` whole-file (`RunStreamLocator`, `RunOutputDir`, `RunOutputFiles`, `RunOutputTail`) out of `drain/` into `tools/tillr-drain/internal/steps/`.
- Keep `Candidate` in `drain/loop.go` (until `e15`), `Steps` in `drain/loop.go`, `ReplayStep` in `drain/trunk.go`, and `type ProcessSteps struct` in `drain/steps.go` (so `drain.ProcessSteps` continues to implement `drain.Steps` and `drain.ReplayStep` over `drain.Candidate` without rewriting ~180 mock methods in `drain/*_test.go`, and so existing `*ProcessSteps` methods in `7` non-`e08` `drain/*.go` files — `events.go`, `gate_recovery.go`, `fixer_gate.go`, `gate_stall.go`, `heavy_revert.go`, `gatespans_bridge.go`, and `procguard_bridge.go` — remain valid Go). Split `steps.go`, `step_check.go`, `adapter_build.go`, `claim_gate.go`, `hooks.go`, `hook_completion.go`, `resume.go`, `stop.go`, `landing_measurements.go`, `gate_start_error.go`, `sync.go`, `drain/loop.go`, and `drain/returned.go` so Layer-4 value types and standalone step/subprocess/hook/claim-gate/measurement/gate-start-error/sync primitives live in `tools/tillr-drain/internal/steps/` (parameterized by Layer-4 `CandidateInfo`/`Config` value structs or scalar arguments, matching [`D-DPD14`](./tillr-drain-package-decomposition.md#D-DPD14)):
  - From `drain/loop.go`: `GateOutcome` (exporting `Finish`, `ForkConflicts`, `Unfinished`, and `UnansweredFork`, updating callers in `drain/steps.go`, `drain/fixer_gate.go`, `drain/fork_drift.go`, `drain/loop.go`, `drain/trunk.go`, and `drain/gate_timing_test.go`), `InheritedFailure`, and step outcome constants (`GatePassed`, `GatePassedInherited`, `GateFailed`, `GateErrored`, `LandLanded`, `LandRefused`, `LandSquashConflict`, `VerdictPassed`, `ScopeEscape`).
  - From `drain/returned.go`: `GateFailingChecks(runDir, runID string) []runhistory.EndingCheck` (so `e15` has `0` `CScan` edits).
  - From the `11` split `e08` files: `LandOutcome`, `LandObservation`, `LandLockEvent`, `LandingMeasurementError`, `SyncOutcome`, `SyncSkippedBlock`, `ClaimGate`, `HookFlags`, `CompletionFault`, `CompleteItemAnswer`, `ParseCompleteItemAnswer`, `StepBuildEnv`, `GateStartErrorDetail`, `IsGateStartErrorDetail`, `GateStartError`, `GateFaultCandidateHead`, `RunStep`, `ResumeSpec`, `ResumeConfig`, `ResumeResult`, `StoreLanes`, `ReadRunForResume`, `RefuseJudged`, `ResumeRequest`, `BoundaryFor`, `LaneFileValue`, `StopConfig`, `StopReport`, `WithRunStartLock`, and pure `steps.go`/`step_check.go`/`adapter_build.go`/`hooks.go`/`hook_completion.go`/`stop.go`/`sync.go` helpers; keep `*ProcessSteps` `drain.Steps`/`drain.ReplayStep` methods, `*Loop` methods, and `rederiveFence` in their already-allowlisted `drain/*.go` files, bridged via `tools/tillr-drain/drain/steps_bridge.go` (`=` type aliases, `const`/`var` re-exports, and `<= 10`-line forwarding wrappers passing `TestArchitecture` without editing `tools/tillr-drain/architecture_test.go`).
- Move only the `1` loop-free, `ProcessSteps`-free, `Candidate`-free whole test file (`run_output_test.go`, `4` `Test*` functions, with a local `scratchUnderDurable(t)` helper in `tools/tillr-drain/internal/steps/scratch_test.go`) to `tools/tillr-drain/internal/steps/`, and add fast loop-free unit tests in `tools/tillr-drain/internal/steps/steps_test.go` covering the extracted Layer-4 primitives. Keep all `11` remaining test files (`29` `Test*` functions; `33` total across the `12` originally listed files) untouched in `tools/tillr-drain/drain/`: `5` `Loop`-/fixture-coupled (`claim_gate_test.go`, `hook_completion_pause_test.go`, `hooks_test.go`, `landing_measurements_test.go`, `stop_exit_test.go`), `2` `HeavyRunner`-/`loopHeld`-coupled (`heavy_order_test.go`, `heavy_progress_event_test.go`), and `4` `ProcessSteps`-/`Candidate`-coupled (`adapter_build_test.go`, `hook_completion_check_test.go`, `inherited_verdict_test.go`, `land_reason_trace_test.go`), alongside `gate_started_internal_test.go`, `step_check_test.go`, `sync_roadmap_order_test.go`, `sync_scope_test.go`, and `sync_trace_test.go`.
- Keep `TestHeavyProcessRunsAffectedChecksFirst` in `"github.com/mschulkind-oss/tillr-drain/drain"` in `tools/gate/go-test-edges.json` (`EdgeB = 0`, because `heavy_order_test.go` stays in `drain/`), update `returned.go` (`GateFailingChecks`) and any moved `steps.go` `classifyCheck` call sites across all three `classification_scan_test.go` files (keeping `drain/steps.go` entries for any `classifyCheck` sites that stay in `drain/steps.go`), and keep `internal/steps` out of `DeferredProofPackages` in `tools/tillr-gate/goaffected/select.go` per [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) Option A (runs in pre-merge `go-affected`).

- **Seat:** `build`
- **After:** `e10`
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/steps && go -C tools/tillr-gate test ./goaffected && go -C tools/tillr-drain test ./drain -run '^TestClassification' && go -C tools/tillr-gate test . -run '^TestClassification' && go -C tools/gate test . -run '^TestClassification'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/steps` compiles and passes `run_output_test.go` (`4` `Test*` functions) plus loop-free `steps_test.go` unit tests at `// tillr-arch: layer=4` with `GateOutcome`, `InheritedFailure`, and `GateFailingChecks` owned by `internal/steps`, zero `drain` imports, `ProcessSteps` and `Candidate` retained in allowlisted `drain/` files, the `11` coupled test files (`29` `Test*` functions) kept untouched in `drain/`, and `drain/steps_bridge.go` passing `TestArchitecture` without editing `tools/tillr-drain/architecture_test.go`.
  - **c2:** All three `classification_scan_test.go` suites pass for `GateFailingChecks` in `internal/steps` and for `steps.go`, `TestHeavyProcessRunsAffectedChecksFirst` remains in `drain/` in `tools/gate/go-test-edges.json` (`EdgeB = 0`), and `DeferredProofPackages` in `tools/tillr-gate/goaffected/select.go` matches the owner's [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) ruling with zero dropped `Test*` functions and clean `just format` + `just pack-sync`.

### Task e11: Extract internal/desk

Implement `E11` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 11 and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/desk/` at `layer=5`:

- Create `tools/tillr-drain/internal/desk/doc.go` declaring `// tillr-arch: layer=5 imports=drainmodel,procguard,boundary,storelog,runhistory,policy,docintake,steps,triage` (trimming to referenced packages `< 5`) and move `comments.go`, `comment_intake.go`, `comment_observatory.go`, `designer.go`, `designer_compaction.go`, `design_answer.go`, `design_continuation.go`, `design_repeat.go`, `design_retry.go`, `design_transport_error.go`, and `design_unanswered.go`, keeping `*Loop` pass/dispatch continuation glue in allowlisted `drain/` files and re-exporting via `tools/tillr-drain/drain/desk_bridge.go`.
- Move loop-free `comment_observatory_test.go` and `designer_response_test.go` (`4` `Test*` functions) to `tools/tillr-drain/internal/desk/`, keeping `designer_compaction_recovery_test.go`, `designer_retire_test.go`, and `designer_snapshot_test.go` in `tools/tillr-drain/drain/`.

- **Seat:** `build`
- **After:** `e08`, `e10`, `e12`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/desk`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/desk` compiles and passes `comment_observatory_test.go` and `designer_response_test.go` at `// tillr-arch: layer=5` with zero `drain` imports, and `drain/desk_bridge.go` passes `TestArchitecture`.
  - **c2:** Zero `Test*` functions are dropped across `tools/tillr-drain/...`, and `just format` + `just pack-sync` leave the pack mirror clean.

### Task e13: Extract internal/stager

Implement `E13` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 13, [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16), and [`D-DPD19`](./tillr-drain-package-decomposition.md#D-DPD19)) by extracting `tools/tillr-drain/internal/stager/` at `layer=6`:

- Create `tools/tillr-drain/internal/stager/doc.go` declaring `// tillr-arch: layer=6 imports=drainmodel,openquestions,procguard,boundary,briefending,evidencebrief,storelog,runhistory,policy,gatespans,docintake,steps,triage,lanepool,desk` (trimming to referenced packages `< 6`; `brief_ending.go` is already extracted to `tools/tillr-drain/internal/briefending/brief_ending.go` at `layer=1` with `drain/brief_ending_bridge.go`, so import `internal/briefending` instead of moving `brief_ending.go`) and move the `13` production files (`stage.go`, `plain_stage.go`, `retry_brief.go`, `node_brief.go`, `lane_copy.go`, `fork_checkout.go`, `fork_check_triage.go`, `fork_drift.go`, `fork_leftover.go`, `held_fork.go`, `held_fork_inputs.go`, `held_lane.go`, and `held_lane_liveness.go`), keeping `Workflow`/`WorkerSession` or `*Loop`-coupled wrappers behind scalar/interface parameters or in allowlisted `drain/*.go` files until `e14` and bridging via `tools/tillr-drain/drain/stager_bridge.go`.
- Move only the `2` loop-free whole test files (`fence_test.go` with `4` `Test*` functions and `stage_questions_context_test.go` with `1` `Test*` function; `5` `Test*` functions total) to `tools/tillr-drain/internal/stager/`, adjusting `Template`'s relative path in `fence_test.go` for `internal/stager/`, adding local `scratchUnderDurable`/`runGit`/`writeForkFile`/`writeForkSafe` test helpers in `internal/stager/`, and retaining non-`Test*` `stagingFixture`/`newStagingFixture`/`seedStagedItem` helpers in `drain/` (called by `drain/lane_target_stale_test.go` and `drain/node_scope_test.go`). Keep the `8` `Loop`-, fixture-, `ProcessSteps`-, `pendingWork`-, or `package drain_test`-coupled test files (`brief_ending_test.go`, `brief_worker_text_test.go`, `fork_leftover_test.go`, `fork_safety_test.go`, `gate_refusal_detail_test.go`, `install_defaults_test.go`, `patch_moves_test.go`, `plain_stage_refusal_test.go`; `14` `Test*` functions; `19` total across the `10` originally listed files) untouched in `tools/tillr-drain/drain/` alongside `fork_test.go`, `heartbeat_busy_test.go`, `stage_conflict_brief_test.go`, and `startup_owner_test.go`.
- Update any moved `fork_drift.go` path and symbol entries across all three `classification_scan_test.go` files (keeping `drain/fork_drift.go` entries for `settleGateFailure` and `markForkGateUnanswered` if they remain as `*Loop` methods in allowlisted `drain/fork_drift.go`).

- **Creates:** `tools/tillr-drain/internal/stager/`
- **Seat:** `build`
- **After:** `e11`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/stager && go -C tools/tillr-drain test ./drain -run '^TestClassification' && go -C tools/tillr-gate test . -run '^TestClassification' && go -C tools/gate test . -run '^TestClassification'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/stager` compiles and passes the `2` moved loop-free test files (`fence_test.go`, `stage_questions_context_test.go`; `5` `Test*` functions) at `// tillr-arch: layer=6` with zero `drain` or `flowgraph` imports, importing already-extracted `internal/briefending` (`layer=1`), keeping the `8` coupled test files (`14` `Test*` functions) untouched in `drain/`, and `drain/stager_bridge.go` passes `TestArchitecture` without editing `tools/tillr-drain/architecture_test.go`.
  - **c2:** All three `classification_scan_test.go` suites pass for `fork_drift.go`, zero `Test*` functions are dropped across `tools/tillr-drain/...`, and `just format` + `just pack-sync` are clean.

### Task e14: Extract internal/flowgraph

Implement `E14` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 14 and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/flowgraph/` at `layer=7`:

- Create `tools/tillr-drain/internal/flowgraph/doc.go` declaring `// tillr-arch: layer=7 imports=drainmodel,boundary,storelog,runhistory,policy,joinmerge,splitclosing,docintake,steps,triage,lanepool,stager` (trimming to referenced packages `< 7`) and move `workflow.go`, `workflow_defaults.go`, `workflow_evaluator.go`, `workflow_exit.go`, `workflow_exit_record.go`, `workflow_failover.go`, `workflow_order.go`, `graph_proposal.go`, `node_outputs.go`, and `worker_session.go`, keeping `*Loop` pass/settlement glue in allowlisted `drain/*.go` files and bridging via `tools/tillr-drain/drain/flowgraph_bridge.go`.
- Move the `4` loop-free whole test files (`workflow_check_test.go`, `workflow_cost_test.go`, `workflow_expansion_contract_test.go`, `workflow_expansion_test.go`; `16` `Test*` functions) to `tools/tillr-drain/internal/flowgraph/`, keeping `worker_session_interrupted_test.go` in `tools/tillr-drain/drain/`.

- **Seat:** `build`
- **After:** `e13`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/flowgraph`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/flowgraph` compiles and passes all `4` moved test files (`16` `Test*` functions) at `// tillr-arch: layer=7` importing `stager` strictly downward with zero `drain` imports, and `drain/flowgraph_bridge.go` passes `TestArchitecture`.
  - **c2:** Zero `Test*` functions are dropped across `tools/tillr-drain/...`, and `just format` + `just pack-sync` leave the pack mirror clean.

### Task e15: Extract internal/judgesettle

Implement `E15` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 15, [`D-DPD12`](./tillr-drain-package-decomposition.md#D-DPD12), and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/judgesettle/` at `layer=8` (concurrent-safe with `e16`):

- Create `tools/tillr-drain/internal/judgesettle/doc.go` declaring `// tillr-arch: layer=8 imports=drainmodel,boundary,diffreview,storelog,runhistory,policy,gateland,joinmerge,reviewcheck,postgatereview,conflictcheck,docintake,steps,triage,lanepool,desk,stager,flowgraph` (trimming to referenced packages `< 8`) and move `parallel.go`, `parallel_failover.go`, `parallel_restart.go`, `judge.go`, `judge_landing.go`, `settle_judge.go`, `paused_judge_unreadable.go`, `restart_judge.go`, `verify_return.go`, `verify_triage.go`, `landing_call.go`, `landing_call_lifecycle.go`, `worker_gate.go`, `commit_continuation.go`, `completion_handoff.go`, `missing_candidate.go`, `retry_candidate.go`, `retry_supersede.go`, `test_fix_hold.go`, and `gate_recovery.go`, plus `Candidate` from `drain/loop.go` and `Candidate`-coupled `returned.go` slices deferred from `E05`, keeping `*Loop`-coupled pass orchestration in allowlisted `drain/` files and bridging via `tools/tillr-drain/drain/judgesettle_bridge.go`.
- Keep `passFixture`-coupled `judge_recovery_test.go`, `gate_recovery_test.go`, and multi-pass judge/parallel tests in `tools/tillr-drain/drain/`, add focused loop-free unit tests in `tools/tillr-drain/internal/judgesettle/`, and touch `0` `classification_scan_test.go` files (`GateFailingChecks` already moved in `e08`), `0` `go-test-edges.json` entries, and `0` files touched by concurrent `e16`.

- **Seat:** `build`
- **After:** `e14`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/judgesettle && go -C tools/tillr-drain test ./drain -run '^Test(EveryHoldReason|HoldReasons)'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/judgesettle` owns `Candidate` and compiles and passes its unit tests at `// tillr-arch: layer=8` with zero `drain` or `fixerloop` imports and zero shared files with `e16`, and `drain/judgesettle_bridge.go` passes `TestArchitecture`.
  - **c2:** `hold_rules_test.go` passes with `Reason*` constants in `internal/judgesettle`, zero existing `Test*` functions are dropped across `tools/tillr-drain/...`, and `just format` + `just pack-sync` are clean.

### Task e16: Extract internal/fixerloop

Implement `E16` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 16 and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/fixerloop/` at `layer=8` (concurrent-safe with `e15`):

- Create `tools/tillr-drain/internal/fixerloop/doc.go` declaring `// tillr-arch: layer=8 imports=drainmodel,boundary,storelog,runhistory,gatespans,faultclear,docintake,steps,triage,lanepool,stager,flowgraph` (trimming to referenced packages `< 8`) and move `fixer_gate.go`, `fixer_paths.go`, `fixer_rebase.go`, `fixer_resolve.go`, `fixer_settle.go`, `fixer_wait.go`, and `flaky_repair.go`, keeping `*Loop`-coupled wrappers in allowlisted `drain/` files (`0` edits to `drain/loop.go`, `0` edits to `tools/gate/go-test-edges.json`, and `0` files shared with `e15`) and bridging via `tools/tillr-drain/drain/fixerloop_bridge.go`.
- Keep `passFixture`/`applyPlan`-coupled `flaky_repair_test.go` in `tools/tillr-drain/drain/`, add focused loop-free unit tests in `tools/tillr-drain/internal/fixerloop/`, and update `fixer_gate.go` and `fixer_resolve.go` across all three `classification_scan_test.go` files.

- **Seat:** `build`
- **After:** `e14`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/fixerloop && go -C tools/tillr-drain test ./drain -run '^TestClassification' && go -C tools/tillr-gate test . -run '^TestClassification' && go -C tools/gate test . -run '^TestClassification'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/fixerloop` compiles and passes its unit tests at `// tillr-arch: layer=8` with zero `drain` or `judgesettle` imports and zero shared files with `e15`, and `drain/fixerloop_bridge.go` passes `TestArchitecture`.
  - **c2:** All three `classification_scan_test.go` suites pass for `tools/tillr-drain/internal/fixerloop/fixer_gate.go` and `tools/tillr-drain/internal/fixerloop/fixer_resolve.go`, zero existing `Test*` functions are dropped across `tools/tillr-drain/...`, and `just format` + `just pack-sync` are clean.

### Task e17: Extract internal/trunkland

Implement `E17` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 17 and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/trunkland/` at `layer=9`:

- Create `tools/tillr-drain/internal/trunkland/doc.go` declaring `// tillr-arch: layer=9 imports=drainmodel,boundary,storelog,runhistory,policy,gatespans,gateland,docintake,steps,triage,lanepool,stager,flowgraph,judgesettle,fixerloop` (trimming to referenced packages `< 9`), move `trunk.go`, `trunk_branch.go`, `trunk_history.go`, `trunk_lock.go`, `trunk_release.go`, `trunk_repair.go`, `trunk_rewrite.go`, `trunk_worktree.go`, `conflict.go`, `conflict_restart.go`, `already_on_trunk.go`, `gate_conflict.go`, `retire.go`, `retired_order.go`, and `revert_withdraw.go`, move trunk-lock/history fields out of `struct Loop` (`drain/loop.go`) onto a `trunkland` coordinator field, keep `*Loop` pass hooks in allowlisted `drain/` files behind `PostLandingNotifier`, and bridge via `tools/tillr-drain/drain/trunkland_bridge.go`.
- Move the `8` loop-free whole test files (`heavy_first_tick_test.go`, `heavy_guard_linux_test.go`, `land_test.go`, `rolling_coverage_test.go`, `rolling_fork_root_test.go`, `rolling_stall_test.go`, `step_argv_contract_test.go`, `trunk_lock_protocol_test.go`; `24` `Test*` functions) to `tools/tillr-drain/internal/trunkland/`, keeping `landing_kind_fixer_test.go`, `replay_concurrent_test.go`, `retirement_landing_test.go`, `rolling_test.go`, `trunk_branch_setting_test.go`, `trunk_lock_test.go`, `trunk_observation_test.go`, `trunk_rewrite_landing_test.go`, and `trunk_test.go` in `tools/tillr-drain/drain/`.
- Move `TestTheDrainLandsThroughTheRealAdapterAndTheRealLander` to `"github.com/mschulkind-oss/tillr-drain/internal/trunkland"` in `tools/gate/go-test-edges.json`, update `trunk.go` and `trunk_release.go` across all three `classification_scan_test.go` files, and update `tools/tillr-drain/drain/trunk_transaction_test.go` to parse `../internal/trunkland/trunk_history.go`.

- **Seat:** `build`
- **After:** `e15`, `e16`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/trunkland && go -C tools/tillr-gate test ./goaffected && go -C tools/tillr-drain test ./drain -run '^Test(TrunkObservationWriteCallbackContainsOnlyStoreWork|Classification)' && go -C tools/tillr-gate test . -run '^TestClassification' && go -C tools/gate test . -run '^TestClassification'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/trunkland` compiles and passes all `8` moved test files (`24` `Test*` functions) at `// tillr-arch: layer=9` with zero `drain` imports, reduced `struct Loop` trunk fields in `drain/loop.go`, and `drain/trunkland_bridge.go` passing `TestArchitecture`.
  - **c2:** `TestTheDrainLandsThroughTheRealAdapterAndTheRealLander` maps to `internal/trunkland` in `tools/gate/go-test-edges.json`, `trunk_transaction_test.go` and all three `classification_scan_test.go` suites pass, zero `Test*` functions are dropped, and `just format` + `just pack-sync` are clean.

### Task e18: Extract internal/heavyproof

Implement `E18` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 18 and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/heavyproof/` at `layer=10` per the owner's ruling on [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1):

- Create `tools/tillr-drain/internal/heavyproof/doc.go` declaring `// tillr-arch: layer=10 imports=drainmodel,boundary,storelog,runhistory,gatespans,gateland,bgactors,docintake,steps,triage,lanepool,stager,flowgraph,judgesettle,fixerloop,trunkland` (trimming to referenced packages `< 10`), move `heavy_loop.go`, `heavy_revert.go`, `heavy_link.go`, and `red_cap.go`, move heavy-proof/revert fields, mutexes, and `heavyWG` out of `struct Loop` (`drain/loop.go`) onto a `heavyproof.Coordinator` behind `RestartBarrier`, and bridge via `tools/tillr-drain/drain/heavyproof_bridge.go`.
- Move the `10` loop-free whole test files (`heavy_disable_test.go`, `heavy_early_test.go`, `heavy_failure_logs_test.go`, `heavy_legacy_log_test.go`, `heavy_ownership_test.go`, `heavy_progress_log_test.go`, `heavy_rebase_test.go`, `heavy_status_line_test.go`, `red_cap_status_test.go`, `site_classify_1d_test.go`; `28` `Test*` functions) to `tools/tillr-drain/internal/heavyproof/`, keeping the `11` `Loop`/`passFixture`-coupled heavy test files in `tools/tillr-drain/drain/`.
- Move `TestHeavyKilledOwnerReapsJudgesBeforeCheckoutRecovery` and `TestHeavySuccessfulDeclarationEndsBackgroundChildren` to `"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"` in `tools/gate/go-test-edges.json`, update `heavy_loop.go` and `heavy_revert.go` across all three `classification_scan_test.go` files, and keep `internal/heavyproof` out of `DeferredProofPackages` in `tools/tillr-gate/goaffected/select.go` per [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) Option A (runs in pre-merge `go-affected`).

- **Seat:** `build`
- **After:** `e17`
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/heavyproof && go -C tools/tillr-gate test ./goaffected && go -C tools/tillr-drain test ./drain -run '^TestClassification' && go -C tools/tillr-gate test . -run '^TestClassification' && go -C tools/gate test . -run '^TestClassification'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/heavyproof` compiles and passes all `10` moved test files (`28` `Test*` functions) at `// tillr-arch: layer=10` with zero `drain` imports, heavy fields/mutexes consolidated off `struct Loop`, and `drain/heavyproof_bridge.go` passing `TestArchitecture`.
  - **c2:** Both moved `heavy_early_test.go` `build_tests` entries map to `internal/heavyproof` in `tools/gate/go-test-edges.json`, all three `classification_scan_test.go` suites pass, and `DeferredProofPackages` in `tools/tillr-gate/goaffected/select.go` matches [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) with zero dropped `Test*` functions and clean `just format` + `just pack-sync`.

### Task e20: Extract internal/planner

Implement `E20` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 20, [`D-DPD9`](./tillr-drain-package-decomposition.md#D-DPD9), [`D-DPD11`](./tillr-drain-package-decomposition.md#D-DPD11)–[`D-DPD14`](./tillr-drain-package-decomposition.md#D-DPD14), and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/planner/` at `layer=11` (before `e19` so `remotepush` imports `planner` strictly downward):

- Create `tools/tillr-drain/internal/planner/doc.go` declaring `// tillr-arch: layer=11 imports=drainmodel,dispatchorder,worktreebudget,storelog,runhistory,policy,pathclaims,bgactors,docintake,triage,lanepool,desk,stager,flowgraph,judgesettle,fixerloop,trunkland,heavyproof` (trimming to referenced packages `< 11`, with zero `remotepush` or `drain` imports) and move `plan.go`, `returned_lane.go`, `pending_cache.go`, `Decision`, `Pass`, `pendingWork` / `readPending` / `foldPendingHistory` (from `drain/pass.go`), `gateStallHold` / `recordGateStallHold` / `firstStallHold`, and the `Decision`-/`pendingWork`-coupled slices deferred in `E04`–`E07` (`dispatches.go`, `running_agents.go`, `readmit.go`, `seat_shares.go`, `seat_review.go`, `quota_probe.go`, `quota_continue.go`, `failover.go`, `backend_outcomes.go`, `backend_availability.go`, `gate_stall.go`, `gate_no_verdict.go`), keeping `*Loop`-bound coordinator methods in allowlisted `drain/` files and bridging via `tools/tillr-drain/drain/planner_bridge.go`.
- Move the `6` loop-free whole test files (`design_desk_completion_test.go`, `design_objection_test.go`, `generated_routing_test.go`, `identity_order_test.go`, `plan_verify_test.go`, `triage_test.go`; `15` `Test*` functions) to `tools/tillr-drain/internal/planner/`, keeping `design_quota_single_test.go`, `repeated_failure_test.go`, `repeated_outputs_test.go`, `rewrite_readers_test.go`, `transition_test.go`, and `wait_release_test.go` in `tools/tillr-drain/drain/`.
- Update `plan.go` and moved `foldPendingHistory` entries across all three `classification_scan_test.go` files (`CScan = 2`).

- **Seat:** `build`
- **After:** `e18`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/planner && go -C tools/tillr-drain test ./drain -run '^Test(EveryHoldReason|HoldReasons|WholeLog|Classification)' && go -C tools/tillr-gate test . -run '^TestClassification' && go -C tools/gate test . -run '^TestClassification'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/planner` owns `Plan`, `Decision`, `Pass`, and `pendingWork`/`readPending`/`foldPendingHistory`, compiles and passes all `6` moved test files (`15` `Test*` functions) at `// tillr-arch: layer=11` with zero `drain` or `remotepush` imports, and `drain/planner_bridge.go` passes `TestArchitecture`.
  - **c2:** All three `classification_scan_test.go` suites, `hold_rules_test.go`, and `whole_log_test.go` pass, zero `Test*` functions are dropped across `tools/tillr-drain/...`, and `just format` + `just pack-sync` are clean.

### Task e19: Extract internal/remotepush

Implement `E19` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 19 and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/remotepush/` at `layer=12` per the owner's ruling on [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1):

- Create `tools/tillr-drain/internal/remotepush/doc.go` declaring `// tillr-arch: layer=12 imports=drainmodel,boundary,storelog,runhistory,policy,steps,triage,lanepool,trunkland,planner` (trimming to referenced packages `< 12`), move `push_state.go`, `push_refused.go`, `remote_sync.go`, `remote_sync_conflict.go`, `remote_sync_filing.go`, `remote_sync_landing.go`, `remote_sync_recovery.go`, and `remote_sync_tree.go`, move remote-push state fields out of `struct Loop` (`drain/loop.go`), and bridge via `tools/tillr-drain/drain/remotepush_bridge.go`.
- Move the `4` loop-free whole test files (`push_publication_test.go`, `push_rewrite_test.go`, `remote_sync_landing_test.go`, `remote_sync_tree_test.go`; `23` `Test*` functions) to `tools/tillr-drain/internal/remotepush/`, keeping `push_refused_test.go` and `remote_sync_filing_test.go` in `tools/tillr-drain/drain/`.
- Move `TestRemoteSyncLandingSettlesRealItemEvidence` to `"github.com/mschulkind-oss/tillr-drain/internal/remotepush"` in `tools/gate/go-test-edges.json`, update `remote_sync_landing.go` across all three `classification_scan_test.go` files, and keep `internal/remotepush` out of `DeferredProofPackages` in `tools/tillr-gate/goaffected/select.go` per [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) Option A (runs in pre-merge `go-affected`).

- **Seat:** `build`
- **After:** `e20`
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/remotepush && go -C tools/tillr-gate test ./goaffected && go -C tools/tillr-drain test ./drain -run '^TestClassification' && go -C tools/tillr-gate test . -run '^TestClassification' && go -C tools/gate test . -run '^TestClassification'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/remotepush` compiles and passes all `4` moved test files (`23` `Test*` functions) at `// tillr-arch: layer=12` importing `planner` strictly downward with zero `drain` imports, and `drain/remotepush_bridge.go` passes `TestArchitecture`.
  - **c2:** `TestRemoteSyncLandingSettlesRealItemEvidence` maps to `internal/remotepush` in `tools/gate/go-test-edges.json`, all three `classification_scan_test.go` suites pass, and `DeferredProofPackages` matches [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) with zero dropped `Test*` functions and clean `just format` + `just pack-sync`.

### Task e22: Extract internal/whyview and lock the drain core ceiling

Implement `E22` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 22, [`D-DPD4`](./tillr-drain-package-decomposition.md#D-DPD4), [`D-DPD8`](./tillr-drain-package-decomposition.md#D-DPD8), and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) by extracting `tools/tillr-drain/internal/whyview/` at `layer=13` and locking the final `architecture_test.go` ceilings:

- Create `tools/tillr-drain/internal/whyview/doc.go` declaring `// tillr-arch: layer=13 imports=drainmodel,worktreebudget,questionwhy,storelog,runhistory,policy,splitclosing,docintake,triage,lanepool,stager,trunkland,heavyproof,planner` (trimming to referenced packages `< 13`), move `why.go` and `why_refusals.go` into `tools/tillr-drain/internal/whyview/`, and re-export `Why(...)` and diagnosis types via `tools/tillr-drain/drain/whyview_bridge.go`.
- Move the `3` loop-free whole test files (`why_fault_mover_test.go`, `why_perf_test.go`, `why_refusals_test.go`; `6` `Test*` functions) to `tools/tillr-drain/internal/whyview/`, keeping `adapter_designer_test.go`, `adapter_policy_test.go`, `fixer_fence_test.go`, `triage_questions_test.go`, `why_retry_lane_test.go`, and `why_rotation_test.go` in `tools/tillr-drain/drain/`, and update `tools/tillr-drain/drain/whole_log_test.go` for `tools/tillr-drain/internal/whyview/why.go`.
- Consolidate remaining subsystem state off `struct Loop` (`drain/loop.go`) and ratchet [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) permanently: shrink `drainAllowlist` to the exact remaining non-bridge coordinator `.go` files in `tools/tillr-drain/drain/` (`<= 45` files, removing all extracted and retired filenames), lower `maxLoopFields` from `159` to `<= 45` (matching the actual post-extraction count), and lower `maxLoopMutexes` from `26` to `<= 8`.

- **Seat:** `build`
- **After:** `e19`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && go -C tools/tillr-drain test ./internal/whyview && go -C tools/tillr-drain test ./drain -run '^Test(WholeLog|EveryHoldReason|HoldReasons)'`
- **Criteria:**
  - **c1:** `tools/tillr-drain/internal/whyview` compiles and passes all `3` moved test files (`6` `Test*` functions) at `// tillr-arch: layer=13` with zero `drain` imports, and `whole_log_test.go` covers `tools/tillr-drain/internal/whyview/why.go`.
  - **c2:** `tools/tillr-drain/architecture_test.go` enforces `len(drainAllowlist) <= 45` (matching only live non-bridge coordinator `.go` files in `drain/`), `maxLoopFields <= 45`, and `maxLoopMutexes <= 8`, with `TestArchitecture` passing in `< 0.2 s`, zero dropped `Test*` functions across `tools/tillr-drain/...`, and clean `just format` + `just pack-sync`.

### Task e23: Apply DeferredProofPackages policy and graduate the design

Implement `E23` ([Section 3.3](./tillr-drain-package-decomposition.md#33-the-22-extraction-queue-items-e01e22) item 23 and [`D-DPD16`](./tillr-drain-package-decomposition.md#D-DPD16)) per the owner's ruling on [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) and graduate the parent design and companion plan:

- Reconcile `DeferredProofPackages` in [`tools/tillr-gate/goaffected/select.go`](../../tools/tillr-gate/goaffected/select.go), `TestDeferredProofPackagesCoveredByHeavyGate` and `TestDrainSubpackageIsolation` in [`tools/tillr-gate/goaffected/selection_test.go`](../../tools/tillr-gate/goaffected/selection_test.go), and [`tools/gate/checks/go-test-tillr-drain.json`](../../tools/gate/checks/go-test-tillr-drain.json) against [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) Option A (only `tillr-drain/drain` stays in `DeferredProofPackages`; all extracted `tools/tillr-drain/internal/*` packages run in pre-merge `go-affected`).
- Once `e08`–`e22` and the `DeferredProofPackages` tests are live on `main`, update [`tillr-drain-package-decomposition.md`](./tillr-drain-package-decomposition.md) (marking `D-DPD1`–`D-DPD16` `Built`, recording the landed SHAs, and setting `status: implemented`, `stage: BUILT`) and update this companion plan (`status: implemented`, `stage: BUILT`, refreshed `**Design stamped at:**` blob SHA), removing [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) from [`docs/tillr/roadmap.md`](../tillr/roadmap.md) if still listed.

- **Seat:** `build`
- **After:** `e22`
- **Verify:** `go -C tools/tillr-gate test ./goaffected && go -C tools/tillr-drain test . -run '^Test(Architecture|Contract)$' && uvx vantage-check docs/design/tillr-drain-package-decomposition.md docs/design/tillr-drain-package-decomposition-plan.md`
- **Criteria:**
  - **c1:** `DeferredProofPackages` in `tools/tillr-gate/goaffected/select.go`, `selection_test.go`, and `tools/gate/checks/go-test-tillr-drain.json` implement the owner's [`OQ-DPD1`](./tillr-drain-package-decomposition.md#OQ-DPD1) ruling across every `tools/tillr-drain/internal/*` package, verified by `go -C tools/tillr-gate test ./goaffected` and `just format` + `just pack-sync`.
  - **c2:** [`tillr-drain-package-decomposition.md`](./tillr-drain-package-decomposition.md) and `tillr-drain-package-decomposition-plan.md` both carry `status: implemented`, `stage: BUILT`, accurate `Built` ledger entries, a matching `**Design stamped at:**` blob SHA, and pass `uvx vantage-check`.
