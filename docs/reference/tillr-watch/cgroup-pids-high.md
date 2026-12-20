---
title: "Alert when container cgroup task utilization climbs toward pids.max"
status: accepted
stage: CURRENT
verified: 2026-12-20
verified_commit: 98dca32c183193dc0dc46c4dc4de9defdf707481
covers:
  - tools/tillr-drain/internal/procguard/cgroup_pids.go
  - tools/tillr-drain/internal/procguard/process_cpu.go
  - tools/tillr-drain/drain/procguard_bridge.go
  - tools/tillr/eventcontract/contract.json
  - tools/tillr/watch/telemetry_source.go
  - tools/tillr-watch/rules/drain-cgroup-pids-high.toml
  - tools/tillr-watch/cgroup_pids_rule_test.go
  - tools/tillr-drain/internal/procguard/cgroup_pids_test.go
tags: [tillr, watch, drain, process, cgroup, alerting, reference]
summary: "How tillr-drain samples container cgroup v2 task counts into drain.cgroup-pids telemetry and how drain-cgroup-pids-high opens a high-severity escalation alert when finite pids.max utilization reaches 50% or any fork failure delta occurs, and auto-clears when fork failures stop and either the cgroup is unlimited or utilization drops below 50%."
vantage:
  status-chip: true
---

# Alert when container cgroup task utilization climbs toward `pids.max`

**Status:** Verified 2026-12-20 against `98dca32c183193dc0dc46c4dc4de9defdf707481`. Built on `main` in `e68efe37` (rule delivery reclassified to `remediation = "escalate"` and `receiver = "operator-session"` in `f8a45056`). Design decision [`D-TW-CPH1`](#D-TW-CPH1) is an operator-request and designer decision (not an owner ruling); the owner may overturn it.

Linux's cgroup v2 `pids` controller counts every live kernel thread (`CLONE_THREAD`) and process across `tillr-drain`, `tillr-gate`, the operator session, and all lanes against one shared `pids.max` ceiling. On 2026-11-29 at about 07:12 ET, the container hit `pids.max = 32768` and died with `fork: retry: Resource temporarily unavailable` without prior warning. To surface a task climb well before container death, `tillr-drain` samples the container's cgroup v2 `pids` files at loop startup and every minute into `drain.cgroup-pids`, and the shipped `drain-cgroup-pids-high` watch rule opens a `high`-severity escalation alert when finite utilization reaches `50%` (`limited == true` and `utilization_pct >= 50`) or any new fork failure occurs (`fork_failures_max_delta > 0`), resolving automatically when `fork_failures_max_delta == 0` and either the cgroup is unlimited (`limited == false`) or utilization returns below `50%`.

| Component | Lives in |
| :--- | :--- |
| Cgroup v2 sampler and `CgroupPidsKind` / `CgroupPidsFact` (`resolveSelfCgroupDir`, `readCgroupPidsSample`, `recordCgroupPidsIfDue`) | `tools/tillr-drain/internal/procguard/cgroup_pids.go` |
| 1-minute cadence hook and snapshot state (`RecordProcessCPUIfDue`, `ProcessCPUSnapshot`, `CPUTrackerParams.CgroupRoot`) | `tools/tillr-drain/internal/procguard/process_cpu.go` |
| Drain package re-exports (`CgroupPidsKind`, `CgroupPidsFact`) | `tools/tillr-drain/drain/procguard_bridge.go` |
| Event contract registration (`"drain.cgroup-pids"`) | `tools/tillr/eventcontract/contract.json` |
| Telemetry DB watch reader (`isTelemetryKind` routing `drain.cgroup-pids` from `.tillr/telemetry.db`) | `tools/tillr/watch/telemetry_source.go` |
| Watch rule definition (`drain-cgroup-pids-high`) | `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` |
| Sampler unit coverage (`TestCgroupPidsRegistrationAndParsing`, `TestCgroupPidsCadenceAndDeltaRecording`) | `tools/tillr-drain/internal/procguard/cgroup_pids_test.go` |
| Rule lint and evaluation coverage (`TestDrainCgroupPidsHighRule`) | `tools/tillr-watch/cgroup_pids_rule_test.go` |

**Reads with:** [`process-slot-bounds-and-run-reaping.md`](../../design/process-slot-bounds-and-run-reaping.md) (root-cause measurements and [`D-PSB2`](../../design/process-slot-bounds-and-run-reaping.md#D-PSB2) producer contract), [`tillr-watch.md`](../../design/tillr-watch.md) (baseline watch architecture, [`D-TW50`](../../design/tillr-watch.md#D-TW50), [`D-TW64`](../../design/tillr-watch.md#D-TW64), [`D-TW73`](../../design/tillr-watch.md#D-TW73), [`D-TW84`](../../design/tillr-watch.md#D-TW84), and [`OQ-TW2`](../../design/tillr-watch.md#OQ-TW2)), [`decision-record-files.md`](../../design/tillr-watch/decision-record-files.md) ([`R-TW-DR1`](../../design/tillr-watch/decision-record-files.md#R-TW-DR1), [`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2)), and [`tillr-watch-alert-workflow.md`](../tillr-watch-alert-workflow.md).

---

## 1. Invariants and scope boundaries

Four invariants govern cgroup task telemetry and alerting:

1. **No fallback when cgroup v2 `pids` files are absent.** Under owner ruling [`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2), `resolveSelfCgroupDir` and `readCgroupPidsSample` read only the unified cgroup v2 `0::<relpath>` path under `CgroupRoot` (default `"/sys/fs/cgroup"`) and return `ok = false` without falling back to `ps` process counts or `RLIMIT_NPROC` approximations (for example on macOS).
2. **Diagnostic guidance only - never an automatic process killer.** Under owner ruling [`OQ-TW2`](../../design/tillr-watch.md#OQ-TW2) and [`D-TW48`](../../design/tillr-watch.md#D-TW48), `drain-cgroup-pids-high` executes no automated kill; its guidance directs the responder to inspect `/proc` by PID, PPID, thread count, and `TILLR_ROOT_RUN_ID` / `TILLR_RUN_ID` and end only verified runaway PIDs individually.
3. **No false alarms on healthy multi-lane load.** Under [`D-TW64`](../../design/tillr-watch.md#D-TW64) and [`D-TW73`](../../design/tillr-watch.md#D-TW73), the `50%` firing threshold (`16,384` of `32,768` kernel tasks) sits `3.48x` above the measured 10-lane drain + gate peak (`4,698` tasks, `14%`, measured 2026-11-29) while preserving half the container budget for response; `[rule.variables]` exposes `cgroup_path`, `pids_max`, and `utilization_pct` for scoped silences, and `[rule.guidance]` never calls a firing alert `"expected"`.
4. **Zero added `Loop` fields or mutexes.** Cgroup sampling state (`lastCgroupPidsAt`, `hasCgroupBaseline`, `lastForkFailuresMax`) lives on `ProcessCPUSnapshot` in `tools/tillr-drain/internal/procguard/process_cpu.go`, keeping `tools/tillr-drain` compliant with `TestArchitecture`.

### What this mechanism does not cover

- **Hard per-run `pids.max` isolation:** Delegating a writable cgroup v2 subtree into `yolo-jail` so each `tillr-run exec` receives its own per-run `pids.max` cap and `cgroup.kill` teardown remains open for the owner in [`OQ-PSB1`](../../design/process-slot-bounds-and-run-reaping.md#OQ-PSB1) (`process-slot-bounds-and-run-reaping.md`).
- **Process CPU tracking:** Per-daemon CPU ticks (`drain.process-cpu`) are sampled separately by `RecordProcessCPUIfDue` in `tools/tillr-drain/internal/procguard/process_cpu.go`.

---

## 2. Recorded fact: `drain.cgroup-pids`

`CgroupPidsKind = "drain.cgroup-pids"` is registered in `tools/tillr-drain/internal/procguard/cgroup_pids.go` via `event.Register(CgroupPidsKind, drainmodel.Utility)`, re-exported in `tools/tillr-drain/drain/procguard_bridge.go`, and listed in `tools/tillr/eventcontract/contract.json`.

`RecordProcessCPUIfDue` (`tools/tillr-drain/internal/procguard/process_cpu.go`) invokes `recordCgroupPidsIfDue` on the loop's startup baseline and once every minute (`processCPUInterval`) thereafter. `recordCgroupPidsIfDue` resolves `<procRoot>/<selfPID>/cgroup` (`0::<relpath>`) under `CPUTrackerParams.CgroupRoot` (default `"/sys/fs/cgroup"`), reads `pids.current`, `pids.max`, optional `pids.peak` (kernel `6.2+`; `0` when absent), and `pids.events` (`max <N>`), and appends one sample via `telemetrydb.AppendSample` with `ObjectType: "cgroup"`, `ObjectID: sample.CgroupPath`, and `SubjectKey: sample.CgroupPath` into `.tillr/telemetry.db` (read during watch evaluation by `readTelemetryObservations` / `isTelemetryKind` in `tools/tillr/watch/telemetry_source.go`). Write errors are reported via `Reportf` without stopping the loop.

| Field | Go / JSON type | Meaning |
| :--- | :--- | :--- |
| `session_id` | `string` | `tillr-drain` loop session ID recording the sample (or `"loop"` if unset). |
| `cgroup_path` | `string` | Canonical cgroup v2 directory read (for example `"/sys/fs/cgroup"`). |
| `limited` | `bool` | `true` when `pids.max` holds a finite positive integer; `false` when `pids.max` is `"max"`. |
| `pids_current` | `int64` | Kernel tasks (processes plus OS threads) currently live in `cgroup_path`. |
| `pids_max` | `int64` | Finite task limit from `pids.max` (`0` when `limited == false`). |
| `pids_peak` | `int64` | Kernel `pids.peak` high-water mark (`0` when absent). |
| `utilization_pct` | `int64` | Integer percentage `(pids_current * 100) / pids_max` when `limited == true`, else `0`. |
| `utilization_bps` | `int64` | Integer basis points `(pids_current * 10000) / pids_max` when `limited == true`, else `0`. |
| `fork_failures_max` | `int64` | Cumulative `max` counter from `pids.events` (`0` if absent). |
| `fork_failures_max_delta` | `int64` | Increase in `fork_failures_max` since the previous sample in this loop session (`0` on startup baseline). |

> [!WARNING]
> Keep every numeric field in `CgroupPidsFact` an `int64` JSON integer, and keep the fork-failure clause on `fork_failures_max_delta` rather than `fork_failures_max`. Relational operators (`<`, `<=`, `>`, `>=`) in `tools/tillr/watch/expression.go` parse operands through `integer(...)` (`json.Number.Int64()`), so a decimal float `utilization_pct` would silently fail to match. Meanwhile, `pids.events` `max` is monotonic for the container's lifetime, so alerting on the cumulative counter would keep the episode stuck open forever after one historical refusal.

---

## 3. Watch rule: `drain-cgroup-pids-high`

`tools/tillr-watch/rules/drain-cgroup-pids-high.toml` evaluates `drain.cgroup-pids` using the unwindowed `predicate_match` pattern (`tools/tillr/watch/rules.go`, [`D-TW50`](../../design/tillr-watch.md#D-TW50), [`D-TW84`](../../design/tillr-watch.md#D-TW84)):

- **One episode per cgroup (`group_by = "cgroup_path"`):** Opens at most one active episode per cgroup path while utilization stays elevated rather than re-notifying on every 1-minute sample ([`D-TW5`](../../design/tillr-watch.md#D-TW5)).
- **Immediate fire and automatic resolution:** Opens on the first sample with `(event.limited == true and event.utilization_pct >= 50) or event.fork_failures_max_delta > 0`, catching both sustained climbs and sub-minute spikes that trigger a kernel fork refusal between samples; clears automatically (`condition-cleared`) once `(event.limited == false or event.utilization_pct < 50) and event.fork_failures_max_delta == 0`.
- **High-severity escalation delivery:** Because exhausting `pids.max` kills `tillr-drain` and the attached operator session together, delivery sets `severity = "high"`, `remediation = "escalate"`, `receiver = "operator-session"`, and `also_notify = ["subscribers"]`.
- **Verification coverage:** `TestCgroupPidsRegistrationAndParsing` and `TestCgroupPidsCadenceAndDeltaRecording` (`tools/tillr-drain/internal/procguard/cgroup_pids_test.go`) verify finite and `"max"` `pids.max`, missing `pids.peak`, startup baseline (`fork_failures_max_delta == 0`), and 1-minute cadence/delta recording; `TestDrainCgroupPidsHighRule` (`tools/tillr-watch/cgroup_pids_rule_test.go`) verifies rule lint (`tillr watch lint`), silence at normal 10-lane load and unlimited `pids.max`, opening/deduplication/resolution across the `50%` threshold, and opening/clearing on `fork_failures_max_delta` spikes.

---

## 4. Current values

Verified at `98dca32c183193dc0dc46c4dc4de9defdf707481`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Event kind | `"drain.cgroup-pids"` (`CgroupPidsKind`) | `tools/tillr-drain/internal/procguard/cgroup_pids.go`, `tools/tillr/eventcontract/contract.json` |
| Default cgroup root | `"/sys/fs/cgroup"` (`defaultCgroupRoot`, overridable via `CPUTrackerParams.CgroupRoot`) | `tools/tillr-drain/internal/procguard/cgroup_pids.go` |
| Rule `id` | `"drain-cgroup-pids-high"` | `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` |
| `scope` / `severity` | `"core"` / `"high"` | `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` |
| `variables` | `cgroup_path`, `pids_max`, `utilization_pct` | `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` |
| `reads.events` | `["drain.cgroup-pids"]` | `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` |
| `group_by` / `pattern` | `"cgroup_path"` / `"predicate_match"` (unwindowed) | `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` |
| `match` | `'(event.limited == true and event.utilization_pct >= 50) or event.fork_failures_max_delta > 0'` | `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` |
| `clear_when` | `'(event.limited == false or event.utilization_pct < 50) and event.fork_failures_max_delta == 0'` | `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` |
| `delivery` | `remediation = "escalate"`, `receiver = "operator-session"`, `also_notify = ["subscribers"]` | `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` |

---

## 5. Why it's this way

This operator-request and designer decision explains choices a maintainer might otherwise undo; the owner may overturn it.

| ID | Ruling |
| :--- | :--- |
| <a id="D-TW-CPH1"></a>**[D-TW-CPH1](#D-TW-CPH1)** | **Operator request and designer decision (not an owner ruling; owner may overturn):** Watch `drain.cgroup-pids` (`CgroupPidsFact` integer payload fields `pids_current`, `pids_max`, `pids_peak`, `utilization_pct`, `utilization_bps`, `fork_failures_max`, `fork_failures_max_delta`, boolean `limited`, and `cgroup_path`, registered in `tools/tillr-drain/internal/procguard/cgroup_pids.go` and `tools/tillr/eventcontract/contract.json`) with shipped rule `tools/tillr-watch/rules/drain-cgroup-pids-high.toml` (`severity = "high"`, `scope = "core"`, `remediation = "escalate"`, `receiver = "operator-session"`, `also_notify = ["subscribers"]`) using unwindowed `predicate_match` grouped by `cgroup_path`, opening when `(event.limited == true and event.utilization_pct >= 50) or event.fork_failures_max_delta > 0` (`16,384 / 32,768` - `3.48x` above the 2026-11-29 10-lane peak of `4,698` while preserving half the container budget, rejecting an `85%` threshold that leaves less than one test burst of headroom, rejecting cumulative `fork_failures_max`, which never resets, and rejecting rolling-window `consecutive_count`, which delays alerting by 5–10 minutes and clears falsely if the loop pauses longer than the window) and clearing when `(event.limited == false or event.utilization_pct < 50) and event.fork_failures_max_delta == 0`. |
