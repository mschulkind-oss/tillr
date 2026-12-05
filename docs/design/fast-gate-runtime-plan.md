---
title: "Fast Gate Runtime — Companion Build Plan"
status: accepted
stage: DECIDED
created: 2026-11-30
updated: 2026-12-05
tags: [design, tillr, gate, performance, plan]
depends-on:
  - fast-gate-runtime.md
planning-actions: none
summary: "Companion build plan for fast-gate-runtime.md declaring five build slices (fgs1 through fgs5, with fgs2 split into fgs2 plus per-module follow-ups fgs2b–fgs2e to stay within the 27-file candidate size limit) with zero open questions."
---

# Fast Gate Runtime — Companion Build Plan

**Design:** [`fast-gate-runtime.md`](./fast-gate-runtime.md) | **Design stamped at:** `e72dc7a1c8b10a19f46ed80a5dc1ed3124ea6cd8`

## Tasks

### Task fgs1: Share prebuilt gate binaries, bypass the yolo git shim in tillr-gate, and parallelize change-checks-test

Implement [`D-FGS2`](./fast-gate-runtime.md#D-FGS2) ([Section 5](./fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget)) across [`tools/gate/change_checks_test.go`](../../tools/gate/change_checks_test.go), [`tools/gate/elapsed_time_test.go`](../../tools/gate/elapsed_time_test.go), [`tools/gate/change_gate_test.go`](../../tools/gate/change_gate_test.go), [`tools/gate/checks/change-checks-test.json`](../../tools/gate/checks/change-checks-test.json), and [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go). Share one `sync.Once` `repo-gate` binary and one `sync.Once` `tillr-gate` binary built with `-ldflags="-s -w"` across the `tools/gate` test process (cleaned up in `TestMain`), replace the `#!/usr/bin/env python3` stub `uvx` in `newChangeFixture(t, true)` with a POSIX `/bin/sh` script, resolve a cached `vantage-check` executable once when present for `newChangeFixture(t, false)`, apply `BypassGitShimEnv` inside `checkEnv` in `tools/tillr-gate/run.go`, deduplicate `TestChangeGate*` between `change-checks-test.json` and `gate-adapters-test.json`, and add `t.Parallel()` across isolated `t.TempDir()` tests and subtests.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/gate test ./... && go -C tools/tillr-gate test . && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `newChangeFixture` and `buildTillrGateForTest` in `tools/gate` build `repo-gate` and `tillr-gate` at most once per `go test` process via `sync.Once` with `-ldflags="-s -w"` (removing temporary binaries on `TestMain` exit), `newChangeFixture(t, true)` writes a POSIX `/bin/sh` stub `uvx` with zero Python invocations, and `newChangeFixture(t, false)` invokes a once-resolved `vantage-check` tool binary directly when present with automatic fallback to `uvx vantage-check`.
  - **c2:** `checkEnv` in `tools/tillr-gate/run.go` applies `BypassGitShimEnv` (matching `goaffected` and `shards`) so gate checks invoke real `git` rather than `/home/agent/.yolo/bin/block/git`, covered by a unit test in `tools/tillr-gate`.
  - **c3:** `TestChangeGateSuitesRunPreMergeOnGateEditsOutsideFastBudget` in `tools/gate/change_checks_test.go` is renamed to `TestChangeSuitesRunPreMergeOnGateEditsOutsideFastBudget` and `tools/gate/checks/change-checks-test.json` narrows `TestChange` to `TestChange([^G]|$)` so `TestChangeGate*` runs in `gate-adapters-test.json` without duplicate execution in `change-checks-test.json`, while every test in `change_checks_test.go`, `elapsed_time_test.go`, and `change_gate_test.go` still runs in one of the two pre-merge checks.
  - **c4:** Isolated temp-repo tests in `change_checks_test.go`, `elapsed_time_test.go`, and `change_gate_test.go` call `t.Parallel()` with zero `go test -race` data races and zero process-global working-directory or environment mutations; `just format` and `just pack-sync` pass.

### Task fgs2: Unthrottle go-affected builds, deduplicate multi-shard links, and make suite CLI binary builds lazy

Implement the `go-affected` runner and shared lazy-build helper portion of [`D-FGS3`](./fast-gate-runtime.md#D-FGS3) ([Section 5](./fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget)) in [`tools/tillr-gate/goaffected/`](../../tools/tillr-gate/goaffected/) and a new shared helper package `tools/tillr/testbin`. Pass `-ldflags="-s -w" -vet=off` in `go-affected` (`go-vet` runs in the same gate), raise `GOMAXPROCS` from `1` to `2` while keeping `-p 1 -parallel 1`, deduplicate multi-shard `cmd/link` actions per package via `-toolexec` without breaking native `go test -json` `(cached)` hits, provide the per-invocation binary cache directory, and ship the shared lazy `sync.Once` binary-build helper that follow-up tasks `fgs2b`–`fgs2e` adopt across the seven `TestMain` suites so every candidate stays within the 27-file `DefaultCandidateSizeLimits` ceiling (`tools/tillr/settings/settings.go`).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test ./goaffected/... && go -C tools/tillr test ./testbin/... && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `RunSelectedTests` in `tools/tillr-gate/goaffected/runner.go` passes `-ldflags="-s -w"` and `-vet=off` to `go test`, sets `GOMAXPROCS=2` while preserving `-p 1 -parallel 1` (keeping tests inside each shard strictly serial), and deduplicates `cmd/link` outputs by build ID across multi-shard invocations of the same package via a `-toolexec` link-cache helper cleaned up when the package's shards finish, while repeat single- and multi-shard runs still hit Go's native `(cached)` test cache.
  - **c2:** A shared lazy CLI binary-build helper package (`tools/tillr/testbin`) provides `sync.Once`-backed lazy `go build -ldflags="-s -w"` resolution and cleanup for suite tests, reading the per-invocation binary cache directory environment variable only inside the lazy build path (so pure-Go shards that never request a CLI binary execute zero child `go build`s and read no per-run cache env var) and guarding shared cache population with file locking and atomic rename keyed by target module/package path and `TILLR_GATE_EDGE_INPUTS`.
  - **c3:** `go-affected` (`RunSelectedTests` in `tools/tillr-gate/goaffected/runner.go`) creates and cleans up the per-invocation binary cache directory and exports its path to shard processes so multiple shards of one `go-affected` run compile each target binary (`tillr-drain`, `tillr-view`, `tillr-store`, `tillr-item`, `tillr-land`, `tillr-run`, `tillr-cli`) at most once when calling `tools/tillr/testbin`.
  - **c4:** Automated tests in `tools/tillr-gate/goaffected` and `tools/tillr/testbin` verify multi-shard link deduplication, preserved `(cached)` hit behavior, zero-build/no-env-read behavior on pure-Go tests, and single-build sharing across concurrent shards; `just format` and `just pack-sync` pass.

### Task fgs2b: Convert tillr-drain and tillr-view TestMain CLI binary builds to lazy helpers

Implement the `tillr-drain` and `tillr-view` suite portion of [`D-FGS3`](./fast-gate-runtime.md#D-FGS3) ([Section 5](./fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget)) across [`tools/tillr-drain/main_test.go`](../../tools/tillr-drain/main_test.go), [`tools/tillr-view/main_test.go`](../../tools/tillr-view/main_test.go), and their sibling test files that reference the package-level `bin` and `viewBin` globals.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** fgs2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^(TestArchitecture|TestVersion)$' && go -C tools/tillr-view test . -run '^(TestEdgeInputs|TestVersion)$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-drain/main_test.go` and its sibling test files in `tools/tillr-drain` replace the eager `TestMain` `go build` and global `bin` variable with lazy `sync.Once` binary resolution via `tools/tillr/testbin` (`-ldflags="-s -w"`), so pure-Go shards (such as `TestArchitecture`) execute zero child `go build`s and read no per-run binary cache env var.
  - **c2:** `tools/tillr-view/main_test.go` and its sibling test files in `tools/tillr-view` replace the eager `TestMain` `go build` and global `viewBin` variable with lazy `sync.Once` binary resolution via `tools/tillr/testbin` (`-ldflags="-s -w"`), so pure-Go shards (such as `TestEdgeInputs`) execute zero child `go build`s and read no per-run binary cache env var.
  - **c3:** `TestArchitecture` in `tools/tillr-drain`, targeted CLI-invoking and pure-Go tests in both modules, `just format`, and `just pack-sync` pass.

### Task fgs2c: Convert tillr-store, tillr-land, and tillr-cli TestMain CLI binary builds to lazy helpers

Implement the `tillr-store`, `tillr-land`, and `tillr-cli` suite portion of [`D-FGS3`](./fast-gate-runtime.md#D-FGS3) ([Section 5](./fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget)) across [`tools/tillr-store/main_test.go`](../../tools/tillr-store/main_test.go), [`tools/tillr-land/main_test.go`](../../tools/tillr-land/main_test.go), [`tools/tillr-cli/main_test.go`](../../tools/tillr-cli/main_test.go), and their sibling test files that reference the package-level `bin`, `itemBin`, and `wrapperBin` globals.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** fgs2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-store test . -run '^TestVersion$' && go -C tools/tillr-land test . -run '^TestVersion$' && go -C tools/tillr-cli test . -run '^TestResolve' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-store/main_test.go` and its sibling test files in `tools/tillr-store` replace the eager `TestMain` `go build` and global `bin` variable with lazy `sync.Once` binary resolution via `tools/tillr/testbin` (`-ldflags="-s -w"`), so pure-Go shards execute zero child `go build`s and read no per-run binary cache env var.
  - **c2:** `tools/tillr-land/main_test.go` and its sibling test files in `tools/tillr-land` replace the eager `TestMain` `go build`s and global `bin`/`itemBin` variables with lazy `sync.Once` binary resolution via `tools/tillr/testbin` (`-ldflags="-s -w"`), so pure-Go shards execute zero child `go build`s and read no per-run binary cache env var.
  - **c3:** `tools/tillr-cli/main_test.go` and its sibling test files in `tools/tillr-cli` replace the eager `TestMain` `go build` and global `wrapperBin` variable with lazy `sync.Once` binary resolution via `tools/tillr/testbin` (`-ldflags="-s -w"`), so pure-Go shards execute zero child `go build`s and read no per-run binary cache env var; `just format` and `just pack-sync` pass.

### Task fgs2d: Convert tillr-item TestMain CLI binary builds to lazy helpers

Implement the `tillr-item` suite portion of [`D-FGS3`](./fast-gate-runtime.md#D-FGS3) ([Section 5](./fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget)) across [`tools/tillr-item/main_test.go`](../../tools/tillr-item/main_test.go) and its sibling test files that reference the package-level `bin` global.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** fgs2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test . -run '^TestVersion$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-item/main_test.go` and its sibling test files in `tools/tillr-item` replace the eager `TestMain` `go build` and global `bin` variable with lazy `sync.Once` binary resolution via `tools/tillr/testbin` (`-ldflags="-s -w"`), so pure-Go shards execute zero child `go build`s and read no per-run binary cache env var.
  - **c2:** Targeted CLI-invoking and pure-Go tests in `tools/tillr-item`, `just format`, and `just pack-sync` pass within the 27-file candidate size limit.

### Task fgs2e: Convert tillr-run TestMain CLI binary builds to lazy helpers

Implement the `tillr-run` suite portion of [`D-FGS3`](./fast-gate-runtime.md#D-FGS3) ([Section 5](./fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget)) across [`tools/tillr-run/main_test.go`](../../tools/tillr-run/main_test.go) and its sibling test files that reference the package-level `bin` global.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** fgs2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-run test . -run '^TestVersion$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-run/main_test.go` and its sibling test files in `tools/tillr-run` replace the eager `TestMain` `go build` and global `bin` variable with lazy `sync.Once` binary resolution via `tools/tillr/testbin` (`-ldflags="-s -w"`), so pure-Go shards execute zero child `go build`s and read no per-run binary cache env var.
  - **c2:** Any lazy-build unit test added for `tools/tillr-run` lives in `tools/tillr-run/main_test.go` (keeping the candidate within the 27-file candidate size limit), and targeted CLI-invoking and pure-Go tests in `tools/tillr-run`, `just format`, and `just pack-sync` pass.

### Task fgs3: Replace cross-module full-drain-compile parity bottlenecks in shards and tillr-loop

Implement [`D-FGS4`](./fast-gate-runtime.md#D-FGS4) ([Section 5](./fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget)) across [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go), [`tools/tillr-drain/drain/committed_events_main_test.go`](../../tools/tillr-drain/drain/committed_events_main_test.go), and [`tools/tillr-loop/loop/loop_test.go`](../../tools/tillr-loop/loop/loop_test.go) so neither parity test compiles every test binary in `tools/tillr-drain` or eagerly builds `tillr-run` and `tillr-gate` just to check test names or CLI flags.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test ./shards -run 'Parity' && go -C tools/tillr-loop test ./loop -run 'TestHookDispatchMatchesDrainFlagCases' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `TestDrainNameParity` in `tools/tillr-gate/shards/shards_test.go` verifies that `ScanPackageTests` (the live discovery path used by `RunCached` and `goaffected`) produces the exact `(import_path, TestName)` set parsed via `go/parser` AST over `go list -json ./...`'s active `TestGoFiles` and `XTestGoFiles` across every package in `tools/tillr-drain` without invoking `go test -list` or `RunUncached` across `tools/tillr-drain`, finishing in under `5 s` on warm cache while a small synthetic fixture test continues to cover `RunUncached` vs `RunCached` discovery parity.
  - **c2:** `runDrainTests` in `tools/tillr-drain/drain/committed_events_main_test.go` defers building fallback `tillr-run` and `tillr-gate` binaries (`-ldflags="-s -w"`) until a test or helper requests them (or honors `TILLR_DRAIN_SKIP_EAGER_BINS=1` when running pure unit tests that spawn neither binary), adding zero new domain `.go` files in `tools/tillr-drain/drain` and keeping `TestArchitecture` green.
  - **c3:** `TestHookDispatchMatchesDrainFlagCases` in `tools/tillr-loop/loop/loop_test.go` runs `TestTillrLoopDefinitionHookFlagParity` with `-ldflags="-s -w" -vet=off` and without triggering eager `tillr-run` or `tillr-gate` builds in `runDrainTests`, preserving full CLI hook-flag parity coverage; `just format` and `just pack-sync` pass.

### Task fgs4: Extract leaf schema packages for tillr-store and narrow go-test-edges.json and change-checks-test.json

Implement [`D-FGS5`](./fast-gate-runtime.md#D-FGS5) ([Section 5](./fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget)) across [`tools/tillr-store/main.go`](../../tools/tillr-store/main.go), `tools/tillr-drain/schema`, `tools/tillr-item/schema`, `tools/tillr-land/schema`, `tools/tillr-run/schema`, [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json), and [`tools/gate/checks/change-checks-test.json`](../../tools/gate/checks/change-checks-test.json).

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** fgs1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-store test ./... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate go-edges && go -C tools/gate test ./... -run 'TestDocuments|TestChange|TestGoEdges' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** SQLite schema registration (`store.RegisterDDL` / `store.RegisterColumn` / schema init) is extracted into leaf exported `schema` subpackages (`github.com/mschulkind-oss/tillr-drain/schema`, `github.com/mschulkind-oss/tillr-item/schema`, `github.com/mschulkind-oss/tillr-land/schema`, `github.com/mschulkind-oss/tillr-run/schema`) that import only `tillr/store` (and stdlib), are blank-imported by both their parent implementation packages and `tools/tillr-store/main.go`, keep `tillr-store init` schema output identical, obey `TestArchitecture` (`D-GR47`), and prevent non-schema edits in `tools/tillr-drain/drain` from marking `tillr-store` import-affected.
  - **c2:** Explicit `build_tests` and `read_tests` maps narrow every multi-test package in `tools/gate/go-test-edges.json` (`tillr-store` — keeping `"tillr-view"` in `builds` because `tools/tillr-store/init_schema_test.go` builds and executes it — plus `tillr-drain`, `tillr-drain/forkgate`, `tillr-drain/keep`, `tillr-watch`, `tillr-gate`, `tillr-gate/goaffected`, `tillr-loop/loop`, `tillr-run`, `tillr-run/run`, `tillr-run/native`, `tillr-item`, `tillr-item/item`, `tillr-view`, `tillr/bench`, `tillr/gitidentity`, and `tillr/watch`) to the exact top-level `Test*` functions that build or read each declared target.
  - **c3:** `tools/gate/checks/change-checks-test.json` replaces wholesale `"tools/tillr/"` in `reads` with the exact `tools/tillr/` paths `tools/gate` imports or invokes (`tools/tillr/checkresult/`, `tools/tillr/disabledtests/`, `tools/tillr/settings/`, `tools/tillr/definition/`, `tools/tillr/store/`, `tools/tillr/packdocs/`, `tools/tillr/packmirror/`, `tools/tillr/tillrdocs/`, `tools/tillr/gitidentity/`, `tools/tillr/testbudgets/`, `tools/tillr/cmd/`, `tools/tillr/go.mod`, `tools/tillr/go.sum`), and `tools/gate/repo-gate go-edges`, `just format`, and `just pack-sync` pass.

### Task fgs5: Refresh tools/go-test-durations.json across all 14 modules and fix shard sizing in go-affected

Implement [`D-FGS6`](./fast-gate-runtime.md#D-FGS6) ([Section 5](./fast-gate-runtime.md#5-five-soundness-preserving-build-slices-and-runtime-budget)) in [`tools/go-test-durations.json`](../../tools/go-test-durations.json) and [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) so no heavy `< 100`-test package runs unsharded on a single core and no fast `>= 100`-test package is forced into `6` separate test binaries.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** fgs2, fgs2b, fgs2c, fgs2d, fgs2e, fgs3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-gate test ./goaffected/... -run 'Shard|Duration|Assign' && go run -C tools/tillr-gate . go-affected --dry-run --root . --base fd76cf16~1 --head fd76cf16 && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/go-test-durations.json` is refreshed from live `go test -json` elapsed measurements across all `14` Go modules under `tools/` (excluding deferred `tools/tillr-drain/drain` only if unchanged, or including all non-deferred packages across `tillr-gate/goaffected`, `tillr-gate/shards`, `tillr-drain`, `tillr-drain/forkgate`, `tillr-drain/keep`, `tillr-drain/internal/*`, `tillr-view`, `tillr-roll/roll`, `tillr-loop/loop`, `tillr-watch`, `tillr-store`, `tillr-run/*`, `tillr-item/*`, `tillr-land/*`, `tillr-cli`, `tillr-trace`, and `tillr/*`).
  - **c2:** `RunPackages` in `tools/tillr-gate/goaffected/runner.go` computes duration-based `shardCount` (`ceil(estTotal / NarrowedShardDurationThreshold)`, clamped to `[2, maxShards]`) for `< 100`-test packages even when `durations[item.ImportPath]` is `nil` (falling back to `1.0 s` per test so any newly added `>= 25`-test package shards automatically between duration refreshes), and sizes `>= 100`-test packages with recorded `pkgDurations` by `ceil(estTotal / NarrowedShardDurationThreshold)` (`1..maxShards`) rather than unconditionally clamping to `MinShards = 6` when `estTotal < NarrowedShardDurationThreshold`.
  - **c3:** Unit tests in `tools/tillr-gate/goaffected` verify shard counts across unrecorded `< 100`-test packages with `>= 25` tests, recorded `< 100`-test heavy packages (`goaffected`, `forkgate`, and `tillr-view` `build_tests`), and recorded `>= 100`-test fast packages; `just format` and `just pack-sync` pass.
