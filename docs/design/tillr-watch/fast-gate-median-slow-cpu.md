---
title: "Key fast-gate-median-slow on rolling 20-run accounted CPU time"
author: "Agent"
date: 2026-12-25
status: accepted
stage: DECIDED
stage-since: 2026-12-25
tags: [tillr, watch, drain, gate, cpu, performance, alert, design]
summary: "Proposed, not built: emit median20_cpu_ms on drain.fast-gate-timing from the last 20 CPU-measured runs (omitting it on any run without accounted CPU and never substituting wall time), and switch fast-gate-median-slow to compare event.median20_cpu_ms against threshold.median20_cpu_ms (90000 ms) with actionable CPU profiling guidance."
next: "Build D-TW-FGMS1 through D-TW-FGMS3 in one commit across tools/tillr-drain/internal/gatespans/gate_timing.go, tools/tillr-watch/rules/fast-gate-slow.toml, their tests, and just pack-sync; the owner may review and overturn any of them."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW43
  - ../tillr-watch.md#D-TW73
  - ./declared-rule-thresholds.md#D-TW-DRT4
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#R-TW-DR2
  - ../../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription
  - ../../reference/operating-rulings.md#32-load-invariant-test-budgets-and-machine-readable-profiling
  - ../../reference/gate.md#D-GR38
  - ../../reference/fast-gate-runtime.md#D-FGS1
related:
  - ../../../tools/tillr-drain/internal/gatespans/gate_timing.go
  - ../../../tools/tillr-watch/rules/fast-gate-slow.toml
  - ../../../config/tillr/gate-policy.json
  - ../../reference/load-invariant-test-budgets-and-slowness-profiling.md
vantage:
  status-chip: true
---

# Key `fast-gate-median-slow` on rolling 20-run accounted CPU time

**Status:** 2026-12-25, verified at `84b5e68c708e`. Nothing specified in [`D-TW-FGMS1`](#D-TW-FGMS1)
through [`D-TW-FGMS3`](#D-TW-FGMS3) is built yet: `rg -n 'median20_cpu_ms|Median20CPUMS' tools/ config/`
returns nothing at `84b5e68c708e`, and [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../../tools/tillr-watch/rules/fast-gate-slow.toml)
still compares `event.median20_wall_ms > threshold.median20_wall_ms` (`90000`). Per owner ruling
[`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1),
and [`D-TW-DR2`](./decision-record-files.md#D-TW-DR2), this standalone record amends
[`D-TW43`](../tillr-watch.md#D-TW43) and [`D-TW-DRT4`](./declared-rule-thresholds.md#D-TW-DRT4)
(item 2) backward-only without editing [`../tillr-watch.md`](../tillr-watch.md) or any existing
file under `docs/design/tillr-watch/`.

> **In short.** `fast-gate-median-slow` currently fires when the 20-run rolling wall-clock median
> (`median20_wall_ms`) exceeds `90000` ms, which can repeatedly wake responders for host CPU
> contention rather than a slower check. This record specifies, and does not yet build,
> `median20_cpu_ms` on `drain.fast-gate-timing` computed strictly from the 20 most recent runs that
> carry accounted `total_cpu_ms`, omitting `median20_cpu_ms` whenever the current run lacks
> accounted CPU or fewer than 20 CPU-measured runs exist (never substituting wall time or zero),
> and switches `fast-gate-median-slow` to `event.median20_cpu_ms > threshold.median20_cpu_ms` at
> the unchanged `90000` ms limit with CPU-focused investigation guidance.

**Why it matters.** Standing owner ruling
[Operating rulings §0.3](../../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription)
(settled 2026-12-09, updated 2026-12-10) directs tillr to *"Measure and report gate speed strictly
in load-invariant CPU time"* while erring toward 2x–10x host CPU oversubscription. Under
[`D-TW73`](../tillr-watch.md#D-TW73), no rule may fire routinely on expected host load. On
2026-12-05 (`a71097ff`), the companion per-run rule `fast-gate-run-slow` moved from `wall_ms` to
`total_cpu_ms > 120000` (`3` consecutive runs in `1h`), leaving `fast-gate-median-slow` as the last
wall-time slow-gate watch rule. On 2026-12-22, an operator request noted that
`fast-gate-median-slow` still compared `median20_wall_ms` to `90000` (with alert
`alrt-9173cfe401d37bfd2b089f386eb93421` last reporting `112556` ms) and can repeatedly wake the
operator for host contention rather than a slower check, while explicitly noting that the most
recent 20 trace runs had no gate artifacts so no fresh wall/CPU conclusion was warranted for that
episode.

**The shape.** `AppendFastGateTiming` computes `median20_cpu_ms` alongside `median20_wall_ms` in
[`gate_timing.go`](../../../tools/tillr-drain/internal/gatespans/gate_timing.go) ([§2](#2-producer-contract-median20_cpu_ms-and-missing-measurement-behavior-d-tw-fgms1)),
and `fast-gate-median-slow` switches its threshold, `match`, `clear_when`, and guidance to
`median20_cpu_ms` ([§3](#3-rule-contract-fast-gate-median-slow-on-accounted-cpu-d-tw-fgms2)) while
preserving `fast-gate-run-slow` and slow-check drift maintenance unchanged
([§4](#4-build-scope-preserved-surfaces-and-verification-d-tw-fgms3)).

**Needs your ruling:** None. Standing owner rulings
([Operating rulings §0.3](../../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription),
[§3.2](../../reference/operating-rulings.md#32-load-invariant-test-budgets-and-machine-readable-profiling),
[`R-TW-DR1`](./decision-record-files.md#R-TW-DR1),
[`R-TW-DR2`](./decision-record-files.md#R-TW-DR2),
[`D-TW73`](../tillr-watch.md#D-TW73), and [`D-GR38`](../../reference/gate.md#D-GR38)) settle the
load-invariant CPU basis and the prohibition on wall-time fallbacks. [`D-TW-FGMS1`](#D-TW-FGMS1)
through [`D-TW-FGMS3`](#D-TW-FGMS3) are designer decisions on the 2026-12-22 operator request, not
owner rulings, and the owner may overturn any of them.

---

## 1. Ground truth on `84b5e68c708e` and why standing rulings decide the basis

1. **`drain.fast-gate-timing` is an event kind, not a watch projection.**
   `storelog.FastGateTimingKind` (`"drain.fast-gate-timing"`) is produced by `RecordGateTiming` and
   `AppendFastGateTiming` in
   [`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../../tools/tillr-drain/internal/gatespans/gate_timing.go),
   persisted to `telemetry.db` via `telemetrydb.AppendSample` (with read fallback to legacy
   `events` rows in `state.db`), and read by `fast-gate-run-slow` and `fast-gate-median-slow` via
   `[rule.reads] events = ["drain.fast-gate-timing"]`.
2. **Accounted CPU already exists per run, but no CPU median exists.**
   `RecordGateTiming` sums `GateCheckMeasurement.CPUTimeMS` across executed (`Execution == "ran"`)
   checks into `FastGateTimingPayload.TotalCPUMS` (`total_cpu_ms`, omitted when no `ran` check has
   a CPU measurement) and records `SlowestCPUCheck` (`slowest_cpu_check`) and `SlowestCPUMS`
   (`slowest_cpu_ms`). `medianFastGateTiming` and `medianFastGateTimingWindow` compute only
   `Median20WallMS` (`median20_wall_ms`) over `wall_ms`.
3. **Missing header target in `fast-gate-slow.toml`.**
   The header comment above `fast-gate-run-slow` in
   [`tools/tillr-watch/rules/fast-gate-slow.toml`](../../../tools/tillr-watch/rules/fast-gate-slow.toml)
   (added in `a71097ff`) cites `docs/design/tillr-watch/fast-gate-run-slow-cpu.md` (`D-TW-FGRS1`).
   That file does not exist on `84b5e68c708e` (`ls docs/design/tillr-watch/` lists no
   `fast-gate-run-slow-cpu.md`). `fast-gate-run-slow` itself is already built and tested on
   `total_cpu_ms > 120000` (`3` consecutive runs in `1h`) and is preserved unchanged by this record.
4. **Why no owner open question is needed.**
   - Measuring gate speed strictly in load-invariant CPU time is settled by
     [Operating rulings §0.3](../../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription)
     and [§3.2](../../reference/operating-rulings.md#32-load-invariant-test-budgets-and-machine-readable-profiling).
   - Refusing to substitute wall time (or zero) when CPU measurement is absent is settled by
     [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2) (*"Explicitly, we NEVER want fallbacks
     anywhere in this project"*).
   - Keeping `fast-gate-median-slow`'s numeric limit at `90000` ms preserves [`D-TW43`](../tillr-watch.md#D-TW43)
     and [`D-FGS1`](../../reference/fast-gate-runtime.md#D-FGS1) without raising the threshold, and
     sits cleanly below both `fast-gate-run-slow` (`total_cpu_ms = 120000`) and
     [`config/tillr/gate-policy.json`](../../../config/tillr/gate-policy.json)'s
     `pre_gate_budget_ms` (`120000`). Both [`D-TW43`](../tillr-watch.md#D-TW43) and
     [`D-TW-DRT4`](./declared-rule-thresholds.md#D-TW-DRT4) are designer decisions rather than
     owner rulings.

---

## 2. Producer contract: `median20_cpu_ms` and missing-measurement behavior ([`D-TW-FGMS1`](#D-TW-FGMS1))

*Designer decision on the 2026-12-22 operator request; not an owner ruling, and the owner may
overturn any part of this section.*

### 2.1 Payload field and per-run CPU eligibility

1. **Add `Median20CPUMS` to `FastGateTimingPayload`:**
   In [`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../../tools/tillr-drain/internal/gatespans/gate_timing.go),
   add `Median20CPUMS *int64` with JSON tag `` `json:"median20_cpu_ms,omitempty"` `` alongside the
   existing `Median20WallMS *int64` (`median20_wall_ms`). Retain `Median20WallMS` and the exported
   `MedianFastGateTiming(tx *store.Tx, wallMS int64)` signature unchanged so existing wall-time
   telemetry readers and tests remain compatible.
2. **Exclude explicitly unavailable CPU measurements in `RecordGateTiming`:**
   In `RecordGateTiming`, a `ran` check contributes to `total_cpu_ms`, `slowest_cpu_check`, and
   `slowest_cpu_ms` only when `m.CPUTimeMS != nil && *m.CPUTimeMS >= 0 && m.CPUSource != "unavailable"`.
   Checks with `Execution != GateExecutionRan` (`reused`, `not-run`) remain excluded. Ran checks
   carrying explicit accounted sources (`"kernel task-clock counter"`, `"cgroup v2 cpu.stat"`, and
   `"process accounting"`, as exercised by `TestRecordGateTimingPreservesCPUAndBudget` in
   [`gate_timing_cpu_test.go`](../../../tools/tillr-drain/internal/gatespans/gate_timing_cpu_test.go))
   and ran checks whose `cpu_source` is omitted when `cpu_time_ms` is present and nonnegative
   contribute to `total_cpu_ms` (with new unit coverage in [§4.1](#41-one-commit-build-scope) for
   both `"unavailable"` exclusion and omitted-`cpu_source` ran checks). When no `ran` check carries
   eligible accounted CPU, `observation.TotalCPUMS` and `FastGateTimingPayload.TotalCPUMS` remain
   `nil` (omitted).

### 2.2 Rolling 20-sample CPU median and explicit missing-measurement table

`AppendFastGateTiming` computes `p.Median20WallMS` (unchanged) and `p.Median20CPUMS` before writing
the `drain.fast-gate-timing` sample. To avoid opening `telemetry.db` twice, `medianFastGateTiming`
(or a paired helper) may compute both medians from the same `telemetry.db` sample slice (falling
back to the legacy `events` table in `state.db` only when `telemetry.db` holds zero
`drain.fast-gate-timing` samples, matching the existing precedence).

| Current run `total_cpu_ms` | Prior CPU-measured `drain.fast-gate-timing` events | Emitted `median20_cpu_ms` | Rule evaluation (`fast-gate-median-slow`) |
| :--- | :--- | :--- | :--- |
| Absent (`nil`) or `< 0` | Any count (0, 19, or more) | Omitted (`nil`); never substitutes `wall_ms`, `median20_wall_ms`, `0`, or a prior run's `median20_cpu_ms` | `match` is `false` (does not fire or re-observe slowness); `clear_when` is `false` (does not silently clear an open episode) |
| Present (`>= 0`) | `< 19` prior events with non-null `total_cpu_ms` (`>= 0`) | Omitted (`nil`); no partial-window median | `match` is `false`; `clear_when` is `false` |
| Present (`>= 0`) | `>= 19` prior events with non-null `total_cpu_ms` (`>= 0`) | Floored middle-pair average `window[9] + (window[10]-window[9])/2` over the sorted 20 values (current run + 19 newest prior CPU-measured runs) | Fires when `> threshold.median20_cpu_ms`; clears when `<= threshold.median20_cpu_ms` |

**Why unmeasured prior runs are skipped in the 19-prior-sample scan rather than invalidating the
next 19 runs.** Routine all-cached fast gates (where every check is `reused` or `not-run` and
zero checks run) legitimately omit `total_cpu_ms`. If a single unmeasured run inside the raw last
20 events forced `median20_cpu_ms` to `nil`, one cached run every 15–20 landings would permanently
blind `fast-gate-median-slow`. Skipping prior events whose `total_cpu_ms` is absent (in
`telemetry.db`: walking newest-first from `len(samples)-1` down to `0` and collecting up to `19`
non-nil nonnegative `TotalCPUMS` values; in the legacy `events` fallback: querying
`WHERE kind = ? AND json_extract(payload, '$.total_cpu_ms') IS NOT NULL AND json_extract(payload, '$.total_cpu_ms') >= 0 ORDER BY seq DESC LIMIT 19`)
keeps genuine expensive gates visible while guaranteeing two strict invariants:

1. Every sample inside `median20_cpu_ms` is a real accounted `total_cpu_ms` measurement — never
   wall time, never zero-imputed, and never extrapolated from fewer than 20 CPU-measured runs.
2. Any run whose own `total_cpu_ms` is absent emits `median20_cpu_ms = nil`, so missing CPU on the
   current run never triggers `fast-gate-median-slow` and never masquerades as measured slowness.

---

## 3. Rule contract: `fast-gate-median-slow` on accounted CPU ([`D-TW-FGMS2`](#D-TW-FGMS2))

*Designer decision on the 2026-12-22 operator request; not an owner ruling, and the owner may
overturn any part of this section.*

Amend `fast-gate-median-slow` in
[`tools/tillr-watch/rules/fast-gate-slow.toml`](../../../tools/tillr-watch/rules/fast-gate-slow.toml)
(backward-only amendment of [`D-TW43`](../tillr-watch.md#D-TW43) and
[`D-TW-DRT4`](./declared-rule-thresholds.md#D-TW-DRT4) item 2):

```toml
# D-TW-FGMS2, docs/design/tillr-watch/fast-gate-median-slow-cpu.md Section 3:
# amends D-TW43 and D-TW-DRT4 (item 2) backward-only to key the 20-run fast-gate
# median warning on load-invariant accounted CPU time at the unchanged 90000 ms
# threshold (below pre_gate_budget_ms and fast-gate-run-slow's 120000 ms limit).
[[rule]]
id = "fast-gate-median-slow"
scope = "core"
severity = "warning"

[rule.reads]
events = ["drain.fast-gate-timing"]

[rule.thresholds]
median20_cpu_ms = 90000

[rule.when]
group_by = "global"
pattern = "predicate_match"
match = 'event.median20_cpu_ms > threshold.median20_cpu_ms'
clear_when = 'event.median20_cpu_ms <= threshold.median20_cpu_ms'
window = "24h"

[rule.guidance]
summary = "The median fast-gate total CPU over the last twenty CPU-measured runs ({{event.median20_cpu_ms}} ms) exceeded {{threshold.median20_cpu_ms}} ms."
check = [
  "Read the newest drain.fast-gate-timing events (total_cpu_ms, slowest_cpu_check, slowest_cpu_ms) and the per-run fast-gate-run-slow alerts, then inspect gate.timing.jsonl and gate.slowness-profile.json in the runs' directories for per-check cpu_time_ms, top_tests, and builds.",
  "Run `tillr-trace slow --json` to inspect rolling p50/p95 check CPU, phases, and recurring slow tests.",
]
do = ["Establish which checks grew in accounted CPU time and what changes made them grow."]

[rule.delivery]
remediation = "auto-item"
receiver = "triage"
```

**Design invariants of this rule definition:**

- **Threshold not raised:** `median20_cpu_ms = 90000` retains the exact `90000` ms numeric limit
  from [`D-TW43`](../tillr-watch.md#D-TW43) and sits below `fast-gate-run-slow`'s
  `total_cpu_ms = 120000` and [`config/tillr/gate-policy.json`](../../../config/tillr/gate-policy.json)'s
  `pre_gate_budget_ms = 120000`. Repositories with legitimately heavier gates override
  `[override.thresholds] median20_cpu_ms` or run `tillr-watch rule tune` under
  [`D-TW-DRT2`](./declared-rule-thresholds.md#D-TW-DRT2).
- **Declared-threshold lint compliance ([`D-TW-DRT3`](./declared-rule-thresholds.md#D-TW-DRT3)):**
  `summary` references `{{event.median20_cpu_ms}}` and `{{threshold.median20_cpu_ms}}` with no
  hardcoded threshold integer literal.
- **Missing-measurement behavior in the watch engine:** `Expression.Eval` (via `compare`) in
  [`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go) evaluates
  comparisons against a `nil` (absent) event field to `false`. Therefore an event omitting
  `median20_cpu_ms` neither matches `when.match` nor matches `when.clear_when` — missing CPU never
  masquerades as measured slowness and never silently clears an open slowness episode.
- **Actionable responder guidance:** `guidance.check` directs triage responders straight to
  `drain.fast-gate-timing` CPU fields (`total_cpu_ms`, `slowest_cpu_check`, `slowest_cpu_ms`),
  per-run `fast-gate-run-slow` alerts, `gate.timing.jsonl`, `gate.slowness-profile.json`
  (`cpu_time_ms`, `top_tests`, `builds`), and `tillr-trace slow --json`.

---

## 4. Build scope, preserved surfaces, and verification ([`D-TW-FGMS3`](#D-TW-FGMS3))

*Designer decision on the 2026-12-22 operator request; not an owner ruling, and the owner may
overturn any part of this section.*

### 4.1 One-commit build scope

1. **[`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../../tools/tillr-drain/internal/gatespans/gate_timing.go):**
   Add `Median20CPUMS *int64` (`json:"median20_cpu_ms,omitempty"`) to `FastGateTimingPayload`,
   guard `RecordGateTiming` against `m.CPUSource == "unavailable"` and negative `*m.CPUTimeMS`,
   and compute `p.Median20CPUMS` in `AppendFastGateTiming` per [§2](#2-producer-contract-median20_cpu_ms-and-missing-measurement-behavior-d-tw-fgms1)
   across both the `telemetry.db` path and the legacy `state.db` `events` fallback path while
   preserving `Median20WallMS` and `MedianFastGateTiming`.
2. **Producer unit tests ([`tools/tillr-drain/drain/gate_timing_test.go`](../../../tools/tillr-drain/drain/gate_timing_test.go) and [`tools/tillr-drain/internal/gatespans/gate_timing_cpu_test.go`](../../../tools/tillr-drain/internal/gatespans/gate_timing_cpu_test.go)):**
   - 20 CPU-measured runs with high `wall_ms` and low `total_cpu_ms` emit the exact floored
     20-run CPU median in `median20_cpu_ms` alongside `median20_wall_ms`.
   - Fewer than 20 CPU-measured runs omit `median20_cpu_ms` (`nil`).
   - A run whose `total_cpu_ms` is absent (unmeasured checks, all-reused checks, or
     `cpu_source: "unavailable"`) omits `median20_cpu_ms` (`nil`) even when 19+ prior runs had high
     `total_cpu_ms` and the current run has high `wall_ms`; a `ran` check with an omitted
     `cpu_source` and nonnegative `cpu_time_ms` still contributes to `total_cpu_ms`.
   - Interleaved unmeasured runs are skipped when collecting the 19 prior CPU-measured samples for
     subsequent measured runs, never substituting `wall_ms` or `0`.
   - Both the `telemetry.db` path and the legacy `events` fallback path match.
3. **[`tools/tillr-watch/rules/fast-gate-slow.toml`](../../../tools/tillr-watch/rules/fast-gate-slow.toml):**
   Apply the [§3](#3-rule-contract-fast-gate-median-slow-on-accounted-cpu-d-tw-fgms2) update to
   `fast-gate-median-slow` without altering `fast-gate-run-slow`.
4. **Watch rule regression tests ([`tools/tillr-watch/fast_gate_slow_rule_test.go`](../../../tools/tillr-watch/fast_gate_slow_rule_test.go)):**
   - In `TestFastGateSlowRules`: assert `medianRule.Thresholds["median20_cpu_ms"] == 90000`, and in
     the `median` subtest verify:
     - high `wall_ms` / high `median20_wall_ms` (`> 90000`) with low `median20_cpu_ms` (`<= 90000`)
       stays silent;
     - high `wall_ms` / high `median20_wall_ms` with missing `median20_cpu_ms` stays silent (missing
       CPU does not masquerade as measured slowness);
     - `median20_cpu_ms > 90000` (even with low `wall_ms`) opens one `global` alert whose summary
       prints both observed `median20_cpu_ms` and threshold `90000 ms` and whose check guidance names
       `drain.fast-gate-timing`, `fast-gate-run-slow`, `gate.timing.jsonl`,
       `gate.slowness-profile.json`, and `tillr-trace slow --json`;
     - a subsequent event omitting `median20_cpu_ms` does not clear the open alert;
     - `median20_cpu_ms <= 90000` resolves the episode, and a subsequent rise reuses the unsettled
       episode in place;
     - the `run` subtest for `fast-gate-run-slow` remains unchanged and green.
   - In `TestShippedRuleThresholdOverrides`: update the `fast-gate-median-slow` override fixture
     and subtest from `median20_wall_ms = 450000` to `median20_cpu_ms = 450000`.
5. **Pack mirror:** Run `just pack-sync` so the mirrored copies under
   `yolo-packs/tillr/files/local/share/tillr/` match `tools/`.

### 4.2 Preserved surfaces and explicit exclusions

- **Preserved unchanged:** `fast-gate-run-slow` in `tools/tillr-watch/rules/fast-gate-slow.toml`;
  `EvaluateSlowCheckDrift` in
  [`tools/tillr-drain/internal/gatespans/slow_check_drift.go`](../../../tools/tillr-drain/internal/gatespans/slow_check_drift.go);
  auto-item routing lists in
  [`tools/tillr-drain/internal/alertroute/auto_item.go`](../../../tools/tillr-drain/internal/alertroute/auto_item.go);
  and `Median20WallMS` / `MedianFastGateTiming` backward compatibility.
- **Explicitly excluded:** raising thresholds above `90000` ms, lowering lane targets, quarantining
  tests, changing dispatch scope, or editing `slow-check-go-affected-2` (per-test/build profile
  evidence is owned separately by
  [`docs/design/affected-test-cpu-profile-evidence.md`](../affected-test-cpu-profile-evidence.md)).

---

## 5. Rejected alternatives

| Alternative | Why rejected |
| :--- | :--- |
| **Fall back to `median20_wall_ms` or `wall_ms` when `total_cpu_ms` is absent** | Directly violates owner ruling [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2) (no fallbacks) and [Operating rulings §0.3](../../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription), and lets missing CPU masquerade as measured slowness under host contention. |
| **Require all 20 of the raw last 20 `drain.fast-gate-timing` events to carry `total_cpu_ms`** | A single all-reused/cached run (zero `ran` checks -> absent `total_cpu_ms`) would blank `median20_cpu_ms` for the next 19 runs, hiding genuine sustained CPU regressions. |
| **Raise `median20_wall_ms` above `90000` ms instead of switching to CPU** | Explicitly excluded by the request and still measures host contention rather than check cost ([Operating rulings §0.3](../../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription)). |
| **Add a separate rule alerting on missing `total_cpu_ms`** | Outside the request's scope; all-cached runs legitimately omit `total_cpu_ms`, so treating absent `total_cpu_ms` as an alarm would fire on healthy cached gates ([`D-TW73`](../tillr-watch.md#D-TW73)). |

---

## 6. Decision Ledger

Every row is a designer decision on the 2026-12-22 operator request, not an owner ruling; the owner
may overturn any of them. `Built` is verified against `84b5e68c708e`.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TW-FGMS1"></a>**[D-TW-FGMS1](#D-TW-FGMS1)** | **Designer decision (owner may overturn):** add `Median20CPUMS *int64` (`median20_cpu_ms`) to `FastGateTimingPayload` in `tools/tillr-drain/internal/gatespans/gate_timing.go`, exclude `cpu_source == "unavailable"` and negative values from `total_cpu_ms`, emit `median20_cpu_ms` only when the current run has nonnegative `total_cpu_ms` and at least 19 prior CPU-measured `drain.fast-gate-timing` events exist (skipping unmeasured prior runs, never substituting wall time or zero), and retain `median20_wall_ms` and `MedianFastGateTiming` for compatibility. | 2026-12-25 | [§2](#2-producer-contract-median20_cpu_ms-and-missing-measurement-behavior-d-tw-fgms1), [§5](#5-rejected-alternatives) | no |
| <a id="D-TW-FGMS2"></a>**[D-TW-FGMS2](#D-TW-FGMS2)** | **Designer decision (owner may overturn):** amend [`D-TW43`](../tillr-watch.md#D-TW43) and [`D-TW-DRT4`](./declared-rule-thresholds.md#D-TW-DRT4) (item 2) backward-only so `fast-gate-median-slow` in `tools/tillr-watch/rules/fast-gate-slow.toml` declares `[rule.thresholds] median20_cpu_ms = 90000`, matches `event.median20_cpu_ms > threshold.median20_cpu_ms`, clears on `event.median20_cpu_ms <= threshold.median20_cpu_ms`, stays silent and non-clearing when `median20_cpu_ms` is absent, and points responders to `drain.fast-gate-timing` CPU fields, `fast-gate-run-slow`, `gate.timing.jsonl`, `gate.slowness-profile.json`, and `tillr-trace slow --json`. | 2026-12-25 | [§3](#3-rule-contract-fast-gate-median-slow-on-accounted-cpu-d-tw-fgms2) | no |
| <a id="D-TW-FGMS3"></a>**[D-TW-FGMS3](#D-TW-FGMS3)** | **Designer decision (owner may overturn):** build in one commit across `gate_timing.go`, `fast-gate-slow.toml`, producer and rule regression tests (including `TestShippedRuleThresholdOverrides`), and `just pack-sync`, preserving `fast-gate-run-slow`, `EvaluateSlowCheckDrift`, and `alertroute` unchanged and excluding threshold raises, lane-target changes, test quarantines, and dispatch-scope changes. | 2026-12-25 | [§4](#4-build-scope-preserved-surfaces-and-verification-d-tw-fgms3) | no |
