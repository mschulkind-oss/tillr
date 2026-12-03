---
title: "Alert when container cgroup task utilization climbs toward pids.max"
author: "Agent"
date: 2026-11-29
status: accepted
stage: BUILT
stage-since: 2026-12-03
tags: [tillr, watch, drain, process, cgroup, design]
summary: "Watch 1-minute drain.cgroup-pids events recorded by tillr-drain's procguard sampler with an unwindowed predicate_match rule (drain-cgroup-pids-high) grouped by cgroup_path, opening a high-severity alert when finite cgroup task utilization reaches 50% (16,384 of 32,768 kernel tasks) or when pids.events records any fork failure, and resolving automatically once utilization drops below 50%. Built on main in e68efe37 (delivery reclassified in f8a45056)."
next: "Graduate to docs/reference/ once ready (built in e68efe37, delivery reclassified in f8a45056; zero open questions remain, and the owner may still overturn D-TW-CPH1)."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW2
  - ../tillr-watch.md#D-TW4
  - ../tillr-watch.md#D-TW5
  - ../tillr-watch.md#D-TW6
  - ../tillr-watch.md#D-TW32
  - ../tillr-watch.md#D-TW41
  - ../tillr-watch.md#D-TW48
  - ../tillr-watch.md#D-TW50
  - ../tillr-watch.md#D-TW64
  - ../tillr-watch.md#D-TW73
  - ../tillr-watch.md#D-TW84
  - ../tillr-watch.md#OQ-TW2
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#R-TW-DR2
  - ./decision-record-files.md#D-TW-DR1
  - ../process-slot-bounds-and-run-reaping.md#D-PSB2
  - ../landing-principles.md#12-a-principle-cites-the-measurement-that-produced-it
  - ../landing-principles.md#15-land-the-smallest-functional-change
related:
  - ../process-slot-bounds-and-run-reaping-plan.md
  - ../tillr-utility-contracts/tillr-watch.md
vantage:
  status-chip: true
---

# Alert when container cgroup task utilization climbs toward `pids.max`

**Status:** 2026-12-03, verified at `95833c6ab0cc`. Built on `main` in `e68efe37` (`tools/tillr-drain/internal/procguard/cgroup_pids.go`, `tools/tillr/eventcontract/contract.json`, `tools/tillr-watch/rules/drain-cgroup-pids-high.toml`, and `tools/tillr-watch/cgroup_pids_rule_test.go`; rule delivery reclassified to `remediation = "escalate"` / `receiver = "operator-session"` in `f8a45056`). MEASURED: `tools/tillr-drain/internal/procguard/cgroup_pids_test.go` and `tools/tillr-watch/cgroup_pids_rule_test.go` pass on `e68efe37` and `95833c6ab0cc`. Per owner ruling [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1), this standalone decision record lives in its own file under `docs/design/tillr-watch/` with zero edits to [`../tillr-watch.md`](../tillr-watch.md) or any other existing file in `docs/design/tillr-watch/`.

> **In short.** On 2026-11-29 at about 07:12 ET, the container exhausted its `pids.max = 32768` cgroup v2 task budget and died, killing both `tillr-drain` and the operator session with zero prior warning because no event or watch rule read `/sys/fs/cgroup/pids.current` or `/sys/fs/cgroup/pids.max`. Having `tillr-drain` sample cgroup v2 task counts once at startup and every minute into `drain.cgroup-pids` ([`D-PSB2`](../process-slot-bounds-and-run-reaping.md#D-PSB2)) lets an unwindowed `predicate_match` rule (`drain-cgroup-pids-high`) grouped by `cgroup_path` fire a `high`-severity alert at `50%` utilization (`16,384` of `32,768` tasks — `3.48x` above the measured 10-lane peak of `4,698` tasks) or on any kernel `pids.events` fork refusal, and resolve automatically once utilization returns below `50%`.

**Why it matters.** Linux's cgroup v2 `pids` controller counts every kernel thread (`CLONE_THREAD`) and process across `tillr-drain`, `tillr-gate`, the operator session, and all lanes. Without a watch rule firing well below `pids.max`, a slow task leak or unsharded test pileup remains invisible until `fork: retry: Resource temporarily unavailable` kills the entire container ([`../process-slot-bounds-and-run-reaping.md` Section 1.1](../process-slot-bounds-and-run-reaping.md#11-one-shared-32768-task-cgroup-v2-pool-pidscurrent-counts-threads-not-just-processes)).

**The shape.** `tillr-drain` (`tools/tillr-drain/internal/procguard/cgroup_pids.go`) appends `drain.cgroup-pids` with integer `utilization_pct` and `utilization_bps` fields on the existing 1-minute `RecordProcessCPUIfDue` cadence ([Section 2](#2-recorded-fact-read-by-the-rule-draincgroup-pids-d-tw-cph1)), and `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` evaluates it with unwindowed `predicate_match` ([Section 3](#3-landed-pattern-and-rule-contract-drain-cgroup-pids-high-d-tw-cph1)), requiring zero rule-language or schema changes.

**Cost.** One shipped TOML rule file (`tools/tillr-watch/rules/drain-cgroup-pids-high.toml`), one entry in [`tools/tillr/eventcontract/contract.json`](../../../tools/tillr/eventcontract/contract.json), and unit evaluation tests alongside the `drain.cgroup-pids` sampler in Task `s2` of [`../process-slot-bounds-and-run-reaping-plan.md`](../process-slot-bounds-and-run-reaping-plan.md).

**Start at [Section 2](#2-recorded-fact-read-by-the-rule-draincgroup-pids-d-tw-cph1)** for the integer payload contract and threshold measurement, and [Section 3](#3-landed-pattern-and-rule-contract-drain-cgroup-pids-high-d-tw-cph1) for the exact TOML rule specification.

**Needs your ruling:** None. Owner rulings [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2), [`OQ-TW2`](../tillr-watch.md#OQ-TW2), [`D-TW48`](../tillr-watch.md#D-TW48), [`D-TW64`](../tillr-watch.md#D-TW64), and [`D-TW73`](../tillr-watch.md#D-TW73) are settled; [`D-TW-CPH1`](#D-TW-CPH1) is the designer's decision from an operator request and may be overturned by the owner.

**Reads with:** [`../process-slot-bounds-and-run-reaping.md`](../process-slot-bounds-and-run-reaping.md) (root-cause measurements and `D-PSB2` producer contract), [`../tillr-watch.md`](../tillr-watch.md) (baseline watch architecture), and [`./decision-record-files.md`](./decision-record-files.md) (standalone watch decision record rules).

---

## 1. Existing Facts, Measurements, and Authority Boundary

### 1.1 Why no existing event suffices and what the 2026-11-29 measurements establish

1. **No existing event records task count or limit:** `drain.process-cpu` in [`tools/tillr-drain/internal/procguard/process_cpu.go`](../../../tools/tillr-drain/internal/procguard/process_cpu.go) tracks CPU tick deltas for only three daemon roles (`drain-loop`, `tillr-watch-wait`, `tillr-view-serve`) and reads nothing from `/sys/fs/cgroup`.
2. **Measured baseline versus `pids.max` (2026-11-29):**
   - Container `pids.max` in `/sys/fs/cgroup/pids.max`: **`32,768` kernel tasks**.
   - Healthy idle + single-lane operation on 2026-11-29: **`320`–`900` tasks (`0%`–`2%`)**.
   - Measured `pids.peak` across active 10-lane drain + gate shard runs after the 2026-11-29 restart: **`4,698` tasks (`14%` of `32,768`)**.
   - Firing threshold **`utilization_pct >= 50` (`16,384` of `32,768` tasks)**: sits **`3.48x` above** the measured 10-lane peak (`4,698`) so normal busy operation never triggers a false alarm ([`D-TW73`](../tillr-watch.md#D-TW73)), while still leaving **`16,384` free task slots** of headroom for diagnosis and targeted PID cleanup before container death.
   - Secondary clause **`fork_failures_max_delta > 0`**: if an abrupt spike ever hits `pids.max` between two 1-minute samples and recovers before the next sample (`pids.events` `max` increments above the previous sample while `utilization_pct` has already dropped below `50`), recording `fork_failures_max_delta` (`int64`, delta since previous sample in this loop session; `0` on startup baseline so historical pre-restart kernel counters do not re-alert forever) still opens the episode immediately until a subsequent clean sample clears it.

### 1.2 Governing owner rulings

Five settled owner rulings govern this record without modification:

- [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) (`2026-11-25`, `"ok, so save that"`): standalone file under `docs/design/tillr-watch/` with zero edits to [`../tillr-watch.md`](../tillr-watch.md) or existing `docs/design/tillr-watch/*.md` files.
- [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2) (`2026-11-16`, `"Explicitly, we NEVER want fallbacks anywhere in this project."`): when cgroup v2 `pids` files are absent (for example on macOS), no fallback to `ps` or `RLIMIT_NPROC` approximations runs.
- [`OQ-TW2`](../tillr-watch.md#OQ-TW2) (`2026-11-21`, `"We don't cover issues. We use this to find the issues and fix them."`) and [`D-TW48`](../tillr-watch.md#D-TW48): `tillr-watch` executes no automatic process killer; guidance directs the responder to inspect top task consumers in `/proc` by exact PID/PPID/TGID thread count and end only verified runaway PIDs individually.
- [`D-TW64`](../tillr-watch.md#D-TW64) and [`D-TW73`](../tillr-watch.md#D-TW73) (`2026-11-22`, `"I never want alerts for expected conditions."`): `[rule.variables]` exposes `cgroup_path`, `pids_max`, and `utilization_pct` for scoped silences, the `50%` threshold stays well above healthy 10-lane peaks, and `[rule.guidance]` never calls a firing alert `"expected"`.

Everything in [`D-TW-CPH1`](#D-TW-CPH1) is **the designer's decision from an operator request — not an owner ruling — and the owner may overturn any part of it**.

---

## 2. Recorded Fact Read by the Rule: `drain.cgroup-pids` ([`D-TW-CPH1`](#D-TW-CPH1))

*Designer's decision (from an operator request, paired with [`D-PSB2`](../process-slot-bounds-and-run-reaping.md#D-PSB2)); the owner may overturn any part of this section.*

- **Event kind and registration:** `CgroupPidsKind = "drain.cgroup-pids"`, registered in `tools/tillr-drain/internal/procguard/cgroup_pids.go` via `event.Register(CgroupPidsKind, drainmodel.Utility)` and listed in [`tools/tillr/eventcontract/contract.json`](../../../tools/tillr/eventcontract/contract.json) so event-contract and `LoadRulesFS` checks validate the shipped rule. Appended with `object_type = "cgroup"` and `object_id = &cgroupPath` ([`D-TW6`](../tillr-watch.md#D-TW6)).
- **Integer numeric contract for `expression.go`:** Because `compare` in [`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go) parses `<`, `<=`, `>`, `>=` operands exclusively via `integer(v)` (`json.Number.Int64()`), every numeric field in `CgroupPidsFact` is an `int64` JSON integer (never a decimal float):

| Field | Go / JSON type | Meaning |
| :--- | :--- | :--- |
| `session_id` | `string` | `tillr-drain` loop session ID recording the sample. |
| `cgroup_path` | `string` | Canonical cgroup v2 directory read (for example `"/sys/fs/cgroup"`). |
| `limited` | `bool` | `true` when `pids.max` holds a finite positive integer; `false` when `pids.max` is `"max"`. |
| `pids_current` | `int64` | Kernel tasks (processes + OS threads) currently live in `cgroup_path`. |
| `pids_max` | `int64` | Finite task limit from `pids.max` (`0` when `limited == false`). |
| `pids_peak` | `int64` | Kernel `pids.peak` high-water mark (`0` when kernel `< 6.2` omits `pids.peak`). |
| `utilization_pct` | `int64` | Integer percentage `(pids_current * 100) / pids_max` when `limited == true`, else `0`. |
| `utilization_bps` | `int64` | Integer basis points `(pids_current * 10000) / pids_max` when `limited == true`, else `0`. |
| `fork_failures_max` | `int64` | Cumulative `max` counter from `pids.events` (`0` if absent). |
| `fork_failures_max_delta` | `int64` | Increase in `fork_failures_max` since the previous sample in this loop session (`0` on the startup baseline sample). |

---

## 3. Landed Pattern and Rule Contract: `drain-cgroup-pids-high` ([`D-TW-CPH1`](#D-TW-CPH1))

*Designer's decision (from an operator request); the owner may overturn any part of this section.*

### 3.1 Landed pattern choice (`predicate_match` without `window`)

`drain-cgroup-pids-high` uses the landed unwindowed **`predicate_match`** pattern in [`tools/tillr/watch/rules.go`](../../../tools/tillr/watch/rules.go) ([`D-TW50`](../tillr-watch.md#D-TW50), [`D-TW84`](../tillr-watch.md#D-TW84)) with `match`, `clear_when`, and no `window`:

1. **One episode per cgroup (`group_by = "cgroup_path"`, [`D-TW5`](../tillr-watch.md#D-TW5)):** Opens at most one active episode for `"/sys/fs/cgroup"` while task utilization stays elevated, rather than re-notifying on every 1-minute sample.
2. **Immediate fire on climb or fork refusal, clean auto-resolution on drop:**
   - `match = '(event.limited == true and event.utilization_pct >= 50) or event.fork_failures_max_delta > 0'`
   - `clear_when = '(event.limited == false or event.utilization_pct < 50) and event.fork_failures_max_delta == 0'`
   - Unlike a rolling-window `consecutive_count` rule (which takes 10 minutes to fire — far too slow when a runaway tree climbs toward `32,768` — and resolves falsely if the drain pauses longer than `window`), unwindowed `predicate_match` fires on the very first 1-minute sample at or above `50%` and holds open until a sample observes utilization back below `50%` with zero new fork failures.
3. **Severity `high` and escalation delivery:** Exhausting `pids.max` kills the container and the attached operator session, so `severity = "high"`, `remediation = "escalate"`, and `receiver = "operator-session"` (`also_notify = ["subscribers"]`, reclassified from `receiver = "foreground"` in `f8a45056`) wake the attached session immediately.

### 3.2 Rule specification (`tools/tillr-watch/rules/drain-cgroup-pids-high.toml`)

```toml
# Incident (2026-11-29 ~07:12 ET): container hit pids.max = 32768 and died with
# fork: Resource temporarily unavailable, ending tillr-drain and the operator session.
# Reads registered kind drain.cgroup-pids (sampled in tools/tillr-drain/internal/procguard/cgroup_pids.go).

[[rule]]
id = "drain-cgroup-pids-high"
scope = "core"
severity = "high"

[rule.variables]
cgroup_path = "cgroup_path"
pids_max = "pids_max"
utilization_pct = "utilization_pct"

[rule.reads]
events = ["drain.cgroup-pids"]

[rule.when]
group_by = "cgroup_path"
pattern = "predicate_match"
match = '(event.limited == true and event.utilization_pct >= 50) or event.fork_failures_max_delta > 0'
clear_when = '(event.limited == false or event.utilization_pct < 50) and event.fork_failures_max_delta == 0'

[rule.guidance]
summary = "Cgroup {{subject}} is using {{event.pids_current}} of {{event.pids_max}} task slots ({{event.utilization_pct}}%, peak {{event.pids_peak}}, new fork failures {{event.fork_failures_max_delta}})."
check = [
  "Read {{subject}}/pids.current, {{subject}}/pids.max, and {{subject}}/pids.events, and group /proc/[0-9]*/status (Threads, PPid, Name) plus TILLR_ROOT_RUN_ID / TILLR_RUN_ID in /proc/[0-9]*/environ to identify which run, test binary, or PPID=1 orphan tree holds the task slots.",
  "Check tillr drain why and tillr view events --kind drain.cgroup-pids to see when the climb started and whether run-processes-live or lane-run-children-live is already holding an ended run's lane."
]
do = [
  "End only verified runaway or leaked PIDs individually by exact PID (never pkill, killall, or pgrep), and file or track the queue item fixing the leak or unsharded suite source."
]

[rule.delivery]
remediation = "escalate"
receiver = "operator-session"
also_notify = ["subscribers"]
```

---

## 4. Rejected Alternatives

| Alternative | Why it fails | Verdict |
| :--- | :--- | :--- |
| **`consecutive_count` with `threshold = 5` or `10` over `30m`** | Waiting 5–10 minutes to alert when `pids.current` has already crossed `16,384 / 32,768` risks container death before the episode opens, and stopping the loop longer than `window` falsely clears the episode. | Rejected. |
| **Alert on `event.fork_failures_max > 0` (cumulative kernel counter) instead of `fork_failures_max_delta > 0`** | `pids.events` `max` is monotonic for the lifetime of the container; checking the raw cumulative total would keep the alert stuck open forever after a single historical fork failure even once `pids.current` returned to `400`. | Rejected. |
| **Set threshold to `utilization_pct >= 85` (`27,852 / 32,768`)** | Leaves fewer than `5,000` slots — roughly one 10-lane test burst — between the first alert and `fork: Resource temporarily unavailable` killing the operator's own shell tools when investigating. `50%` (`16,384`) sits `3.48x` above measured 10-lane peak (`4,698`) while preserving half the container budget for response. | Rejected. |

---

## 5. Open Questions

None. (Per-run writable cgroup delegation and `pids.max` partitioning are owned by [`OQ-PSB1`](../process-slot-bounds-and-run-reaping.md#OQ-PSB1) in [`../process-slot-bounds-and-run-reaping.md`](../process-slot-bounds-and-run-reaping.md).)

---

## 6. Decision Ledger

[`D-TW-CPH1`](#D-TW-CPH1) is a decision from the 2026-11-29 operator request and the designer; it is **not** an owner ruling, and the owner may overturn any part of it. `Built` is checked against `95833c6ab0cc`.

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TW-CPH1"></a>**[D-TW-CPH1](#D-TW-CPH1)** | **Operator request and designer decision (not an owner ruling; owner may overturn):** Watch `drain.cgroup-pids` (`CgroupPidsFact` integer payload fields `pids_current`, `pids_max`, `pids_peak`, `utilization_pct`, `utilization_bps`, `fork_failures_max`, `fork_failures_max_delta`, boolean `limited`, and `cgroup_path`, registered in `tools/tillr-drain/internal/procguard/cgroup_pids.go` and `tools/tillr/eventcontract/contract.json`) with shipped rule `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` (`severity = "high"`, `scope = "core"`, `remediation = "escalate"`, `receiver = "operator-session"`, `also_notify = ["subscribers"]`) using unwindowed `predicate_match` grouped by `cgroup_path`, opening when `(event.limited == true and event.utilization_pct >= 50) or event.fork_failures_max_delta > 0` and clearing when `(event.limited == false or event.utilization_pct < 50) and event.fork_failures_max_delta == 0`. | 2026-11-29 | [Section 2](#2-recorded-fact-read-by-the-rule-draincgroup-pids-d-tw-cph1), [Section 3](#3-landed-pattern-and-rule-contract-drain-cgroup-pids-high-d-tw-cph1), [Section 4](#4-rejected-alternatives) | Yes (`e68efe37`, delivery updated `f8a45056`) |
