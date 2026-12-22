---
title: "Prevent premature lane release and unpinned sibling drops in parallel writer settlement - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - parallel-writer-settlement-ordering.md
summary: "Revalidated at commit 91e69daa9f8993ab85c4a6c8056c3f832db6d0e8: single-commit build slice (pws1) fixing parallel-writer group settlement ownership, pin-before-passed ordering, and fail-loudly join pin resolution in tools/tillr-drain/drain, with deterministic regression tests and zero open-question waits."
---

# Prevent premature lane release and unpinned sibling drops in parallel writer settlement - implementation plan

**Design:** [`parallel-writer-settlement-ordering.md`](./parallel-writer-settlement-ordering.md)
**Tree surveyed at:** `91e69daa9f8993ab85c4a6c8056c3f832db6d0e8` (revalidated 2026-12-22; original survey 2026-12-08)

All decisions ([`D-PWS1`](./parallel-writer-settlement-ordering.md#D-PWS1)–[`D-PWS4`](./parallel-writer-settlement-ordering.md#D-PWS4)) are designer's decisions (synthesized from the filed request and code inspection), which the owner may overturn. The 2026-12-22 dependency review found no contradiction with the later operating rulings or item-graph join contract, so the decisions, task shape, and zero-open-question wait remain settled.

## Ground truth on HEAD (`91e69daa9f8993ab85c4a6c8056c3f832db6d0e8`)

- **`tools/tillr-drain/internal/planner/types.go` (`ParallelNodes`):** clears `primary.Parallel = nil` on every returned element, so `len(d.Parallel) > 0` is always false when `settleParallelWriters` calls `settleNode` on each element.
- **`tools/tillr-drain/drain/parallel.go` (`settleParallelWriters`):** iterates `for i, node := range nodes` calling `l.settleNode(...)`, then checks `allPassed` and calls `l.nextWorkflowNode` + `l.advanceNode` (or `l.markExamined` / `l.finishWorkflow`).
- **`tools/tillr-drain/drain/workflow.go` (`settleNodeFormat`, `settleSkippedNode`, `runJoinStage`):**
  - `settleNodeFormat` calls `acceptNodeSettlementWithExtras` (which updates `node_runs SET outcome='passed'` in `tools/tillr-drain/drain/node_outputs.go`) *before* `pinNodeCommit`, skips `pinNodeCommit` when `head == nodeBase`, and checks `if isParallelWriterDecision(d) && len(d.Parallel) > 0` before falling through to `markExamined` / `advanceNode`.
  - `settleSkippedNode` has the same `if isParallelWriterDecision(d) && len(d.Parallel) > 0` guard.
  - `runJoinStage` resolves `nodePinRef(d.ItemID, s.ID) + "^{commit}"` for each incoming write sibling and silently `continue`s on `pErr != nil`.
- **`tools/tillr-drain/drain/parallel_writers_test.go`:** tests `claimParallelWithWorks`, `stageParallel`, `pinNodeCommit`, and `runJoinStage` directly, without exercising `settleParallelWriters`.

## Map and traps

- **Drain architecture rules (`TestArchitecture`):** do NOT add any new domain `.go` file under `tools/tillr-drain/drain/`; keep all code edits in existing `workflow.go`, `parallel.go`, and `parallel_writers_test.go`. Do not raise any `TestArchitecture` ceiling or mutex/field count on `struct Loop`.
- **Standalone concurrent writer fallback:** when `claimParallelWithWorks` dispatches only one concurrent writer (for example under lane-count pressure), `settleNodeFormat` runs directly with `inParallelGroup == false` and must still call `markExamined` / `advanceNode` as before.
- **Direct `runJoinStage` unit tests:** `TestParallelWritersClaimPinAndJoin` and `TestJoinConflictSplicesReconcileAndEscalatesRepeat` in `parallel_writers_test.go` (and `command_step_refusal_test.go`) call `runJoinStage` directly after pinning siblings, without updating `node_runs.outcome` to `'passed'`. Skipping only `"skipped"` / `"handled-fail"` siblings preserves compatibility with direct unit tests while rejecting any missing pin on active or `"passed"` siblings.
- **Validation before pinning:** keep `pinNodeCommit` *after* all refusal/validation checks (boundary, fence, format, planner flaw checks) and *before* `acceptNodeSettlementWithExtras` commits `node_runs.outcome = 'passed'`, so refused runs are never pinned.
- **Formatting and pack mirror:** because changes touch `tools/tillr-drain/`, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task pws1: Fix parallel-writer group settlement ownership, pin-before-passed ordering, and fail-loudly join pin resolution

Update [`tools/tillr-drain/drain/parallel.go`](../../tools/tillr-drain/drain/parallel.go) and [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) so that:

1. `settleParallelWriters` invokes member settlement with an explicit `inParallelGroup = true` parameter (replacing the dead `len(d.Parallel) > 0` guard in `settleNodeFormat` and `settleSkippedNode`) so member settlement never calls `markExamined`, `advanceNode`, or `finishWorkflow` while `settleParallelWriters` owns the single group transition ([Section 2.1](./parallel-writer-settlement-ordering.md#21-single-owner-for-parallel-writer-group-transitions-d-pws1), [`D-PWS1`](./parallel-writer-settlement-ordering.md#D-PWS1)).
2. `settleNodeFormat` writes `pinNodeCommit` (for all non-landing parallel writers with `head != ""`, including `head == nodeBase`) or `pinLane` (for non-parallel writers with `head != "" && head != nodeBase`) *before* `acceptNodeSettlementWithExtras` commits `node_runs.outcome = 'passed'` to SQLite ([Section 2.2](./parallel-writer-settlement-ordering.md#22-durable-git-pin-before-node_runsoutcome--passed-d-pws2), [`D-PWS2`](./parallel-writer-settlement-ordering.md#D-PWS2)). Note: if `acceptNodeSettlementWithExtras` returns a `plannerFlawCallError`, it only applies to proposal-producing stages (`plan`), not parallel write pieces; still ensure pinning does not run on refused stages.
3. `runJoinStage` reads `node_runs` outcomes for `(d.ItemID, d.Attempt)`, skips `"skipped"` and `"handled-fail"` siblings, returns an explicit error (without mutating `primaryWT` or calling `cleanupParallelNodeCheckouts`) when any other incoming write sibling's `NodePinRef` does not resolve to a commit, and skips siblings whose resolved commit equals `base` ([Section 2.3](./parallel-writer-settlement-ordering.md#23-fail-loudly-on-missing-sibling-pins-in-runjoinstage-d-pws3), [`D-PWS3`](./parallel-writer-settlement-ordering.md#D-PWS3)).
4. Add deterministic regression tests in [`tools/tillr-drain/drain/parallel_writers_test.go`](../../tools/tillr-drain/drain/parallel_writers_test.go) covering `settleParallelWriters` event/lease ordering, zero-change parallel writer pinning, and `runJoinStage` fail-loudly behavior ([Section 2.4](./parallel-writer-settlement-ordering.md#24-regression-coverage-and-architecture-compliance-d-pws4), [`D-PWS4`](./parallel-writer-settlement-ordering.md#D-PWS4)).

Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 60s ./drain -run '^(TestParallelWriters|TestJoin|TestCommandStepRefusal)' && go -C tools/tillr-drain test -timeout 60s . -run '^TestArchitecture$' && go -C tools/tillr test -timeout 180s ./scenario -run '^TestScenarioPieces/claude$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `settleParallelWriters` settles all member nodes with `inParallelGroup = true` so neither `settleNodeFormat` nor `settleSkippedNode` calls `markExamined`, `advanceNode`, or `finishWorkflow` during member settlement; only `settleParallelWriters` emits the single group transition (`markExamined`, `advanceNode`, or `finishWorkflow`) after all members finish.
  - **c2:** `settleNodeFormat` writes `pinNodeCommit` before `acceptNodeSettlementWithExtras` marks `node_runs.outcome = 'passed'`, and pins parallel writers even when `head == nodeBase`.
  - **c3:** `runJoinStage` returns a non-nil error without mutating `primaryWT` or deleting sibling worktrees when a non-skipped incoming write sibling lacks a resolvable `NodePinRef`, while still skipping `"skipped"` / `"handled-fail"` siblings and zero-change (`headSHA == base`) siblings cleanly.
  - **c4:** Regression tests in [`tools/tillr-drain/drain/parallel_writers_test.go`](../../tools/tillr-drain/drain/parallel_writers_test.go), `TestArchitecture`, `TestScenarioPieces/claude`, `just format`, and `just pack-sync` all pass cleanly.
