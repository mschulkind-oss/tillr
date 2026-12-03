---
title: "Load-invariant test-budget targets and machine-readable slowness profiling"
status: accepted
stage: BUILT
updated: 2026-12-03
tags:
  - tillr
  - gate
  - trace
  - drain
  - budgets
  - profiling
  - observability
  - design
summary: "Specifies repo-configurable test-budget targets in gate-policy.json, evaluates load-invariant measurements (kernel process-tree CPU time and static structural proxies) alongside non-CPU slow waits, defines a machine-readable slowness profile emitted by tillr-gate and summarized by tillr-trace slow for the whale and builders, and separates load-invariant pre-merge gate pressure from deduplicated asynchronous drift maintenance filing under owner rulings OQ-TB1 through OQ-TB4 (all Option A) and the 2026-12-03 pre_gate_budget_ms dividing line. All six slices TB-B1 through TB-B6 (32e29dcf, e9d5b5ba, 34f2f6e7, aed9e76b, 39b4acbd, 78ff1b2e) and the pre_gate_budget_ms dividing line (57e4ecfe, 4f32278e) are built on main."
next: "None — all six slices (TB-B1 through TB-B6) and the pre_gate_budget_ms dividing line (57e4ecfe, 4f32278e) are built on main; ready to graduate to a reference document."
depends-on:
  - ./landing-principles.md
  - ../reference/gate-test-capacity.md
  - ./fast-gate-runtime.md
  - ../reference/tillr-watch-alert-workflow.md
  - ../tillr/decision-provenance-review.md
related:
  - ../reference/gate.md
  - ./test-runner-adapters.md
  - ./tillr-repository-landing-steps-and-item-kinds.md
vantage:
  status-chip: true
---

# Load-invariant test-budget targets and machine-readable slowness profiling

**Status:** 2026-12-03 (verified against `040560fadf28`; `MEASURED: go -C tools/tillr-drain test -timeout 60s ./internal/gatespans -run 'Test.*SlowCheck|Test.*Drift' and go -C tools/tillr-gate test -timeout 60s ./goaffected -run 'Test.*PreGateBudget' pass`). All six slices — `TB-B1` (`32e29dcf`), `TB-B2` (`e9d5b5ba`), `TB-B3` (`34f2f6e7`), `TB-B4` (`aed9e76b`), `TB-B5` (`39b4acbd`), and `TB-B6` (`78ff1b2e`) — plus the 2026-12-03 `pre_gate_budget_ms` dividing line and `TB-B5` budget pressure (`57e4ecfe`, `4f32278e`) are built on `main`, and this document is ready to graduate to a reference document. Owner rulings [`OQ-TB1`](#OQ-TB1) through [`OQ-TB4`](#OQ-TB4) (all Option A) are recorded in the [Decision Ledger](#decision-ledger); decisions [`D-TB1`](#D-TB1) through [`D-TB6`](#D-TB6) are **the designer's decisions from a 2026-12-01 operator request, not owner rulings**, and the owner may overturn any of them ([decision provenance review](../tillr/decision-provenance-review.md#6-how-this-stops-happening)).

<!-- vantage: block emphasis=strong tone=note -->
> **In short.** Keeping test suites fast on a busy multi-lane host requires separating two planes:
> **active pre-merge pressure** enforced only on 100% deterministic load-invariant signals
> (structural checks on a candidate's diff), and **asynchronous drift maintenance** that files one
> deduplicated `slow-check-<slug>` item with a machine-readable slowness profile attached whenever
> an existing check drifts over its repository-declared CPU or rolling wall-clock target. Both
> planes feed from one versioned JSON profile emitted by `tillr-gate` and aggregated by
> `tillr-trace slow`, so the whale and builders diagnose bottlenecks directly while the Observatory
> remains a thin view over the same data.

**Why it matters.** Suites grow slower one serial test, redundant `go build` subprocess, or
explicit `time.Sleep` at a time. Today, watch rules emit passive wall-clock warnings while
`gate.timing.jsonl` discards CPU accounting and diagnosing where time went requires manual log
inspection or visually reading an Observatory timeline.

**The shape.** Repository-declared targets in
[`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) configure
`tillr-gate` (profiling + load-invariant candidate checks), `tillr-trace slow` (phase- and
check-level JSON summaries consumed by the whale and `tillr-view`), and `tillr-drain`
(deduplicated drift maintenance filing).

**Start at [Section 2](#2-evaluating-load-invariant-measurements-and-non-cpu-waits)** — the
measurement boundary. Everything else follows from what can and cannot convict a candidate under
host load.

**Needs your ruling:** None — [`OQ-TB1`](#OQ-TB1), [`OQ-TB2`](#OQ-TB2), [`OQ-TB3`](#OQ-TB3), and
[`OQ-TB4`](#OQ-TB4) are all settled as Option A.

**Reads with:** [landing principles](./landing-principles.md) (convicting only on candidate fault),
[fast-gate runtime](./fast-gate-runtime.md) (baseline runqueue-wait measurements), and
[gate test capacity](../reference/gate-test-capacity.md) (kernel scheduling and stall-watchdog rulings).

---

## 1. Problem, Baseline, and Governing Rulings

### 1.1 What exists today — and where the gaps are

Inspection of the tree at `5c306ee7b6d4` establishes six concrete gaps between today's gate
machinery and active, load-invariant test-budget control:

1. **Gate policy holds one wall-clock scalar.** `ReadGatePolicy` in
   [`tools/tillr-drain/redcap/policy.go`](../../tools/tillr-drain/redcap/policy.go) parses
   [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) into four active fields:
   `landing_strategy`, `auto_revert`, `budget_ms` (default `10000`), and `lane_base`. Per-check
   `budget_ms` declarations in `tools/gate/checks/*.json` are statically summed against
   `FastTierCapMS = 9000` (`cmdGateBudget` in
   [`tools/gate/gate_budget.go`](../../tools/gate/gate_budget.go)) at admission time, and strictly
   advisory against wall-clock `DurationMS` at runtime
   ([`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go)).
2. **CPU accounting is measured, then discarded before timing logs.**
   [`tools/tillr-gate/cpu_linux.go`](../../tools/tillr-gate/cpu_linux.go) measures process-tree CPU
   time via `perf_event_open` (`PERF_COUNT_SW_TASK_CLOCK`) or `/proc` fallback and writes
   `cpu_time_ms` and `cpu_source` onto `VerdictCheck` in `gate.verdict.json`. However,
   `RecordGateTiming` in
   [`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../tools/tillr-drain/internal/gatespans/gate_timing.go)
   discards `cpu_time_ms`, `cpu_source`, `budget_ms`, and `over_budget_ms` when writing
   `gate.timing.jsonl` and `drain.fast-gate-timing`, leaving downstream observability wall-clock
   only.
3. **Test-level profiling drops parallelism and subtests.** `TestEvent` parsing in
   [`tools/tillr-gate/shards/runner.go`](../../tools/tillr-gate/shards/runner.go) ignores `pause`
   and `cont` actions from `go test -json`. `RunCLI` in
   [`tools/tillr-gate/shards/cli.go`](../../tools/tillr-gate/shards/cli.go) drops subtests
   (names containing `/`) when recording wall-clock durations into `tools/go-test-durations.json`.
   Moreover, `RunShard` (`shards/runner.go`), `RunCachedGroup`
   ([`tools/tillr-gate/shards/cached.go`](../../tools/tillr-gate/shards/cached.go)), and
   [`tools/tillr-gate/goaffected/runner.go`](../../tools/tillr-gate/goaffected/runner.go) enforce
   `-test.parallel=1` / `-parallel 1` and `GOMAXPROCS=1` per shard.
4. **Structural slowness drivers are unchecked.** `elapsedTimeHitsInText` and
   `shortDeadlineHitsInText` in [`tools/gate/elapsed_time.go`](../../tools/gate/elapsed_time.go)
   refuse `time.Since` assertions and short `< 5m` `select` timeouts, but do not check
   `time.Sleep`, missing `t.Parallel()`, or redundant `exec.Command("go", "build", ...)`
   subprocesses inside tests (present across 60+ test files under `tools/tillr-*`).
5. **No machine-readable slowness summary exists in `tillr-trace`.**
   [`tools/tillr-trace/main.go`](../../tools/tillr-trace/main.go) exposes `tick`, `audit`, `run`,
   `cost`, `discrepancies`, and `refusals`, but no `slow` subcommand. Diagnosing why a run or gate
   was slow requires manually correlating `steps.jsonl`, `gate.timing.jsonl`, `gate.verdict.json`,
   and `proc-exec.jsonl`, or visually inspecting `tillr-view`'s timeline waterfall
   ([`tools/tillr-view/serveobs.go`](../../tools/tillr-view/serveobs.go)).
6. **Watch rules are passive and legacy daily budget items were retired.**
   [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml)
   (`fast-gate-run-slow` at 60 s wall, `fast-gate-median-slow` at 90 s median wall) and
   [`tools/tillr-watch/rules/drain-pass-step-slow.toml`](../../tools/tillr-watch/rules/drain-pass-step-slow.toml)
   emit warnings only. The earlier `gate-budget-YYYY-MM-DD` items filed daily alarms without check
   isolation and are actively closed by `releaseGeneratedTriage` (`gateBudgetCloseReason` in
   [`tools/tillr-drain/drain/fixer_resolve.go`](../../tools/tillr-drain/drain/fixer_resolve.go)).

### 1.2 Governing rulings and landing principles

Any design for active test-budget pressure must stay inside six settled owner rulings and landing
principles:

- **[`D-GR15`](../reference/gate.md#D-GR15) / [`R-GTC4`](../reference/gate-test-capacity.md#R-GTC4)
  (owner ruling, 2026-11-17):** *"target budgets, watch for stalls, but don't let 'load is high'
  cause failures that would otherwise finish just fine."* Wall-clock elapsed time must never
  convict a candidate.
- **[`R-GTC5`](../reference/gate-test-capacity.md#R-GTC5) (owner ruling, 2026-11-24):** The kernel schedules
  runnable threads; tillr never reads `/proc/loadavg` or waits for an idle machine before starting
  or judging a gate.
- **[Landing Principle 1](./landing-principles.md#1-a-refusal-must-be-a-verdict) and
  [Landing Principle 14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran):**
  A refusal must name what the candidate itself did wrong; host contention or pre-existing suite
  drift happening inside a run's window must never hold or refuse an innocent candidate.
- **[Landing Principle 3](./landing-principles.md#3-gate-what-will-be-the-tip-once):** A mechanism
  whose cost rises with trunk activity is pointed the wrong way; lanes must not serialize on a
  quiet-host lock to measure budgets.
- **[Landing Principle 9](./landing-principles.md#9-fix-the-machinery-never-hand-carry-the-work):**
  When existing checks drift over target without a candidate defect, the answer is one deduplicated
  repair/maintenance item rather than refusing unrelated lanes.
- **[`R-AW2`](../reference/tillr-watch-alert-workflow.md#R-AW2) (owner ruling, 2026-11-21):** Watch rules
  apply no automatic remedies; any automated maintenance filing belongs in `tillr-drain` (or whale
  triage), not `tillr-watch`.

### 1.3 Terms

- **Load-invariant measurement** *(coined here)*: a metric of candidate or check cost whose value
  does not rise merely because unrelated processes compete for the host's CPU runqueue (for
  example, kernel process-tree CPU time or static AST counts), as distinct from wall-clock elapsed
  time.
- **Active gate pressure** *(coined here)*: synchronous, deterministic pre-merge refusal on a
  candidate's own diff or changed packages using only load-invariant signals.
- **Drift maintenance filing** *(coined here)*: asynchronous, deduplicated item filing by
  `tillr-drain` when an existing check's observed cost drifts over its repository-declared target,
  without refusing innocent candidates.
- **Non-CPU wait** *(coined here)*: wall-clock time a test spends blocked off-CPU (explicit sleeps,
  lock contention, slow disk or network I/O, child waits) that does not advance process-tree CPU
  counters.

---

## 2. Evaluating Load-Invariant Measurements and Non-CPU Waits

Under ten concurrent lanes plus trunk proof on a 32-core host, runqueue wait adds 20%–38% to
whole-check wall time
([fast-gate runtime §2.2](./fast-gate-runtime.md#22-whole-check-processor-work-vs-processor-wait-2026-11-30-head-32c85ff0)).
Wall-clock duration therefore cannot be a pre-merge refusal signal. Below is the evaluation of
every load-invariant measurement available to tillr, its failure modes, and what it misses.

### 2.1 Process-tree CPU time

| Source | Mechanism | Load invariance | Caveats and failure modes | Safe for pre-merge refusal? |
| :--- | :--- | :--- | :--- | :--- |
| **Linux `perf_event_open`** (built in `cpu_linux.go`) | `PERF_COUNT_SW_TASK_CLOCK` with `inherit` + `enable_on_exec` | High: counts on-CPU nanoseconds across all descendants, excluding runqueue wait | Denied (`EPERM`/`EACCES`) in default unprivileged containers without `CAP_PERFMON`; minor (~5–10%) variance from shared L3 cache/TLB contention and CPU frequency scaling under heavy load | No — advisory and drift only ([`OQ-TB1`](#OQ-TB1)) |
| **Cgroup v2 `cpu.stat` (`usage_usec`)** (not yet wired) | Read `usage_usec` (`user_usec + system_usec`) on a per-check delegated sub-cgroup | High: exact kernel process-tree CPU without `perf_event_open` or `/proc` scanning | Requires delegated cgroup v2 subtree (see [gate test capacity §3.2](../reference/gate-test-capacity.md#32-startup-cgroup-v2-probe-and-operating-jail-behavior)); same minor cache/frequency variance | No — advisory and drift only ([`OQ-TB1`](#OQ-TB1)) |
| **`/proc` fallback** (built in `cpu_linux.go`) | 1 s scan of `/proc/<pid>/stat` and `task/<tid>/schedstat` | Low-medium: approximates CPU time | 1 s polling misses short-lived subprocesses whose parent exits between ticks; `cutime`/`cstime` quantized to 10 ms ticks; high procfs overhead under load | **Never** — advisory profiling only |
| **Non-Linux (`cpu_other.go`)** | Unavailable today (`getrusage(RUSAGE_CHILDREN)` possible post-exit) | N/A | No kernel task-clock API; `RUSAGE_CHILDREN` is post-wait only and coarse | **Never** — advisory profiling only |

**Granularity limit.** Go's `go test -json` reports per-test wall-clock `Elapsed` seconds, not
per-test CPU time. Kernel task-clock and cgroup counters therefore measure CPU at **check** or
**shard** granularity. Per-test ranking in the slowness profile still uses `go test -json`
`Elapsed` (which is valuable for finding the top outliers inside a check), while budget comparison
against `cpu_budget_ms` operates at check/shard granularity where kernel CPU accounting exists.

### 2.2 Structural proxies (100% load-invariant)

Structural checks inspect the candidate's own code or deterministic execution counts. Their result
is identical on an idle host and a saturated host:

1. **Explicit sleeps (`time.Sleep`, bare `<-time.After(...)` waits in tests).** Extending
   [`tools/gate/elapsed_time.go`](../../tools/gate/elapsed_time.go) with AST detection on added or
   modified test functions catches the largest preventable source of zero-CPU wall-clock bloat.
   Legitimate sleeps (for example, testing a real clock or watchdog) use the existing declaration
   file (`tools/gate-timing-declarations.json`) with a stated reason.
2. **Redundant subprocess builds (`exec.Command("go", "build", ...)`).** Static AST inspection in
   changed test files flags `go build` / `go test -c` invocations outside a shared `sync.Once` /
   `TestMain` helper, and runtime profiling counts actual `go build` executions per package.
   Recompiling binaries per test wastes both CPU and disk cache regardless of host load.
3. **Serial versus parallel tests (`t.Parallel()`).** Static AST inspection counts test functions
   calling `t.Parallel()` versus running serially, and `go test -json` `pause`/`cont` events verify
   actual parallel execution.
   - **Important trade-off:** Because `shards/runner.go`, `shards/cached.go`, and
     `goaffected/runner.go` currently pass `-test.parallel=1` and `GOMAXPROCS=1` per shard,
     parallelism today is *inter-process* across shards rather than *intra-process*. Moreover,
     tests calling `t.Setenv`, `os.Chdir`, or mutating package globals legitimately cannot call
     `t.Parallel()`. Under [`OQ-TB2`](#OQ-TB2) (Option A), `require_parallel_tests` defaults to
     `mode: "profile"` (reporting serial vs. parallel counts in the slowness profile), letting
     repositories opt into `mode: "block"` per package with `// tillr:serial <reason>` once
     intra-package parallelism is enabled.

### 2.3 Handling non-CPU slow waits: the two-plane split (`D-TB1`)

Tests blocked on lock contention, slow SQLite syncs, filesystem churn, or subprocess I/O consume
almost zero CPU, so pure CPU budgets miss them. Yet refusing a candidate on wall-clock time
violates [`D-GR15`](../reference/gate.md#D-GR15) and
[Landing Principle 14](./landing-principles.md#14-convict-a-run-on-what-it-did-not-on-what-happened-while-it-ran),
and waiting for an idle host violates [`R-GTC5`](../reference/gate-test-capacity.md#R-GTC5).

This design resolves the tension with a strict **two-plane architecture** ([`D-TB1`](#D-TB1)):

- **Plane 1 — Active pre-merge gate pressure (candidate-scoped, blocking):** Refuses a candidate
  only on 100% deterministic static structural violations attributable to the candidate's own diff:
  explicit sleeps, redundant subprocess builds, and unannotated serial tests in packages opted into
  `require_parallel_tests` `mode: "block"` ([`OQ-TB2`](#OQ-TB2)). Per [`OQ-TB1`](#OQ-TB1)
  (Option A), `cpu_budget_ms` stays advisory at candidate gate: neither CPU time nor wall-clock
  duration ever fails a candidate gate.
- **Plane 2 — Asynchronous drift maintenance (check-scoped, non-blocking):** Tracks both
  `cpu_time_ms` and rolling `wall_ms` / off-CPU wait across recent runs. When an existing check
  drifts over its declared `cpu_budget_ms` or `wall_target_ms` across `min_over_target_runs` of
  `window_runs` ([`OQ-TB3`](#OQ-TB3)), no candidate is refused; instead, `tillr-drain` auto-files
  one deduplicated `slow-check-<slug>` maintenance item with the machine-readable slowness profile
  attached when `drift.file_maintenance_item` is `true` ([`OQ-TB4`](#OQ-TB4)).

---

## 3. Repo-Configurable Test-Budget Targets in `gate-policy.json` (`D-TB2`)

Rather than hardcoding language- or repository-specific thresholds in `tillr-gate` or
`tillr-drain`, each repository declares its test-budget targets in
[`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json) under a new optional
top-level `"test_budgets"` object. When `"test_budgets"` is absent, tillr applies no test-budget
refusals and files no drift items, preserving full backward compatibility for repositories that
have not configured targets.

```json
{
  "landing_strategy": "after-merge",
  "auto_revert": true,
  "budget_ms": 10000,
  "lane_base": "tip",
  "test_budgets": {
    "top_slowest_tests": 10,
    "checks": {
      "go-affected": {
        "cpu_budget_ms": 25000,
        "wall_target_ms": 40000
      },
      "go-test-tillr-drain": {
        "cpu_budget_ms": 180000,
        "wall_target_ms": 120000
      }
    },
    "structural": {
      "forbid_explicit_sleep": {
        "mode": "block",
        "allowlist_file": "tools/gate-timing-declarations.json"
      },
      "forbid_redundant_builds": {
        "mode": "block",
        "max_builds_per_package": 1,
        "allowlist_file": "tools/gate-timing-declarations.json"
      },
      "require_parallel_tests": {
        "mode": "profile",
        "opt_out_marker": "tillr:serial"
      }
    },
    "drift": {
      "file_maintenance_item": true,
      "window_runs": 10,
      "min_over_target_runs": 3
    }
  }
}
```

### Schema rules, defaults, and failure modes

- **Units and defaults:** Every duration field ends in `_ms` and is a positive integer (`>= 1`).
  `top_slowest_tests` defaults to `10` (clamped `1..100`). Every structural rule `mode` defaults to
  `"off"` and accepts `"off"`, `"profile"`, or `"block"`. `drift.file_maintenance_item` defaults to
  `false`; `drift.window_runs` defaults to `10`; `drift.min_over_target_runs` defaults to `3`.
- **Strict validation:** `ReadGatePolicy` in
  [`tools/tillr-drain/redcap/policy.go`](../../tools/tillr-drain/redcap/policy.go) (and a shared
  read-only parser in `tools/tillr-gate`) refuses explicit `null` values, non-positive durations,
  invalid `mode` values, or `min_over_target_runs > window_runs` at startup and during the
  `gate-budget` admission check.
- **Check-ID alignment and `"*"` fallback:** `cmdGateBudget`
  ([`tools/gate/gate_budget.go`](../../tools/gate/gate_budget.go)) verifies that every key in
  `test_budgets.checks` (other than `"*"`) matches a declared check ID in `tools/gate/checks/`,
  failing admission on typos so a misspelled check name cannot silently disable a target. When
  `"*"` is declared, an exact check-ID entry overrides `"*"` field by field; checks with no exact
  entry inherit `"*"`.
- **Per-package opt-in for `require_parallel_tests` ([`OQ-TB2`](#OQ-TB2)):**
  `require_parallel_tests` accepts an optional `"packages"` array of repo-relative package path
  prefixes (omitted or empty applies to all changed Go packages) so a repository can keep global
  profiling while opting individual packages into `mode: "block"` once intra-package parallelism
  is enabled.
- **Advisory-only CPU budgets ([`OQ-TB1`](#OQ-TB1)):** `cpu_budget_ms` and `wall_target_ms` are
  advisory targets that populate `gate.slowness-profile.json` and drive asynchronous drift
  maintenance; neither field ever blocks a candidate gate. No `cpu_block_multiplier` field is
  accepted.
- **One writer:** `config/tillr/gate-policy.json` is version-controlled repository policy edited
  through normal commits; neither `tillr-gate` nor `tillr-drain` ever mutates it.

---

## 4. Machine-Readable Slowness Profiling (`D-TB3`, `D-TB4`, `D-TB5`)

To let the whale and builders diagnose slowness without reading Observatory timelines, profiling
flows through one versioned JSON contract (`record_version: 1`, matching
[test-runner-adapters.md](./test-runner-adapters.md)) from `tillr-gate` to `tillr-trace slow`,
with `tillr-view` projecting the exact same payload.

### 4.1 Preserve CPU accounting across the timing pipeline (`D-TB3`)

`RecordGateTiming` in
[`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../tools/tillr-drain/internal/gatespans/gate_timing.go)
must stop dropping CPU fields from `VerdictCheck`:

- Add `cpu_time_ms` (`*int64`), `cpu_source` (`string`), `budget_ms` (`*int`), and
  `over_budget_ms` (`*int64`) to `GateCheckMeasurement` in `gate.timing.jsonl`.
- Add `total_cpu_ms` (`*int64`) and `slowest_cpu_check` / `slowest_cpu_ms` to
  `FastGateTimingPayload` (`drain.fast-gate-timing`).
- Add cgroup v2 `cpu.stat` (`usage_usec`) accounting in `tools/tillr-gate/` as a second
  kernel-backed source between `perf_event_open` and the `/proc` fallback, so unprivileged
  containers with delegated cgroups retain load-invariant CPU accounting.

### 4.2 Per-gate slowness profile from `tillr-gate` (`D-TB4`)

On every gate run, `tillr-gate` emits `gate.slowness-profile.json` alongside `gate.verdict.json`
(and accepts `--profile-out` / `TILLR_GATE_PROFILE_OUT`, mirroring existing evidence sidecars in
[`tools/tillr-gate/goevidence.go`](../../tools/tillr-gate/goevidence.go)):

```json
{
  "record_version": 1,
  "kind": "gate.slowness-profile",
  "verdict_id": "verdict-...",
  "run_id": "run-...",
  "generated_at": "2026-12-01T15:00:00Z",
  "checks": [
    {
      "check_id": "go-affected",
      "execution": "ran",
      "result": "pass",
      "wall_ms": 38400,
      "cpu_time_ms": 21900,
      "cpu_source": "kernel task-clock counter",
      "cpu_utilization_ratio": 0.57,
      "budget": {
        "cpu_budget_ms": 25000,
        "wall_target_ms": 40000,
        "over_cpu_budget_ms": 0,
        "over_wall_target_ms": 0
      },
      "top_tests": [
        {
          "package": "tillr-drain/drain",
          "test": "TestLoopRestart/recovery",
          "elapsed_ms": 4120,
          "parallel": false,
          "cached": false,
          "shard": 2
        }
      ],
      "parallelism": {
        "total_tests": 84,
        "parallel_tests": 12,
        "serial_tests": 72,
        "pause_events_seen": 12,
        "runner_parallel_limit": 1
      },
      "builds": {
        "go_build_invocations": 6,
        "cached_packages": 9,
        "uncached_packages": 3,
        "test_subprocess_builds": [
          {
            "file": "tools/tillr-drain/drain/cli_test.go",
            "test": "TestCLISmoke",
            "count": 3
          }
        ]
      },
      "structural_findings": [
        {
          "rule": "forbid_explicit_sleep",
          "file": "tools/tillr-drain/drain/retry_test.go",
          "symbol": "TestRetryBackoff",
          "severity": "profile",
          "detail": "time.Sleep(2 * time.Second) without declaration"
        }
      ]
    }
  ]
}
```

**Design details and edge cases:**

- **Multi-shard CPU versus wall time:** Because sharded checks run up to `k` parallel processes,
  whole-check `cpu_time_ms` can legitimately exceed `wall_ms`. The profile therefore reports
  `cpu_utilization_ratio` (`cpu_time_ms / wall_ms`, omitted when `wall_ms == 0`) rather than a
  misleading whole-check `wall_ms - cpu_time_ms`, and reports per-shard `off_cpu_ms` only when
  individual shards are single-threaded (`GOMAXPROCS=1`).
- **Subtests and `pause`/`cont` parsing:** `tools/tillr-gate/shards/` parses `pause` and `cont`
  actions from `go test -json` to mark `parallel: true` and count `pause_events_seen`, and retains
  subtests (`TestA/sub`) in `top_tests` (while keeping `tools/go-test-durations.json` top-level
  only so shard assignment stays unchanged).
- **Non-Go, reused, and failed-write behavior:** A check that does not emit `go test -json` (or
  was `reused` / `not-run`) still produces a valid entry with `wall_ms`, `cpu_time_ms`,
  `cpu_source`, and empty `top_tests`, `builds.test_subprocess_builds`, and `structural_findings`
  arrays. `tillr-gate` writes `gate.slowness-profile.json` atomically (temp file + rename); a
  profile write error logs a warning to stderr and never turns a passing verdict red. Missing
  profile data never fails a check.

### 4.3 Phase-level `tillr-trace slow` CLI and Observatory thin view (`D-TB5`)

Add a read-only `slow` subcommand to [`tools/tillr-trace/`](../../tools/tillr-trace/):

```text
tillr-trace slow [--runs N] [--check CHECK_ID] [--json] [run_id]
```

- **Invariants preserved:** Read-only SQLite store (`mode=ro`, `PRAGMA query_only = ON`), transient
  in-memory corpus, zero disk index, default `--runs 100` (`--runs 0` for unbounded), compact
  stdout JSON with `enc.SetEscapeHTML(false)` when `--json` is passed, and a concise plain-text
  table when `--json` is omitted. Missing or unreadable artifacts are recorded under `unreadable`
  rather than aborting the command.
- **Single-run mode (`tillr-trace slow --json <run_id>`):** Joins `steps.jsonl` (drain phases:
  `plan`, `stage`, `run`, `gate`, `land`, `verdict`), `gate.timing.jsonl`, `gate.verdict.json`,
  `gate.slowness-profile.json`, and `proc-exec.jsonl`. Emits:
  - `phases`: ordered drain phase breakdown (`phase`, `wall_ms`, `share_pct`, `exit_code`, plus
    unaccounted gap).
  - `gate_checks`: per-check CPU, wall, budget delta, `top_tests`, `parallelism`, `builds`, and
    `structural_findings`.
  - `bottlenecks`: ranked list of top slowness contributors (`kind`: `"phase"`, `"check"`,
    `"test"`, `"redundant_build"`, `"explicit_sleep"`, `"serial_tests"`) so the whale can act in
    one read.
- **Aggregate mode (`tillr-trace slow --runs N --json`):** Computes rolling p50/p95 `wall_ms` per
  drain phase, rolling p50/p95 `cpu_time_ms` and `wall_ms` per gate check, budget-overrun counts,
  top recurring slow tests, and aggregate structural counts across the last `N` runs.
- **Observatory as a thin view:** `traceReader` in
  [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) calls
  `tillr-trace slow <run_id> --json` (and aggregate `tillr-trace slow --runs N --json`) to serve
  `/api/v1/runs/{id}/slow` and summary panels, avoiding any duplicated timing aggregation in
  `tillr-view`.

---

## 5. Active Gate Pressure vs. Deduplicated Drift Maintenance Filing (`D-TB6`)

### 5.1 Active pre-merge gate pressure (candidate diff only)

When a repository sets a structural rule to `mode: "block"` in `test_budgets.structural`:

- **Diff-scoped evaluation:** Structural rules inspect **only added or modified test functions**
  (and newly added test files) in the candidate's diff against `base_sha`, using the same
  added-only discipline as `tools/gate/checks/citations.json`. Pre-existing debt in untouched
  tests never convicts an unrelated candidate.
- **Actionable refusal output:** A refusal prints the rule ID, file path, test function name,
  offending construct, and how to fix or declare an exception (for example, moving `go build` into
  a `sync.Once` helper or replacing `time.Sleep` with a condition wait).
- **Zero host-load sensitivity:** No wall-clock threshold and no `/proc`-fallback CPU measurement
  can ever fail a candidate gate.

### 5.2 Deduplicated drift maintenance filing (`D-TB6`)

When an existing check drifts over its declared `cpu_budget_ms` or `wall_target_ms` across
`drift.min_over_target_runs` within the last `drift.window_runs` completed runs:

- **Window eligibility and single-writer discipline:** Only completed observations where the check
  actually executed (`execution == "ran"`, excluding `reused` and `not-run`) enter the
  `drift.window_runs` window. `cpu_budget_ms` comparisons apply only when `cpu_source` is
  kernel-backed (`"kernel task-clock counter"` or `"cgroup v2 cpu.stat"`), never `/proc` fallback
  or `"unavailable"`; sustained `wall_target_ms` comparisons apply across all executed runs
  ([`OQ-TB3`](#OQ-TB3)). `tillr-drain` is the sole writer of `slow-check-*` items and
  `.tillr/profiles/<item_id>.json`.
- **One writer, outside `tillr-watch`:** Drift evaluation runs in `tillr-drain` after recording
  a completed gate or trunk-proof timing observation (never inside `tillr-watch`, preserving
  [`R-AW2`](../reference/tillr-watch-alert-workflow.md#R-AW2)). Existing `fast-gate-run-slow` and
  `fast-gate-median-slow` rules in `tools/tillr-watch/rules/fast-gate-slow.toml` remain passive
  warnings whose guidance points receivers to `tillr-trace slow --json`.
- **Per-check deduplication key:** Maintenance items use ID prefix `slow-check-` with base ID
  `slow-check-<slug>` (for example, `slow-check-go-affected`), following the
  `FlakyRepairPrefix` (`flaky-<slug>`) pattern in
  [`tools/tillr-drain/drain/flaky_repair.go`](../../tools/tillr-drain/drain/flaky_repair.go) and
  rejecting the retired daily `gate-budget-YYYY-MM-DD` pattern.
- **Open-item suppression and profile attachment:**
  1. Query open items matching `item_id = 'slow-check-<slug>'` or
     `item_id GLOB 'slow-check-<slug>-[0-9]*'`.
  2. If an open item already exists, **do not file another item**. Instead, overwrite the item's
     latest profile snapshot at `.tillr/profiles/<item_id>.json` (atomic write-and-rename) and
     append a `fixer.logs`-style update event so the assigned builder or whale reads the newest
     `gate.slowness-profile` data.
  3. If no open item exists (and any prior `slow-check-<slug>` already landed), file the next
     sequence (`slow-check-<slug>`, then `slow-check-<slug>-2`, etc.) with the slowness profile
     attached and criteria naming the top slow tests, redundant builds, and structural findings.
- **Non-blocking queue placement:** `slow-check-*` is registered in `IsGeneratedItem`
  ([`tools/tillr-drain/internal/triage/defect.go`](../../tools/tillr-drain/internal/triage/defect.go))
  so it bypasses document-block intake triage, and runs at ordinary priority without holding
  unrelated queue work.

---

### 5.3 Pre-gate budget as the pre-merge / post-merge dividing line (Owner ruling 2026-12-03)

Under the owner's 2026-12-03 ruling
([operating rulings §3.1](../reference/operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)),
a repository-configured load-invariant CPU-time **pre-gate budget** (`pre_gate_budget_ms` in
`config/tillr/gate-policy.json`) defines the dividing line between pre-merge and post-merge testing:

1. **Under the pre-gate budget → pre-merge gate:** Changed-package unit and integration checks
   whose measured CPU cost is within `pre_gate_budget_ms` run pre-merge before landing, catching
   deterministic unit regressions before they touch `main`.
2. **Explicitly `post-merge` suites:** Long cross-binary end-to-end suites (such as
   `tools/tillr/scenario`) are marked `post-merge` explicitly and run on trunk proof without being
   treated as budget violations.
3. **Over-budget unit/integration packages → post-merge + budget pressure:** Any unit/integration
   package whose CPU cost exceeds `pre_gate_budget_ms` (such as `tools/tillr-drain/drain` at 61.5m
   CPU today) runs post-merge **and** triggers automatic `TB-B5` budget-pressure maintenance:
   `tillr` attaches a `tillr-trace slow` profile, files/prioritizes one deduplicated
   `slow-check-<slug>` speed-up/split item, and may throttle ordinary work on that package until
   its CPU cost drops back under `pre_gate_budget_ms`.

---

## Open Questions

None — all open questions are settled in the [Decision Ledger](#decision-ledger) below.

---

## Decision Ledger

### Owner rulings in this document

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-TB1"></a>[`OQ-TB1`](#OQ-TB1) | **Owner ruling (Option A).** Keep `cpu_budget_ms` advisory at candidate gate (driving profiles and drift maintenance items), and restrict hard pre-merge refusals to 100% deterministic structural checks. | 2026-12-01, owner | [Section 2.1](#21-process-tree-cpu-time), [Section 5.1](#51-active-pre-merge-gate-pressure-candidate-diff-only) | Yes (`aed9e76b`, `78ff1b2e`) |
| <a id="OQ-TB2"></a>[`OQ-TB2`](#OQ-TB2) | **Owner ruling (Option A).** Default `require_parallel_tests` to `mode: "profile"` (reporting serial vs. parallel counts in the slowness profile) and let repos opt into `mode: "block"` per package once intra-package parallelism is enabled. | 2026-12-01, owner | [Section 2.2](#22-structural-proxies-100-load-invariant), [Section 3](#3-repo-configurable-test-budget-targets-in-gate-policyjson-d-tb2) | Yes (`aed9e76b`, `78ff1b2e`) |
| <a id="OQ-TB3"></a>[`OQ-TB3`](#OQ-TB3) | **Owner ruling (Option A).** Trigger drift maintenance filing on either `cpu_time_ms` exceeding `cpu_budget_ms` or sustained rolling `wall_ms` exceeding `wall_target_ms` (`window_runs=10`, `min_over_target_runs=3`), while keeping candidate gates strictly non-blocking on wall time. | 2026-12-01, owner | [Section 2.3](#23-handling-non-cpu-slow-waits-the-two-plane-split-d-tb1), [Section 5.2](#52-deduplicated-drift-maintenance-filing-d-tb6) | Yes (`aed9e76b`, `78ff1b2e`, `39b4acbd`) |
| <a id="OQ-TB4"></a>[`OQ-TB4`](#OQ-TB4) | **Owner ruling (Option A).** Auto-file one deduplicated `slow-check-<slug>` item in `tillr-drain` (non-blocking, ordinary rank, slowness profile attached) when `drift.file_maintenance_item` is `true` in `gate-policy.json`. | 2026-12-01, owner | [Section 5.2](#52-deduplicated-drift-maintenance-filing-d-tb6) | Yes (`aed9e76b`, `78ff1b2e`, `39b4acbd`, `57e4ecfe`) |

### Standing owner rulings rested on

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| `D-GR15` | Target budgets, watch for stalls, never let high host load fail valid work ([gate reference](../reference/gate.md#D-GR15)). | 2026-11-17 | [Section 1.2](#12-governing-rulings-and-landing-principles) | Yes |
| `D-GR38` | Keep ~40 s median fast-gate target with continuous performance monitoring ([gate reference](../reference/gate.md#D-GR38)). | 2026-11-21 | [Section 1.2](#12-governing-rulings-and-landing-principles) | Yes |
| `R-GTC5` | Kernel schedules runnable threads; never infer host load or wait for a quiet machine ([gate test capacity](../reference/gate-test-capacity.md#R-GTC5)). | 2026-11-24 | [Section 1.2](#12-governing-rulings-and-landing-principles) | Yes |
| `R-AW2` | Watch rules apply no automatic remedies ([watch alert workflow](../reference/tillr-watch-alert-workflow.md#R-AW2)). | 2026-11-21 | [Section 5.2](#52-deduplicated-drift-maintenance-filing-d-tb6) | Yes |

### Designer's decisions in this document

Every row below is **the designer's decision from a 2026-12-01 operator request, not an owner
ruling**, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TB1"></a>`D-TB1` | **Two-plane split (load-invariant active gate vs. asynchronous drift maintenance).** *(Designer's decision; owner may overturn.)* Candidate gates refuse only on load-invariant diff-scoped signals (never wall-clock time or `/proc` CPU fallback); existing-check drift and non-CPU waits are handled asynchronously without refusing innocent candidates. | 2026-12-01 | [Section 2.3](#23-handling-non-cpu-slow-waits-the-two-plane-split-d-tb1) | Yes (`aed9e76b`, `78ff1b2e`, `39b4acbd`, `57e4ecfe`, `4f32278e`) |
| <a id="D-TB2"></a>`D-TB2` | **Repo-configurable `test_budgets` block in `config/tillr/gate-policy.json`.** *(Designer's decision; owner may overturn.)* Repositories declare per-check `cpu_budget_ms` / `wall_target_ms`, structural rule modes, and drift windows in `gate-policy.json`; absent blocks leave targets disabled with no repo-specific defaults hardcoded in tillr. | 2026-12-01 | [Section 3](#3-repo-configurable-test-budget-targets-in-gate-policyjson-d-tb2) | Yes (`aed9e76b`, `78ff1b2e`) |
| <a id="D-TB3"></a>`D-TB3` | **Preserve CPU accounting in `gate.timing.jsonl` and `drain.fast-gate-timing`, and add cgroup v2 `cpu.stat` fallback.** *(Designer's decision; owner may overturn.)* Stop discarding `cpu_time_ms` and `cpu_source` between `VerdictCheck` and timing logs, and add delegated cgroup v2 `cpu.stat` between `perf_event_open` and `/proc`. | 2026-12-01 | [Section 4.1](#41-preserve-cpu-accounting-across-the-timing-pipeline-d-tb3) | Yes (`32e29dcf`) |
| <a id="D-TB4"></a>`D-TB4` | **Versioned `gate.slowness-profile.json` (`record_version: 1`) emitted by `tillr-gate`.** *(Designer's decision; owner may overturn.)* Emit top-N slow tests (including subtests), `pause`/`cont` parallelism counts, build/subprocess-build counts, CPU vs. wall utilization, and structural findings as a structured JSON sidecar. | 2026-12-01 | [Section 4.2](#42-per-gate-slowness-profile-from-tillr-gate-d-tb4) | Yes (`e9d5b5ba`) |
| <a id="D-TB5"></a>`D-TB5` | **`tillr-trace slow` CLI and `tillr-view` thin projection.** *(Designer's decision; owner may overturn.)* Add `tillr-trace slow [--runs N] [--check CHECK_ID] [--json] [run_id]` preserving read-only / no-index invariants, and back `tillr-view` slowness views directly on `tillr-trace slow --json`. | 2026-12-01 | [Section 4.3](#43-phase-level-tillr-trace-slow-cli-and-observatory-thin-view-d-tb5) | Yes (`34f2f6e7`) |
| <a id="D-TB6"></a>`D-TB6` | **Per-check deduplicated `slow-check-<slug>` maintenance items with attached profile.** *(Designer's decision; owner may overturn; auto-filing and dual CPU/wall triggers settled as Option A in [`OQ-TB3`](#OQ-TB3) and [`OQ-TB4`](#OQ-TB4).)* Replace retired daily `gate-budget-YYYY-MM-DD` items with one open item per drifting check, refreshing `.tillr/profiles/<item_id>.json` instead of duplicating items. | 2026-12-01 | [Section 5.2](#52-deduplicated-drift-maintenance-filing-d-tb6) | Yes (`39b4acbd`, `57e4ecfe`) |

---

## 6. Follow-Up Build Items

Companion plan [`load-invariant-test-budgets-and-slowness-profiling-plan.md`](./load-invariant-test-budgets-and-slowness-profiling-plan.md)
tracks the six build slices below (`tb-b1` through `tb-b6`). All six slices and the
[Section 5.3](#53-pre-gate-budget-as-the-pre-merge--post-merge-dividing-line-owner-ruling-2026-12-03)
`pre_gate_budget_ms` dividing line (`57e4ecfe`, `4f32278e`) are built on `main`.

| Slice | Title | Scope | Status / Waits on |
| :--- | :--- | :--- | :--- |
| `TB-B1` | Preserve CPU accounting in timing logs and add cgroup v2 `cpu.stat` source | Carry `cpu_time_ms`, `cpu_source`, `budget_ms`, and `over_budget_ms` into `GateCheckMeasurement` (`gate.timing.jsonl`) and `FastGateTimingPayload` (`drain.fast-gate-timing`) in [`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../tools/tillr-drain/internal/gatespans/gate_timing.go); add delegated cgroup v2 `cpu.stat` accounting between `perf_event_open` and `/proc` in [`tools/tillr-gate/cpu_linux.go`](../../tools/tillr-gate/cpu_linux.go), with unit tests. | Built (`32e29dcf`) |
| `TB-B2` | Emit machine-readable `gate.slowness-profile.json` from `tillr-gate` | Parse `pause`/`cont` events and subtest durations in [`tools/tillr-gate/shards/`](../../tools/tillr-gate/shards/) and [`tools/tillr-gate/goaffected/`](../../tools/tillr-gate/goaffected/), count subprocess `go build` invocations, and write `gate.slowness-profile.json` (`record_version: 1`) from [`tools/tillr-gate/run.go`](../../tools/tillr-gate/run.go) with tests covering Go, non-Go, and reused checks. | Built (`e9d5b5ba`) |
| `TB-B3` | Add `tillr-trace slow` CLI and wire `tillr-view` thin view | Implement `tillr-trace slow [--runs N] [--check CHECK_ID] [--json] [run_id]` in [`tools/tillr-trace/`](../../tools/tillr-trace/) joining `steps.jsonl`, `gate.timing.jsonl`, `gate.verdict.json`, `gate.slowness-profile.json`, and `proc-exec.jsonl` (read-only, no index, default `--runs 100`), and expose `/api/v1/runs/{id}/slow` in [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go) via `traceReader`. | Built (`34f2f6e7`) |
| `TB-B4` | Add `test_budgets` policy parsing and diff-scoped structural gate checks | Extend `ReadGatePolicy` in [`tools/tillr-drain/redcap/policy.go`](../../tools/tillr-drain/redcap/policy.go) and `cmdGateBudget` in [`tools/gate/gate_budget.go`](../../tools/gate/gate_budget.go) for `test_budgets`; extend [`tools/gate/elapsed_time.go`](../../tools/gate/elapsed_time.go) and gate checks with diff-scoped `forbid_explicit_sleep`, `forbid_redundant_builds`, and `require_parallel_tests` rules (advisory CPU budgets per [`OQ-TB1`](#OQ-TB1); `require_parallel_tests` defaulting to `profile` mode per [`OQ-TB2`](#OQ-TB2)). | Built (`aed9e76b`) |
| `TB-B5` | Implement deduplicated drift detection and `slow-check-<slug>` maintenance filing | Add rolling CPU and wall-clock drift evaluation ([`OQ-TB3`](#OQ-TB3)) in `tools/tillr-drain/`, profile attachment at `.tillr/profiles/<item_id>.json`, automatic `slow-check-*` deduplicated filing and `IsGeneratedItem` registration ([`OQ-TB4`](#OQ-TB4)), and update [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../tools/tillr-watch/rules/fast-gate-slow.toml) guidance to reference `tillr-trace slow --json`. | Built (`39b4acbd`, `57e4ecfe`) |
| `TB-B6` | Measure repository baseline and configure initial `test_budgets` targets | Measure per-check `cpu_time_ms`, `cpu_source`, and structural counts across this repository's checks after `TB-B2` lands, and populate initial `test_budgets` targets in [`config/tillr/gate-policy.json`](../../config/tillr/gate-policy.json). | Built (`78ff1b2e`) |
