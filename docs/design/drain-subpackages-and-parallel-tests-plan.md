---
title: "Implementation plan: sub-package boundaries and native t.Parallel() test isolation for tools/tillr-drain/drain"
status: accepted
stage: DECIDED
updated: 2026-12-16
planning-actions: none
tags:
  - tillr
  - drain
  - architecture
  - testing
  - parallelism
  - plan
summary: "Ordered non-overlapping build tasks (dpt-s1 through dpt-s8d) for drain-subpackages-and-parallel-tests.md against HEAD 962a297eb8d4: removing mutable-global test blockers and init() os.Setenv, enabling native t.Parallel() across internal/* and hermetic drain tests, adding a gate lint rule banning raw os.Setenv/os.Unsetenv/os.Chdir in *_test.go (OQ-DPT3), relaxing -parallel 1/GOMAXPROCS=1 in tillr-gate shards (OQ-DPT2), and refactoring parameterizable Setenv tests to injected config (OQ-DPT1)."
depends-on:
  - drain-subpackages-and-parallel-tests.md
vantage:
  status-chip: true
---

# Implementation plan: sub-package boundaries and native `t.Parallel()` test isolation for `tools/tillr-drain/drain`

**Design:** [`drain-subpackages-and-parallel-tests.md`](./drain-subpackages-and-parallel-tests.md)
**Design stamped at:** `d3c7c71947591c1d66cae09042bcce04fbe791d8`
**Tree stamped at:** `962a297eb8d49ae4246449595ae420a9245034ec`

Companion build plan for [Sub-package boundaries and native `t.Parallel()` test isolation for `tools/tillr-drain/drain`](./drain-subpackages-and-parallel-tests.md). All owner open questions ([`OQ-DPT1`](./drain-subpackages-and-parallel-tests.md#OQ-DPT1), [`OQ-DPT2`](./drain-subpackages-and-parallel-tests.md#OQ-DPT2), [`OQ-DPT3`](./drain-subpackages-and-parallel-tests.md#OQ-DPT3), and parent [`OQ-DPD1`](../reference/tillr-drain-package-decomposition.md#OQ-DPD1)) are settled; zero open questions remain.

## Map and traps

- **Tree status at `87a727347712` (verified 2026-12-16; original baseline was `962a297eb8d4`):** `S1` (`d6ff560f`), `S2` (`f0fc2d8e`), `S3` (`c4b5b3f8`), and major parts of `S8` have already landed. At `87a727347712`, `300` `tools/tillr-drain/drain/*_test.go` files (`986` calls) and `160` `tools/tillr-drain/internal/**/*_test.go` files (`581` calls) call `t.Parallel()` (`rg -l 't\.Parallel\(' tools/tillr-drain/drain --glob '*_test.go' | wc -l`), and `46` `tools/tillr-drain/drain/*_test.go` files call `Setenv`/`Unsetenv`/`Chdir` (`2` raw `os.*` files — `committed_events_main_test.go` and `detached_gate_relative_root_test.go` — plus `40` `t.Setenv` and `6` `t.Chdir` files, counted with `rg -l 't\.Setenv\(|t\.Chdir\(|os\.Setenv\(|os\.Unsetenv\(|os\.Chdir\(' tools/tillr-drain/drain --glob '*_test.go' | wc -l`). `dpt-s1` below is scoped to the remaining post-`d6ff560f` mutable/global seams settled in [`D-DPT8`](./drain-subpackages-and-parallel-tests.md#7-decision-ledger).
- **De-duplication with [`tillr-drain-package-decomposition-plan.md``tillr-drain-package-decomposition-plan.md`:** Slices `S4`–`S7` (`E08` `internal/steps`, `E11` `internal/desk`, `E13` `internal/stager`, `E14` `internal/flowgraph`, `E15` `internal/judgesettle`, `E16` `internal/fixerloop`, `E17` `internal/trunkland`, `E18` `internal/heavyproof`, `E20` `internal/planner`, `E19` `internal/remotepush`, `E22` `internal/whyview`) and `E23` (`DeferredProofPackages` graduation) are already materialized as concrete build tasks (`e08`, `e11`, `e13`–`e20`, `e22`, `e23`) in [`tillr-drain-package-decomposition-plan.md``tillr-drain-package-decomposition-plan.md`. This plan declares **only** the non-overlapping test-isolation, native `t.Parallel()`, `shards` relaxation, and gate-lint tasks (`dpt-s1`, `dpt-s2`, `dpt-s3a`, `dpt-s3b`, `dpt-s8a`, `dpt-s8b`, `dpt-s8c`, `dpt-s8d`, `dpt-s8i`) so queue sync never creates duplicate extraction items.
- **`tools/tillr-drain` architecture rules (`TestArchitecture`):** [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go) forbids adding new domain `.go` files in `tools/tillr-drain/drain/` (new domain code belongs in `tools/tillr-drain/internal/<pkg>`), limits non-`init` functions in `*_bridge.go` / `*_aliases.go` to `<= 10` lines (`checkBridgeAST`), caps `struct Loop` at `maxLoopFields = 148` (`143` used at `87a727347712`) and `maxLoopMutexes = 22` (`21` used), leaves `LoopConfig` uncapped, and enforces [`D-GR47`](../reference/gate.md#D-GR47) (no `drain/proctest` or other sub-package may import `drain`). Never raise or weaken a ceiling in `TestArchitecture`.
- **Zero-dropped-test parity (`CheckDrainTestParity` in [`tools/tillr-gate/goaffected/parity.go`](../../tools/tillr-gate/goaffected/parity.go)):** Never delete, rename, or convert a top-level `Test*` function into a `t.Run` subtest while refactoring tests for `t.Parallel()` (`D-DPT5`).
- **Process isolation in `process_identity_test.go`:** Already landed in `d6ff560f` — [`tools/tillr-drain/drain/process_identity_test.go`](../../tools/tillr-drain/drain/process_identity_test.go) has no `init()` or `os.Setenv`, and `TestMain` in [`tools/tillr-drain/drain/committed_events_main_test.go`](../../tools/tillr-drain/drain/committed_events_main_test.go) sets the unique per-process `TILLR_LOOP_STORE` before `m.Run()`. Preserve this invariant.
- **Pack mirror (`just pack-sync`) and formatting (`just format`):** Every commit touching `tools/tillr*` must stage new files, run `just format`, and run `just pack-sync` in the same commit.

## Tasks

### Task dpt-s1: Remove mutable-global test blockers and `init()` `os.Setenv` in `drain`

Finish Slice `S1` ([Remaining post-`d6ff560f` seams](./drain-subpackages-and-parallel-tests.md#remaining-post-d6ff560f-mutable-global-seams-at-87a727347712-d-dpt8), [Section 3.3](./drain-subpackages-and-parallel-tests.md#33-mandatory-safety-invariants-and-failure-modes-d-dpt4), and `D-DPT4` / `D-DPT8` in the [Decision Ledger](./drain-subpackages-and-parallel-tests.md#7-decision-ledger)) across `tools/tillr-drain/` without weakening `TestArchitecture`. The initial `S1` removals (`process_identity_test.go` `init()` `os.Setenv` moved into `TestMain` in `committed_events_main_test.go`, the `4` `os.Stderr` trace redirects, the `3` timeout variables, `reap_scan_test.go`'s `l.cfg.ProcScans`, `pending_cache_test.go`'s `EventsFolded`, and the other original hook swaps) already landed in `d6ff560f` and must be preserved. Implement the exact per-seam injection mechanisms settled in [`D-DPT8`](./drain-subpackages-and-parallel-tests.md#7-decision-ledger) for the three remaining seams at `87a727347712`:

- **`liveRunWorkers` (and co-swapped `currentLoopOwner` / `processInCheckout`) via `LoopConfig`:** Add optional per-instance function fields `LiveRunWorkers func(path, id string, here *LoopOwner) ([]*runFaceOwner, error)`, `CurrentLoopOwner func() (*LoopOwner, error)`, and `ProcessInCheckout func(p *runFaceOwner, path string) (bool, error)` under `// Per-instance test seams (nil in production).` in `LoopConfig` ([`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)), plus thin `(*Loop)` helper methods (`liveRunWorkers`, `currentLoopOwner`, `processInCheckout`) in `loop.go` falling back to the package defaults in [`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go). Route the `(*Loop)` production call sites through them: `(*Loop).heldLaneProcesses` ([`tools/tillr-drain/drain/held_lane_liveness.go`](../../tools/tillr-drain/drain/held_lane_liveness.go)), `(*Loop).processInLane` ([`tools/tillr-drain/drain/procguard_bridge.go`](../../tools/tillr-drain/drain/procguard_bridge.go), keeping the wrapper at `3` lines), `(*Loop).observeRunningWithoutRun` ([`tools/tillr-drain/drain/item_fault.go`](../../tools/tillr-drain/drain/item_fault.go)), `(*Loop).releaseExamination` ([`tools/tillr-drain/drain/pass.go`](../../tools/tillr-drain/drain/pass.go)), `(*Loop).claimCandidateLand` ([`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go)), `(*Loop).interruptBuildRun` and `(*Loop).reclaimDetachedGateExaminationsWith` ([`tools/tillr-drain/drain/restart_examination.go`](../../tools/tillr-drain/drain/restart_examination.go)), `(*Loop).awaitBuildReader` ([`tools/tillr-drain/drain/runhistory_bridge.go`](../../tools/tillr-drain/drain/runhistory_bridge.go), replacing the two calls in place so it stays at `10` lines for `checkBridgeAST`), and `(*Loop).liveChildProcessChecker` ([`tools/tillr-drain/drain/worktree_collect.go`](../../tools/tillr-drain/drain/worktree_collect.go)) via an unexported `liveChildProcessCheckerWith` helper so exported `LiveChildProcessChecker` keeps its signature. Leave standalone `endRunsWithLocator` in [`tools/tillr-drain/drain/stop.go`](../../tools/tillr-drain/drain/stop.go) calling `liveRunWorkers` directly and leave Phase 1 `TestTillrLoopDefinitionHookFlagParity` in [`tools/tillr-drain/drain/definition_hook_parity_test.go`](../../tools/tillr-drain/drain/definition_hook_parity_test.go) unchanged. Migrate `TestCollectIdleWorktreesScansLiveRunWorkersAtMostOnce` and `TestPeriodicDirGCReportsIncompleteProcessProbeOnce` in [`tools/tillr-drain/drain/worktree_collect_test.go`](../../tools/tillr-drain/drain/worktree_collect_test.go) (setting `l.cfg.*` after `l` is constructed), `TestCandidateReleaseLosesClaimBeforeResetIntent` in [`tools/tillr-drain/drain/examination_release_test.go`](../../tools/tillr-drain/drain/examination_release_test.go), `TestPeriodicDirGCKeepsLandingWorktreeUntilCoordinatorFinishes` in [`tools/tillr-drain/drain/completion_collect_dispatch_test.go`](../../tools/tillr-drain/drain/completion_collect_dispatch_test.go), and `TestStaleLandingReleaseKeepsSuccessorsLease` in [`tools/tillr-drain/drain/landing_and_candidate_guards_test.go`](../../tools/tillr-drain/drain/landing_and_candidate_guards_test.go) to `l.cfg.LiveRunWorkers` / `l.cfg.CurrentLoopOwner` / `l.cfg.ProcessInCheckout`.
- **`pendingFolds` via per-store `PendingHistoryCacheEntry.Folds`:** Add `Folds atomic.Int64` to `PendingHistoryCacheEntry` in [`tools/tillr-drain/internal/planner/pending_cache.go`](../../tools/tillr-drain/internal/planner/pending_cache.go). In [`tools/tillr-drain/internal/planner/pass.go`](../../tools/tillr-drain/internal/planner/pass.go), update `ReadPendingHistoryForItems` and `ReadPendingHistoryStateWithHook` to resolve the store path (`r.StorePath()` first, falling back to `runhistory.ReaderStorePath(r)` when empty) and increment `PendingHistoryCacheFor(storePath).Folds.Add(1)` when non-empty alongside `PendingFolds.Add(1)`. Migrate `TestReclaimEndedItemLanesSkipsPendingFoldAndTempSorts` ([`tools/tillr-drain/drain/ended_item_lane_test.go`](../../tools/tillr-drain/drain/ended_item_lane_test.go)), `TestWhyFoldsPendingHistoryOnce` ([`tools/tillr-drain/drain/why_perf_test.go`](../../tools/tillr-drain/drain/why_perf_test.go)), and `TestMeasureExaminationEventFloodPlanRead` ([`tools/tillr-drain/drain/quota_flood_perf_test.go`](../../tools/tillr-drain/drain/quota_flood_perf_test.go)) to assert deltas against `pendingHistoryCacheFor(f.storePath).Folds.Load()`.
- **`pausedJudgeReopenFullScans` via per-store `pausedJudgeEligibleCacheEntry.fullScans`:** Add `fullScans atomic.Int64` to `pausedJudgeEligibleCacheEntry` in [`tools/tillr-drain/drain/paused_judge_unreadable.go`](../../tools/tillr-drain/drain/paused_judge_unreadable.go), and in `loadPausedJudgeEligibleFull` resolve the store path (`r.StorePath()` first, falling back to `runhistory.ReaderStorePath(r)` when empty) and increment `pausedJudgeEligibleCacheFor(storePath).fullScans.Add(1)` when non-empty alongside `pausedJudgeReopenFullScans.Add(1)`. Migrate `TestReopenPausedJudgeUnreadableSnapshotCacheAndInvalidation` and `BenchmarkReopenPausedJudgeUnreadableSnapshotCached` in [`tools/tillr-drain/drain/paused_judge_unreadable_test.go`](../../tools/tillr-drain/drain/paused_judge_unreadable_test.go) to read `pausedJudgeEligibleCacheFor(storePath).fullScans.Load()`.

- **Seat:** build
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -race ./drain -run 'TestATestProcessSweepsUnderAStoreNoOtherProcessShares|TestCollectIdleWorktreesScansLiveRunWorkersAtMostOnce|TestPeriodicDirGCReportsIncompleteProcessProbeOnce|TestCandidateReleaseLosesClaimBeforeResetIntent|TestPeriodicDirGCKeepsLandingWorktreeUntilCoordinatorFinishes|TestStaleLandingReleaseKeepsSuccessorsLease|TestReclaimEndedItemLanesSkipsPendingFoldAndTempSorts|TestWhyFoldsPendingHistoryOnce|TestMeasureExaminationEventFloodPlanRead|TestReopenPausedJudgeUnreadableSnapshotCacheAndInvalidation'`
- **Criteria:**
  - **c1:** `LoopConfig` provides `LiveRunWorkers`, `CurrentLoopOwner`, and `ProcessInCheckout` seams routed from all listed `(*Loop)` call sites and `liveChildProcessCheckerWith`; all `4` affected `(*Loop)` test files (`5` tests) use `l.cfg.*` with zero package-global swaps.
  - **c2:** Per-store `PendingHistoryCacheEntry.Folds` and `pausedJudgeEligibleCacheEntry.fullScans` replace process-global `pendingFolds` and `pausedJudgeReopenFullScans` reads across all `4` affected counter test files, while `process_identity_test.go` stays free of `init()` / `os.Setenv` and `TestMain` (`committed_events_main_test.go`) preserves unique `TILLR_LOOP_STORE` setup.
  - **c3:** `go -C tools/tillr-drain test . -run '^TestArchitecture$'` passes without raising or weakening any ceiling, zero `Test*` functions are dropped (`CheckDrainTestParity`), all touched tests pass under `-race`, and `just format` + `just pack-sync` are clean.

### Task dpt-s2: Enable native `t.Parallel()` across existing `tools/tillr-drain/internal/*` packages

Implement Slice `S2` ([Section 3.2](./drain-subpackages-and-parallel-tests.md#32-why-a-drainproctest-sub-package-violates-d-gr47--and-the-two-mechanism-isolation-design-d-dpt3), [Section 3.3](./drain-subpackages-and-parallel-tests.md#33-mandatory-safety-invariants-and-failure-modes-d-dpt4), and [Section 5](./drain-subpackages-and-parallel-tests.md#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice)) across all existing packages under [`tools/tillr-drain/internal/`](../../tools/tillr-drain/internal/). Add `t.Parallel()` as the very first statement of every hermetic top-level `Test*` function (and safe `t.Run` subtests) across all `47` layered `internal/*` packages, keeping any test that calls `t.Setenv` or `t.Chdir` sequential in Phase 1 (and migrating any raw `os.Setenv`/`os.Unsetenv`/`os.Chdir` inside `internal/*` tests such as [`tools/tillr-drain/internal/policy/adapter_path_test.go`](../../tools/tillr-drain/internal/policy/adapter_path_test.go) to `t.Setenv`/`t.Chdir`). Keep `TestArchitecture` green, drop zero `Test*` functions, and run `just format` and `just pack-sync`.

- **Seat:** build
- **After:** dpt-s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -race ./internal/...`
- **Criteria:**
  - **c1:** Every hermetic top-level `Test*` function across `tools/tillr-drain/internal/...` calls `t.Parallel()` as its first statement, while any test using `t.Setenv`/`t.Chdir` stays in Phase 1 (sequential) with zero raw `os.Setenv`/`os.Unsetenv`/`os.Chdir` calls remaining in `tools/tillr-drain/internal/...`.
  - **c2:** `go -C tools/tillr-drain test -race ./internal/...` passes cleanly with zero data races, zero panics (`t.Setenv called in parallel test`), and zero leaked background goroutines.
  - **c3:** `TestArchitecture` passes, zero `Test*` functions are dropped (`CheckDrainTestParity`), and `just format` + `just pack-sync` are clean.

### Task dpt-s3a: Enable native `t.Parallel()` on loop-free hermetic test files in `drain`

Implement the first batch of Slice `S3` ([Section 3.1](./drain-subpackages-and-parallel-tests.md#31-exact-classification-of-all-682-drain-test-files-at-b7f6fe90), [Section 3.3](./drain-subpackages-and-parallel-tests.md#33-mandatory-safety-invariants-and-failure-modes-d-dpt4), and [Section 5](./drain-subpackages-and-parallel-tests.md#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice)) across `tools/tillr-drain/drain/*_test.go`. Add first-line `t.Parallel()` to every top-level `Test*` function in loop-free hermetic `*_test.go` files in `tools/tillr-drain/drain/` (files with no `Setenv`/`Unsetenv`/`Chdir` and no `Loop`/`passFixture` driver), preserving all `Setenv`/`Unsetenv`/`Chdir` files in Phase 1 (sequential). Fix any shared-fixture race exposed under `-race` without relaxing `TestArchitecture` or dropping any `Test*` function, and run `just format` and `just pack-sync`.

- **Seat:** build
- **After:** dpt-s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -race -timeout 120s ./drain -run 'Test(Architecture|Contract|EveryReasonConstantHasAHoldRule|AllDefinedHoldReasonsAreClassified|PendingCache|SiteClassify|Gathered)'`
- **Criteria:**
  - **c1:** All loop-free hermetic `*_test.go` files in `tools/tillr-drain/drain/` (excluding `Setenv`/`Unsetenv`/`Chdir` files and `Loop`-exercising files deferred to `dpt-s3b`) call `t.Parallel()` as the first statement of each top-level `Test*` function.
  - **c2:** No `Setenv`/`Unsetenv`/`Chdir` test calls `t.Parallel()`, no `t.Parallel()` test calls `t.Setenv`/`t.Chdir`, and representative targeted `-race` runs across the parallelized batch pass with zero data races or panics.
  - **c3:** `TestArchitecture` passes, zero `Test*` functions are dropped (`CheckDrainTestParity`), and `just format` + `just pack-sync` are clean.

### Task dpt-s3b: Enable native `t.Parallel()` on remaining loop-exercising hermetic test files in `drain`

Implement the second batch of Slice `S3` ([Section 3.1](./drain-subpackages-and-parallel-tests.md#31-exact-classification-of-all-682-drain-test-files-at-b7f6fe90), [Section 3.3](./drain-subpackages-and-parallel-tests.md#33-mandatory-safety-invariants-and-failure-modes-d-dpt4), and [Section 5](./drain-subpackages-and-parallel-tests.md#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice)) across `tools/tillr-drain/drain/*_test.go`. Add first-line `t.Parallel()` to every remaining hermetic (non-`Setenv`/`Unsetenv`/`Chdir`) `*_test.go` file in `tools/tillr-drain/drain/` that exercises `Loop` or `passFixture`, ensuring every Phase 1 sequential test cleans up background goroutines before returning so Phase 2 parallel tests run race-free. Keep `TestArchitecture` green, drop zero `Test*` functions, and run `just format` and `just pack-sync`.

- **Seat:** build
- **After:** dpt-s3a
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -race -timeout 120s ./drain -run 'Test(PassTrunk|RelaunchClaim|EndedItem|WorktreeCollect|PausedJudgeUnreadable|ReapScan|StoppedByOperator|TrunkRepairLaneRestore)'`
- **Criteria:**
  - **c1:** Every non-`Setenv`/`Unsetenv`/`Chdir` `*_test.go` file in `tools/tillr-drain/drain/` calls `t.Parallel()` as the first statement of each top-level `Test*` function (leaving only `Setenv`/`Unsetenv`/`Chdir` tests in Phase 1).
  - **c2:** Phase 1 sequential tests wait for any background goroutines before returning, and targeted `-race` runs exercising Phase 1 + Phase 2 together pass with zero races or `t.Setenv called in parallel test` panics.
  - **c3:** `TestArchitecture` passes, zero `Test*` functions are dropped (`CheckDrainTestParity`), and `just format` + `just pack-sync` are clean.

### Task dpt-s8a: Add gate lint rule banning raw `os.Setenv`, `os.Unsetenv`, and `os.Chdir` in `*_test.go`

Implement the [`OQ-DPT3`](./drain-subpackages-and-parallel-tests.md#OQ-DPT3) (Option A) piece of Slice `S8` ([Section 5](./drain-subpackages-and-parallel-tests.md#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice) and the [Decision Ledger](./drain-subpackages-and-parallel-tests.md#7-decision-ledger)) across [`tools/gate/`](../../tools/gate/) without modifying `tools/tillr-drain/architecture_test.go`. Add a fast, deterministic AST-based `change`-scope gate lint check (wired into [`tools/gate/main.go`](../../tools/gate/main.go) and declared under `tools/gate/checks/`) that inspects added or modified `*_test.go` files against `base_sha` and refuses raw `os.Setenv`, `os.Unsetenv`, and `os.Chdir` calls outside `func TestMain(m *testing.M)`, instructing authors to use `t.Setenv`/`t.Chdir` (or injected config) instead. Add unit tests in `tools/gate/` covering allowed `TestMain` setup, allowed `t.Setenv`/`t.Chdir`, refused raw `os.Setenv`/`os.Unsetenv`/`os.Chdir` in `Test*` and `init()`, and untouched-file scoping. Run `just format` and `just pack-sync` if any `tools/tillr*` file changes.

- **Seat:** build
- **After:** dpt-s1
- **Waits on questions:** none
- **Verify:** `go -C tools/gate test . -run 'Test.*ProcessGlobal|Test.*TestEnvLint|Test.*Setenv|TestChangeGate'`
- **Criteria:**
  - **c1:** A fast `change`-scope gate check in `tools/gate/` (registered in `tools/gate/main.go` and `tools/gate/checks/`) AST-parses changed `*_test.go` files and refuses raw `os.Setenv`, `os.Unsetenv`, and `os.Chdir` calls outside `func TestMain(m *testing.M)` with an actionable error message naming file, function, and call.
  - **c2:** `tools/tillr-drain/architecture_test.go` is untouched, honoring [`OQ-DPT3`](./drain-subpackages-and-parallel-tests.md#OQ-DPT3) Option A (standard gate lint rule, not `TestArchitecture`).
  - **c3:** Unit tests in `tools/gate/` cover `init()`, `Test*`, helper functions, `TestMain` exemption, `t.Setenv`/`t.Chdir` acceptance, and `base_sha..head_sha` diff scoping; `just format` passes.

### Task dpt-s8b: Relax `-parallel 1` and `GOMAXPROCS=1` in `tillr-gate shards` for `t.Parallel()` packages

Implement the [`OQ-DPT2`](./drain-subpackages-and-parallel-tests.md#OQ-DPT2) piece of Slice `S8` ([Section 4](./drain-subpackages-and-parallel-tests.md#4-gate-parity-edge-and-sharding-alignment), [Section 5](./drain-subpackages-and-parallel-tests.md#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice), and the [Decision Ledger](./drain-subpackages-and-parallel-tests.md#7-decision-ledger)) across [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go), [`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go), [`tools/tillr-gate/shards/edges.go`](../../tools/tillr-gate/shards/edges.go), and [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go). Detect packages whose tests use `t.Parallel()` (and packages below `ShardThreshold = 100` tests) and stop forcing `-parallel 1` / `-test.parallel=1` and `GOMAXPROCS=1` for those packages, running `< 100`-test packages natively without custom sharding so `go-test-tillr-drain` unifies with native `go test ./...` as sub-packages shrink below `100` tests. Update [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go) (`TestSingleTestShardSetsGOMAXPROCSAndP1` and new coverage for `t.Parallel()`-enabled and `< 100`-test packages), keeping sequential-only sharded packages unchanged. Run `just format` and `just pack-sync`.

- **Seat:** build
- **After:** dpt-s2, dpt-s3b
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test ./shards -run 'TestSingleTestShard|Test.*Parallel|Test.*Cached|Test.*Threshold' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-gate/shards/runner.go` and `tools/tillr-gate/shards/cached.go` omit `-parallel 1` / `-test.parallel=1` and `GOMAXPROCS=1` for `t.Parallel()`-enabled packages (without throttling for host CPU oversubscription per [`OQ-DPT2`](./drain-subpackages-and-parallel-tests.md#OQ-DPT2)), while preserving serial execution for packages with zero `t.Parallel()` tests.
  - **c2:** Packages with fewer than `ShardThreshold` (`100`) tests run as a single native `go test` invocation without custom sharding, and `tools/tillr-gate/shards/shards_test.go` verifies both parallel-enabled and serial-only packages.
  - **c3:** `just format` and `just pack-sync` pass.

### Task dpt-s8c: Refactor `PATH`, subprocess stub, `git` env, and SQLite trace `Setenv` tests to injected config

Implement the first batch of [`OQ-DPT1`](./drain-subpackages-and-parallel-tests.md#OQ-DPT1) in Slice `S8` ([Section 3.1](./drain-subpackages-and-parallel-tests.md#31-exact-classification-of-all-682-drain-test-files-at-b7f6fe90) and [Section 5](./drain-subpackages-and-parallel-tests.md#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice)) across `tools/tillr-drain/drain/` (and `tools/tillr-store/` if adding `WithTraceWriter` where needed). Replace process-global `t.Setenv`/`os.Setenv` mutations with injected per-instance config for the four highest-volume categories:
1. `PATH` mock-binary lookups → explicit binary paths on `ProcessSteps` or child-only `cmd.Env`;
2. Subprocess stub IPC variables (`STUB_*`, `GATE_*`, `PASS_*`, `WALL_STOP`, `CRASH_STOP`, `WORKER_PIDS`) → `ProcessSteps.ChildEnv` merged into child `cmd.Env`;
3. `git` environment variables (`GIT_CONFIG_GLOBAL`, `GIT_AUTHOR_DATE`, `GIT_COMMITTER_DATE`, `GIT_CEILING_DIRECTORIES`) → `cmd.Env` on `git` helper invocations;
4. `TILLR_SQLITE_TRACE` → injected `io.Writer` trace configuration.

Add first-line `t.Parallel()` to every migrated test file that no longer mutates process-global env or cwd. Keep `TestArchitecture` green (no new domain `.go` file in `drain/`, `struct Loop` within ceilings), drop zero `Test*` functions, and run `just format` and `just pack-sync`.

- **Seat:** build
- **After:** dpt-s3b, dpt-s8a
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -race -timeout 120s ./drain -run 'Test(LandReasonTrace|SessionTrace|SyncTrace|ProcessSteps|Git)'`
- **Criteria:**
  - **c1:** `PATH`, subprocess-stub IPC, `git` env, and `TILLR_SQLITE_TRACE` test files in `tools/tillr-drain/drain/` pass env/writer configuration per-instance (`ProcessSteps.ChildEnv`, explicit binary paths, `git` `cmd.Env`, trace writer) instead of mutating process-global env, and call first-line `t.Parallel()`.
  - **c2:** Targeted `-race` runs over the migrated files pass with zero data races or `t.Setenv called in parallel test` panics, and `TestArchitecture` passes without raising any ceiling.
  - **c3:** Zero `Test*` functions are dropped (`CheckDrainTestParity`), and `just format` + `just pack-sync` are clean.

### Task dpt-s8d: Refactor `LoopConfig` runtime-path, restart-roll, and system-env `Setenv` tests to injected config

Implement the second batch of [`OQ-DPT1`](./drain-subpackages-and-parallel-tests.md#OQ-DPT1) in Slice `S8` ([Section 3.1](./drain-subpackages-and-parallel-tests.md#31-exact-classification-of-all-682-drain-test-files-at-b7f6fe90) and [Section 5](./drain-subpackages-and-parallel-tests.md#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice)) across `tools/tillr-drain/drain/`. Replace the remaining parameterizable `Setenv`/`Unsetenv` mutations with injected config:
1. Tillr runtime paths and config (`TILLR_LOOP_STORE`, `TILLR_INSTALL_ROOT`, `TILLR_RUN_BIN`, `TILLR_CONFIG_DIR`, `TILLR_PI_BUILDS_DIR`, `TILLR_REPO_ROOT`, `TILLR_RUN_ID`) → explicit fields on `LoopConfig` / `ProcessSteps`;
2. Non-exec process restart and roll state (`TILLR_RESTART_REQUEST`, `TILLR_RESTART_FROM`, `TILLR_LAUNCHER`, `ROLL_*`, `SCHEMA_ROLL_*`) → `LoopConfig.CarriedRestart` or an injected `GetEnv` hook;
3. System / harness env and credential resets (`HOME`, `XDG_CONFIG_HOME`, `XDG_RUNTIME_DIR`, `AWS_*`, `GITHUB_TOKEN`) → injected config paths / mock providers.

Add first-line `t.Parallel()` to every migrated test file so only the ~`8` genuinely process-global test files (`Chdir` tests and true exec/signal tests: `comment_intake_test.go`, `hook_completion_test.go`, `stage_launch_coordinator_test.go`, `step_check_test.go`, `stopped_check_test.go`, `committed_events_main_test.go`, `live_scale_stop_test.go`, `restart_test.go`) remain sequential in Phase 1. Keep `TestArchitecture` green, drop zero `Test*` functions, and run `just format` and `just pack-sync`.

- **Seat:** build
- **After:** dpt-s8c
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test -race -timeout 120s ./drain -run 'Test(Restart|Roll|Config|InstallRoot|LiveScale)'`
- **Criteria:**
  - **c1:** All parameterizable runtime-path, restart-roll, and system-env `Setenv`/`Unsetenv` test files in `tools/tillr-drain/drain/` use injected config (`LoopConfig`, `ProcessSteps`, or `GetEnv`) and call first-line `t.Parallel()`, leaving only genuinely process-global `Chdir` / exec / signal tests in Phase 1 (`<= 12` `Setenv`/`Unsetenv`/`Chdir` files in `drain/`).
  - **c2:** Targeted `-race` runs over the migrated files pass with zero data races or `t.Setenv called in parallel test` panics, and `TestArchitecture` passes without raising any ceiling.
  - **c3:** Zero `Test*` functions are dropped (`CheckDrainTestParity`), and `just format` + `just pack-sync` are clean.

### Task dpt-s8i: Refactor remaining `PATH`-shim `Setenv` tests (batch 2) and enforce `<= 12` process-global ceiling

Complete the remaining `PATH`-shim and parameterizable `Setenv`/`Unsetenv` test migrations for [`OQ-DPT1`](./drain-subpackages-and-parallel-tests.md#OQ-DPT1) in Slice `S8` ([Section 3.1](./drain-subpackages-and-parallel-tests.md#31-exact-classification-of-all-682-drain-test-files-at-b7f6fe90) and [Section 5](./drain-subpackages-and-parallel-tests.md#5-low-risk-slice-by-slice-migration-plan-trunk-green-at-every-slice)) across `tools/tillr-drain/drain/*_test.go` (down from `47` `Setenv`/`Unsetenv`/`Chdir` files at `a78cb7ce`). Replace remaining `PATH`-shim and parameterizable `Setenv`/`Unsetenv` mutations with injected per-instance config (`ProcessSteps.ChildEnv`, explicit binary paths, `GitEnv`, `LoopConfig`, or injected `GetEnv`), add first-line `t.Parallel()` to every migrated test file, and enforce the `<= 12` process-global (`Setenv`/`Unsetenv`/`Chdir`) test-file ceiling in `tools/tillr-drain/drain/` so only genuinely process-global `Chdir` / exec / signal tests remain sequential in Phase 1. Keep `TestArchitecture` green without raising any ceiling, drop zero `Test*` functions (`CheckDrainTestParity`), and run `just format` and `just pack-sync`.

- **Seat:** build
- **After:** dpt-s8d
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && test "$(rg -l '\.(Setenv|Unsetenv|Chdir)\(' tools/tillr-drain/drain/*_test.go | wc -l)" -le 12`
- **Criteria:**
  - **c1:** Remaining `PATH`-shim and parameterizable `Setenv`/`Unsetenv` test files in `tools/tillr-drain/drain/` use injected per-instance config and call first-line `t.Parallel()`, bringing `tools/tillr-drain/drain/*_test.go` to `<= 12` `Setenv`/`Unsetenv`/`Chdir` files (genuinely process-global `Chdir` / exec / signal tests only).
  - **c2:** Targeted `-race` runs over the migrated test files pass with zero data races or `t.Setenv called in parallel test` panics, and `TestArchitecture` passes without raising or weakening any ceiling.
  - **c3:** Zero `Test*` functions are dropped (`CheckDrainTestParity`), and `just format` + `just pack-sync` are clean.
