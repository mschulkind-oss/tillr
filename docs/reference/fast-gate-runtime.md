---
title: "Fast-gate runtime optimizations and runqueue-wait measurements"
status: accepted
stage: CURRENT
verified: 2026-12-07
verified_commit: 672b02905befcb905f504b014bd5ae266f20c9ae
covers:
  - tools/gate/gate_budget_test.go
  - tools/gate/change_checks_test.go
  - tools/gate/elapsed_time_test.go
  - tools/gate/change_gate_test.go
  - tools/gate/checks/change-checks-test.json
  - tools/gate/go-test-edges.json
  - tools/go-test-durations.json
  - tools/tillr-gate/run.go
  - tools/tillr-gate/goaffected/runner.go
  - tools/tillr-gate/goaffected/shard_sizing_test.go
  - tools/tillr-gate/internal/linkcache/linkcache.go
  - tools/tillr-gate/shards/shards_test.go
  - tools/tillr-gate/shards/ast_parity_test.go
  - tools/tillr/testbin/testbin.go
  - tools/tillr-drain/main_test.go
  - tools/tillr-drain/drain/committed_events_main_test.go
  - tools/tillr-drain/schema/schema.go
  - tools/tillr-drain/schema/ddl/ddl.go
  - tools/tillr-view/main_test.go
  - tools/tillr-store/main.go
  - tools/tillr-store/main_test.go
  - tools/tillr-item/main_test.go
  - tools/tillr-item/schema/schema.go
  - tools/tillr-land/main_test.go
  - tools/tillr-land/schema/schema.go
  - tools/tillr-run/main_test.go
  - tools/tillr-run/schema/schema.go
  - tools/tillr-cli/main_test.go
  - tools/tillr-loop/loop/loop_test.go
  - tools/tillr-watch/rules/fast-gate-slow.toml
tags:
  - tillr
  - gate
  - performance
  - testing
  - reference
summary: "How tillr keeps pre-merge fast-gate execution under its ~40 s median target without skipping checks or adding load-triggered timeouts: shared test-process binaries, git-shim bypass, parallelized change-checks-test, GOMAXPROCS=2 and -toolexec link deduplication in go-affected, lazy sync.Once CLI test binaries via tools/tillr/testbin, AST-based parity tests, leaf tillr-store schema packages with narrowed go-test-edges.json and change-checks-test.json reads, and duration-based shard sizing over 176 recorded Go packages."
vantage:
  status-chip: true
---

# Fast-gate runtime optimizations and runqueue-wait measurements

**Status:** Verified 2026-12-07 against `672b02905befcb905f504b014bd5ae266f20c9ae`. All five
check-preserving optimization slices are built on `main` (`54c8d8d2`, `86ccdb06`, `ac65bd3b`,
`fd5b9a1d`, `4f008e62`, `60793da1`, `a78cb7ce`, `459519d3`, `08126498`, `204003e8`). Standing owner
rulings ([`D-GR15`](./gate.md#D-GR15), [`D-GR38`](./gate.md#D-GR38), [`R-WT2`](./workspace-tmpfs-scratch.md#R-WT2),
[`R-GC1`](../design/gate-test-caching.md#R-GC1), [`D-GR53`](./gate.md#D-GR53),
[`D-GR56`](./fast-gate-tillr-drain-options.md#OQ-DFG1), [`OQ-GR6`](./gate.md#OQ-GR6), and
[`OQ-GR7`](./gate.md#OQ-GR7)) and designer's decisions [`D-FGS1`](#D-FGS1) through
[`D-FGS6`](#D-FGS6) (open to owner overturn) are preserved in [Why it's this way](#7-why-its-this-way).

Tillr holds pre-merge fast-gate latency within its ~`40 s` median target ([`D-GR38`](./gate.md#D-GR38))
without skipping checks, weakening coverage, or adding load-triggered timeouts ([`D-GR15`](./gate.md#D-GR15)).
Every optimization removes redundant compilation, linking, wrapper-process spawning, or unnarrowed
cross-package fan-out in `change-checks-test` and `go-affected` while preserving full verification
soundness.

| Component | Lives in |
| :--- | :--- |
| `tools/gate` shared `repo-gate` wrapper (`REPO_GATE_TEST_AS_MAIN=1`), `sync.Once` `tillr-gate` binary, POSIX `/bin/sh` stub `uvx`, cached `vantage-check` resolution, and `t.Parallel()` fixtures | [`tools/gate/gate_budget_test.go`](../../tools/gate/gate_budget_test.go) (`buildRepoGateForTest`, `cleanupTestBinaries`), [`tools/gate/change_checks_test.go`](../../tools/gate/change_checks_test.go) (`TestMain`, `resolveVantageCheck`, `newChangeFixture`, `buildTillrGateForTest`), [`tools/gate/elapsed_time_test.go`](../../tools/gate/elapsed_time_test.go), [`tools/gate/change_gate_test.go`](../../tools/gate/change_gate_test.go) |
| Gate-wide `BypassGitShimEnv` in check environments | [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) (`checkEnv`, `checkEnvWithStripped`) |
| Disjoint `change-checks-test` `-run` filter and narrowed `tools/tillr/` `reads` | [`tools/gate/checks/change-checks-test.json`](../../tools/gate/checks/change-checks-test.json) |
| `go-affected` build flags (`-ldflags=-s -w -vet=off`, `GOMAXPROCS=2`), per-package `-toolexec` link deduplication, and duration-based shard sizing | [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) (`RunSelectedTests`, `ShardThreshold`, `MinShards`, `NarrowedShardDurationThreshold`), [`tools/tillr-gate/internal/linkcache/linkcache.go`](../../tools/tillr-gate/internal/linkcache/linkcache.go) (`Main`, `QuotedCommand`), [`tools/tillr-gate/goaffected/shard_sizing_test.go`](../../tools/tillr-gate/goaffected/shard_sizing_test.go) |
| Shared lazy `sync.Once` CLI binary builder with per-invocation cache | [`tools/tillr/testbin/testbin.go`](../../tools/tillr/testbin/testbin.go) (`New`, `(*Binary).Resolve`, `(*Binary).Path`, `(*Binary).Cleanup`, `CacheDirEnv`), adopted by `main_test.go` in `tillr-drain`, `tillr-view`, `tillr-store`, `tillr-item`, `tillr-land`, `tillr-run`, and `tillr-cli` |
| AST-based `tillr-drain` test-name parity and `TILLR_DRAIN_SKIP_EAGER_BINS=1` hook-flag parity | [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go) (`TestDrainNameParity`, `TestRunUncachedVsRunCachedDiscoveryParity`), [`tools/tillr-gate/shards/ast_parity_test.go`](../../tools/tillr-gate/shards/ast_parity_test.go) (`astPackageTests`), [`tools/tillr-drain/drain/committed_events_main_test.go`](../../tools/tillr-drain/drain/committed_events_main_test.go) (`TestMain`), [`tools/tillr-loop/loop/loop_test.go`](../../tools/tillr-loop/loop/loop_test.go) (`TestHookDispatchMatchesDrainFlagCases`) |
| Leaf SQLite schema registration packages and narrowed cross-module test edges | [`tools/tillr-store/main.go`](../../tools/tillr-store/main.go), [`tools/tillr-drain/schema/schema.go`](../../tools/tillr-drain/schema/schema.go), [`tools/tillr-drain/schema/ddl/ddl.go`](../../tools/tillr-drain/schema/ddl/ddl.go), [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), [`tools/tillr-land/schema/schema.go`](../../tools/tillr-land/schema/schema.go), [`tools/tillr-run/schema/schema.go`](../../tools/tillr-run/schema/schema.go), [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) |
| Per-test elapsed duration table across 176 Go packages | [`tools/go-test-durations.json`](../../tools/go-test-durations.json) |
| Observational slow-gate watch rules | [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) (`fast-gate-run-slow`, `fast-gate-median-slow`) |

**Reads with:** [Gate](./gate.md) (fast and heavy tiers, `D-GR15`, `D-GR38`, [`OQ-GR6`](./gate.md#OQ-GR6), [`OQ-GR7`](./gate.md#OQ-GR7)),
[Gate test capacity](./gate-test-capacity.md) (kernel scheduling and `nice` classes),
[Load-invariant test budgets and slowness profiling](./load-invariant-test-budgets-and-slowness-profiling.md)
(active structural rules, `gate.slowness-profile.json`, and `tillr-trace slow`),
[RAM-backed `/tmp` and scratch bounds](./workspace-tmpfs-scratch.md) (stripped shards and per-check
`/tmp` bounds), [Fast-gate `tillr-drain` options](./fast-gate-tillr-drain-options.md) ([`OQ-DFG1`](./fast-gate-tillr-drain-options.md#OQ-DFG1)),
[Gate test caching](../design/gate-test-caching.md) (`R-GC1` and Landlock verdict caching), and
[Landing principles](../design/landing-principles.md) (Principles 1, 3, 8, 9, 12, 14, and 18).

**Terms:**

- **Processor working time (`sched_oncpu_ms`):** nanoseconds threads spent executing on a logical CPU,
  read from field 1 of Linux `/proc/<pid>/task/<tid>/schedstat`.
- **Processor wait time (`sched_rq_wait_ms`):** nanoseconds runnable threads spent queued in a
  kernel runqueue waiting for a logical CPU, read from field 2 of `/proc/<pid>/task/<tid>/schedstat`.
- **Mean active cores (`sched_oncpu_ms / wall_ms`):** average number of logical CPUs kept busy over
  a check's wall duration; values near `1.0` on a multi-core host indicate critical-path
  serialization rather than CPU scarcity.
- **Link-cache wrapper (`tillr-gate shards --link-cache`):** a Go `-toolexec` shim that
  synchronizes concurrent `cmd/link` invocations by `sha256(-buildid)` so multi-shard `go test`
  runs link each test binary once per package.

---

## 1. `change-checks-test` and `tillr-gate` check-environment optimizations

`tools/gate` and `tools/tillr-gate` eliminate per-fixture compilation, wrapper overhead, and serial
execution in `change-checks-test` ([`D-FGS2`](#D-FGS2)):

- **Zero-compile `repo-gate` test wrapper and `sync.Once` `tillr-gate` binary:**
  `buildRepoGateForTest` ([`tools/gate/gate_budget_test.go`](../../tools/gate/gate_budget_test.go))
  runs under `sync.Once` and writes a `/bin/sh` wrapper that sets `REPO_GATE_TEST_AS_MAIN=1` and
  re-executes `os.Executable()` (dispatched to `main()` at the top of `TestMain` in
  [`tools/gate/change_checks_test.go`](../../tools/gate/change_checks_test.go)), avoiding any child
  `go build` for `repo-gate`. `buildTillrGateForTest` builds `tillr-gate` at most once per test
  process under `sync.Once`, and `TestMain` calls `cleanupTestBinaries()` on exit.
- **POSIX `/bin/sh` stub `uvx` and cached `vantage-check`:** `newChangeFixture(t, true)` writes a
  `/bin/sh` stub `uvx` script with zero Python startups. `newChangeFixture(t, false)` calls
  `resolveVantageCheck()`, which resolves a local `vantage-check` executable once via `sync.Once`
  (falling back to `uvx vantage-check` when unavailable).
- **Direct `/bin/git` via `BypassGitShimEnv`:** `checkEnvWithStripped`
  ([`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go)) applies `shards.BypassGitShimEnv` so
  every check spawned by `tillr-gate` bypasses the `/bin/sh` block wrapper around `git`.
- **Disjoint `-run` filter, scoped `reads`, and `t.Parallel()`:**
  [`tools/gate/checks/change-checks-test.json`](../../tools/gate/checks/change-checks-test.json)
  matches `TestChange([^G]|$)|TestChangeGoModule` so `TestChangeGate*` executes once in
  [`gate-adapters-test.json`](../../tools/gate/checks/gate-adapters-test.json) instead of twice in
  parallel, and scopes `reads` to the exact `tools/tillr/` subpackages `tools/gate` imports or
  invokes (`checkresult`, `disabledtests`, `settings`, `definition`, `store`, `packdocs`,
  `packmirror`, `tillrdocs`, `gitidentity`, `testbudgets`, `cmd`, `go.mod`, `go.sum`;
  [`D-FGS5`](#D-FGS5)). Isolated `t.TempDir()` fixtures in `change_checks_test.go`,
  `elapsed_time_test.go`, and `change_gate_test.go` call `t.Parallel()`.

---

## 2. `go-affected` toolchain flags, link deduplication, and lazy CLI test binaries

`RunSelectedTests` ([`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go))
and `tools/tillr/testbin` cut redundant compilation and linking across affected Go packages
([`D-FGS3`](#D-FGS3)):

- **Toolchain flags and `GOMAXPROCS=2`:** Each shard executes
  `go test -json -ldflags=-s -w -vet=off -timeout 0 -p 1 -parallel 1` with `GOMAXPROCS=2`. Tests
  inside each shard stay strictly serial (`-p 1 -parallel 1`), while `cmd/compile` and `cmd/link`
  use two threads and skip DWARF/symbol tables (`-s -w`) and redundant `cmd/vet`
  ([`go-vet.json`](../../tools/gate/checks/go-vet.json) runs full `go vet ./...` across affected
  modules in the same gate).
- **Per-package `-toolexec` link deduplication:** When a package runs across multiple shards,
  `RunSelectedTests` creates a per-package temporary directory under `TILLR_GATE_LINK_CACHE_DIR`
  (`linkcache.DirEnv`), sets `TILLR_GATE_LINK_CACHE_COPY=1` (`linkcache.CopyOnHitEnv`, copying
  cached binaries on hit so concurrent `go test` build-ID rewrites never hit `ETXTBSY`), and passes
  `-toolexec "<tillr-gate> shards --link-cache"` (`linkcache.QuotedCommand`). `linkcache.Main`
  ([`tools/tillr-gate/internal/linkcache/linkcache.go`](../../tools/tillr-gate/internal/linkcache/linkcache.go))
  passes non-link tools straight through and synchronizes matching `link` actions on
  `<cacheDir>/<sha256(buildid)>.lock`, preserving native `go test -json` `(cached)` hits.
- **Lazy `sync.Once` CLI binary builds (`tools/tillr/testbin`):**
  [`tools/tillr/testbin/testbin.go`](../../tools/tillr/testbin/testbin.go) provides `testbin.New`,
  `(*Binary).Resolve`, `(*Binary).Path`, and `(*Binary).Cleanup`. `Resolve` builds the target CLI
  with `go build -ldflags=-s -w` at most once per process and reads `TILLR_TEST_BIN_CACHE_DIR`
  (`testbin.CacheDirEnv`) and `TILLR_GATE_EDGE_INPUTS` (`testbin.EdgeInputsEnv`) only inside the
  lazy build path. When `TILLR_TEST_BIN_CACHE_DIR` is exported by `RunSelectedTests`, concurrent
  shards synchronize on `<cacheDir>/<sha256(targetDir\x00pkg\x00edgeInputs)>.lock` with `flock` and
  atomic rename so each binary is built at most once per `go-affected` invocation. Pure-Go shards
  (such as `TestArchitecture` in `tools/tillr-drain` or `TestEdgeInputs` in `tools/tillr-view`)
  never request a binary, run zero child `go build`s, and never read `TILLR_TEST_BIN_CACHE_DIR`,
  keeping native Go test caching intact. All seven CLI test suites (`tillr-drain`, `tillr-view`,
  `tillr-store`, `tillr-item`, `tillr-land`, `tillr-run`, and `tillr-cli`) use `testbin` in their
  root `main_test.go`.

---

## 3. Direct parity checks without full `tillr-drain` compilation

Two cross-module parity tests avoid compiling all `tillr-drain` test binaries or eagerly building
`tillr-run` and `tillr-gate` ([`D-FGS4`](#D-FGS4)):

- **AST test-name parity (`tillr-gate/shards`):** `TestDrainNameParity`
  ([`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go))
  compares `ScanPackageTests` against `go list -json ./...` plus `astPackageTests`
  ([`tools/tillr-gate/shards/ast_parity_test.go`](../../tools/tillr-gate/shards/ast_parity_test.go),
  using `go/parser` over each package's active `TestGoFiles` and `XTestGoFiles`), eliminating 102
  `tillr-drain` test-binary links per run. `TestRunUncachedVsRunCachedDiscoveryParity` covers
  `RunUncached` vs `RunCached` discovery parity on a lightweight synthetic module.
- **Lazy hook-flag parity (`tillr-loop/loop`):** `TestMain` in
  [`tools/tillr-drain/drain/committed_events_main_test.go`](../../tools/tillr-drain/drain/committed_events_main_test.go)
  skips eager fallback builds of `tillr-run` and `tillr-gate` when
  `TILLR_DRAIN_SKIP_EAGER_BINS=1` is set (and builds them with `-ldflags=-s -w` otherwise).
  `TestHookDispatchMatchesDrainFlagCases`
  ([`tools/tillr-loop/loop/loop_test.go`](../../tools/tillr-loop/loop/loop_test.go)) runs
  `go test -ldflags=-s -w -vet=off ./drain -run ^TestTillrLoopDefinitionHookFlagParity$` with
  `TILLR_DRAIN_SKIP_EAGER_BINS=1`.

---

## 4. Leaf `tillr-store` schema packages and narrowed test edges

To keep non-schema edits in `tools/tillr-drain` from fanning out across `tillr-store`,
`tillr-watch`, and `tillr/bench` ([`D-FGS5`](#D-FGS5)):

- **Leaf `schema` registration packages:** SQLite schema DDL and column registrations live in four
  leaf packages — `tools/tillr-drain/schema` (with `tools/tillr-drain/schema/ddl`),
  `tools/tillr-item/schema`, `tools/tillr-land/schema`, and `tools/tillr-run/schema` — importing
  only `tillr/store` and standard library packages. [`tools/tillr-store/main.go`](../../tools/tillr-store/main.go)
  blank-imports all four `schema` packages (alongside `tillr/loops`, `tillr/watch`, and
  `tillr-item/item` + `tillr-run/run` for `seed` record-to-row mappings) without importing
  `tillr-drain/drain` or `tillr-land/land`.
- **Narrowed `build_tests` and `read_tests` maps:**
  [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json) declares explicit
  `build_tests` and `read_tests` maps across multi-test packages (verified by `repo-gate go-edges`)
  so cross-module dependency edits select only the specific `Test*` functions that build or read
  the changed target rather than whole suites.

---

## 5. Duration table and duration-based shard sizing in `go-affected`

[`tools/go-test-durations.json`](../../tools/go-test-durations.json) records per-test elapsed
durations across `176` Go packages under `tools/` (preserving deferred `tillr-drain/drain`), and
`RunSelectedTests` ([`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go),
covered by [`tools/tillr-gate/goaffected/shard_sizing_test.go`](../../tools/tillr-gate/goaffected/shard_sizing_test.go))
sizes shards by estimated duration rather than test count alone ([`D-FGS6`](#D-FGS6)):

- **Packages with `< 100` tests (`len(tests) < ShardThreshold`):** When `len(nonEdge) >= 2`,
  `RunSelectedTests` sums recorded per-test durations (defaulting to `0.1 s` for an unrecorded test
  inside a recorded package, or `1.0 s` per test when `durations[importPath] == nil`). Whenever
  `estTotal >= NarrowedShardDurationThreshold` (`25.0 s`), it splits the package into
  `ceil(estTotal / 25.0)` shards clamped to `[2, maxShards]`, so newly added packages with 25+
  tests shard automatically even before a duration refresh.
- **Packages with `>= 100` tests (`len(tests) >= ShardThreshold`):** When `pkgDurations != nil`,
  shard count is `ceil(estTotal / 25.0)` clamped to `[1, maxShards]`, avoiding unnecessary 6-way
  linking on fast unit-test packages. When `pkgDurations == nil`, shard count falls back to
  `max(MinShards, len(nonEdge)/125)` (`MinShards = 6`) clamped to `maxShards`.

---

## 6. Baseline runqueue-wait measurements and current values

### 6.1 Runqueue-wait vs. processor-work baseline (`2026-11-30`, `HEAD` `32c85ff0`)

Before these five slices landed, whole-gate medians across 230+ pre-merge runs over 48 hours on a
32-logical-CPU Linux host (`7.3.5-zen1-1-zen` x86_64, 10 active worker lanes plus rolling trunk
proof) sat at `95.2 s`–`159.6 s`, with `go-affected` at `102.3 s`–`188.1 s` and
`change-checks-test` at `94.8 s`–`171.6 s`. A `PTRACE_SEIZE` exit tracer reading
`/proc/<pid>/task/<tid>/schedstat` on `2026-11-30` (`HEAD` `32c85ff0`, `nice 15`, clean `/tmp`
`TMPDIR`/`GOTMPDIR`, `NODE_DISABLE_COMPILE_CACHE=1`) separated processor work from kernel runqueue
wait:

| Measured check & candidate (`2026-11-30`, `32c85ff0`) | Load avg (`start -> end`) | Wall (`s`) | Processor work `sched_oncpu` (`s`) | Processor wait `sched_rq_wait` (`s`) | Wait share of runnable time | Mean active cores | Spawned processes / tasks |
| :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: |
| `change-checks-test` (gate-clean `PATH`, warm `GOCACHE`) | `58.13 -> 32.14` | `67.40` | `85.28` (`65.61 u + 22.97 s`) | `21.95` | `20.5%` | `1.27` | `17,682` / `33,661` |
| `change-checks-test` (heavier load + lane shims on `PATH`) | `57.53 -> 75.39` | `136.68` | `189.40` (`126.90 u + 80.17 s`) | `113.53` | `37.5%` | `1.39` | `93,654` / `110,941` |
| `go-affected` on `c843cfa5` (`16` pkgs, `24` shards; warm `GOCACHE`) | `57.54 -> 47.54` | `69.78` | `309.78` (`249.39 u + 68.90 s`) | `167.15` | `35.0%` | `4.44` | `14,623` / `21,547` |
| `go-affected` on `fd76cf16` (`20` pkgs, `38` shards; warm `GOCACHE`) | `68.03 -> 43.12` | `201.80` | `972.67` (`773.23 u + 221.11 s`) | `464.66` | `32.3%` | `4.82` | `29,778` / `57,190` |

That baseline established two durable facts referenced by
[load-invariant test budgets](./load-invariant-test-budgets-and-slowness-profiling.md):

1. Kernel runqueue wait was a `20%`–`38%` multiplier under 10-lane load, not the sole cause of the
   `150 s` median — serialized builds (`1.27` active cores in `change-checks-test`) and unsharded
   stragglers dominated wall time even at zero runqueue wait.
2. Redundant compilation and linking inside each gate (`1,058 CPU-seconds` and `47,460` spawned
   processes on a median commit) was itself driving host runqueue saturation, violating the central
   rule of [landing principles](../design/landing-principles.md) that per-lane gate cost must not
   rise with trunk activity.

### 6.2 Current values

Verified at `672b02905befcb905f504b014bd5ae266f20c9ae`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Pre-merge fast-gate median target | ~`40 s` | [`docs/reference/gate.md`](./gate.md#D-GR38) (`D-GR38`) |
| `fast-gate-run-slow` watch rule | `total_cpu_ms > 120000` for `3` consecutive runs in `1h` | [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) |
| `fast-gate-median-slow` watch rule | `median20_wall_ms > 90000` over `24h` | [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) |
| `go-affected` shard flags & concurrency | `-ldflags=-s -w -vet=off -timeout 0 -p 1 -parallel 1`, `GOMAXPROCS=2` | [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) (`RunSelectedTests`) |
| `go-affected` sharding thresholds | `ShardThreshold = 100`, `MinShards = 6`, `NarrowedShardDurationThreshold = 25.0` | [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) |
| Link-cache wrapper flag & env vars | `tillr-gate shards --link-cache`, `TILLR_GATE_LINK_CACHE_DIR`, `TILLR_GATE_LINK_CACHE_COPY=1` | [`tools/tillr-gate/internal/linkcache/linkcache.go`](../../tools/tillr-gate/internal/linkcache/linkcache.go) |
| Lazy CLI binary cache env vars | `TILLR_TEST_BIN_CACHE_DIR` (`CacheDirEnv`), `TILLR_GATE_EDGE_INPUTS` (`EdgeInputsEnv`) | [`tools/tillr/testbin/testbin.go`](../../tools/tillr/testbin/testbin.go) |
| `repo-gate` test-binary self-exec env var | `REPO_GATE_TEST_AS_MAIN=1` | [`tools/gate/gate_budget_test.go`](../../tools/gate/gate_budget_test.go), [`tools/gate/change_checks_test.go`](../../tools/gate/change_checks_test.go) |
| Skip eager drain test binaries env var | `TILLR_DRAIN_SKIP_EAGER_BINS=1` | [`tools/tillr-drain/drain/committed_events_main_test.go`](../../tools/tillr-drain/drain/committed_events_main_test.go), [`tools/tillr-loop/loop/loop_test.go`](../../tools/tillr-loop/loop/loop_test.go) |
| Recorded packages in duration table | `176` Go packages | [`tools/go-test-durations.json`](../../tools/go-test-durations.json) |

---

## 7. Why it's this way

### Standing owner rulings rested on

| ID | Ruling | Verbatim quote & source |
| :--- | :--- | :--- |
| [`D-GR15`](./gate.md#D-GR15) | Target runtime budgets and watch for stalls, without adding load-triggered timeouts that convict healthy candidates. | Owner ruling (`2026-11-17`, [`gate.md`](./gate.md#D-GR15)): *"target budgets, watch for stalls, but don't let 'load is high' cause failures that would otherwise finish just fine."* |
| [`D-GR38`](./gate.md#D-GR38) | Keep the pre-merge gate target at ~`40 s` median with continuous performance monitoring. | Owner ruling (`2026-11-21`, [`gate.md`](./gate.md#D-GR38)): *"if you think drain suite selected tests are 40 seconds, let's do that, and monitor how it goes, just make sure we have perf monitoring all over it. 10 seconds was apsirational"* |
| [`R-WT2`](./workspace-tmpfs-scratch.md#R-WT2) | Shrink `/tmp` binary and scratch churn so `tmpfs`-backed check scratch fits comfortably in RAM. | Owner ruling (`2026-11-24`, [`workspace-tmpfs-scratch.md`](./workspace-tmpfs-scratch.md#R-WT2)): *"when we move to the separate repo, you can set ephemeral storage to tmpfs so we don't destroy btrfs with our /tmp usage and if we shrink /tmp usage enough we won't destroy ram either."* |
| [`R-GC1`](../design/gate-test-caching.md#R-GC1) | Optimize gate test execution aggressively wherever soundness is preserved. | Owner ruling (`2026-11-25`, [`gate-test-caching.md`](../design/gate-test-caching.md#R-GC1)): *"if we know it's correct, we can be just as aggressive as possible."* |
| [`D-GR53`](./gate.md#D-GR53) | Defer `tools/tillr-drain/drain` out of pre-merge `go-affected` into the after-merge trunk proof. | Owner ruling (`2026-11-25`, [`gate.md`](./gate.md#D-GR53)): *"sounds like a good idea. do it"* |
| [`D-GR56`](./fast-gate-tillr-drain-options.md#OQ-DFG1) | Keep `tools/tillr-drain/drain` deferred while collecting runtime evidence ([`OQ-DFG1`](./fast-gate-tillr-drain-options.md#OQ-DFG1) Option C). | Owner ruling (`2026-11-25`, [`fast-gate-tillr-drain-options.md`](./fast-gate-tillr-drain-options.md#OQ-DFG1)): *"ro DFG1, let's stick wiht C. you think it's a good idea and it's not hurting. we'll collect more info and make another deciison in the future."* |
| [`OQ-GR6`](./gate.md#OQ-GR6) | Keep `change-checks-test` and `gate-adapters-test` in the pre-merge landing gate on gate edits (Option A). | Owner ruling (`2026-11-25`, [`gate.md`](./gate.md#OQ-GR6)): *"GR4. B. GR5. A. your choice if ti changes. not high stakes. GR6. A. GR7. B"* |
| [`OQ-GR7`](./gate.md#OQ-GR7) | Schedule work classes by `nice` priority (`repair 0`, `proof 5`, `gate 10`, `worker 15`). | Owner ruling (`2026-11-25`, [`gate.md`](./gate.md#OQ-GR7)): *"GR4. B. GR5. A. your choice if ti changes. not high stakes. GR6. A. GR7. B"* |

### Designer's decisions (owner may overturn)

| ID | Decision | Basis |
| :--- | :--- | :--- |
| <a id="D-FGS1"></a>`D-FGS1` | Keep the ~`40 s` accepted fast-gate median ([`D-GR38`](./gate.md#D-GR38)) and existing watch alert coverage in [`fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml), fixing redundant builds, unsharded `< 100`-test packages, and unnarrowed edges rather than raising the accepted target. | Designer's decision (`2026-11-30`, from an operator request, within [`D-GR38`](./gate.md#D-GR38), [`D-GR15`](./gate.md#D-GR15), and [`R-GC1`](../design/gate-test-caching.md#R-GC1)). |
| <a id="D-FGS2"></a>`D-FGS2` | Share `repo-gate` and `tillr-gate` test binaries per test process, replace the Python stub `uvx` with `/bin/sh`, apply `BypassGitShimEnv` in `tillr-gate` `checkEnv`, deduplicate `TestChangeGate*` between `change-checks-test.json` and `gate-adapters-test.json`, and run isolated `t.TempDir()` fixtures in `tools/gate` with `t.Parallel()`. | Designer's decision (`2026-11-30`, from an operator request, within [`OQ-GR6`](./gate.md#OQ-GR6) and [`R-GC1`](../design/gate-test-caching.md#R-GC1)). |
| <a id="D-FGS3"></a>`D-FGS3` | In `tillr-gate go-affected`, pass `-ldflags=-s -w -vet=off` (`go-vet` already runs in the same gate), raise `GOMAXPROCS` from `1` to `2` while keeping `-p 1 -parallel 1`, deduplicate multi-shard `cmd/link` actions per package via `-toolexec` without breaking native `(cached)` hits, and make `TestMain` target CLI builds lazy (`sync.Once`) and shareable across shards of one `go-affected` invocation via `tools/tillr/testbin`. | Designer's decision (`2026-11-30`, from an operator request, within [`R-GC1`](../design/gate-test-caching.md#R-GC1) and [`R-WT2`](./workspace-tmpfs-scratch.md#R-WT2)). |
| <a id="D-FGS4"></a>`D-FGS4` | Check `ScanPackageTests` in `TestDrainNameParity` against `go list -json` + `go/parser` AST discovery without compiling `51` `tillr-drain` test binaries twice, and skip eager `tillr-run`/`tillr-gate` builds in `TestHookDispatchMatchesDrainFlagCases` via `TILLR_DRAIN_SKIP_EAGER_BINS=1`. | Designer's decision (`2026-11-30`, from an operator request, within [`D-GR53`](./gate.md#D-GR53), [`D-GR56`](./fast-gate-tillr-drain-options.md#OQ-DFG1), and [`R-GC1`](../design/gate-test-caching.md#R-GC1)). |
| <a id="D-FGS5"></a>`D-FGS5` | Extract leaf `schema` registration packages (`tillr-drain/schema`, `tillr-item/schema`, `tillr-land/schema`, `tillr-run/schema`) for `tillr-store`, populate `build_tests` and `read_tests` across unnarrowed entries in `tools/gate/go-test-edges.json`, and scope `change-checks-test.json` `reads` to the `tools/tillr/` packages `tools/gate` imports or invokes. | Designer's decision (`2026-11-30`, from an operator request, within [`R-GC1`](../design/gate-test-caching.md#R-GC1) and [landing principles §3](../design/landing-principles.md#3-gate-what-will-be-the-tip-once)). |
| <a id="D-FGS6"></a>`D-FGS6` | Refresh `tools/go-test-durations.json` across all Go modules and size `goaffected` shards by estimated duration so `< 100`-test packages without `pkgDurations` shard when default-weighted duration `>= 25.0 s` and `>= 100`-test packages with `pkgDurations` size shards from `ceil(estTotal / 25.0)` rather than forcing `MinShards = 6`. | Designer's decision (`2026-11-30`, from an operator request, within [`D-GR38`](./gate.md#D-GR38) and [`R-GC1`](../design/gate-test-caching.md#R-GC1)). |
