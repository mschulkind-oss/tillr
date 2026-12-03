---
title: "Load-invariant test-budget targets and machine-readable slowness profiling"
status: accepted
stage: CURRENT
verified: 2026-12-03
verified_commit: 7c80739fe501cc5e85b9d01d81ed4703a37d14d3
covers:
  - config/tillr/gate-policy.json
  - tools/tillr/testbudgets/policy.go
  - tools/gate/gate_budget.go
  - tools/gate/elapsed_time.go
  - tools/tillr-gate/cpu_linux.go
  - tools/tillr-gate/policy.go
  - tools/tillr-gate/profile.go
  - tools/tillr-gate/checks.go
  - tools/tillr-gate/registry.go
  - tools/tillr-gate/run.go
  - tools/tillr-gate/main.go
  - tools/tillr-gate/internal/profile/profile.go
  - tools/tillr-gate/shards/profile.go
  - tools/tillr-gate/shards/runner.go
  - tools/tillr-gate/shards/cli.go
  - tools/tillr-gate/shards/cached.go
  - tools/tillr-gate/shards/edges.go
  - tools/tillr-gate/goaffected/select.go
  - tools/tillr-gate/goaffected/runner.go
  - tools/tillr-gate/goaffected/cli.go
  - tools/tillr-gate/goaffected/discovery.go
  - tools/tillr-drain/redcap/policy.go
  - tools/tillr-drain/internal/drainmodel/constants.go
  - tools/tillr-drain/internal/triage/defect.go
  - tools/tillr-drain/internal/gatespans/gate_timing.go
  - tools/tillr-drain/internal/gatespans/slow_check_drift.go
  - tools/tillr-drain/drain/plan.go
  - tools/tillr-trace/slow.go
  - tools/tillr-trace/main.go
  - tools/tillr-trace/render.go
  - tools/tillr-view/serve.go
  - tools/tillr-view/serveread.go
  - tools/tillr-watch/rules/fast-gate-slow.toml
tags:
  - tillr
  - gate
  - trace
  - drain
  - budgets
  - profiling
  - observability
  - reference
summary: "How tillr enforces repo-configurable load-invariant test budgets in gate-policy.json, separates diff-scoped structural pre-merge gate pressure from asynchronous slow-check drift maintenance and pre_gate_budget_ms post-merge deferral, emits versioned gate.slowness-profile.json sidecars, and serves phase- and check-level slowness reports via tillr-trace slow and Observatory."
vantage:
  status-chip: true
---

# Load-invariant test-budget targets and machine-readable slowness profiling

**Status:** Verified 2026-12-03 against `7c80739fe501cc5e85b9d01d81ed4703a37d14d3`. Owner rulings [`OQ-TB1`](#OQ-TB1) through [`OQ-TB4`](#OQ-TB4) and the 2026-12-03 `pre_gate_budget_ms` ruling, together with designer decisions [`D-TB1`](#D-TB1) through [`D-TB6`](#D-TB6) (open to owner overturn), are preserved in [Why it's this way](#7-why-its-this-way).

Tillr keeps test suites fast on a busy multi-lane host by separating two planes over one machine-readable profiling pipeline: **active pre-merge gate pressure** refuses a candidate only on 100% deterministic, diff-scoped structural violations, while **asynchronous drift maintenance** tracks kernel process-tree CPU time and rolling wall time across completed runs and files one deduplicated `slow-check-<slug>` maintenance item with an attached slowness profile whenever a check or package drifts over its repository-declared target. Both planes consume `gate.slowness-profile.json` emitted by `tillr-gate`, summarized on demand by `tillr-trace slow`, and projected by Observatory without duplicating aggregation logic.

| Component | Lives in |
| :--- | :--- |
| `test_budgets` policy parser, defaults, and `"*"` resolution | `tools/tillr/testbudgets/policy.go` (`Policy`, `ReadRepo`, `ParseGatePolicyBytes`, `ResolveCheck`, `IsPostMergePackage`, `PackageExceedsPreGateBudget`) |
| Drain gate-policy integration and admission validation | `tools/tillr-drain/redcap/policy.go` (`ReadGatePolicy`), `tools/gate/gate_budget.go` (`cmdGateBudget`) |
| Diff-scoped structural AST checks | `tools/gate/elapsed_time.go` (`forbid_explicit_sleep`, `forbid_redundant_builds`, `require_parallel_tests`) |
| Kernel CPU accounting (`perf_event_open`, cgroup v2 `cpu.stat`, `/proc` fallback) | `tools/tillr-gate/cpu_linux.go` (`startAccountedCommand`, `openTaskClock`, `openCgroupV2`) |
| Pre-gate budget deferral (`pre_gate_budget_ms` and `post_merge_packages`) | `tools/tillr-gate/goaffected/select.go` (`resolveDeferredPackages`, `DeferredOverBudget`), `tools/tillr-gate/policy.go` (`checkExceedsPreGateBudget`), `tools/tillr-gate/checks.go`, `tools/tillr-gate/registry.go` |
| Per-check and per-gate slowness profiling | `tools/tillr-gate/internal/profile/profile.go`, `tools/tillr-gate/shards/profile.go`, `tools/tillr-gate/goaffected/runner.go`, `tools/tillr-gate/profile.go` (`SlownessProfile`, `BuildSlownessProfile`) |
| Timing log CPU propagation and rolling drift / over-budget maintenance filing | `tools/tillr-drain/internal/gatespans/gate_timing.go` (`RecordGateTiming`, `GateCheckMeasurement`, `FastGateTimingPayload`), `tools/tillr-drain/internal/gatespans/slow_check_drift.go` (`EvaluateSlowCheckDrift`, `evaluateOverBudgetPackages`, `SlowCheckBaseID`) |
| `slow-check-*` generated-item identity and over-budget package throttling | `tools/tillr-drain/internal/drainmodel/constants.go` (`SlowCheckPrefix`, `IsSlowCheckItem`, `ReasonOverBudgetThrottle`), `tools/tillr-drain/internal/triage/defect.go` (`IsGeneratedItem`), `tools/tillr-drain/drain/plan.go` |
| Phase- and check-level slowness CLI and Observatory endpoint | `tools/tillr-trace/slow.go` (`qSlowRun`, `qSlowAggregate`, `SlowRunReport`, `SlowAggregateReport`), `tools/tillr-trace/render.go`, `tools/tillr-view/serve.go` (`slowPayload`), `tools/tillr-view/serveread.go` (`traceReader`) |
| Observational slow-gate watch rules | `tools/tillr-watch/rules/fast-gate-slow.toml` (`fast-gate-run-slow`, `fast-gate-median-slow`) |

**Reads with:** [Gate](./gate.md) (gate tiers, `gate.timing.jsonl`, and `D-GR15` / `D-GR38`), [Gate test capacity](./gate-test-capacity.md) (kernel scheduling and `R-GTC4` / `R-GTC5`), [Operating rulings](./operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable) (the `pre_gate_budget_ms` dividing line), [Watch alert workflow](./tillr-watch-alert-workflow.md) (`R-AW2`), [Landing principles](../design/landing-principles.md) (Principles 1, 3, 9, and 14), and [Fast-gate runtime](../design/fast-gate-runtime.md) (runqueue-wait measurements).

**Terms:**

- **Load-invariant measurement:** a metric of candidate or check cost whose value does not rise merely because unrelated processes compete for host CPU runqueues (kernel process-tree CPU time or static AST counts), as distinct from wall-clock elapsed time.
- **Active gate pressure:** synchronous, deterministic pre-merge refusal on a candidate's own diff using only load-invariant structural signals.
- **Drift maintenance filing:** asynchronous, deduplicated item filing by `tillr-drain` when an existing check or package drifts over its repository-declared target, without refusing innocent candidates.
- **Non-CPU wait:** wall-clock time a test spends blocked off-CPU (explicit sleeps, lock contention, disk or network I/O, child waits) that does not advance process-tree CPU counters.
- **Pre-gate budget (`pre_gate_budget_ms`):** repository-declared load-invariant CPU-time ceiling dividing pre-merge checks from post-merge checks and budget-pressure maintenance.

---

## 1. Two-plane architecture and measurement invariants

Host CPU contention inflates wall-clock check duration without any candidate defect. Tillr enforces a strict two-plane split ([`D-TB1`](#D-TB1)):

- **Plane 1 — Active pre-merge gate pressure (candidate-scoped, blocking):** Refuses a candidate only on deterministic diff-scoped AST violations in `mode: "block"`: explicit sleeps, redundant `go build` subprocesses, and unannotated serial tests in packages opted into `require_parallel_tests`. Neither `cpu_budget_ms` nor `wall_target_ms` ever fails a candidate gate ([`OQ-TB1`](#OQ-TB1), [`D-GR15`](./gate.md#D-GR15), [`R-GTC5`](./gate-test-capacity.md#R-GTC5)).
- **Plane 2 — Asynchronous drift maintenance (check- and package-scoped, non-blocking):** Evaluates kernel-backed `cpu_time_ms` and rolling `wall_ms` across recent completed runs in `tillr-drain`. Over-target checks and over-`pre_gate_budget_ms` packages file or refresh one deduplicated `slow-check-<slug>` maintenance item with the latest slowness profile attached ([`OQ-TB3`](#OQ-TB3), [`OQ-TB4`](#OQ-TB4)).

### Kernel CPU accounting hierarchy

On Linux, `startAccountedCommand` (`tools/tillr-gate/cpu_linux.go`) measures process-tree CPU time using the first available source in order:

1. **`perf_event_open` (`PERF_COUNT_SW_TASK_CLOCK` with `inherit` and `enable_on_exec`):** reports `cpu_source: "kernel task-clock counter"`. Counts on-CPU nanoseconds across all descendants while excluding runqueue wait.
2. **Delegated cgroup v2 `cpu.stat` (`usage_usec`):** `openCgroupV2` creates a temporary sub-cgroup under the process's delegated cgroup v2 path and attaches the check process, reporting `cpu_source: "cgroup v2 cpu.stat"`. Retains load-invariant kernel CPU accounting in unprivileged containers without `CAP_PERFMON`.
3. **`/proc` fallback:** periodic `/proc/<pid>/stat` and `schedstat` polling when both kernel sources are unavailable. Because polling misses short-lived descendants and quantizes ticks, `/proc` and `"unavailable"` measurements are strictly advisory and are excluded from `cpu_budget_ms` drift evaluation.

Because `go test -json` reports per-test wall-clock `Elapsed` seconds rather than per-test CPU time, budget comparisons against `cpu_budget_ms` operate at check and shard granularity where kernel CPU accounting exists, while per-test ranking in `top_tests` uses `go test -json` elapsed times to surface outliers inside a check.

> [!WARNING]
> Do not add a `cpu_block_multiplier` or wall-clock refusal to candidate gating. `testbudgets.ParseRaw` explicitly rejects `cpu_block_multiplier`, and candidate gates must never read `/proc/loadavg` or wait for a quiet host ([`OQ-TB1`](#OQ-TB1), [`R-GTC5`](./gate-test-capacity.md#R-GTC5)).

---

## 2. Repository policy (`test_budgets` in `gate-policy.json`)

Repositories declare test-budget targets in `config/tillr/gate-policy.json` under the optional `"test_budgets"` object ([`D-TB2`](#D-TB2)). When `"test_budgets"` is absent, `testbudgets.DefaultAbsent()` leaves structural rules in `"off"` mode and drift filing disabled, preserving backward compatibility for repositories without targets.

- **Parsing and strict validation:** `testbudgets.ParseGatePolicyBytes` (`tools/tillr/testbudgets/policy.go`) is shared by `ReadGatePolicy` (`tools/tillr-drain/redcap/policy.go`), `tools/tillr-gate`, and `cmdGateBudget` (`tools/gate/gate_budget.go`). It rejects explicit `null` values, non-positive `_ms` durations, invalid `mode` values (outside `"off"`, `"profile"`, `"block"`), `min_over_target_runs > window_runs`, and any `cpu_block_multiplier` key.
- **Check-ID alignment and `"*"` fallback:** `cmdGateBudget` verifies that every key in `test_budgets.checks` other than `"*"` matches a declared check ID under `tools/gate/checks/`, failing admission on typos. `Policy.ResolveCheck` applies exact check-ID entries over `"*"` field by field.
- **One writer:** `config/tillr/gate-policy.json` is version-controlled repository policy edited through normal commits; neither `tillr-gate` nor `tillr-drain` ever writes to it.

### Pre-gate budget dividing line (`pre_gate_budget_ms`)

`pre_gate_budget_ms` and `post_merge_packages` (accepted inside `test_budgets` or at the top level of `gate-policy.json`, with `test_budgets` taking precedence when both are present) divide pre-merge and post-merge testing ([Operating rulings §3.1](./operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)):

1. **Within `pre_gate_budget_ms`:** Changed-package unit and integration checks whose CPU budget is at or below `pre_gate_budget_ms` run pre-merge before landing.
2. **Explicit `post_merge_packages`:** Cross-binary end-to-end suites listed in `post_merge_packages` run post-merge on trunk proof without triggering budget-pressure maintenance.
3. **Over `pre_gate_budget_ms`:** `resolveDeferredPackages` (`tools/tillr-gate/goaffected/select.go`) defers over-budget Go packages into `DeferredOverBudget` (falling back to `DeferredProofPackages` when `pre_gate_budget_ms` is absent), and `checkExceedsPreGateBudget` (`tools/tillr-gate/policy.go`, called from `checks.go` and `registry.go`) excludes over-budget `lane_gate_selects` checks from fast pre-merge gating. Those packages and checks run post-merge and trigger automatic `slow-check-*` budget-pressure maintenance ([Section 5](#5-asynchronous-drift-maintenance-and-over-budget-throttling)).

---

## 3. Machine-readable slowness profiling

### 3.1 Timing pipeline CPU propagation

`RecordGateTiming` (`tools/tillr-drain/internal/gatespans/gate_timing.go`) carries CPU and budget fields from `VerdictCheck` into both run-local and store-level timing records ([`D-TB3`](#D-TB3)):

- **`gate.timing.jsonl` (`GateCheckMeasurement`):** records `cpu_time_ms`, `cpu_source`, `budget_ms`, and `over_budget_ms` for `ran` checks alongside `execution` and `wall_ms`, without altering `reused` or `not-run` semantics.
- **`drain.fast-gate-timing` (`FastGateTimingPayload`):** records `total_cpu_ms`, `slowest_cpu_check`, and `slowest_cpu_ms` across executed checks with deterministic lexicographic tie-breaking by check ID.

### 3.2 Per-gate slowness profile (`gate.slowness-profile.json`)

On every gate run, `tillr-gate` builds a versioned `SlownessProfile` (`record_version: 1`, `kind: "gate.slowness-profile"`, `BuildSlownessProfile` in `tools/tillr-gate/profile.go`) and writes `gate.slowness-profile.json` atomically (temp file and rename) alongside `gate.verdict.json`, honoring `--profile-out` and `TILLR_GATE_PROFILE_OUT` ([`D-TB4`](#D-TB4)).

Each `checks[]` entry carries `check_id`, `execution`, `result`, `wall_ms`, `cpu_time_ms`, `cpu_source`, `cpu_utilization_ratio`, `budget` (`cpu_budget_ms`, `wall_target_ms`, `over_cpu_budget_ms`, `over_wall_target_ms`), `top_tests`, `parallelism`, `builds`, and `structural_findings`:

- **Multi-shard CPU utilization:** Because sharded checks run parallel processes, `cpu_time_ms` can legitimately exceed `wall_ms`. The profile reports `cpu_utilization_ratio` (`cpu_time_ms / wall_ms`, rounded to four decimals and omitted when `wall_ms == 0`) rather than a whole-check `wall_ms - cpu_time_ms`.
- **Subtests, `pause`/`cont`, and build counts:** `tools/tillr-gate/shards/profile.go` and `tools/tillr-gate/goaffected/runner.go` parse `pause` and `cont` actions from `go test -json` (`parallel: true`, `pause_events_seen`), retain subtests (`TestA/sub`) in `top_tests` while keeping `tools/go-test-durations.json` top-level only so shard assignment stays unchanged, and collect `builds` counts (`go_build_invocations`, `cached_packages`, `uncached_packages`, `test_subprocess_builds`).
- **Cache-fingerprint exclusion:** Profile sidecar output env vars (`TILLR_GATE_PROFILE_OUT` and the internal per-check profile env var) are excluded from cache fingerprints in `tools/tillr-gate/shards/edges.go` and `tools/tillr-gate/goaffected/discovery.go` so temp output paths never invalidate test caches.
- **Non-Go, reused, and write-failure behavior:** Non-Go, `reused`, and `not-run` checks emit valid entries with empty `top_tests`, `builds.test_subprocess_builds`, and `structural_findings` arrays. A profile write error logs a warning to stderr and never turns a passing verdict red.

### 3.3 `tillr-trace slow` CLI and Observatory thin view

`tillr-trace slow [--runs N] [--check CHECK_ID] [--json] [run_id]` (`tools/tillr-trace/slow.go`, `main.go`, `render.go`) preserves all read-only `tillr-trace` invariants: SQLite opens with `mode=ro` and `PRAGMA query_only = ON`, builds a transient in-memory corpus with zero disk writes or persistent indexes, formats compact JSON with HTML escaping disabled when `--json` is passed (or a plain-text table otherwise), and records missing or corrupt sidecars under `unreadable` instead of aborting ([`D-TB5`](#D-TB5)).

- **Single-run mode (`<run_id>` -> `SlowRunReport`):** Joins `steps.jsonl`, `gate.timing.jsonl`, `gate.verdict.json`, `gate.slowness-profile.json`, and `proc-exec.jsonl` into ordered `phases` (`phase`, `wall_ms`, `share_pct`, `exit_code`, plus `unaccounted_ms`), `gate_checks`, `proc_summary`, and ranked `bottlenecks` (`kind` in `"phase"`, `"check"`, `"test"`, `"redundant_build"`, `"explicit_sleep"`, `"serial_tests"`).
- **Aggregate mode (no `<run_id>` -> `SlowAggregateReport`):** Across the last `N` runs (default `100`, `--runs 0` unbounded, optionally filtered by `--check`), computes rolling p50/p95 `wall_ms` per drain phase, rolling p50/p95 `cpu_time_ms` and `wall_ms` per gate check, budget-overrun counts, top recurring slow tests, and aggregate structural counts.
- **Observatory thin view:** `GET /api/v1/runs/{id}/slow` (`slowPayload` in `tools/tillr-view/serve.go`) delegates directly to `traceReader` (`tools/tillr-view/serveread.go`), invoking `tillr-trace slow` without duplicating timing aggregation inside `tillr-view`.

---

## 4. Diff-scoped structural gate checks

`tools/gate/elapsed_time.go` enforces three deterministic AST rules configured under `test_budgets.structural` (`"off"`, `"profile"`, or `"block"`):

1. **`forbid_explicit_sleep`:** flags `time.Sleep` and bare `<-time.After(...)` waits in tests, honoring declared exceptions in `allowlist_file` (`tools/gate-timing-declarations.json`).
2. **`forbid_redundant_builds`:** flags `exec.Command("go", "build", ...)` and `go test -c` invocations outside a shared `TestMain` or `sync.Once` helper beyond `max_builds_per_package`, honoring `allowlist_file`.
3. **`require_parallel_tests`:** flags test functions missing `t.Parallel()`, defaulting to `mode: "profile"` when `test_budgets` is present ([`OQ-TB2`](#OQ-TB2)). Supports an optional `packages` repo-relative prefix filter for per-package opt-in to `mode: "block"` and an inline `// tillr:serial <reason>` comment opt-out (`opt_out_marker`).

All three rules inspect **only added or modified test functions and newly added test files** in the candidate's diff against `base_sha`, so pre-existing debt in untouched tests never convicts an unrelated candidate. In `mode: "block"`, refusals print the rule ID, file path, test symbol, offending construct, and remediation or declaration instructions.

---

## 5. Asynchronous drift maintenance and over-budget throttling

After `RecordGateTiming` publishes `drain.fast-gate-timing`, `tillr-drain` invokes `EvaluateSlowCheckDrift` (`tools/tillr-drain/internal/gatespans/slow_check_drift.go`) when `test_budgets.drift.file_maintenance_item` is `true` ([`D-TB6`](#D-TB6), [`OQ-TB4`](#OQ-TB4)). Drift evaluation lives strictly in `tillr-drain`, never in `tillr-watch` ([`R-AW2`](./tillr-watch-alert-workflow.md#R-AW2)).

- **Window and source eligibility ([`OQ-TB3`](#OQ-TB3)):** Only completed observations with `execution == "ran"` enter the rolling `window_runs` window (`reused` and `not-run` are excluded). `cpu_budget_ms` and `pre_gate_budget_ms` comparisons apply only when `cpu_source` is kernel-backed (`"kernel task-clock counter"` or `"cgroup v2 cpu.stat"`), never `/proc` fallback or `"unavailable"`. Sustained `wall_target_ms` comparisons apply across all executed runs.
- **Per-check and per-package deduplication:** Maintenance items use prefix `slow-check-` (`SlowCheckPrefix`, base ID `SlowCheckBaseID(checkID)` -> `slow-check-<slug>`), registered in `IsGeneratedItem` (`tools/tillr-drain/internal/triage/defect.go`) so they bypass document-block intake triage. When an open item matching `slow-check-<slug>` or `slow-check-<slug>-[0-9]*` already exists, `tillr-drain` refreshes `.tillr/profiles/<item_id>.json` atomically and appends an update event without filing a duplicate. Otherwise it files the next sequence (`slow-check-<slug>`, `slow-check-<slug>-2`, ...) at ordinary non-blocking rank with criterion `reduce-check-slowness` naming top slow tests, redundant builds, and structural findings.
- **Over-budget package pressure and throttling:** When `pre_gate_budget_ms` is set, `evaluateOverBudgetPackages` files or refreshes prioritized `slow-check-<slug>` items for non-`post_merge_packages` packages whose measured CPU time exceeds `pre_gate_budget_ms`. When `drift.throttle_over_budget_packages` is `true`, `planner` (`tools/tillr-drain/drain/plan.go`) holds ordinary non-express, non-generated items overlapping an open `slow-check-*` item's paths on `ReasonOverBudgetThrottle` (`over-budget-throttle`) until the package drops back under budget.
- **Watch rules:** `fast-gate-run-slow` and `fast-gate-median-slow` in `tools/tillr-watch/rules/fast-gate-slow.toml` remain observational warnings whose `check` guidance points receivers to `tillr-trace slow --json`.

---

## 6. Current values

Verified at `7c80739fe501cc5e85b9d01d81ed4703a37d14d3`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Policy file | `config/tillr/gate-policy.json` (`test_budgets` block) | `tools/tillr/testbudgets/policy.go` (`ReadRepo`) |
| Repo `pre_gate_budget_ms` | `120000` (2 minutes CPU) | `config/tillr/gate-policy.json` |
| Repo `post_merge_packages` | `["github.com/mschulkind-oss/tillr/scenario"]` | `config/tillr/gate-policy.json` |
| `top_slowest_tests` default / clamp | `10` (`1..100`) | `tools/tillr/testbudgets/policy.go` (`DefaultAbsent`, `ParseRaw`) |
| Default structural allowlist | `tools/gate-timing-declarations.json` | `tools/tillr/testbudgets/policy.go` (`DefaultAllowlistFile`) |
| Default `require_parallel_tests` mode (when `test_budgets` present) / marker | `"profile"` / `"tillr:serial"` | `tools/tillr/testbudgets/policy.go` (`defaultPresent`) |
| Repo structural modes | `forbid_explicit_sleep: "block"`, `forbid_redundant_builds: "block"` (`max_builds_per_package: 1`), `require_parallel_tests: "profile"` | `config/tillr/gate-policy.json` |
| Drift defaults / repo settings | `file_maintenance_item: false` (repo: `true`), `window_runs: 10`, `min_over_target_runs: 3`, `throttle_over_budget_packages: false` (repo: `true`) | `tools/tillr/testbudgets/policy.go`, `config/tillr/gate-policy.json` |
| Slowness profile schema / file / flag / env | `record_version: 1`, `kind: "gate.slowness-profile"`, `gate.slowness-profile.json`, `--profile-out`, `TILLR_GATE_PROFILE_OUT` | `tools/tillr-gate/profile.go`, `tools/tillr-gate/main.go` |
| Kernel-backed `cpu_source` values | `"kernel task-clock counter"`, `"cgroup v2 cpu.stat"` | `tools/tillr-gate/cpu_linux.go`, `tools/tillr-drain/internal/gatespans/slow_check_drift.go` |
| Drift item prefix / criterion / profile path | `slow-check-` (`SlowCheckPrefix`), `reduce-check-slowness` (`SlowCheckCriterion`), `.tillr/profiles/<item_id>.json` | `tools/tillr-drain/internal/drainmodel/constants.go`, `tools/tillr-drain/internal/gatespans/slow_check_drift.go` |
| Over-budget package throttle hold reason | `"over-budget-throttle"` (`ReasonOverBudgetThrottle`) | `tools/tillr-drain/internal/drainmodel/constants.go` |
| Slowness CLI and default window | `tillr-trace slow [--runs N] [--check CHECK_ID] [--json] [run_id]` (default `--runs 100`, `0` unbounded) | `tools/tillr-trace/main.go`, `tools/tillr-trace/slow.go` |
| Observatory slowness endpoint | `GET /api/v1/runs/{id}/slow` | `tools/tillr-view/serve.go` (`slowPayload`) |

---

## 7. Why it's this way

[`OQ-TB1`](#OQ-TB1) through [`OQ-TB4`](#OQ-TB4) record the owner's dated rulings (alongside standing rulings [`D-GR15`](./gate.md#D-GR15), [`R-GTC5`](./gate-test-capacity.md#R-GTC5), [`R-AW2`](./tillr-watch-alert-workflow.md#R-AW2), and the 2026-12-03 `pre_gate_budget_ms` ruling in [Operating rulings §3.1](./operating-rulings.md#31-pre-gate-budget-dividing-line-and-flake-only-auto-disable)); [`D-TB1`](#D-TB1) through [`D-TB6`](#D-TB6) are designer decisions from the 2026-12-01 operator request that the owner may overturn.

| ID | Ruling / rationale | Date |
| :--- | :--- | :--- |
| <a id="OQ-TB1"></a>[`OQ-TB1`](#OQ-TB1) | **Owner ruling (Option A):** Keep `cpu_budget_ms` strictly advisory at candidate gate (driving profiles and drift maintenance items), and restrict hard pre-merge refusals to 100% deterministic structural checks; reject `cpu_block_multiplier`. | 2026-12-01, owner |
| <a id="OQ-TB2"></a>[`OQ-TB2`](#OQ-TB2) | **Owner ruling (Option A):** Default `require_parallel_tests` to `mode: "profile"` (reporting serial vs. parallel counts in the slowness profile) and let repositories opt into `mode: "block"` per package with `// tillr:serial` opt-outs once intra-package parallelism is enabled. | 2026-12-01, owner |
| <a id="OQ-TB3"></a>[`OQ-TB3`](#OQ-TB3) | **Owner ruling (Option A):** Trigger drift maintenance filing on either kernel-backed `cpu_time_ms` exceeding `cpu_budget_ms` or sustained rolling `wall_ms` exceeding `wall_target_ms`, while keeping candidate gates strictly non-blocking on wall time. | 2026-12-01, owner |
| <a id="OQ-TB4"></a>[`OQ-TB4`](#OQ-TB4) | **Owner ruling (Option A):** Auto-file one deduplicated `slow-check-<slug>` maintenance item in `tillr-drain` (non-blocking, ordinary rank, slowness profile attached) when `drift.file_maintenance_item` is `true` in `gate-policy.json`. | 2026-12-01, owner |
| <a id="D-TB1"></a>`D-TB1` | **Designer's decision (owner may overturn):** Enforce the two-plane split: load-invariant diff-scoped structural rules block candidates; check-level CPU and non-CPU wall drift is handled asynchronously so host contention or pre-existing debt never convicts an innocent candidate. | 2026-12-01, designer |
| <a id="D-TB2"></a>`D-TB2` | **Designer's decision (owner may overturn):** Declare all test-budget targets in version-controlled `config/tillr/gate-policy.json` (`test_budgets`), with absent blocks leaving targets disabled and zero repo-specific defaults hardcoded in tillr. | 2026-12-01, designer |
| <a id="D-TB3"></a>`D-TB3` | **Designer's decision (owner may overturn):** Propagate `cpu_time_ms`, `cpu_source`, `budget_ms`, and `over_budget_ms` into `gate.timing.jsonl` and `drain.fast-gate-timing`, and add delegated cgroup v2 `cpu.stat` between `perf_event_open` and `/proc`. | 2026-12-01, designer |
| <a id="D-TB4"></a>`D-TB4` | **Designer's decision (owner may overturn):** Emit `gate.slowness-profile.json` (`record_version: 1`) from `tillr-gate` with subtest `top_tests`, `pause`/`cont` parallelism counts, build/subprocess-build counts, `cpu_utilization_ratio`, and structural findings, treating write failures as non-fatal warnings. | 2026-12-01, designer |
| <a id="D-TB5"></a>`D-TB5` | **Designer's decision (owner may overturn):** Expose `tillr-trace slow` as a read-only, index-free CLI over run artifacts and back `tillr-view`'s `/api/v1/runs/{id}/slow` endpoint directly on it so timing aggregation exists in one place. | 2026-12-01, designer |
| <a id="D-TB6"></a>`D-TB6` | **Designer's decision (owner may overturn; auto-filing and dual triggers settled in [`OQ-TB3`](#OQ-TB3) and [`OQ-TB4`](#OQ-TB4)):** Replace retired daily `gate-budget-YYYY-MM-DD` items with one open `slow-check-<slug>` item per drifting check or over-budget package, refreshing `.tillr/profiles/<item_id>.json` instead of duplicating items. | 2026-12-01, designer |
