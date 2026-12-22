---
title: "Deflake drain loop tests that fail under heavy parallel load - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - drain-parallel-loop-test-deflake.md
summary: "Reconciled on 2026-12-22 with the D-DPT8 parallel-test seam audit: single cohesive build slice (dpl1) discriminates package-wide test interference, reproduces and eliminates the parallel -race timing dependence across five drain loop tests, and preserves t.Parallel(), TestArchitecture ceilings, and pack-sync with zero open-question waits."
---

# Deflake drain loop tests that fail under heavy parallel load - implementation plan

**Design:** [`drain-parallel-loop-test-deflake.md`](./drain-parallel-loop-test-deflake.md)
**Tree initially surveyed at:** `571eea12bc08` (2026-12-08)
**Dependency reconciliation:** 2026-12-22 (including [`D-DPT8`](./drain-subpackages-and-parallel-tests.md#remaining-post-d6ff560f-mutable-global-seams-at-87a727347712-d-dpt8))

All decisions ([`D-DPL1`](./drain-parallel-loop-test-deflake.md#D-DPL1)–[`D-DPL4`](./drain-parallel-loop-test-deflake.md#D-DPL4)) are designer's decisions (synthesized from the filed request and settled parallel-test rules in [`drain-subpackages-and-parallel-tests.md`](./drain-subpackages-and-parallel-tests.md)), which the owner may overturn. Task `dpl1` waits on zero open questions.

## Ground truth on HEAD (`571eea12bc08`)

- **Five parallel loop tests** in `tools/tillr-drain/drain/` share `newLoopFixture`, `f.steps(...)`, and `loop.Run(context.Background())` with `t.Parallel()`:
  - `TestTheLoopMeasuresWhatEveryRunSpentAndRunsOn`, `TestALandedDrainIsNotARepeatedRefusal`, and `TestAFailedCandidateGoesBackToItsWorkerUntilItRepeats` in [`tools/tillr-drain/drain/loop_test.go`](../../tools/tillr-drain/drain/loop_test.go);
  - `TestConflictWithToolsAndMirrorHandsOnlyToolsPathToWorkerAndRegeneratesMirror` in [`tools/tillr-drain/drain/conflict_mirror_test.go`](../../tools/tillr-drain/drain/conflict_mirror_test.go);
  - `TestItemWorktreesRepairStagingFailureSurvivesRestartWithoutCancelingSiblings` in [`tools/tillr-drain/drain/item_worktrees_restart_ext_test.go`](../../tools/tillr-drain/drain/item_worktrees_restart_ext_test.go).
- **Phase-aware interference discriminator:** the current tests that swap `liveRunWorkers`, `currentLoopOwner`, or `processInCheckout`, and the tests that delta `pendingFolds` or `pausedJudgeReopenFullScans`, are Phase 1-only (no `t.Parallel()`). Do not treat adding them to one `-run` selection as overlap with the five Phase 2 tests. Use such a selection only to test cleanup or surviving background work; require a concurrent-assignment `-race` report or a sibling sentinel observed after Phase 2 begins before assigning the failure to a `D-DPT8` seam. Use genuinely Phase 2 siblings as a separate load control, and attribute a failure to extra load only—not to the Phase 1 global swap. Apply the per-instance/per-store isolation mechanisms only when the seam is actually proved.
- **Candidate timing surfaces** identified on `571eea12bc08` and retained after the dependency reconciliation:
  - `runClaimWindow` (`2 * time.Second`) in [`tools/tillr-drain/drain/claim_gate.go`](../../tools/tillr-drain/drain/claim_gate.go) and SQLite `SQLITE_BUSY` contention on concurrent loop/subprocess writes;
  - `checkSurvivingRunProcesses` in [`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go) and `SurvivingRunProcessesWithOptions` in [`tools/tillr-drain/internal/procguard/surviving_processes.go`](../../tools/tillr-drain/internal/procguard/surviving_processes.go);
  - `Loop.countSpend`, `Loop.runAlreadySettled`, and `Loop.settle` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go);
  - `recordingStager.Stage` in [`tools/tillr-drain/drain/conflict_test.go`](../../tools/tillr-drain/drain/conflict_test.go) and `failingItemWorktreeRepairStager` in [`tools/tillr-drain/drain/item_worktrees_restart_ext_test.go`](../../tools/tillr-drain/drain/item_worktrees_restart_ext_test.go).

## Map and traps

- **Architecture rules (`tools/tillr-drain`):** No new domain `.go` file in `tools/tillr-drain/drain/` (place new production helpers in an appropriate `internal/<pkg>`), `*_bridge.go` and `*_aliases.go` stay within the 10-line forwarding rule, and `struct Loop` stays under its field and mutex ceilings. Verify with `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.
- **No whole-module `go test ./...`:** Reproduce and verify using targeted `-run` patterns with `-race -parallel 5 -count=3 -timeout 600s` (never whole-module `go test ./...` in a lane). The generous timeout is a hang bound for `-race`; it does not replace the semantic assertions or justify a masking-only change.
- **Formatting and pack mirror:** Because changes touch `tools/tillr-drain/` (and potentially `tools/tillr-run/`), run `just format` after `git add` and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task dpl1: Reproduce and eliminate parallel `-race` timing dependences in the five drain loop tests

Reproduce the intermittent parallel `-race` failures (rejected or held candidates, double-counted runs) across `TestTheLoopMeasuresWhatEveryRunSpentAndRunsOn`, `TestALandedDrainIsNotARepeatedRefusal`, `TestAFailedCandidateGoesBackToItsWorkerUntilItRepeats`, `TestConflictWithToolsAndMirrorHandsOnlyToolsPathToWorkerAndRegeneratesMirror`, and `TestItemWorktreesRepairStagingFailureSurvivesRestartWithoutCancelingSiblings` under concurrent load ([Section 1](./drain-parallel-loop-test-deflake.md#1-affected-tests-and-observed-failure-modes), [Section 2.0](./drain-parallel-loop-test-deflake.md#20-reconciliation-with-the-parallel-test-dependency-d-dpl2), and [Section 2.1](./drain-parallel-loop-test-deflake.md#21-candidate-timing-surfaces-to-inspect-during-reproduction-d-dpl2)). First separate the Phase 2 load control from the Phase 1 cleanup-leak control: current `D-DPT8` swap/counter siblings cannot overlap the five, so ordinary failure after adding them is not shared-state evidence. Require concurrent-assignment or post-Phase-2 sentinel evidence before invoking a `D-DPT8` fix, then remove the proved timing dependence in the drain loop or test harness without dropping `t.Parallel()`, weakening assertions, reducing parallelism, or masking with arbitrary sleeps or a timeout-only change ([`D-DPL1`](./drain-parallel-loop-test-deflake.md#D-DPL1), [`D-DPL2`](./drain-parallel-loop-test-deflake.md#D-DPL2)). Add targeted regression coverage pinning the eliminated timing dependence ([`D-DPL4`](./drain-parallel-loop-test-deflake.md#D-DPL4)), keep `TestArchitecture` ceilings intact, and run `just format` and `just pack-sync` before committing ([`D-DPL3`](./drain-parallel-loop-test-deflake.md#D-DPL3)).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 600s -race -parallel 5 -count=3 ./drain -run '^(TestTheLoopMeasuresWhatEveryRunSpentAndRunsOn|TestALandedDrainIsNotARepeatedRefusal|TestAFailedCandidateGoesBackToItsWorkerUntilItRepeats|TestConflictWithToolsAndMirrorHandsOnlyToolsPathToWorkerAndRegeneratesMirror|TestItemWorktreesRepairStagingFailureSurvivesRestartWithoutCancelingSiblings)$' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** All five named tests in [`tools/tillr-drain/drain/loop_test.go`](../../tools/tillr-drain/drain/loop_test.go), [`tools/tillr-drain/drain/conflict_mirror_test.go`](../../tools/tillr-drain/drain/conflict_mirror_test.go), and [`tools/tillr-drain/drain/item_worktrees_restart_ext_test.go`](../../tools/tillr-drain/drain/item_worktrees_restart_ext_test.go) retain `t.Parallel()` and their semantic assertions. The discriminator records that current `D-DPT8` siblings are Phase 1 cleanup/load controls rather than overlap partners; a seam is causal only with concurrent-assignment or post-Phase-2 sentinel evidence. The proved timing dependence causing rejected/held candidates or double-counted runs is removed at its source rather than masked with sleep padding, reduced parallelism, or a timeout-only change.
  - **c2:** A targeted regression test in the same commit pins the eliminated timing dependence, and all five named tests pass repeatedly in parallel under `-race` (`-parallel 5 -count=3`).
  - **c3:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, the repository-wide Go guard tests, `just format`, `just pack-sync`, and `just fast-checks` all pass cleanly.
