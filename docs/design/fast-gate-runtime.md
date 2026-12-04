---
title: "Bringing the Fast Gate Back Under Its Forty-Second Median"
status: accepted
stage: DECIDED
created: 2026-11-30
updated: 2026-11-30
tags: [design, tillr, gate, performance, testing]
depends-on:
  - landing-principles.md
  - ../reference/gate-test-capacity.md
  - gate-test-caching.md
  - ../reference/workspace-tmpfs-scratch.md
  - ../reference/fast-gate-tillr-drain-options.md
summary: "Repeatable Linux scheduler and subprocess measurements separate processor wait from processor work in go-affected and change-checks-test, trace the commits that grew both checks, and specify five check-preserving build tasks that return the fast gate median under 40 seconds."
---

# Bringing the Fast Gate Back Under Its Forty-Second Median

**Stage:** Decided | **Updated:** 2026-11-30
**Needs your ruling:** None — [`D-FGS1`](#D-FGS1), [`D-FGS2`](#D-FGS2), [`D-FGS3`](#D-FGS3), [`D-FGS4`](#D-FGS4), [`D-FGS5`](#D-FGS5), and [`D-FGS6`](#D-FGS6) are designer's decisions from an operator request within [`D-GR38`](#D-GR38), [`D-GR15`](#D-GR15), [`R-GC1`](#R-GC1), [`R-WT2`](#R-WT2), [`OQ-GR6`](../reference/gate.md#OQ-GR6), and [`OQ-GR7`](../reference/gate.md#OQ-GR7), which the owner may overturn.
**Companion build plan:** [`fast-gate-runtime-plan.md`](./fast-gate-runtime-plan.md)

## 1. Problem and Forty-Eight-Hour Baseline

Across more than 230 pre-merge gate runs in the 48 hours ending `2026-11-30T12:45:00-05:00` on a
32-logical-CPU Linux host (`7.3.5-zen1-1-zen` x86_64, 1-minute load average `49` at `12:40 PM ET`
with ten active worker lanes and a rolling trunk proof), whole-gate medians sat between `95.2 s`
and `159.6 s`. Inside those runs:

- [`go-affected`](../../tools/gate/checks/go-affected.json) medians ranged from `102.3 s` to
  `188.1 s`.
- [`change-checks-test`](../../tools/gate/checks/change-checks-test.json) medians ranged from
  `94.8 s` to `171.6 s`.

Both checks sit well above the ~`40 s` target accepted in [`D-GR38`](#D-GR38), above the `60 s`
single-run watch threshold (`fast-gate-run-slow` in
[`fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml)), and above the `90 s`
rolling-median watch threshold (`fast-gate-median-slow`, whose `2026-11-21` baseline median was
`65.4 s`).

Replaying candidate check selection (`tillr-gate change-gate` and `tillr-gate go-affected --dry-run`)
over all `185` commits landed in the 48-hour window `2026-11-28T12:45:00-05:00` through
`2026-11-30T12:45:00-05:00` up to `32c85ff0` shows why those two checks govern the whole-gate
median:

| Corpus slice (`185` landed commits, `2026-11-28` to `2026-11-30`) | Count | Share of commits | Selected work per matching commit |
| :--- | ---: | ---: | :--- |
| `go-affected` selects `>= 1` Go test package | `128` | `69.2%` | median `20` packages / `38` shards; `p75` `38` packages / `65` shards; `max` `64` packages / `115` shards |
| `change-checks-test` matches `reads` | `76` | `41.1%` | `61` top-level `Test*` functions (`42` subtests), `0` `t.Parallel()` calls |
| Both `go-affected` and `change-checks-test` (+ `gate-adapters-test`) run concurrently in the same gate | `72` | `38.9%` | `runPlanChecks` in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) runs all non-exclusive checks in parallel |
| Neither check runs (docs-only or config-only outside `tools/gate/`) | `53` | `28.6%` | fast checks (`documents`, `citations`, `scratch`, `provenance`, `commit-identity`) finish in `< 10 s` |

Because `runPlanChecks` launches every non-exclusive check in [`tools/gate/checks/`](../../tools/gate/checks/)
at once, any edit under `tools/tillr/`, `tools/tillr-gate/`, `tools/gate/`, or pack mirrors runs
`go-affected`, `change-checks-test`, `gate-adapters-test`, `go-build`, and `go-vet` simultaneously
inside one candidate gate (`72 / 185 = 38.9%` of commits).

## 2. Repeatable Measurements Separating Processor Wait from Processor Work

### 2.1 Measurement Method

Elapsed wall time (`wall_ms`) conflates three distinct quantities:

1. **Processor working time (`sched_oncpu_ms`):** nanoseconds threads actually spent executing on a
   logical CPU, read from field 1 of Linux `/proc/<pid>/task/<tid>/schedstat` (cross-checked against
   `wait4` `ru_utime + ru_stime`).
2. **Processor wait time (`sched_rq_wait_ms`):** nanoseconds runnable threads spent queued in a
   kernel runqueue waiting for a logical CPU, read from field 2 of
   `/proc/<pid>/task/<tid>/schedstat`. The processor-wait share of runnable thread time is
   `sched_rq_wait_ms / (sched_oncpu_ms + sched_rq_wait_ms)`.
3. **Critical-path serialization (`mean_active_cores = sched_oncpu_ms / wall_ms`):** how many
   logical CPUs the check keeps busy on average. A check with `mean_active_cores = 1.27` on a
   32-CPU host takes `67.4 s` of wall time even when processor wait is modest because its work is
   serialized onto a single test goroutine or a single unsharded straggler package.

To capture every short-lived `compile`, `link`, `go`, `git`, `vet`, and `vantage-check` child
thread before its `/proc/<pid>/task/<tid>/schedstat` disappears on exit, each benchmark below was
recorded on `2026-11-30` at `HEAD` `32c85ff0` on the 32-CPU host (`nice 15`, clean `/tmp`
`TMPDIR`/`GOTMPDIR`, `NODE_DISABLE_COMPILE_CACHE=1`, and lane shim directories stripped from `PATH`
to match [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go)) under a `PTRACE_SEIZE` tracer
(`PTRACE_O_TRACEFORK | PTRACE_O_TRACEVFORK | PTRACE_O_TRACECLONE | PTRACE_O_TRACEEXEC | PTRACE_O_TRACEEXIT`)
that reads `/proc/<pid>/task/<tid>/schedstat` at `PTRACE_EVENT_EXIT` for every spawned task. Any
operator can reproduce the wall and CPU totals with `/usr/bin/time -v` on the commands below and
the exact `schedstat` split with `perf sched timehist` or `/proc/<tid>/schedstat` exit sampling:

```bash
# 1. Reproduce change-checks-test under gate-clean environment
TMP=$(mktemp -d /tmp/cct-bench-XXXXXX)
env -u TILLR_RUN_ID NODE_DISABLE_COMPILE_CACHE=1 TMPDIR="$TMP" GOTMPDIR="$TMP" \
  /usr/bin/time -v go -C tools/gate test ./... \
  -run "TestDocuments|TestChange|TestElapsedTime|TestScratch|TestCitations|TestDesignCitations|TestProvenance"
rm -rf "$TMP"

# 2. Reproduce go-affected on the p25 drain commit (c843cfa5) and median 48h commit (fd76cf16)
TMP=$(mktemp -d /tmp/ga-bench-XXXXXX)
DUR=$(mktemp -d /tmp/ga-dur-XXXXXX)
env -u TILLR_RUN_ID NODE_DISABLE_COMPILE_CACHE=1 TMPDIR="$TMP" GOTMPDIR="$TMP" YOLO_DURABLE_DIR="$DUR" \
  /usr/bin/time -v go run -C tools/tillr-gate . go-affected \
  --root "$PWD" --base c843cfa5~1 --head c843cfa5 --evidence-out "$TMP/c843cfa5.ev.json"
env -u TILLR_RUN_ID NODE_DISABLE_COMPILE_CACHE=1 TMPDIR="$TMP" GOTMPDIR="$TMP" YOLO_DURABLE_DIR="$DUR" \
  /usr/bin/time -v go run -C tools/tillr-gate . go-affected \
  --root "$PWD" --base fd76cf16~1 --head fd76cf16 --evidence-out "$TMP/fd76cf16.ev.json"
rm -rf "$TMP" "$DUR"
```

### 2.2 Whole-Check Processor Work vs. Processor Wait (`2026-11-30`, `HEAD` `32c85ff0`)

| Measured check & candidate | Load avg (`start -> end`) | Wall (`s`) | Processor work `sched_oncpu` (`s`) | Processor wait `sched_rq_wait` (`s`) | Wait share of runnable time | Mean active cores (`oncpu / wall`) | Spawned processes / tasks |
| :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: |
| `change-checks-test` (gate-clean `PATH`, warm host `GOCACHE`) | `58.13 -> 32.14` | `67.40` | `85.28` (`65.61 u + 22.97 s`) | `21.95` | `20.5%` | `1.27` | `17,682` / `33,661` |
| `change-checks-test` (heavier load + lane shims on `PATH`) | `57.53 -> 75.39` | `136.68` | `189.40` (`126.90 u + 80.17 s`) | `113.53` | `37.5%` | `1.39` | `93,654` / `110,941` |
| `go-affected` on `c843cfa5` (`16` pkgs, `24` shards, `4` cached; warm host `GOCACHE`) | `57.54 -> 47.54` | `69.78` | `309.78` (`249.39 u + 68.90 s`) | `167.15` | `35.0%` | `4.44` | `14,623` / `21,547` |
| `go-affected` on `fd76cf16` (48h median: `20` pkgs, `38` shards, `0` cached; warm host `GOCACHE`) | `68.03 -> 43.12` | `201.80` | `972.67` (`773.23 u + 221.11 s`) | `464.66` | `32.3%` | `4.82` | `29,778` / `57,190` |
| `go-affected` on `c843cfa5` (library-warm, test-cold `GOCACHE` upper bound) | `35.00 -> 36.78` | `188.52` | `1,618.65` (`1,513.93 u + 126.84 s`) | `382.15` | `19.1%` | `8.59` | `18,073` / `34,510` |
| `go-affected` on `fd76cf16` (library-warm, test-cold `GOCACHE` upper bound) | `36.78 -> 41.47` | `348.85` | `2,237.61` (`1,991.60 u + 283.29 s`) | `1,290.99` | `36.6%` | `6.41` | `35,169` / `74,706` |

Two conclusions follow directly from separating `sched_oncpu` from `sched_rq_wait`:

1. **Processor wait is a real `20%–38%` multiplier under 10-lane + trunk-proof load, not the primary
   cause of the `150 s` median.** Even if processor wait were `0.0 s` on an otherwise idle 32-core
   machine, removing the `20.5%` runqueue wait leaves `change-checks-test` at `~53.6 s` (because
   `85.28 s` of CPU executes almost serially at `1.27` active cores), and removing the `32.3%`
   runqueue wait on the median commit `fd76cf16` leaves `go-affected` at `~136.6 s` (pinned behind
   single-shard stragglers).
2. **The gate's own redundant compilation and linking is a primary source of the host's runqueue
   saturation.** A single median candidate commit touching `tools/tillr-gate` or `tools/tillr`
   burns `972.67 s` (`go-affected`) + `85.28 s` (`change-checks-test`) = `1,057.95 CPU-seconds`
   (`17.6 CPU-minutes`, spawning `47,460` processes) even on a warm host `GOCACHE`. Three
   concurrent candidate gates alongside a rolling trunk proof and ten worker sessions keep the
   32-core runqueue depth at `43–68`, inflating `sched_rq_wait` for every check and worker on the
   host.

### 2.3 Where `change-checks-test` Spends Its Time

Subprocess `schedstat` attribution for `change-checks-test` (`67.40 s` wall, `85.28 s`
`sched_oncpu`, `21.95 s` `sched_rq_wait`, `exit 0`):

| Subprocess (`comm`) | Processes | Tasks | Processor work `oncpu` (`s`) | Share of `oncpu` | Processor wait `rq_wait` (`s`) | Root cause in [`tools/gate/`](../../tools/gate/) |
| :--- | ---: | ---: | ---: | ---: | ---: | :--- |
| `link` (Go `cmd/link`) | `256` | `1,296` | `26.30` | `30.8%` | `4.89` | `newChangeFixture` in [`change_checks_test.go`](../../tools/gate/change_checks_test.go) runs `go build -o gateBin .` from scratch on every fixture (`~95` fixtures across tests and subtests) instead of `sync.Once`, plus `buildTillrGateForTest` without `-ldflags="-s -w"` |
| `git` (+ `/bin/sh` block wrapper) | `15,827` | `16,593` | `21.31` | `25.0%` | `1.98` | `checkEnv` in [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) does not call `BypassGitShimEnv`, so every `git` call inside `change-checks-test` and `repo-gate` forks the `/bin/sh` wrapper `/home/agent/.yolo/bin/block/git` (`3–5` processes per `git` invocation) |
| `go` (`cmd/go` driver) | `390` | `1,998` | `20.09` | `23.6%` | `9.36` | Module graph loading and build action scheduling across `~95` serial `go build` invocations |
| `vantage-check` + `.uv-wrapped` + `python*` (real renderer) | `100` | `860` | `12.99` | `15.2%` | `1.40` | `20` real `uvx vantage-check` invocations across `newChangeFixture(t, false)` tests, serialized one at a time |
| `python3` (stub `uvx`) | `71` | `71` | `2.82` | `3.3%` | `2.70` | `newChangeFixture(t, true)` writes a `#!/usr/bin/env python3` stub `uvx` script, paying CPython interpreter startup `71` times just to append one line to a file |
| `gate.test` + `repo-gate` + `compile` + `vet` | `1,038` | `12,843` | `1.77` | `2.1%` | `1.62` | Actual Go test logic and `repo-gate` check execution (`< 2.5%` of CPU) |

Across all `61` matched top-level `Test*` functions in [`change_checks_test.go`](../../tools/gate/change_checks_test.go),
[`elapsed_time_test.go`](../../tools/gate/elapsed_time_test.go), and
[`change_gate_test.go`](../../tools/gate/change_gate_test.go), **zero** call `t.Parallel()`. Every
`go build`, fixture `git commit`, and `vantage-check` subprocess runs strictly back-to-back on one
goroutine (`mean_active_cores = 1.27`). Furthermore, the `-run` pattern in
[`change-checks-test.json`](../../tools/gate/checks/change-checks-test.json) includes unanchored
`TestChange`, which also matches all `TestChangeGate*` functions in `change_gate_test.go` — the
exact suite [`gate-adapters-test.json`](../../tools/gate/checks/gate-adapters-test.json) is already
running concurrently in the same gate.

### 2.4 Where `go-affected` Spends Its Time

Subprocess `schedstat` attribution for `go-affected` on the warm host `GOCACHE` (`2026-11-30`,
`HEAD` `32c85ff0`, `exit 0`):

| Subprocess (`comm`) | `c843cfa5` procs | `c843cfa5` `oncpu` (`s`) | `c843cfa5` `rq_wait` (`s`) | `fd76cf16` procs | `fd76cf16` `oncpu` (`s`) | `fd76cf16` `rq_wait` (`s`) | Root cause |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: | :--- |
| `compile` (`cmd/compile`) | `227` | `18.12` | `5.84` | `2,809` | `328.28` (`33.8%`) | `94.85` | Recompiling uncached packages, child `go build` targets, and whole `tillr-drain` trees under `GOMAXPROCS=1` |
| `link` (`cmd/link`) | `430` | `130.06` (`42.0%`) | `17.70` | `1,188` | `174.74` (`18.0%`) | `17.47` | Linking every shard separately without `-ldflags="-s -w"`, linking `TestMain` target binaries per shard, and linking all `51` `tillr-drain` test binaries twice inside `TestDrainNameParity` |
| `go` (`cmd/go`) | `399` | `47.99` (`15.5%`) | `54.79` | `1,578` | `184.94` (`19.0%`) | `109.26` | Per-shard `go test` + child `go build` + `go list` invocations throttled to `GOMAXPROCS=1` |
| `tillr-drain` + `*.test` binaries | `880` | `83.51` (`27.0%`) | `64.18` | `1,910` | `219.45` (`22.6%`) | `191.50` | Subprocess integration tests (`forkgate`, `keep`, `tillr-view`, `tillr-drain`, `goaffected`, `shards`) |
| `git` | `10,996` | `22.48` (`7.3%`) | `18.30` | `19,840` | `42.10` (`4.3%`) | `38.12` | Fixture repository creation and worktree/merge tests |
| `vet` (`cmd/vet`) | `90` | `7.62` (`2.5%`) | `6.34` | `312` | `23.16` (`2.4%`) | `13.46` | `go test` runs `cmd/vet` on every shard even though [`go-vet.json`](../../tools/gate/checks/go-vet.json) already runs full `go vet` across affected modules in the same gate |

Even with `workers <= 16` in `RunPackages` ([`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go)),
wall time is governed by long **single-shard critical-path stragglers** and **unnarrowed cross-tool
fan-out**:

| Package (`import_path`) | `c843cfa5` wall (`s`) / shards | `fd76cf16` wall (`s`) / shards | 48h Go-commit hit rate | Why it dominates wall time |
| :--- | ---: | ---: | ---: | :--- |
| `github.com/mschulkind-oss/tillr-gate/goaffected` | `2.85 s` / `1` (`1` test) | **`174.53 s` / `1`** (`ALL`, `92` tests) | `18.0%` (`[ALL]` when `tillr-gate`, `checks/`, or `go-test-edges.json` changes) | `92 < ShardThreshold (100)` and **absent from [`tools/go-test-durations.json`](../../tools/go-test-durations.json)** (`pkgDurations == nil`), so `RunPackages` runs all `92` subprocess tests serially in **1 shard** (`-parallel 1`, `GOMAXPROCS=1`) |
| `github.com/mschulkind-oss/tillr-gate/shards` | **`41.35 s` / `1`** (`TestDrainNameParity`) | **`134.88 s` / `6`** (`ALL`, incl. `TestDrainNameParity`) | `77.3%` (`99 / 128`) | `TestDrainNameParity` in [`shards_test.go`](../../tools/tillr-gate/shards/shards_test.go) runs `go test -json -list . ./...` in `tools/tillr-drain` (`51` binary links) **and** `RunUncached(drainAbs, ...)` (`51` more `go test -c` binary links, including `drain.test`) under `GOMAXPROCS=1` just to compare test names (`41.4 s` warm, `74.5 s–150.1 s` when `tillr-drain` compiles) |
| `github.com/mschulkind-oss/tillr-drain` | **`55.56 s` / `3`** (`ALL`, `71` tests) | **`101.64 s` / `3`** (`ALL`, `71` tests) | `82.0%` (`105 / 128`) | `54` end-to-end tests added since `2026-11-23` are missing from `go-test-durations.json`; each of the `3` shards links `tillr-drain.test` and runs `TestMain` (`go build -o bin .` under `GOMAXPROCS=1` without `-ldflags="-s -w"`), even on shards that never call `invoke` |
| `github.com/mschulkind-oss/tillr-view` | **`61.63 s` / `1`** (`20` `build_tests`) | **`85.91 s` / `1`** (`20` `build_tests`) | `45.3%` (`58 / 128`) | Stale `go-test-durations.json` sums those `20` `tillr-drain`-building Observatory tests to `14.6 s < 25.0 s` (`NarrowedShardDurationThreshold`), packing `62–86 s` of serial work + `TestMain` binary builds into **1 shard** |
| `github.com/mschulkind-oss/tillr-drain/forkgate` | **`33.91 s` / `1`** (`ALL`) | **`68.47 s` / `1`** (`ALL`) | `82.0%` (`105 / 128`) | Unnarrowed `"builds": ["tillr-drain", "tillr-gate"]` in [`go-test-edges.json`](../../tools/gate/go-test-edges.json) + absent from `go-test-durations.json` (`1` shard) |
| `github.com/mschulkind-oss/tillr-roll/roll` | — | **`47.70 s` / `1`** (`ALL`) | on `tillr-roll` / `tillr` edits | Absent from `go-test-durations.json` (`< 100` tests -> `1` shard) |
| `github.com/mschulkind-oss/tillr-store` | **`29.47 s` / `2`** (`ALL`) | **`45.30 s` / `2`** (`ALL`) | `85.2%` (`109 / 128`) | [`tools/tillr-store/main.go`](../../tools/tillr-store/main.go) blank-imports `_ "github.com/mschulkind-oss/tillr-drain/drain"` solely for SQLite schema registration, pulling `tillr-store` (and downstream `tillr-watch` + `tillr/bench`) into every `tillr-drain/drain` edit |
| `github.com/mschulkind-oss/tillr-drain/keep` | **`25.37 s` / `1`** (`ALL`) | **`44.81 s` / `1`** (`ALL`) | `81.2%` (`104 / 128`) | `"builds": ["tillr-drain", "tillr-loop"]` narrows `tillr-loop` (`1` test) but leaves `tillr-drain` unnarrowed and lacks `go-test-durations.json` entries, running every `drain-stub` test in `1` shard |
| `github.com/mschulkind-oss/tillr-watch` | **`24.89 s` / `6`** (`ALL`) | **`31.44 s` / `6`** (`ALL`) | `77.3%` (`99 / 128`) | Triggered via `"builds": ["tillr-store"]` (no `build_tests`), and `>= 100` tests with `pkgDurations == nil` forces `MinShards = 6`, linking `tillr-watch.test` `6` times |
| `github.com/mschulkind-oss/tillr-loop/loop` | `0.00 s` (cached) / **`53.25 s`–`66.94 s` uncached** (`1` test) | **`28.57 s` / `1`** (`ALL`) | `71.1%` (`91 / 128`) | `TestHookDispatchMatchesDrainFlagCases` in [`loop_test.go`](../../tools/tillr-loop/loop/loop_test.go) runs `go test ./drain -run ^TestTillrLoopDefinitionHookFlagParity$`, whose `TestMain` (`runDrainTests` in [`committed_events_main_test.go`](../../tools/tillr-drain/drain/committed_events_main_test.go)) eagerly builds `tillr-run` and `tillr-gate` and links `drain.test` under `GOMAXPROCS=1` before running a `0.00 s` flag-slice check |

Across `fd76cf16` on the warm host `GOCACHE`, **`0 / 38` shards hit Go's native `(cached)` test
result cache** (`4 / 24` on `c843cfa5`), confirming the ~`90%` cross-worktree miss rate measured in
[`gate-test-caching.md`](./gate-test-caching.md): each lane's distinct worktree path, per-run
`GIT_CONFIG_GLOBAL`, and unnarrowed `TILLR_GATE_EDGE_INPUTS` digest bust `go test` caching on
almost every affected package.

## 3. Which Landed Changes Made Both Checks Grow

### 3.1 Landed Changes That Grew `change-checks-test`

| Commit (date) | Change | Runtime mechanism introduced |
| :--- | :--- | :--- |
| `6bbdf911` (`2026-11-17`) | Added module `replace` dependencies (`"tools/tillr/"`, `"tools/tillr-gate/"`) to `reads` of [`change-checks-test.json`](../../tools/gate/checks/change-checks-test.json) | Widened trigger scope to `41.1%` of all commits (`76 / 185` in the 48h window), co-scheduling `change-checks-test` alongside `go-affected` on `38.9%` of commits |
| `8059209b` (`2026-11-25`) | Ported repository gate checks and `change_checks_test.py` from Python to Go (`change_checks_test.go`, `elapsed_time_test.go`) | Replaced Python module import with `exec.Command("go", "build", "-o", gateBin, ".")` inside `newChangeFixture` (rebuilding `repo-gate` per test instead of `sync.Once` like `buildRepoGateForTest` in `tree_checks_test.go`), wrote a `python3` stub `uvx`, and omitted `t.Parallel()` across all tests |
| `738bb57b` (`2026-11-25`) | Added `TestDocumentsWatchDecisionRecord*` fixtures in `change_checks_test.go` | Added multi-commit serial fixtures + real `vantage-check` calls onto the single test goroutine |
| `659b8f38` (`2026-11-26`) | Implemented [`OQ-GR6`](#OQ-GR6) Option A: moved `change-checks-test.json` and `gate-adapters-test.json` from `scope: "tree"` to `scope: "change", tier: "heavy"` | Moved `change-checks-test` and `gate-adapters-test` into the pre-merge candidate gate, added `TestChangeGateSuitesRunPreMergeOnGateEditsOutsideFastBudget` (`7` `newChangeFixture`s + `buildTillrGateForTest`), and left `-run` matching `TestChangeGate*` in both checks |
| `7bfd2b6f` (`2026-11-28`) | Added `TestDocumentsUnroutedQuestion*` and `TestDocumentsPlanningIndexExcludesScratch` in `change_checks_test.go` | Added `3` more serial `newChangeFixture(t, false)` suites invoking real `uvx vantage-check` |
| `6564b02d` (`2026-11-29`) | Added `TestProvenance` to `change-checks-test.json` (`27` `newChangeFixture(t, true)` calls across subtest loops in `change_checks_test.go`) | Added `27` serial `go build` + `cmd/link` + `git init`/`commit` cycles inside `TestProvenanceCheckQuestionClosure` (`11` cases) and `TestProvenanceCheckDesignerDecisionsDisclosed` (`12` cases) right inside the measured 48-hour window |

### 3.2 Landed Changes That Grew `go-affected`

| Commit (date) | Change | Runtime mechanism introduced |
| :--- | :--- | :--- |
| `b5613360` (`2026-11-22`) | Enabled `go-affected` in the pre-merge landing gate | Brought affected Go package shards into pre-merge gate wall time under the ~`40 s` [`D-GR38`](#D-GR38) budget |
| `cdd81839` (`2026-11-23`) | Extracted `workflow`, `remotesync`, `fixer`, and `heavyrun` subpackages; last broad package coverage in [`tools/go-test-durations.json`](../../tools/go-test-durations.json) | Every package ported or extracted after `2026-11-23` (`goaffected`, `shards`, `forkgate`, `keep`, `tillr-roll/roll`, `tillr-loop/loop`, `tillr-watch`, `tillr/bench`, `tillr-drain/internal/*`) lacked `go-test-durations.json` entries, disabling `< 100`-test duration sharding (`pkgDurations == nil`) |
| `f17d0c36`, `bc431c25`, `8231d777` (`2026-11-25`) | Added `tillr-drain/forkgate` edge; ported `shards` and `go-affected` from Python to Go | `RunPackages` in `goaffected/runner.go` hardcoded `GOMAXPROCS=1` on `go test` (throttling `cmd/compile`, `cmd/link`, `cmd/go`, and `TestMain` child `go build`s onto 1 thread), ran separate `go test` builds per shard without `-ldflags="-s -w"` or `-vet=off`, and gated `< 100`-test duration sharding on `durations[importPath] != nil` |
| `da8eedec`, `ff91d16e` (`2026-11-26`) | Ported `tillr-watch`, `tillr-loop`, `tillr-roll`, `tillr-trace`, and `tillr` subpackages from Python to Go | Doubled the Go package and test count reachable from `tools/tillr` and `tools/tillr-store`; added `TestHookDispatchMatchesDrainFlagCases` in `tillr-loop/loop`, re-pulling `tillr-drain/drain` compilation + `runDrainTests` binary builds into pre-merge `go-affected` (`53.2 s`) despite [`D-GR53`](#D-GR53) |
| `59c72862` (`2026-11-26`) through `c843cfa5` (`2026-11-30`) | Extracted `tillr-drain/internal/*` packages, added `TestDrainNameParity` in `tillr-gate/shards`, and added `54` integration tests to root `tools/tillr-drain` | `TestDrainNameParity` linked all `51` `tillr-drain` test binaries twice per run (`41.4 s–150.1 s`); root `tools/tillr-drain` grew from `17` smoke tests (`1.1 s`) to `71` tests (`55.6 s–101.6 s` across `3` shards, each running `TestMain` `go build`) |
| `82a8a26e` (`2026-11-30`) | Added cross-module `builds` and `reads` edges (`gc1` of [`gate-test-caching-plan.md`](./gate-test-caching-plan.md)) | Made missing edges sound (`R-GC1`), but left `tillr-store`, `tillr-drain/forkgate`, `tillr-drain/keep`, `tillr-watch`, `tillr-drain`, `tillr-gate`, `tillr-gate/goaffected`, `tillr-loop/loop`, and `tillr/bench` without `build_tests`/`read_tests` narrowing, selecting whole suites (`[ALL]`) and busting `TILLR_GATE_EDGE_INPUTS` on `77%–85%` of Go commits |

## 4. Audit Against Landing Principles and Constraints

Every candidate fix was checked against [`docs/design/landing-principles.md`](./landing-principles.md)
before selection:

- **No skipped checks, no time limits, no raised alert thresholds ([§1](./landing-principles.md#1-a-refusal-must-be-a-verdict), [§8](./landing-principles.md#8-a-gate-that-cannot-answer-must-say-which), [§14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran), [`D-GR15`](#D-GR15)).**
  Raising `fast-gate-run-slow` (`60 s`), raising `fast-gate-median-slow` (`90 s`), or revising
  [`D-GR38`](#D-GR38) upward from ~`40 s` would normalize `16+ CPU-minutes` of avoidable redundant
  linking and unsharded execution (`D-FGS1`). Adding per-check timeouts would turn host load into
  false candidate convictions, violating [`D-GR15`](#D-GR15) and
  [`landing-principles.md` §14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran).
  Passing `-vet=off` inside `go-affected` does **not** skip `go vet`: [`go-vet.json`](../../tools/gate/checks/go-vet.json)
  already runs the full `go vet ./...` analyzer suite (a strict superset of `go test`'s built-in
  vet subset) across every affected Go module in the same pre-merge gate. Similarly, narrowing
  `TestChange` in `change-checks-test.json` so `TestChangeGate*` runs once in
  `gate-adapters-test.json` rather than twice in parallel removes only duplicate execution of the
  identical test functions.
- **Point per-lane gate cost away from trunk activity ([§3](./landing-principles.md#3-gate-what-will-be-the-tip-once), [§9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work), [§18](./landing-principles.md#18-a-passing-verifier-judgment-survives-a-clean-loop-rebase-the-gate-runs-once-on-the-rebased-tree)).**
  The central rule of [`landing-principles.md`](./landing-principles.md) is that a mechanism whose
  cost rises with trunk activity is pointed the wrong way. Today, every concurrent candidate gate
  that touches `tools/tillr-drain` or `tools/tillr` triggers unnarrowed whole-package builds across
  `tillr-store`, `tillr-watch`, `tillr/bench`, `forkgate`, `keep`, `shards` (`102` binary links),
  and `loop`, burning `310–973 CPU-seconds` per gate and driving host runqueue wait to `32%–38%`
  for every other lane. Cutting redundant compilation, linking, and false dependency edges lowers
  both critical-path wall time *and* cross-lane runqueue wait simultaneously.
- **Clean composition with `gate-test-caching` and `workspace-tmpfs-scratch` ([§12](./landing-principles.md#12-a-principle-cites-the-measurement-that-produced-it)).**
  Tasks `gc4`–`gc7` of [`gate-test-caching-plan.md`](./gate-test-caching-plan.md) wait on open
  rulings [`OQ-GC1`](./gate-test-caching.md#OQ-GC1)–[`OQ-GC5`](./gate-test-caching.md#OQ-GC5)
  (Landlock read sandboxing and shared cross-worktree verdict storage),
  and [`workspace-tmpfs-scratch.md`](../reference/workspace-tmpfs-scratch.md#2-shrunk-build-shard-and-test-footprints) strips
  and deduplicates links in `tools/tillr-gate/shards` and `tools/gate/go_build.go` without touching
  `tools/tillr-gate/goaffected` or `tools/gate/change_checks_test.go`. None of the five tasks below
  waits on an open question or duplicates `s4` or `gc4`–`gc7`.

## 5. Five Soundness-Preserving Build Slices and Runtime Budget

The companion plan ([`fast-gate-runtime-plan.md`](./fast-gate-runtime-plan.md)) files five build
tasks (`fgs1`–`fgs5`):

1. **Task `fgs1` — Share prebuilt gate binaries, bypass the yolo `git` shim in `tillr-gate`, and parallelize `change-checks-test` (`D-FGS2`).**
   - Build `repo-gate` and `tillr-gate` once per `tools/gate` test process via `sync.Once` with
     `-ldflags="-s -w"` (cleaned up in `TestMain`, matching `buildRepoGateForTest` in
     `tree_checks_test.go`), removing `~95` redundant `go build`s (`256` `cmd/link`s = `26.3 s`
     CPU + `20.1 s` `cmd/go` CPU).
   - Replace the `#!/usr/bin/env python3` stub `uvx` in `newChangeFixture(t, true)` with a POSIX
     `/bin/sh` script (`2.8 s` CPU saved), and resolve a cached `vantage-check` binary once for
     `newChangeFixture(t, false)` when available (`2.1 s` wrapper CPU saved).
   - Apply `BypassGitShimEnv` in `checkEnv` ([`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go))
     so every gate check invokes `/bin/git` directly rather than `/home/agent/.yolo/bin/block/git`
     (`15,827` `git`/subshell spawns reduced by `> 80%`).
   - Make `change-checks-test.json`'s `-run` regex disjoint from `gate-adapters-test.json`'s
     `TestChangeGate*` tests (renaming `TestChangeGateSuitesRunPreMergeOnGateEditsOutsideFastBudget`
     in `change_checks_test.go` to `TestChangeSuitesRunPreMergeOnGateEditsOutsideFastBudget` and
     matching `TestChange([^G]|$)`), and enable bounded `t.Parallel()` across isolated `t.TempDir()`
     fixtures in `change_checks_test.go`, `elapsed_time_test.go`, and `change_gate_test.go`.
2. **Task `fgs2` — Unthrottle `go-affected` toolchain builds, deduplicate multi-shard links with `-ldflags="-s -w" -vet=off`, and build suite CLI binaries lazily once (`D-FGS3`).**
   - In [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go), pass
     `-ldflags="-s -w"` and `-vet=off` (`go-vet` runs in the same gate), lift `GOMAXPROCS` from `1`
     to `2` while keeping `-p 1 -parallel 1` so tests inside each shard remain strictly serial, and
     deduplicate `cmd/link` across multi-shard invocations of the same package via a `-toolexec`
     build-id link cache (preserving native `go test -json` `(cached)` hits on single- and
     multi-shard runs).
   - Convert eager `TestMain` `go build`s in `tools/tillr-drain/main_test.go`,
     `tools/tillr-view/main_test.go`, `tools/tillr-store/main_test.go`,
     `tools/tillr-item/main_test.go`, `tools/tillr-land/main_test.go`,
     `tools/tillr-run/main_test.go`, and `tools/tillr-cli/main_test.go` into lazy `sync.Once`
     helpers (`-ldflags="-s -w"`) called only by tests that actually invoke the built binary (so
     pure Go shards such as `TestArchitecture` and `TestContract*` run `0` child `go build`s and
     remain `go test`-cacheable), backed by an optional per-`go-affected` binary cache directory
     read only inside that lazy builder.
3. **Task `fgs3` — Replace the two cross-module `tillr-drain` full-compile parity bottlenecks with direct parity checks (`D-FGS4`).**
   - Rewrite `TestDrainNameParity` in [`tools/tillr-gate/shards/shards_test.go`](../../tools/tillr-gate/shards/shards_test.go)
     to verify `ScanPackageTests` (the live scanner used by `RunCached` and `goaffected`) against
     `go list -json ./...` + `go/parser` AST test function discovery across all packages of
     `tools/tillr-drain` (plus one lightweight synthetic `RunUncached` vs `RunCached` parity fixture),
     eliminating `102` `tillr-drain` test-binary links (`41.4 s–150.1 s` -> `< 1.5 s`).
   - Make `runDrainTests` in [`tools/tillr-drain/drain/committed_events_main_test.go`](../../tools/tillr-drain/drain/committed_events_main_test.go)
     build `tillr-run` and `tillr-gate` lazily on demand (with `-ldflags="-s -w"` and zero new
     domain `.go` files in `drain/`, keeping `TestArchitecture` green), and pass `-ldflags="-s -w" -vet=off`
     in `TestHookDispatchMatchesDrainFlagCases` ([`tools/tillr-loop/loop/loop_test.go`](../../tools/tillr-loop/loop/loop_test.go)),
     cutting `TestHookDispatchMatchesDrainFlagCases` from `53.2 s` to `~3–5 s`.
4. **Task `fgs4` — Decouple `tillr-store` schema registration from full implementation packages and narrow `go-test-edges.json` and `change-checks-test.json` (`D-FGS5`).**
   - Move SQLite schema migration registration into narrow exported `schema` packages
     (`tillr-drain/schema`, `tillr-item/schema`, `tillr-land/schema`, `tillr-run/schema`, each
     importing only `tillr/store` and obeying `TestArchitecture` `D-GR47`), imported by both the
     owning package and [`tools/tillr-store/main.go`](../../tools/tillr-store/main.go). Remove the
     unused `"tillr-view"` entry from `tillr-store`'s `builds` edge so non-schema `tillr-drain`
     edits stop triggering `tillr-store` (`45.3 s`), `tillr-watch` (`31.4 s`), `tillr/bench`
     (`19.0 s`), and `tillr/cmd/tillr-bench` (`10.8 s`).
   - Add explicit `build_tests` and `read_tests` maps (verified by `repo-gate go-edges`) for the
     unnarrowed entries in [`tools/gate/go-test-edges.json`](../../tools/gate/go-test-edges.json)
     (`tillr-drain`, `tillr-drain/forkgate`, `tillr-drain/keep`, `tillr-watch`, `tillr-gate`,
     `tillr-gate/goaffected`, `tillr-loop/loop`, `tillr-run`, `tillr-run/run`, `tillr-run/native`,
     `tillr-item`, `tillr-item/item`, `tillr-view`, `tillr/bench`, `tillr/gitidentity`, and
     `tillr/watch`).
   - Scope [`tools/gate/checks/change-checks-test.json`](../../tools/gate/checks/change-checks-test.json)
     `reads` from wholesale `"tools/tillr/"` to the `tools/tillr/` subpackages `tools/gate` imports
     or invokes (`checkresult`, `disabledtests`, `settings`, `definition`, `store`, `packdocs`,
     `packmirror`, `tillrdocs`, `gitidentity`, `cmd`, `go.mod`, `go.sum`).
5. **Task `fgs5` — Refresh `tools/go-test-durations.json` across all 14 Go modules and fix duration-based shard sizing in `go-affected` (`D-FGS6`).**
   - Record current per-test durations across all `14` Go modules in
     [`tools/go-test-durations.json`](../../tools/go-test-durations.json), covering
     `tillr-gate/goaffected` (`174.5 s` -> `6` shards), `tillr-view` (`85.9 s` -> `3–4` shards),
     `tillr-drain/forkgate` (`68.5 s` -> `3` shards), `tillr-roll/roll` (`47.7 s` -> `2` shards),
     `tillr-drain/keep` (`44.8 s` -> `2` shards), `tillr-drain` (`54` new tests), `tillr-watch`,
     `tillr-loop/loop`, `tillr-store`, and `tillr-drain/internal/*`.
   - Update `RunPackages` in [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go)
     so (a) `< 100`-test packages lacking a `durations` map entry still shard when default-weighted
     duration (`len(nonEdge) * 1.0 s`) `>= NarrowedShardDurationThreshold` (`25.0 s`), preventing
     any newly added package from silently running `90+` tests in `1` shard between duration
     refreshes, and (b) `>= 100`-test packages with recorded `pkgDurations` size shards from
     `ceil(estTotal / NarrowedShardDurationThreshold)` (`1..maxShards`) rather than forcing
     `MinShards = 6` on `< 10 s` unit-test packages.

### Projected Runtime and CPU Budget After `fgs1`–`fgs5`

| Workload slice (share of 48h commits) | Measured today (`HEAD` `32c85ff0`, warm host `GOCACHE` under 10-lane load) | Projected after `fgs1`–`fgs5` (including `15%–20%` residual processor wait) | Why it lands under ~`40 s` ([`D-GR38`](#D-GR38)) |
| :--- | :--- | :--- | :--- |
| Non-Go commits (`30.8%`), including `change-checks-test` edits | `67.4 s` (`94.8–171.6 s` median in 48h window); `85.3 s` CPU | **`5–9 s` wall** (`~18 s` CPU across `6–8` goroutines) | `fgs1` removes `~95` `go build`s, `python3` stub `uvx`, and `/bin/sh` git-shim subshells, and parallelizes `change-checks-test` |
| `p25` Go commit (`c843cfa5`, `tillr-drain` edit) | `69.8 s` wall; `309.8 s` CPU + `167.2 s` wait | **`18–26 s` wall** (`~75 s` CPU) | `TestDrainNameParity` drops `41.4 s -> ~1 s` (`fgs3`), `tillr-store`/`watch`/`bench` drop out on non-schema edits (`fgs4`), `tillr-view` shards `3×` (`fgs5`), and `tillr-drain` builds once (`fgs2`) |
| **Median 48h commit** (`fd76cf16`, `20` pkgs across `tillr-gate` + `tillr-drain`) | `201.8 s` wall; `972.7 s` CPU + `464.7 s` wait | **`26–35 s` wall** (`~190 s` CPU) | `goaffected` shards `1 -> 6` + links once (`174.5 s -> ~24 s`), `shards` drops `TestDrainNameParity` + links once (`134.9 s -> ~18 s`), `tillr-view` & `forkgate` shard `3×`, and per-gate CPU falls `~5×`, cutting host runqueue wait across all lanes |

Because `53 / 185` (`28.6%`) of commits run neither check (`< 10 s`), non-Go `change-checks-test`
commits fall to `5–9 s`, `p25` Go commits fall to `18–26 s`, and `p50` (`fd76cf16`-class) commits
fall to `26–35 s`, the overall pre-merge fast-gate median returns **below the ~`40 s` target
accepted in [`D-GR38`](#D-GR38)** and well below `fast-gate-run-slow` (`60 s`) and
`fast-gate-median-slow` (`90 s`) — before any held `gate-test-caching` (`gc4`–`gc7`) question is
even ruled.

## 6. Decision Ledger

### Standing Owner Rulings Rested On

| ID | Decision | Provenance & Verbatim Quote |
| :--- | :--- | :--- |
| <a id="D-GR15"></a>`D-GR15` | Target runtime budgets and watch for stalls, without adding load-triggered timeouts that convict healthy candidates. | Owner ruling (`2026-11-17`, [`docs/reference/gate.md`](../reference/gate.md#D-GR15)): *"target budgets, watch for stalls, but don't let 'load is high' cause failures that would otherwise finish just fine."* |
| <a id="D-GR38"></a>`D-GR38` | Keep the pre-merge gate target at ~`40 s` median with continuous performance monitoring. | Owner ruling (`2026-11-21`, [`docs/reference/gate.md`](../reference/gate.md#D-GR38)): *"if you think drain suite selected tests are 40 seconds, let's do that, and monitor how it goes, just make sure we have perf monitoring all over it. 10 seconds was apsirational"* |
| <a id="R-WT2"></a>`R-WT2` | Shrink `/tmp` binary and scratch churn so `tmpfs`-backed check scratch fits comfortably in RAM. | Owner ruling (`2026-11-24`, [`workspace-tmpfs-scratch.md`](../reference/workspace-tmpfs-scratch.md#R-WT2)): *"when we move to the separate repo, you can set ephemeral storage to tmpfs so we don't destroy btrfs with our /tmp usage and if we shrink /tmp usage enough we won't destroy ram either."* |
| <a id="R-GC1"></a>`R-GC1` | Optimize gate test execution aggressively wherever soundness is preserved. | Owner ruling (`2026-11-25`, [`gate-test-caching.md`](./gate-test-caching.md#R-GC1)): *"if we know it's correct, we can be just as aggressive as possible."* |
| <a id="D-GR53"></a>`D-GR53` | Defer `tools/tillr-drain/drain` out of pre-merge `go-affected` into the after-merge trunk proof. | Owner ruling (`2026-11-25`, [`docs/reference/gate.md`](../reference/gate.md#D-GR53)): *"sounds like a good idea. do it"* |
| <a id="D-GR56"></a>`D-GR56` | Keep `tools/tillr-drain/drain` deferred while collecting runtime evidence ([`OQ-DFG1`](../reference/fast-gate-tillr-drain-options.md#OQ-DFG1) Option C). | Owner ruling (`2026-11-25`, [`fast-gate-tillr-drain-options.md`](../reference/fast-gate-tillr-drain-options.md#OQ-DFG1)): *"ro DFG1, let's stick wiht C. you think it's a good idea and it's not hurting. we'll collect more info and make another deciison in the future."* |
| <a id="OQ-GR6"></a>[`OQ-GR6`](../reference/gate.md#OQ-GR6) | Keep `change-checks-test` and `gate-adapters-test` in the pre-merge landing gate on gate edits (Option A). | Owner ruling (`2026-11-25`, [`docs/reference/gate.md`](../reference/gate.md#OQ-GR6)): *"GR4. B. GR5. A. your choice if ti changes. not high stakes. GR6. A. GR7. B"* |
| <a id="OQ-GR7"></a>[`OQ-GR7`](../reference/gate.md#OQ-GR7) | Schedule work classes by `nice` priority (`repair 0`, `proof 5`, `gate 10`, `worker 15`). | Owner ruling (`2026-11-25`, [`docs/reference/gate.md`](../reference/gate.md#OQ-GR7)): *"GR4. B. GR5. A. your choice if ti changes. not high stakes. GR6. A. GR7. B"* |

### Designer's Decisions in This Document

| ID | Decision | Basis |
| :--- | :--- | :--- |
| <a id="D-FGS1"></a>`D-FGS1` | Keep the ~`40 s` accepted fast-gate median ([`D-GR38`](#D-GR38)) and existing `60 s` / `90 s` watch thresholds in [`fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml), and file five check-preserving build tasks (`fgs1`–`fgs5`) that bring the median back under `40 s` rather than raising the accepted target. | designer's decision — from an operator request, within [`D-GR38`](#D-GR38), [`D-GR15`](#D-GR15), and [`R-GC1`](#R-GC1), because measurements in [Section 2](#2-repeatable-measurements-separating-processor-wait-from-processor-work) show `> 75%` of the wall-time growth comes from redundant builds, unsharded `< 100`-test packages, and unnarrowed edges rather than irreducible test work. |
| <a id="D-FGS2"></a>`D-FGS2` | Share `sync.Once` `repo-gate` and `tillr-gate` test binaries (`-ldflags="-s -w"`), replace the Python stub `uvx` with `/bin/sh`, apply `BypassGitShimEnv` in `tillr-gate` `checkEnv`, deduplicate `TestChangeGate*` between `change-checks-test.json` and `gate-adapters-test.json`, and run isolated `t.TempDir()` fixtures in `tools/gate` with `t.Parallel()`. | designer's decision — from an operator request, within [`OQ-GR6`](#OQ-GR6) and [`R-GC1`](#R-GC1). |
| <a id="D-FGS3"></a>`D-FGS3` | In `tillr-gate go-affected`, pass `-ldflags="-s -w" -vet=off` (`go-vet` already runs in the same gate), raise `GOMAXPROCS` from `1` to `2` while keeping `-p 1 -parallel 1`, deduplicate multi-shard `cmd/link` actions per package via `-toolexec` without breaking native `(cached)` hits, and make `TestMain` target CLI builds lazy (`sync.Once`) and shareable across shards of one `go-affected` invocation. | designer's decision — from an operator request, within [`R-GC1`](#R-GC1) and [`R-WT2`](#R-WT2). |
| <a id="D-FGS4"></a>`D-FGS4` | Rewrite `TestDrainNameParity` (`tillr-gate/shards`) to check `ScanPackageTests` against `go list -json` + `go/parser` AST discovery without compiling `51` `tillr-drain` test binaries twice, and make `runDrainTests` (`tillr-drain/drain`) build `tillr-run` and `tillr-gate` lazily so `TestHookDispatchMatchesDrainFlagCases` (`tillr-loop/loop`) stops paying eager binary builds. | designer's decision — from an operator request, within [`D-GR53`](#D-GR53), [`D-GR56`](#D-GR56), and [`R-GC1`](#R-GC1). |
| <a id="D-FGS5"></a>`D-FGS5` | Extract leaf `schema` registration packages (`tillr-drain/schema`, `tillr-item/schema`, `tillr-land/schema`, `tillr-run/schema`) for `tillr-store`, populate `build_tests` and `read_tests` across unnarrowed entries in `tools/gate/go-test-edges.json`, and scope `change-checks-test.json` `reads` to the `tools/tillr/` packages `tools/gate` imports or invokes. | designer's decision — from an operator request, within [`R-GC1`](#R-GC1) and [`landing-principles.md` §3](./landing-principles.md#3-gate-what-will-be-the-tip-once). |
| <a id="D-FGS6"></a>`D-FGS6` | Refresh `tools/go-test-durations.json` across all `14` Go modules and update `goaffected` shard sizing so `< 100`-test packages without `pkgDurations` still shard when default-weighted duration `>= 25.0 s` and `>= 100`-test packages with `pkgDurations` size shards from `ceil(estTotal / 25.0)` rather than forcing `MinShards = 6` on `< 10 s` packages. | designer's decision — from an operator request, within [`D-GR38`](#D-GR38) and [`R-GC1`](#R-GC1). |
