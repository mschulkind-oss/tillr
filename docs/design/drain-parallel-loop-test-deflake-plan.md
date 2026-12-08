---
title: "Deflake drain loop tests that fail under heavy parallel load — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-08
planning-actions: none
depends-on:
  - drain-parallel-loop-test-deflake.md
summary: "Surveyed at commit 571eea12bc08: single cohesive build slice (dpl1) reproducing and eliminating the parallel -race timing dependence across five tools/tillr-drain/drain loop tests while preserving t.Parallel(), TestArchitecture ceilings, and pack-sync, with zero open-question waits."
---

# Deflake drain loop tests that fail under heavy parallel load — implementation plan

**Design:** [`drain-parallel-loop-test-deflake.md`](./drain-parallel-loop-test-deflake.md)
**Tree surveyed at:** `571eea12bc08` (2026-12-08)

All decisions ([`D-DPL1`](./drain-parallel-loop-test-deflake.md#D-DPL1)–[`D-DPL4`](./drain-parallel-loop-test-deflake.md#D-DPL4)) are designer's decisions (synthesized from the filed request and settled parallel-test rules in [`drain-subpackages-and-parallel-tests.md`](./drain-subpackages-and-parallel-tests.md)), which the owner may overturn. Task `dpl1` waits on zero open questions.

## Ground truth on HEAD (`571eea12bc08`)

- **Five parallel loop tests** in `tools/tillr-drain/drain/` share `newLoopFixture`, `f.steps(...)`, and `loop.Run(context.Background())` with `t.Parallel()`:
  - `TestTheLoopMeasuresWhatEveryRunSpentAndRunsOn`, `TestALandedDrainIsNotARepeatedRefusal`, and `TestAFailedCandidateGoesBackToItsWorkerUntilItRepeats` in [`tools/tillr-drain/drain/loop_test.go`](../../tools/tillr-drain/drain/loop_test.go);
  - `TestConflictWithToolsAndMirrorHandsOnlyToolsPathToWorkerAndRegeneratesMirror` in [`tools/tillr-drain/drain/conflict_mirror_test.go`](../../tools/tillr-drain/drain/conflict_mirror_test.go);
  - `TestItemWorktreesRepairStagingFailureSurvivesRestartWithoutCancelingSiblings` in [`tools/tillr-drain/drain/item_worktrees_restart_ext_test.go`](../../tools/tillr-drain/drain/item_worktrees_restart_ext_test.go).
- **Candidate timing surfaces** identified on `571eea12bc08`:
  - `runClaimWindow` (`2 * time.Second`) in [`tools/tillr-drain/drain/claim_gate.go`](../../tools/tillr-drain/drain/claim_gate.go) and SQLite `SQLITE_BUSY` contention on concurrent loop/subprocess writes;
  - `checkSurvivingRunProcesses` in [`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go) and `SurvivingRunProcessesWithOptions` in [`tools/tillr-drain/internal/procguard/surviving_processes.go`](../../tools/tillr-drain/internal/procguard/surviving_processes.go);
  - `Loop.countSpend`, `Loop.runAlreadySettled`, and `Loop.settle` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go);
  - `recordingStager.Stage` in [`tools/tillr-drain/drain/conflict_test.go`](../../tools/tillr-drain/drain/conflict_test.go) and `failingItemWorktreeRepairStager` in [`tools/tillr-drain/drain/item_worktrees_restart_ext_test.go`](../../tools/tillr-drain/drain/item_worktrees_restart_ext_test.go).

## Map and traps

- **Architecture rules (`tools/tillr-drain`):** No new domain `.go` file in `tools/tillr-drain/drain/` (place new production helpers in an appropriate `internal/<pkg>`), `*_bridge.go` and `*_aliases.go` stay within the 10-line forwarding rule, and `struct Loop` stays under its field and mutex ceilings. Verify with `go -C tools/tillr-drain test . -run '^TestArchitecture$'`.
- **No whole-module `go test ./...`:** Reproduce and verify using targeted `-run` patterns with `-race -parallel 5 -count=3 -timeout 180s` (never whole-module `go test ./...` in a lane).
- **Formatting and pack mirror:** Because changes touch `tools/tillr-drain/` (and potentially `tools/tillr-run/`), run `just format` after `git add` and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit.

## Tasks

### Task dpl1: Reproduce and eliminate parallel `-race` timing dependences in the five drain loop tests

Reproduce the intermittent parallel `-race` failures (rejected or held candidates, double-counted runs) across `TestTheLoopMeasuresWhatEveryRunSpentAndRunsOn`, `TestALandedDrainIsNotARepeatedRefusal`, `TestAFailedCandidateGoesBackToItsWorkerUntilItRepeats`, `TestConflictWithToolsAndMirrorHandsOnlyToolsPathToWorkerAndRegeneratesMirror`, and `TestItemWorktreesRepairStagingFailureSurvivesRestartWithoutCancelingSiblings` under concurrent load ([Section 1](./drain-parallel-loop-test-deflake.md#1-affected-tests-and-observed-failure-modes), [Section 2.1](./drain-parallel-loop-test-deflake.md#21-candidate-timing-surfaces-to-inspect-during-reproduction-d-dpl2)). Remove the underlying timing dependence(s) in the drain loop or test harness without dropping `t.Parallel()`, weakening assertions, or masking with arbitrary sleeps ([`D-DPL1`](./drain-parallel-loop-test-deflake.md#D-DPL1), [`D-DPL2`](./drain-parallel-loop-test-deflake.md#D-DPL2)). Add targeted regression coverage pinning the eliminated timing dependence ([`D-DPL4`](./drain-parallel-loop-test-deflake.md#D-DPL4)), keep `TestArchitecture` ceilings intact, and run `just format` and `just pack-sync` before committing ([`D-DPL3`](./drain-parallel-loop-test-deflake.md#D-DPL3)).

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test -timeout 180s -race -parallel 5 -count=3 ./drain -run '^(TestTheLoopMeasuresWhatEveryRunSpentAndRunsOn|TestALandedDrainIsNotARepeatedRefusal|TestAFailedCandidateGoesBackToItsWorkerUntilItRepeats|TestConflictWithToolsAndMirrorHandsOnlyToolsPathToWorkerAndRegeneratesMirror|TestItemWorktreesRepairStagingFailureSurvivesRestartWithoutCancelingSiblings)$' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** All five named tests in [`tools/tillr-drain/drain/loop_test.go`](../../tools/tillr-drain/drain/loop_test.go), [`tools/tillr-drain/drain/conflict_mirror_test.go`](../../tools/tillr-drain/drain/conflict_mirror_test.go), and [`tools/tillr-drain/drain/item_worktrees_restart_ext_test.go`](../../tools/tillr-drain/drain/item_worktrees_restart_ext_test.go) retain `t.Parallel()` and their semantic assertions, with the timing dependence causing rejected/held candidates or double-counted runs removed at its source rather than masked with sleep padding.
  - **c2:** A targeted regression test in the same commit pins the eliminated timing dependence, and all five named tests pass repeatedly in parallel under `-race` (`-parallel 5 -count=3`).
  - **c3:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'`, the repository-wide Go guard tests, `just format`, `just pack-sync`, and `just fast-checks` all pass cleanly.
