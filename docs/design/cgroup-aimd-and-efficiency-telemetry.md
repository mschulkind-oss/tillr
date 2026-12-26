---
title: "Cgroup-scoped game-theory AIMD and decomposed load-invariant throughput, CPU, and conflict telemetry"
status: draft
stage: DESIGN
updated: 2026-12-25
tags:
  - tillr
  - tillr-drain
  - tillr-view
  - aimd
  - cgroup
  - telemetry
  - observatory
  - design
summary: "Upgrades tillr-drain's local AIMD controller from host-wide PSI to jail-local cgroup v2 signals targeting a positive CPU-pressure band, and extends the landed tillr-view efficiency engine with jail CPU, starvation, risk-zone and conflict metrics that say when a number is measured, estimated, partial or unavailable."
next: "Rule OQ-AIMD1 (adaptive lane ceiling vs. operator-set ordinary_lanes) and OQ-AIMD2 (jail-local CPU pressure target band vs. Ruling 3.8 rails) before cutting build slices."
depends-on:
  - ../reference/operating-rulings.md
  - ./drain-efficiency-metrics.md
  - ./observatory-control-room.md
  - ../reference/load-invariant-test-budgets-and-slowness-profiling.md
  - ../reference/observatory-redesign.md
related:
  - ./tillr-live-drain-config.md
  - ./constant-time-critical-paths.md
  - ./tiered-storage-and-event-compaction.md
vantage:
  status-chip: true
---

# Cgroup-scoped game-theory AIMD and decomposed load-invariant throughput, CPU, and conflict telemetry

**Status:** 2026-12-25. Nothing built for v2. The v1 AIMD controller and the landed first part of [`drain-efficiency-metrics.md`](./drain-efficiency-metrics.md) were re-verified at `1738d90b`; the run-ID and heavy-proof facts were checked at `9b626ddf`, where the other cited code is unchanged. Drafted from saved idea [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt).

> **In short.** Today `tillr-drain`'s AIMD controller reads host-wide `/proc/pressure/{cpu,memory}`, cannot scale above a static `ordinary_lanes` cap after a test suite speeds up, and logs decisions only as text. `tillr-view efficiency` now reports landing rate, utilization, retries and spend, but nothing about CPU, starvation or merge conflicts, so it cannot separate a faster test suite from more lanes or a noisy neighbor. Reading jail-local cgroup v2 signals to target a small positive `cpu.pressure some` band lets each jail claim its Linux CFS fair share, and extending the landed efficiency engine factors `landings/hr` into jail CPU harvested, CPU per landing, CPU goodput, and conflict tax.

**Why it matters.** An agentic drain alternates between network-bound LLM turns (~0% local CPU) and intense local CPU bursts (`build`, `test`, `gate`). Too few lanes leave host cores idle while agents wait on API responses; too many lanes stack CPU runqueues, slow wall-clock gates, cool prompt caches, and increase merge conflicts without adding CPU throughput. Worse, reacting to host-wide CPU pressure causes a polite jail to back off whenever a sibling jail runs a heavy build, surrendering its Linux CFS (`cpu.weight`) fair share. Without decomposed backward-looking telemetry, neither the whale nor coding agents can tell whether a `landings/hr` shift came from a 50% faster test suite, a lane-count change, a noisy sibling jail, or rising merge conflicts.

**The shape.** One jail-local **cgroup v2 sampler** feeds a pure **AIMD v2 controller** that records structured `drain.cgroup-aimd` samples into Tier-2 `telemetry.db`. The existing efficiency engine in `tools/tillr-view` gains CPU, risk-zone and conflict groups, so the CLI, the planned `GET /api/v1/efficiency` route, the Observatory and compact `running`/`statusline` fields all read one computation.

**Cost.** Replaces host-wide PSI reads in [`tools/tillr-drain/internal/aimd/psi.go`](../../tools/tillr-drain/internal/aimd/psi.go), extends `aimd.Controller` and `Loop.evaluateAIMDWith`, adds one Tier-2 sample kind and one counter rollup table, keeps raw `drain.lane-cpu` rows longer, and adds `trunk_commits_elapsed` and jail CPU receipts to landing and run-start events. It waits on two owner policy rulings ([`OQ-AIMD1`](#OQ-AIMD1), [`OQ-AIMD2`](#OQ-AIMD2)).

**Start at [Section 2](#2-cgroup-scoped-aimd-v2-controller-d-aimd1-d-aimd2)** for the jail-local controller and non-cgroup fallback contract, and **[Section 3](#3-decomposed-load-invariant-telemetry-d-aimd3-d-aimd4)** for the counter evidence rules, the CPU budget, and the metric catalog.

**Needs your ruling:** [`OQ-AIMD1`](#OQ-AIMD1), [`OQ-AIMD2`](#OQ-AIMD2).

**Reads with:** [`cgroup-aimd-and-efficiency-telemetry-plan.md`](./cgroup-aimd-and-efficiency-telemetry-plan.md) (the implementation plan seed - incomplete while [`OQ-AIMD1`](#OQ-AIMD1) and [`OQ-AIMD2`](#OQ-AIMD2) are open), [`drain-efficiency-metrics.md`](./drain-efficiency-metrics.md) (the efficiency engine, CLI face, HTTP route and Pulse card this design extends), [`operating-rulings.md` Section 3.8](../reference/operating-rulings.md#38-time-goodput-decentralized-aimd-lane-control-and-warm-cache-pre-pause-compaction) (current v1 AIMD ruling), [`observatory-control-room.md`](./observatory-control-room.md) (existing Control Room cards), and [`load-invariant-test-budgets-and-slowness-profiling.md`](../reference/load-invariant-test-budgets-and-slowness-profiling.md) (existing `cpu_time_ms` accounting).

**Terms.**

- **Jail accounting root** *(coined here)*: the one cgroup v2 directory that contains the drain process and every process it starts, and no sibling jail. Its `cpu.stat`, `cpu.pressure` and `memory.*` files therefore describe this whole jail. [Section 2.1](#21-architecture-jail-local-sampler-pure-controller-and-telemetry-pipeline-d-aimd1) says how to find it.
- **CFS fair-share target** *(coined here)*: the control objective of keeping jail-local `cpu.pressure some` positive while eligible work is queued and hard memory and I/O rails are healthy, because Linux CFS grants a jail its `cpu.weight` share only while it has runnable tasks.
- **Counter reading** *(coined here)*: one recorded pair of a timestamp and the jail's cumulative `usage_usec` at that instant.
- **Continuous segment** *(coined here)*: a run of counter readings with one `cgroup_id`, a counter that never decreases, and no gap between neighbors longer than `max_sample_gap_ms`.
- **Landed attempt** *(coined here)*: the whole numbered try that a successful landing came from, with all of its workflow nodes, restarts and resumes. [Section 3.2](#32-cpu-budget-reconciliation-and-decomposed-metrics-d-aimd4) says how runs map to it.
- **CPU budget** *(coined here)*: the split of the CPU a jail measurably used over an interval into categories that add up to that total. It *reconciles* when the attributed categories do not exceed the measured total.
- **CPU-budget identity** *(coined here)*: $\text{landings/hr} = (\text{jail CPU-sec/hr} / \text{productive CPU-sec per landing}) \times \text{CPU goodput}$, claimed only for a budget that reconciles.
- **Risk-zone jail CPU** *(coined here)*: the jail CPU used between an item's run start and its landing, a load-invariant measure of how much work this jail did while the branch was open.

---

## 1. Ground truth on `1738d90b` and standing constraints

### 1.1 Standing owner rulings that bound this design

Four standing owner rulings in [`docs/reference/operating-rulings.md`](../reference/operating-rulings.md) and [`docs/reference/observatory-redesign.md`](../reference/observatory-redesign.md) govern this work:

1. **Throughput over latency and permissive CPU oversubscription ([Section 0.3](../reference/operating-rulings.md#03-pooling-file-churn-and-cpu-oversubscription), [Section 1.3](../reference/operating-rulings.md#13-throughput-over-latency)).** Optimize total queue throughput rather than single-item latency; report gate speed in load-invariant CPU time; do not collapse lanes on moderate CPU pressure when memory, I/O, and throughput are healthy.
2. **Lane-target sanctity ([Section 1.4](../reference/operating-rulings.md#14-standing-restart-authority-and-lane-target-sanctity)).** Never lower an owner-set lane target without asking; machine-local targets live in `.tillr/state.db` via `tillr-drain scale`. Any adaptive ceiling above an operator target directly touches this boundary and is put to the owner in [`OQ-AIMD1`](#OQ-AIMD1).
3. **Decentralized multi-jail AIMD ([Section 3.8](../reference/operating-rulings.md#38-time-goodput-decentralized-aimd-lane-control-and-warm-cache-pre-pause-compaction)).** Multiple independent jails share one host with zero cross-jail coordination; host `cpu.weight` determines weighted fairness. Amending its compiled `85%`/`92%` CPU PSI rails to a jail-local positive `cpu.pressure some` target band is put to the owner in [`OQ-AIMD2`](#OQ-AIMD2).
4. **Truthful observability, no silent fallbacks, and Observatory usage without dollar prices (`R-TW-DR2`, [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way), [Section 3.10](../reference/operating-rulings.md#310-every-alarm-names-its-responder-or-it-is-not-an-alarm)).** Missing cgroup signals or non-Git metrics must report explicitly as `unavailable` or `not_applicable`, never silently `0`. Observatory HTML pages show usage and dimensionless percentages rather than dollar prices ([`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way)), while CLI `--json` reports provider-reported USD with explicit partial/unknown coverage (never estimated prices). Any future telemetry watch rule must name its responder.

### 1.2 Verified state and gaps on `1738d90b`

Inspected directly across `docs/` and `tools/` on `1738d90b`, with the last two points of item 5 added from `9b626ddf`:

1. **Host-wide PSI reads and collapsed availability in `internal/aimd`:**
   - `ReadHostPSI` in [`tools/tillr-drain/internal/aimd/psi.go`](../../tools/tillr-drain/internal/aimd/psi.go) reads `/proc/pressure/cpu` and `/proc/pressure/memory` (host-wide, vulnerable to sibling-jail interference) and prefers `/sys/fs/cgroup/io.pressure` only for I/O. It parses only `some avg60`, ignoring `full`, `avg10`, `cpu.stat` `usage_usec`, `memory.current`, `memory.max`, and `nproc`.
   - `PSIReadings.Available` is a single conjunction (`cpuAvailable && ioAvailable && memAvailable`), and unread files silently return `0` with no per-signal provenance.
2. **Static ceiling, log-only observability, and missing inputs in `drain/live_scale.go`:**
   - `Loop.evaluateAIMDWith` in [`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go) samples at most once per `15s` (`aimdSampleInterval`), moves the target between the live floor (`ordinaryLaneFloor`, the saved `min_lanes` or `1`) and the saved ordinary lane count, never above it, logs only text on changes (`loop: aimd ...`), and emits **no** structured telemetry sample.
   - `aimd.Signals` has no eligible-work count, memory headroom, CPU usage counter, or conflict rate.
3. **Reusable cgroup v2 substrate already exists (unconnected to AIMD):**
   - `resolveSelfCgroupDir` in [`tools/tillr-drain/internal/procguard/cgroup_pids.go`](../../tools/tillr-drain/internal/procguard/cgroup_pids.go) already locates the unified `0::` self cgroup and writes `drain.cgroup-pids` into Tier-2 `telemetry.db`.
   - `readCgroupCPUStat` in [`tools/tillr/stallwatch/cpu_linux.go`](../../tools/tillr/stallwatch/cpu_linux.go) already parses `usage_usec` from `cpu.stat`.
   - `InitProcessPriority` in [`tools/tillr-drain/internal/procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go) places child work in per-class subgroups. **It can also move the drain itself:** when it sets up delegation (`tryInitCgroupPriority`), it moves the processes of the drain's own cgroup into a `supervisor` child. After that, `/proc/self/cgroup` names `supervisor`, whose counters cover the drain and none of its workers, so a sampler that simply reads its own cgroup would report almost no CPU.
4. **A `tillr-view efficiency` engine has landed, without CPU or conflict metrics:**
   - `computeEfficiency` in [`tools/tillr-view/efficiency.go`](../../tools/tillr-view/efficiency.go) and the `efficiency` face in [`tools/tillr-view/efficiency_cli.go`](../../tools/tillr-view/efficiency_cli.go) implement the first task of [`drain-efficiency-metrics.md`](./drain-efficiency-metrics.md): arbitrary `--window`, `--since`, `--until` and `--bucket 1h|6h|1d` ranges, landing rate, lane utilization, median landed build duration, retry multiplier, spend and token goodput, and top non-landed leaks. The capacity timeline (`ef1b`), `GET /api/v1/efficiency` (`ef2`) and the Pulse card (`ef3`) are still owed in its [build plan](./drain-efficiency-metrics-plan.md).
   - It reports no jail CPU, CPU per landing, starvation, risk zone, clean-apply rate or conflict tax. `projectControlRoomEfficiencySQL` in [`tools/tillr-view/control_room_metrics.go`](../../tools/tillr-view/control_room_metrics.go) has a gate CPU median, but only over fixed `24h` and `7d` rows.
   - `item-request-dbf0fd90cc` is not named in any tracked file except the saved idea and this design. The idea describes it as "`tillr-view efficiency` + Observatory card", which is exactly the scope of [`drain-efficiency-metrics.md`](./drain-efficiency-metrics.md), so this design treats that document as the request's design.
5. **CPU records overlap, and most are short-lived:**
   - `RecordLaneCPU` in [`tools/tillr-drain/internal/storelog/lane_cpu.go`](../../tools/tillr-drain/internal/storelog/lane_cpu.go) writes one `drain.lane-cpu` row per executed step, including gate steps and heavy proofs. `drain.fast-gate-timing` and `drain.heavy-progress` record the same gate and proof CPU again, so adding the three streams counts it twice.
   - Proof, rolling-check and roll rows are recorded against lane `trunk` with no item. That CPU serves several landings at once and cannot be charged to one item.
   - Raw Tier-2 samples are pruned after 24 hours (`RawRetentionWindow` in [`tools/tillr-drain/internal/telemetrydb/telemetrydb.go`](../../tools/tillr-drain/internal/telemetrydb/telemetrydb.go)). Rollups keep per-category sums for `drain.lane-cpu` but lose the item, so CPU goodput cannot be computed for older windows today.
   - One attempt has many run IDs. `workflowNodeRunID` in [`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go) gives each workflow node its own, and restarts and resumes add more, while a landing receipt has one `run_id`. `tillr-view efficiency` links runs and landings by item only and has no notion of an attempt.
   - `settleDetachedHeavyProof` in [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go) writes the heavy-proof record without a start time, unlike the other `recordLaneCPU` callers in that package. The supervisor in [`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_proof_supervisor.go) knows it (`HeavyProofFace.StartedAtMS`) but leaves it out of its result, `HeavyProofDone`. The same function writes the record before `checkRestartAdmission`, and `AppendSample` does not remove duplicates, so a restart at that moment counts one proof twice.
6. **Landing receipts lack risk-zone fields:** `Landing` in [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go) records `base_sha`, `trunk_before`, `trunk_after` and `result`, but no count of trunk commits elapsed and no jail CPU reading.

---

## 2. Cgroup-scoped AIMD v2 controller (`D-AIMD1`, `D-AIMD2`)

### 2.1 Architecture: jail-local sampler, pure controller, and telemetry pipeline (`D-AIMD1`)

*Designer's decision (from saved idea [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt)); the owner may overturn this. Adaptive ceiling policy is in [`OQ-AIMD1`](#OQ-AIMD1) and target band thresholds are in [`OQ-AIMD2`](#OQ-AIMD2).*

```mermaid
flowchart LR
    cg["Jail accounting root (cgroup v2): cpu.stat, cpu.pressure, memory.current, memory.max, memory.pressure, io.pressure + nproc"] --> samp["CgroupSampler (effectful shell; Linux cgroup v2 or non-cgroup adapter)"]
    q["Store & Telemetry inputs: eligible_work, GateSem queue_wait, FastGateTiming stretch, run.finish TTL gaps, land.landing conflict_rate_15m"] --> ctrl["Pure aimd.Controller.Update(at, bounds, Signals)"]
    samp --> ctrl
    ctrl --> eff["Effective ordinary lane target in [min_lanes, ceiling]"]
    ctrl --> tdb["Tier-2 telemetry.db: drain.cgroup-aimd samples + 5m/1h/1d counter rollups"]
    tdb --> proj["Existing efficiency engine (computeEfficiency in tools/tillr-view), extended"]
    core["state.db: runs, land.landing; telemetry.db: drain.lane-cpu"] --> proj
    proj --> cli["tillr-view efficiency (text and --json)"]
    proj --> api["GET /api/v1/efficiency, Drain Efficiency card, /performance"]
    proj --> run["tillr-view running --json, status, statusline"]
```

- **Finding the jail accounting root:**
  - Resolve it once at loop startup, **before** `InitProcessPriority` runs, starting from `resolveSelfCgroupDir` in [`tools/tillr-drain/internal/procguard/cgroup_pids.go`](../../tools/tillr-drain/internal/procguard/cgroup_pids.go) and keeping the `CgroupMountRoot` and `ProcSelfCgroupPath` test overrides on `Loop`.
  - If the drain's own cgroup is a `supervisor` directory that an earlier tillr process created, the root is its parent. A restarted loop inside the same container starts in that state.
  - If the class subgroups would be created outside the drain's own cgroup, beside it under a shared parent, no single directory covers this jail alone. Report the cgroup fields as `unavailable` with reason `no_single_accounting_root`; do not read the shared parent, which may include siblings.
  - If no class subgroups are created (the POSIX nice fallback), children stay in the drain's own cgroup, which is then the root.
  - **Never silently fall back to host-wide `/proc/pressure/cpu` or `/proc/pressure/memory`** for the game-theory control signal: falling back silently to host-wide CPU PSI would re-introduce the exact multi-jail surrender trap (`R-TW-DR2`). If `<jail_cgroup>/cpu.pressure` is unreadable, mark `cpu_psi` as `unavailable` and enter the explicit non-cgroup contract in [Section 2.3](#23-non-cgroup-and-non-linux-portability-contract-d-aimd2).
- **Per-signal provenance (replacing single `PSIAvailable bool`):**
  Every sampled resource carries an explicit status (`measured`, `unavailable`, `unreadable`) and source path:
  - `cpu_usage_usec` (`cpu.stat` `usage_usec`, cumulative) plus `cgroup_id`, which combines the kernel boot ID with the directory's device and inode, so a recreated cgroup or a reboot always changes it
  - `cpu_some_avg10`, `cpu_some_avg60`, `cpu_full_avg10`, `cpu_full_avg60` (`cpu.pressure`, validated finite in `[0, 100]`)
  - `mem_current_bytes`, `mem_max_bytes` (`memory.current`, `memory.max`; `"max"` recorded as `mem_limited: false` rather than `0`)
  - `mem_some_avg60`, `mem_full_avg60` (`memory.pressure`, validated finite in `[0, 100]`)
  - `io_some_avg60` (`io.pressure`, validated finite in `[0, 100]`)
  - `nproc` (`runtime.NumCPU()` plus effective `cpu.max` quota cores when `cpu.max` is finite, exposed as `host_nproc` and `quota_cores`)

### 2.2 Pure controller state machine, signals, and invariants (`D-AIMD1`)

*Designer's decision; the owner may overturn this. Ceiling authority waits on [`OQ-AIMD1`](#OQ-AIMD1); CPU pressure band waits on [`OQ-AIMD2`](#OQ-AIMD2).*

`aimd.Controller.Update(at time.Time, bounds Bounds, sig Signals) Decision` stays a pure, lock-safe, zero-I/O function. Beyond existing `GateQueueWaitP50`, `WallCPUStretch`, and `PromptCacheTTLMisses`, `Signals` adds:

- `EligibleOrdinaryWork int` — count of ready ordinary items that could start now if a lane were free. Items held back by a backend, seat or work cap do not count, because another lane would not start them. **Zero eligible work never triggers scale-up**, preventing lane target drift during quiet queues.
- `MemHeadroomPct *float64` — `(mem_max - mem_current) / mem_max * 100` when `memory.max` is finite (`nil` when unlimited or unavailable).
- `ConflictRate15m *float64` — fraction of `land.landing` first attempts in the trailing 15 minutes (`min_samples >= 4`) that ended in `squash-conflict` (`nil` on non-Git charters or insufficient samples).

**Control rules and explicit safety precedence (subject to [`OQ-AIMD1`](#OQ-AIMD1) and [`OQ-AIMD2`](#OQ-AIMD2)):**

Sustained positive `cpu.pressure some` is a **closed-loop measured target** (tracked via time-weighted `cpu_starvation_pct` and restored by `+1` recovery whenever pressure drops below `TargetLow` with healthy safety rails), **not** an absolute guarantee that checking `cpu_some_avg60` before a decrease can enforce. To eliminate any conflict when CPU pressure is low while memory or I/O is near exhaustion, the controller separates **hard safety rails** from **soft quality/CPU-oversubscription rails**:

1. **Hard safety rails (unconditional precedence over CPU feeding, even when `cpu_some_avg60 <= TargetLow`):**
   - **Memory headroom guard (default `< 15%` hold, `< 8%` congested)** OR **cgroup `memory.pressure some avg60`** (`>= 5%` hold, `>= 15%` congested) OR **`io.pressure some avg60`** (`>= 5%` hold, `>= 15%` congested): preventing OOM kills and disk thrashing takes unconditional priority over keeping CPU queued, stepping lanes down (`floor(target * 0.75)`, bounded below by `min(bounds.MinLanes, bounds.MaxLanes)`) regardless of current `cpu_some_avg60`.
2. **Soft quality & CPU-oversubscription rails (governed by [`OQ-AIMD2`](#OQ-AIMD2)):**
   - **Conflict-rate rail (Git charters only, `min_samples >= 4`):** rising trailing conflict rate (`>= 20%` hold, `>= 35%` soft ease-back) halts upward expansion and eases back when excess parallel lanes collide on `main`.
   - **Gate queue wait & prompt-cache TTL guard:** preserved from Ruling 3.8 (`15s`/`60s` gate wait p50; `>0`/`>=3` TTL gaps), with `WallCPUStretch` (`1.5×`/`3.0×`, `total_cpu_ms >= 1000`) corroborated by jail-local PSI when available.
   - **Self-inflicted CPU oversubscription:** high jail-local `cpu.pressure some` corroborated by `full` (`some >= 60%` AND `full >= 10%` under [`OQ-AIMD2`](#OQ-AIMD2) Option A) triggers gentle multiplicative ease-back (`floor(target * 0.75)`).
   - **How soft rails interact with low CPU pressure:** When `cpu_some_avg60 <= TargetLow`, soft quality/CPU ease-back holds instead of decreasing (under [`OQ-AIMD2`](#OQ-AIMD2) Option A), avoiding voluntary CFS-share surrender for non-fatal latency while hard memory/I/O rails remain free to decrease immediately. If any decrease still causes `cpu_some_avg60` to fall below `TargetLow` on subsequent ticks, closed-loop feedback scales back up `+1` per cooldown as soon as the triggering rail clears.
3. **Game-theory CPU feeding (when all hard and soft rails are green):**
   - **Starved (`cpu_some_avg60 < TargetLow` AND `EligibleOrdinaryWork > 0`):** additive increase `+1` per cooldown (`30s` default) up to `bounds.MaxLanes`. Automatically harvests freed CPU when a test suite becomes 50% faster or when sibling jails go quiet.
   - **Target band (`TargetLow <= cpu_some_avg60 <= TargetHigh`, or moderate `some` with low `full`):** hold current target so ~1–2 CPU bursts remain runnable and Linux CFS delivers 100% of idle host cores and full `cpu.weight` fair share under contention.
4. **One-writer ownership and concurrency:**
   - `tillr-drain` loop is the sole runtime evaluator of `aimd.Controller` and sole writer of `drain.cgroup-aimd` telemetry samples.
   - AIMD adjusts only the **in-memory effective ordinary lane limit**; it **never** mutates saved `ordinary_lanes` in `drain_runtime_config` (preserving Ruling 1.4). Express lanes and document desks remain outside ordinary AIMD throttling (`effectiveRotationLanes`).
   - All cgroup file reads occur outside any SQLite `ReadTx` (preserving `TestCheckpointRetry` / `checkpoint_retry_test.go`).
   - Manual `tillr-drain scale --lanes N` (or `--min-lanes N`) updates `bounds` immediately on the next pass, clamping the effective target into `[min(MinLanes, MaxLanes), MaxLanes]` without losing controller telemetry history. As in v1's `UpdateWithFloor`, a saved floor of `0` is valid.

### 2.3 Non-cgroup and non-Linux portability contract (`D-AIMD2`)

*Designer's decision (from saved idea [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt) and `R-TW-DR2`); the owner may overturn this.*

Define a small `ResourceSampler` interface in `tools/tillr-drain/internal/aimd/` with two explicit implementations compiled via Go build tags:

| Environment | Implementation | Signals provided | Behavior & truthfulness |
| :--- | :--- | :--- | :--- |
| **Linux with cgroup v2 (`cpu.stat` + `cpu.pressure` readable at a jail accounting root)** | `CgroupV2Sampler` (`cgroup_linux.go`) | Jail-local `cpu.stat`, `cpu.pressure` (`some`/`full`), `memory.current`/`memory.max`, `memory.pressure`, `io.pressure`, `nproc` | Full AIMD v2, plus `effective_cores_used`, `cpu_starvation_pct` and `risk_zone_jail_cpu_sec` with the evidence rules of [Section 3.1](#31-sampling-storage-counter-preserving-rollups-and-landing-receipts-d-aimd3). |
| **macOS, BSD, or Linux without cgroup v2 pressure/stat** | `PortableFallbackSampler` (`cgroup_other.go` + runtime fallback when cgroup files absent) | `nproc` only from OS; all cgroup fields explicitly `status: "unavailable"` (never `0`). Controller uses local delay/contention signals (`WallCPUStretch`, `GateQueueWaitP50`, `PromptCacheTTLMisses`, `ConflictRate15m`) | Emits `sampler_mode: "delay-only-no-cgroup"` on every `drain.cgroup-aimd` sample. Never fakes `0%` CPU pressure to trigger blind scale-up above baseline: without cgroup `cpu.pressure`, upward expansion stops at `bounds.BaselineLanes` (still recovering back up to baseline after delay congestion clears). |

---

## 3. Decomposed load-invariant telemetry (`D-AIMD3`, `D-AIMD4`)

### 3.1 Sampling storage, counter-preserving rollups, and landing receipts (`D-AIMD3`)

*Designer's decision (applying [`tiered-storage-and-event-compaction.md`](./tiered-storage-and-event-compaction.md) and [`constant-time-critical-paths.md`](./constant-time-critical-paths.md)); the owner may overturn this.*

This settles the idea's sampling question cleanly on the repository's existing Tier-2 telemetry architecture without bloating `state.db`'s append-only `events` table:

1. **Periodic `drain.cgroup-aimd` samples in Tier-2 `telemetry.db`.** On every AIMD tick (`aimdSampleInterval`, `15s`), `tillr-drain` writes one compact row into `telemetry_samples`, the table that already holds `drain.cgroup-pids`, `drain.fast-gate-timing` and `drain.lane-cpu`. The payload carries `sampler_mode`, `cgroup_id`, `cpu_usage_usec` (nullable), `host_nproc`, `quota_cores`, `cpu_some_avg10`, `cpu_some_avg60`, `cpu_full_avg60`, `mem_current_bytes`, `mem_max_bytes`, `mem_some_avg60`, `io_some_avg60`, `eligible_work`, `active_ordinary_lanes`, `conflict_rate_15m`, `wall_cpu_stretch`, `gate_queue_wait_p50_ms`, `ttl_misses`, `state`, `prev_target`, `target`, `baseline_lanes`, `max_lanes`, `target_low_pct`, `target_high_pct`, `changed` and `reason`. The row's timestamp is taken when `cpu.stat` is read, so the row is a counter reading.

2. **Time-weighted starvation.** For each pair of consecutive samples, let $\Delta t_i$ be the elapsed time and `max_sample_gap_ms = 3 * aimdSampleInterval` (`45s` by default).
   - If $\Delta t_i$ exceeds `max_sample_gap_ms` (missed ticks, a stopped loop, a suspended host), credit it to `unmeasured_gap_ms` and do **not** carry the earlier state across the gap.
   - Otherwise credit $\Delta t_i$ to `observed_ms`; if `s[i].eligible_work > 0`, also to `eligible_observed_ms`; if in addition `s[i].cpu_some_avg60 < s[i].target_low_pct`, also to `starved_ms`.
   - `cpu_starvation_pct = starved_ms / observed_ms * 100`, and `cpu_starvation_given_backlog_pct = starved_ms / eligible_observed_ms * 100`.

3. **Rollups keep real readings, one row per continuous segment.** The generic `telemetry_rollups` columns (count, sum, percentiles) cannot carry a counter. Add a counter rollup table with the same `5m`/`1h`/`1d` buckets and retention, holding one row per continuous segment inside each bucket: `first_ts_ms`, `last_ts_ms`, `cgroup_id`, `first_usage_usec`, `last_usage_usec`, `observed_ms`, `eligible_observed_ms`, `starved_ms`, and the first sample's eligible and starved flags. Segments in neighboring buckets join when they share a `cgroup_id`, the counter does not decrease, and the span between them is at most `max_sample_gap_ms`. A joined span is credited using the later segment's first-sample flags. Any other break is a gap or a reset and stays outside the covered interval.

4. **What a window query may claim.** Jail CPU over an interval is known only as the difference of two counter readings in one continuous segment. A window endpoint that merely lies near a sample, or on a nominal `5m`, `1h` or `1d` bucket edge, has no reading of its own: a bucket's first reading usually falls some seconds after its edge. Queries therefore never interpolate the counter. They use only segments whose first and last readings both lie inside `[since, until]`, and every cgroup-backed field reports one of four states:

   | State | When it applies | What is returned |
   | :--- | :--- | :--- |
   | **`exact`** | A recorded reading exists at `since` **and** at `until`, to the millisecond, and both belong to one continuous segment (one `cgroup_id`, no decrease, no gap over `max_sample_gap_ms`). | The difference of those two readings over the full window. |
   | **`partial`** | At least one segment lies inside the window, but an endpoint has no reading, or a gap, a reset or missing history interrupts it. | The value over the covered interval only, with `covered_from`, `covered_until`, `covered_ms`, `covered_pct`, `unmeasured_gap_ms`, `reset_count` and the reasons. |
   | **`estimated`** | The value contains wall-time proration of execution records ([Section 3.2](#32-cpu-budget-reconciliation-and-decomposed-metrics-d-aimd4)). | The value, the prorated amount, and the same coverage fields. |
   | **`unavailable`** | No segment lies inside the window, the sampler ran in `delay-only-no-cgroup` mode, or `telemetry.db` is unreadable. | `null` with a reason, never `0`. |

   A rolling `--window 24h` will normally be `partial` with `covered_pct` just under 100, because its endpoints rarely land on a sample. That is the intended honest answer. A caller who needs `exact` repeats the query with the returned `covered_from` and `covered_until`, which are real readings printed with millisecond precision; when they belong to one segment the second answer is `exact`. A bucketed query applies the same rule to each bucket. After raw samples are pruned, a rollup segment that crosses an endpoint is dropped whole, using the finest bucket size still retained, so coverage shrinks instead of a boundary being guessed.

5. **Item-level CPU survives past one day.** Keep raw `drain.lane-cpu` rows as long as the `1h` rollups (90 days) instead of 24 hours. They are written once per executed step, not once per tick, and they are the only record that ties CPU to an item. For a window that starts before the oldest retained row, the CPU budget is `unavailable` with reason `attribution_pruned`.

6. **Per-item receipts for risk-zone and conflict metrics:**
   - On `run.start` and on `land.landing` ([`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go)), record a counter reading: `jail_cpu_usage_usec`, `cgroup_id` and its timestamp. Omit it when cgroup v2 is unavailable. Two receipts with the same `cgroup_id` and a non-decreasing counter give an exact difference, because `cpu.stat` lives exactly as long as its cgroup.
   - On `land.landing` for Git charters only, record `trunk_commits_elapsed` (`git rev-list --count base_sha..trunk_before`, counted at landing time) and `attempt_index` (which landing attempt this is for the item in its current landing cycle). Later reads then need no Git history.

### 3.2 CPU budget, reconciliation, and decomposed metrics (`D-AIMD4`)

*Designer's decision (from saved idea [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt)); the owner may overturn this.*

Two questions need two separate numbers: where this jail's CPU went during a window, and how much CPU an average landed item cost over its whole life.

**1. The window CPU budget.** Let $W$ be the covered interval from [Section 3.1](#31-sampling-storage-counter-preserving-rollups-and-landing-receipts-d-aimd3): the time inside the requested window for which counter readings exist. $C_{\text{jail}}$ is the measured CPU over $W$. Everything below uses that same $W$, never the requested window when the two differ.

**Attributed CPU** comes from `drain.lane-cpu` alone. `drain.fast-gate-timing` and `drain.heavy-progress` repeat the same gate and proof CPU, so they supply per-check detail and are never added. Each record goes to exactly one category, judged by the item's state when the query runs:

| Category | CPU it holds |
| :--- | :--- |
| `productive_landed_cpu_sec` | Every run and step of a landed attempt, as defined below. |
| `landed_rework_cpu_sec` | All other runs of items that landed: earlier attempts that were refused, stalled or replaced, and helper runs that belong to no attempt. |
| `landed_unsorted_cpu_sec` | Items that landed under a receipt that does not say which attempt won. Normally zero. |
| `unlanded_cpu_sec` | Items closed without landing. |
| `in_flight_cpu_sec` | Items not yet finished. |
| `trunk_shared_cpu_sec` | Records with no item: heavy proofs, rolling checks and rolls, which serve several landings at once. |

**The landed attempt.** An *attempt* is one try at an item, numbered from 1 by the drain. It is not one run: each workflow node has its own run ID, and so does each restart or resume. The **landed attempt** *(coined here)* is the whole attempt that a successful landing came from: all of its workflow nodes, all restarts and resumes of those nodes, and its gate and landing steps. A `land.landing` receipt names only one of those runs, so it is used to find the attempt, never as the full list of winning runs.

- **How a run maps to its attempt.** Every run ID the drain gives an attempt starts with `run-<item>-a<N>`, where `N` is the attempt number and `<item>` is shortened for long item IDs. What follows names the part: `-n<J>` for a node, `-r<K>` for a resume, `-judge` for a judge, `-restart`, `-failover`, `-fresh` or `-interrupted` for a continuation, and a suffix for a revised graph. `N` stays the same across all of them ([`tools/tillr-drain/internal/drainmodel/run_id.go`](../../tools/tillr-drain/internal/drainmodel/run_id.go)). Read `N` from the receipt's `run_id` with the item-aware rule of `AttemptFromRunID` in that file. Every record of that item with the same `N` is productive.
- **Why not `node_runs`.** That table keeps one row for each item, attempt and node. A restart replaces the row's run ID and a resume deletes the rows of later nodes, so runs that used CPU are missing from it.
- **An item that landed more than once** has one landed attempt for each successful receipt.
- **A new attempt number means rework before it.** When a refusal, including a merge conflict, sends an item back under a new number, the earlier attempt is rework even if the new one continued its conversation or commits. This matches the saved words, which count retries as lost. Reader results that a retry reuses stay charged to the attempt that ran them, so rework can be slightly overstated.
- **A resume under the same number is productive.** `resumed_landed_cpu_sec` shows how much of the productive CPU came from `-r<K>` runs, so a reader who wants the stricter view can subtract it. It is a part of `productive_landed_cpu_sec`, not another category.
- **When the attempt is unknown.** If the receipt has no run ID, or one without an attempt number, only the run it names is productive. The item's other CPU goes to `landed_unsorted_cpu_sec`, and `cpu_goodput_pct` is then marked `lower_bound`. Nothing is guessed from times or lanes.

**Placing records in time.** A record that ran wholly inside one segment of $W$ counts in full and is *exactly placed*. A record that crosses an edge of $W$ has one CPU total and no record of when it was spent, so its share is **prorated** by wall-time overlap. That share is an estimate. A record with no start time cannot be placed; its CPU is reported as `unplaced_cpu_sec` and is not added to any category. The budget is `estimated` whenever any prorated or unplaced CPU is present, and reports `exactly_placed_cpu_sec` and `prorated_cpu_sec` for each category, so the reader sees how much rests on proration.

**Heavy proofs must carry their start time, and be recorded once.** Today every heavy-proof record lacks a start time, so none could enter `trunk_shared_cpu_sec`. Two changes fix this:

- The proof supervisor reads the time once, before it starts any child process. It writes that value as `started_at_ms` in both its live status file, which already has the field, and its result file (`HeavyProofDone`), which does not. The drain copies it into the `drain.lane-cpu` record. The start then covers all the CPU the record counts.
- The drain writes the record once for each proof, in the settlement that also clears the result file. Today it writes the record before checking whether a restart is pending. A pending restart leaves the result file for the next process, which writes the same CPU again.

Older heavy-proof rows are not repaired. They stay in `unplaced_cpu_sec`, and a budget that contains one stays `estimated`, until they age out. The start is never inferred from the finish time.

**Reconciling.** Let $A$ be the sum of the six attributed categories in the table.

- **If $A \le C_{\text{jail}}$, the budget reconciles.** The remainder, `untracked_cpu_sec` $= C_{\text{jail}} - A$, is a real category: the drain loop itself, short subprocesses, unplaced records, and steps still running, whose CPU is recorded only when they finish. The seven categories add up to $C_{\text{jail}}$, and `cpu_goodput_pct = productive_landed_cpu_sec / C_jail * 100` lies in `[0, 100]` because of that sum, not because of a cap.
- **If $A > C_{\text{jail}}$, the budget does not reconcile.** Records claim more CPU than the jail used, which proration can cause when a step burned its CPU outside $W$. The decomposition, `cpu_goodput_pct` and the identity are then `unavailable` with reason `budget_unreconciled`. The report shows `attributed_cpu_sec`, `jail_cpu_sec`, `discrepancy_cpu_sec` ($A - C_{\text{jail}}$) and the prorated part of $A$, so the cause can be checked. **Nothing is clamped or rescaled:** raising the remainder to zero or capping goodput at 100% would print categories that add up to more than the total. `jail_cpu_sec` and `effective_cores_used` stay valid, because they do not depend on the records.
- **If $C_{\text{jail}}$ is `unavailable`,** so are the budget and `cpu_goodput_pct`. `attributed_cpu_goodput_pct` (productive over $A$, with $A$ taken over the requested window) is a separate field with its own name, so it is never read as a share of the jail's CPU.

**The identity.** For a budget that reconciles, with $L > 0$ landings in $W$, $H$ the length of $W$ in hours, and $C_{\text{productive}} > 0$:

$$\text{landings/hr} = \frac{C_{\text{jail}} / H}{C_{\text{productive}} / L} \times \frac{C_{\text{productive}}}{C_{\text{jail}}} = \frac{L}{H}$$

It carries the weakest state among its inputs: `estimated` when any part of the budget is prorated or unplaced, else `partial` when $W$ is shorter than the request, else `exact`. The identity's landing rate covers $W$. The existing `landing_rate` fields keep covering the requested window.

**2. Lifetime CPU per landing (the before-and-after test for a faster suite).** For the items that landed in the window, `lifetime_cpu_ms_per_landing.{total,gate,worker,other}` is all their `drain.lane-cpu` over the current landing cycle, including work before the window opened, divided by the number of those items. It uses whole records, so it needs no proration and does not depend on the budget. Halving a suite's CPU halves `gate` here. Items whose earliest rows were pruned are left out of both sides and counted in `excluded_items`. Proof CPU has no item, so `proof_cpu_ms_per_landing` is reported beside it as post-gate trunk CPU that finished in the window divided by the landings in the window.

The mapping from recorded categories is `gate` = `pre-gate`, `worker` = `agent`, `proof` = `post-gate`, and `other` = `build` plus `staging/git`.

**Metric catalog (all over `--window`, `--since`, `--until`, `--bucket`).** Every field carries its state from [Section 3.1](#31-sampling-storage-counter-preserving-rollups-and-landing-receipts-d-aimd3). Landing rate, utilization, retry multiplier, spend goodput and token goodput already exist and keep their definitions in [`drain-efficiency-metrics.md`](./drain-efficiency-metrics.md).

| Group | Field | Exact formula / source | Non-cgroup / non-Git behavior |
| :--- | :--- | :--- | :--- |
| **CPU harvesting** | `jail_cpu_sec`, `effective_cores_used` | Counter difference over $W$, and that difference divided by the length of $W$ | `unavailable` without cgroup v2. |
| **CPU harvesting** | `realized_global_cpu_share` | `effective_cores_used / host_nproc` (also `realized_quota_cpu_share` when `cpu.max` is finite) | `unavailable` without cgroup v2. |
| **CPU harvesting** | `cpu_starvation_pct`, `cpu_starvation_given_backlog_pct` | Time-weighted over `observed_ms` and `eligible_observed_ms`; gaps excluded and reported | `unavailable` without cgroup v2. |
| **CPU per landing (window)** | `window_productive_cpu_ms_per_landing` | $C_{\text{productive}} / L$ over $W$, the term used in the identity | `unavailable` without a budget that reconciles. |
| **CPU per landing (lifetime)** | `lifetime_cpu_ms_per_landing.{total,gate,worker,other}`, `proof_cpu_ms_per_landing` | Whole `drain.lane-cpu` records, as defined above | Works everywhere the steps' CPU is recorded. |
| **Gate load ratio** | `gate_wall_to_cpu_ratio` | Median and p95 of `wall_ms / total_cpu_ms` over fast gates that ran and finished in the window (`total_cpu_ms >= 1000`) | Works everywhere. |
| **Goodput (CPU)** | `cpu_goodput_pct`, the seven budget categories and `resumed_landed_cpu_sec` | $C_{\text{productive}} / C_{\text{jail}}$ when the budget reconciles; `unavailable` with `budget_unreconciled` and the discrepancy when it does not | `unavailable`; `attributed_cpu_goodput_pct` is reported under its own name. |
| **Goodput (spend)** | `spend.landed_rework_cost_usd`, `tokens.landed_rework_tokens` | Added to the existing blocks: the part of landed-item spend that went to runs outside the landed attempt, by the same rule as `landed_rework_cpu_sec`, so a multi-node attempt that lands first time reports zero. Runs of an item whose landed attempt is unknown are left out and counted in `landed_unsorted_runs`. The existing `goodput_ratio` counts all runs of landed items ([`D-EF4`](./drain-efficiency-metrics.md#D-EF4)) and is not redefined; these fields let a reader compare it with the stricter CPU split | Missing cost stays unreported with `lower_bound`, as today. |
| **Risk zone** | `trunk_commits_elapsed.{p50,p95,max}` | `land.landing.trunk_commits_elapsed` (`base_sha..trunk_before`) | `status: "not_applicable"` on non-Git charters. |
| **Risk zone** | `risk_zone_jail_cpu_sec.{p50,p95}` | Difference between the landing receipt and the first run-start receipt of the landing cycle, when both share a `cgroup_id` and the counter did not decrease | `unavailable` without cgroup v2; items spanning a reset are excluded and counted in `cgroup_reset_excluded_count`. |
| **Risk zone** | `risk_zone_wall_sec.{p50,p95}` | `(landed_at - item_first_started_at)` as human context alongside load-invariant jail CPU | Works everywhere. |
| **Conflicts** | `clean_apply_rate_pct` | Of `land.landing` rows with `attempt_index == 1` and result `landed` or `squash-conflict`, the share that `landed`; `refused` rows are counted separately | `not_applicable` on non-Git charters. |
| **Conflicts** | `conflict_tax_cpu_sec`, `conflict_tax_tokens`, `conflict_tax_usd` | CPU, tokens and reported USD of conflict-fix and conflict-answer runs that started in the window, using whole records. This is a separate view of CPU the budget already holds, whether as rework or inside a landed attempt, so it is never added to the budget | `not_applicable` on non-Git charters; unreported USD sets `lower_bound`. |

---

## 4. Surfaces, `item-request-dbf0fd90cc` convergence, and truthfulness (`D-AIMD5`, `D-AIMD6`)

### 4.1 Shared read-only projection across CLI, HTTP, Observatory, and statusline (`D-AIMD5`)

*Designer's decision (extending [`D-EF2`](./drain-efficiency-metrics.md#D-EF2), [`D-EF6`](./drain-efficiency-metrics.md#D-EF6), [`D-EF7`](./drain-efficiency-metrics.md#D-EF7) and [`D-EF8`](./drain-efficiency-metrics.md#D-EF8)); the owner may overturn this.*

Extend the engine that already exists instead of building a second one. The new groups are computed inside `computeEfficiency` in [`tools/tillr-view/efficiency.go`](../../tools/tillr-view/efficiency.go), from the same `state.db` read transaction and the same separate read-only `telemetry.db` snapshot that task `ef1b` introduces.

1. **`tillr-view efficiency`:** no new flags. The existing range, `--bucket 1h|6h|1d`, `--top`, `--now`, `--store` and `--json` flags apply. The `view.efficiency` record gains `cpu`, `cpu_budget`, `risk_zone`, `conflicts` and `controller` blocks. The `controller` block is the latest AIMD sample: `state`, `target`, `baseline_lanes`, `max_lanes`, the target band, `sampler_mode` and `reason`. Text output adds a short decomposition table and prints the state, coverage and any budget discrepancy beside each number.
2. **HTTP and Observatory:** the same groups are added to `GET /api/v1/efficiency` when task `ef2` provides that route, through its priceless field list, so `conflict_tax_usd` and `landed_rework_cost_usd` appear only in the CLI ([`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way)). The **Drain Efficiency** card from task `ef3` gains effective cores, CPU goodput, clean-apply rate and an AIMD badge (`target/ceiling · state`), and `/performance` gains the time series. The existing **Speed & Efficiency** card stays unchanged, as [`D-EF8`](./drain-efficiency-metrics.md#D-EF8) requires.
3. **`tillr-view running --json`, `status` and `statusline`:** extend `runningThroughput` ([`tools/tillr-view/running_throughput.go`](../../tools/tillr-view/running_throughput.go)) and `statusline` with `aimd_state`, `aimd_target`, `aimd_ceiling`, `cpu_some_avg60`, `effective_cores_used` and `cpu_starvation_pct` from recent `drain.cgroup-aimd` samples.
4. **Coordination with `item-request-dbf0fd90cc`:** its design and first code are the efficiency engine above. Slices from this design come after `ef1b`, and their HTTP and card parts come after `ef2` and `ef3`. Nothing from that plan is repeated here.

### 4.2 Degenerate cases, charters, and failure modes (`D-AIMD6`)

*Designer's decision; the owner may overturn this.*

- **Zero landings ($L = 0$):** landing rate is `0`, every per-landing value is `null` with reason `no_samples`, the identity is not reported, and `cpu_goodput_pct` is `0` only when the budget reconciles and $C_{\text{jail}} > 0$. Never `NaN`, `Inf` or a divide-by-zero panic.
- **Budget that does not reconcile:** the decomposition and goodput are `unavailable` with the discrepancy shown; jail CPU, effective cores and lifetime CPU per landing are still reported. A bucketed query applies this per bucket, so one bad bucket does not hide the others.
- **History before this shipped:** windows that predate `drain.cgroup-aimd` or the new landing receipts are computed over the covered part, with `partial` and `covered_pct`, so a short history is never mistaken for a full one. Heavy-proof rows written before they carried a start time stay unplaced and keep their budget `estimated` ([Section 3.2](#32-cpu-budget-reconciliation-and-decomposed-metrics-d-aimd4)).
- **Container or cgroup restart mid-window:** a changed `cgroup_id` or a decreasing counter ends the segment. The covered interval becomes two segments and the state is at best `partial`. An item spanning the restart has no `risk_zone_jail_cpu_sec`.
- **Non-Git charters:** `trunk_commits_elapsed`, `clean_apply_rate_pct` and `conflict_tax_*` report `not_applicable` (never `0%` or `100%`), and `ConflictRate15m` is `nil` in `aimd.Signals`.
- **Missing or corrupt `telemetry.db`:** fields read from it are `unavailable` with the error as the reason, while `state.db` metrics such as landing rate, spend goodput and clean-apply rate are still reported.

---

## 5. Open questions for the owner

Only genuine owner policy decisions that amend or intersect standing owner rulings are opened here ([`operating-rulings.md` Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents)).

1. <a id="OQ-AIMD1"></a>💬 **OQ-AIMD1: May AIMD v2 auto-scale ordinary lanes above an operator-set `ordinary_lanes` target?**

   <!-- vantage: question id=OQ-AIMD1 leaning="Option A - keep ordinary_lanes as a hard manual cap by default and add an explicit opt-in adaptive ceiling via tillr-drain scale." -->

   Standing [Operating Ruling 1.4](../reference/operating-rulings.md#14-standing-restart-authority-and-lane-target-sanctity) protects operator-set lane targets (`tillr-drain scale`), and today's v1 controller in [`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go) treats saved `ordinary_lanes` strictly as a hard upper ceiling (it can throttle below `ordinary_lanes`, down to the saved floor, and recover back up to it, never exceed it). However, [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt) wants AIMD v2 to harvest freed CPU automatically after a 50% test-suite speedup across repositories with very different LLM-wait to CPU-burst ratios, without staying pinned to an artificially low static lane cap when RAM and merge-conflict rates are healthy.

   - **Option A - Explicit adaptive ceiling separate from the starting target.** Keep `ordinary_lanes` as a hard manual cap by default (zero silent surprise for existing setups), and add an explicit opt-in adaptive ceiling via `tillr-drain scale` (for example a new `--adaptive-max 16` flag, saved as `ordinary_lanes_max` beside the starting target that `--lanes` sets). When enabled, AIMD v2 scales freely inside `[min, max]` (bounded by the RAM headroom guard) without modifying the saved baseline.
   - **Option B - Keep `ordinary_lanes` as a hard ceiling forever.** AIMD v2 only scales down below `ordinary_lanes` under pressure and recovers back up to it; harvesting freed CPU after a test speedup requires the operator or whale to raise `ordinary_lanes` manually.
   - **Option C - Auto-expand above saved `ordinary_lanes` by default.** Allow AIMD v2 to scale above any configured `ordinary_lanes` target automatically whenever jail-local CPU pressure is below target and RAM/conflict rails are healthy, bounded only by a RAM-derived safety ceiling.

   _Leaning:_ Option A. It preserves lane-target predictability on every repository and machine while giving self-tuning repositories full automatic CPU harvesting across wildly different LLM-wait vs. CPU-burst ratios with one explicit scale command, whereas Option B leaves freed CPU unharvested and Option C can silently exceed an intentional API or disk concurrency cap.

   **Answer:**

   > _(empty - fill in when decided)_

2. <a id="OQ-AIMD2"></a>💬 **OQ-AIMD2: Should AIMD v2 amend Operating Ruling 3.8's `85%/92%` CPU PSI rails to a jail-local `10%–25%` positive pressure target band, and how should hard safety rails take precedence over keeping CPU pressure positive?**

   <!-- vantage: question id=OQ-AIMD2 leaning="Option A - amend Ruling 3.8 to a jail-local 10%-25% cpu.pressure some target band as a closed-loop measured target, where hard memory/IO safety rails unconditionally override CPU feeding while soft CPU/quality ease-back holds when CPU pressure is already <= 10%." -->

   Standing [Operating Ruling 3.8](../reference/operating-rulings.md#38-time-goodput-decentralized-aimd-lane-control-and-warm-cache-pre-pause-compaction) (settled 2026-12-09) sets permissive CPU PSI rails (`<85%` headroom, `>=92%` congested) alongside protective memory and I/O PSI rails (`5%`/`15%`), because host-wide CPU PSI climbs quickly under healthy oversubscription. Switching from host-wide `/proc/pressure/cpu` to jail-local `/sys/fs/cgroup/cpu.pressure` isolates this jail from sibling jails and lets the controller steer directly on this jail's own runnable queue. [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt) proposes targeting a small positive `cpu.pressure some` band (`~10%–25%`) so ~1–2 CPU bursts stay ready for Linux CFS, while also protecting RAM headroom and merge-conflict rates. Two coupled policy questions need one clear rule: (1) whether to replace the `85%/92%` CPU rails with a `10%–25%` target band, and (2) what happens when `cpu.pressure some` is low (`<= 10%`) **at the same time** memory is nearly exhausted or I/O/conflict pressure spikes. Note that sustained positive `cpu.pressure some` is a **closed-loop measured target** (monitored via time-weighted `cpu_starvation_pct` and recovered on the next cooldown once safe), not an absolute guarantee that checking pressure before a decrease can enforce.

   - **Option A - Amend Operating Ruling 3.8 to a jail-local `10%–25%` target band; hard memory/I/O rails unconditionally override CPU feeding while soft quality/CPU ease-back respects the `10%` floor.** Scale up `+1` when jail-local `cpu.pressure some avg60 < 10%` with eligible queued work and all rails green; hold in `[10%, 25%]` (and hold up to `60%` while `full avg60 < 10%` and other rails are green). **Hard safety precedence:** memory headroom `< 8%`, `memory.pressure some >= 15%`, or `io.pressure some >= 15%` **always** decrease lanes (`×0.75`, down to `min_lanes`) even when `cpu.pressure some <= 10%`, because preventing OOM kills and disk thrashing outweighs keeping CPU queued. **Soft quality/CPU ease-back:** self-inflicted CPU oversubscription (`some >= 60%` AND `full >= 10%`), conflict rate `>= 35%`, gate wait `>= 60s`, or `>= 3` TTL misses ease back only while `cpu.pressure some > 10%` (holding when `some <= 10%` so the jail never voluntarily surrenders CFS share for non-fatal latency). Closed-loop feedback climbs back `+1` per cooldown if any decrease drops `some` below `10%` after the rail clears. Expose all band thresholds in runtime config.
   - **Option B - Split regime (`85%/92%` below baseline, `10%–25%` band only above baseline), with hard memory/I/O rails always overriding.** Keep the existing `85%/92%` CPU PSI backoff rails inside `[min, baseline]`, and apply Option A's `10%–25%` positive target band and soft-rail floor only when auto-expanding above baseline (if enabled under [`OQ-AIMD1`](#OQ-AIMD1)). Hard memory/I/O safety rails unconditionally override CPU feeding in both regimes.
   - **Option C - Keep the `85%/92%` CPU PSI rails verbatim, only switch pressure reads to jail-local cgroup v2, with hard memory/I/O rails always overriding.** Stop reading host-wide `/proc/pressure/{cpu,memory}`, keep pushing toward the lane ceiling whenever jail-local CPU PSI `< 85%`, and allow memory/I/O/conflict/delay rails to decrease lanes regardless of `cpu.pressure some`.

   _Leaning:_ Option A. Holding once the jail's CPU queue is fed matches the two-stage pipeline physics and avoids stacking excess lanes that inflate gate wall time, cool prompt caches, and increase merge conflicts; giving hard memory/I/O safety rails unconditional precedence eliminates OOM/thrash deadlock when CPU pressure is low, while keeping soft ease-back above the `10%` floor and relying on closed-loop recovery preserves multi-jail CFS fairness. Option B creates a two-regime discontinuity at baseline, and Option C overshoots whenever a high adaptive ceiling is configured.

   **Answer:**

   > _(empty - fill in when decided)_

---

## 6. What done looks like

1. **Multi-jail fair-share stability:** Running two competing `tillr` jails on one shared Linux host shows neither jail voluntarily ceding its CFS share when the sibling starts a heavy build; each jail maintains positive `cpu.pressure some` (low `cpu_starvation_pct`) while hard memory/I/O rails are healthy and expands automatically when the sibling finishes.
2. **Automatic CPU harvesting:** Cutting a synthetic test suite's CPU cost in half on a drain with queued work causes AIMD v2 (under the settled [`OQ-AIMD1`](#OQ-AIMD1) / [`OQ-AIMD2`](#OQ-AIMD2) rule) to observe `cpu_some_avg60 < TargetLow`, scale ordinary lanes up without manual intervention, and show rising `effective_cores_used` and `landings/hr` while `lifetime_cpu_ms_per_landing.gate` drops by 50%.
3. **Measured first on `tillr` itself before generalizing:** Record a real baseline on `tillr` (`tillr-view efficiency --window 24h --bucket 1h --json`) before enabling AIMD v2 auto-tuning, then a follow-up after rollout. Compare `effective_cores_used`, `lifetime_cpu_ms_per_landing`, `cpu_goodput_pct`, `cpu_starvation_pct`, `trunk_commits_elapsed` and `clean_apply_rate_pct`, and use them to calibrate the defaults before other repositories receive them.
4. **A CPU budget that adds up or says it does not:** `tillr-view efficiency --json` prints seven categories whose sum equals `jail_cpu_sec`. An item whose multi-node attempt lands first time shows zero rework in CPU, tokens and cost. A heavy proof that ran inside the window appears in `trunk_shared_cpu_sec` and does not make the budget `estimated`. A fixture whose prorated records exceed the counter prints `unavailable`, `budget_unreconciled` and the discrepancy, with no clamped value anywhere. The CLI, the HTTP route and the Observatory show the same non-price numbers from one engine.
5. **Honest historical queries:** a window whose endpoints are real readings in one segment is `exact`. The same window moved by one second is `partial` with the covered interval, and so is a window aligned to `1h` bucket edges with no reading on them. Re-running a query with a returned single-segment `covered_from` and `covered_until` gives `exact`.
6. **Honest portability:** On macOS and non-cgroup hosts, cgroup fields are `unavailable` (never `0`) and AIMD runs in explicit `delay-only-no-cgroup` mode; on non-Git charters, conflict and trunk fields are `not_applicable`.

---

## 7. Decision Ledger

Every `D-AIMD*` row below is a **designer's decision (from saved idea [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt)); the owner may overturn any of them.** Owner decisions [`OQ-AIMD1`](#OQ-AIMD1) and [`OQ-AIMD2`](#OQ-AIMD2) remain open above.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-AIMD1"></a>`D-AIMD1` | **Designer's decision (from saved idea [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt)); the owner may overturn this.** Read jail-local cgroup v2 signals (`cpu.stat`, `cpu.pressure` `some`/`full`, `memory.current`/`memory.max`, `memory.pressure`, `io.pressure`, plus `nproc`/`cpu.max`) from the jail accounting root, resolved before `InitProcessPriority` can move the drain into a `supervisor` child, and report `unavailable` when no single directory covers this jail alone. Replace aggregate `PSIAvailable` with per-signal provenance, add `EligibleOrdinaryWork`, `MemHeadroomPct`, and `ConflictRate15m` to pure `aimd.Signals`, keep AIMD strictly in-memory without mutating saved `ordinary_lanes`, separate unconditional hard memory/I/O safety rails from soft quality/CPU ease-back, and treat positive `cpu.pressure some` as a closed-loop measured target (ceiling authority waits on [`OQ-AIMD1`](#OQ-AIMD1); CPU target band and safety precedence wait on [`OQ-AIMD2`](#OQ-AIMD2)). | 2026-12-22, refined 2026-12-25 | [§2.1](#21-architecture-jail-local-sampler-pure-controller-and-telemetry-pipeline-d-aimd1), [§2.2](#22-pure-controller-state-machine-signals-and-invariants-d-aimd1) | No |
| <a id="D-AIMD2"></a>`D-AIMD2` | **Designer's decision (from saved idea [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt) and `R-TW-DR2`); the owner may overturn this.** Define an explicit `ResourceSampler` interface with `CgroupV2Sampler` (Linux cgroup v2) and `PortableFallbackSampler` (macOS / non-cgroup): never silently fall back to host-wide `/proc/pressure/cpu`, report absent cgroup fields as `status: "unavailable"` (never `0`), emit `sampler_mode: "delay-only-no-cgroup"`, and cap delay-only upward recovery at `baseline_lanes`. | 2026-12-22 | [§2.3](#23-non-cgroup-and-non-linux-portability-contract-d-aimd2) | No |
| <a id="D-AIMD3"></a>`D-AIMD3` | **Designer's decision (applying [`tiered-storage-and-event-compaction.md`](./tiered-storage-and-event-compaction.md) and [`constant-time-critical-paths.md`](./constant-time-critical-paths.md)); the owner may overturn this.** Emit `drain.cgroup-aimd` counter readings on each AIMD tick (`15s`) into Tier-2 `telemetry.db`, with time-weighted starvation that excludes gaps, and a counter rollup table holding one row per continuous segment. Call jail CPU `exact` only when a recorded reading exists at both requested endpoints within one continuous segment; otherwise report the covered interval as `partial`. Keep raw `drain.lane-cpu` rows for 90 days. Put jail CPU readings on run start and `land.landing`, and `trunk_commits_elapsed` and `attempt_index` on Git `land.landing` receipts. Rejected: treating a sample near an endpoint, or a nominal bucket edge, as a reading at that endpoint; interpolating the counter. | 2026-12-22, refined 2026-12-25 | [§3.1](#31-sampling-storage-counter-preserving-rollups-and-landing-receipts-d-aimd3) | No |
| <a id="D-AIMD4"></a>`D-AIMD4` | **Designer's decision (from saved idea [`item-idea-74e870c15d.txt`](../ideas/item-idea-74e870c15d.txt)); the owner may overturn this.** Split measured jail CPU over the covered interval into six attributed categories from `drain.lane-cpu` alone plus an untracked remainder. Count as productive the whole landed attempt, meaning every run that shares the attempt number of the run in the landing receipt, and use the same rule for rework spend. Give heavy-proof records a start time and write each one once; leave older rows unplaced. Label a budget containing prorated or unplaced records `estimated` and show the prorated amount. When attributed CPU exceeds the measured total, report the decomposition, `cpu_goodput_pct` and the identity as `unavailable` (`budget_unreconciled`) with the discrepancy. Report lifetime CPU per landing separately from whole records, and add starvation, effective cores, risk-zone, clean-apply and conflict-tax metrics. Rejected: counting only the run named in the landing receipt, which reports ordinary workflow nodes as rework; listing an attempt's runs from `node_runs`, which loses restarted and resumed runs; inferring a missing start time; clamping the remainder to zero or goodput to 100%, rescaling categories to fit, adding `drain.fast-gate-timing` or `drain.heavy-progress` to `drain.lane-cpu`, and redefining the landed spend goodput. | 2026-12-22, refined 2026-12-25 | [§3.2](#32-cpu-budget-reconciliation-and-decomposed-metrics-d-aimd4) | No |
| <a id="D-AIMD5"></a>`D-AIMD5` | **Designer's decision (extending [`D-EF2`](./drain-efficiency-metrics.md#D-EF2), [`D-EF6`](./drain-efficiency-metrics.md#D-EF6), [`D-EF7`](./drain-efficiency-metrics.md#D-EF7) and [`D-EF8`](./drain-efficiency-metrics.md#D-EF8), and respecting [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way)); the owner may overturn this.** Extend the landed `computeEfficiency` engine and the `tillr-view efficiency` face with CPU, budget, risk-zone, conflict and controller blocks, and carry them to `GET /api/v1/efficiency`, the **Drain Efficiency** card and `/performance` after tasks `ef1b`, `ef2` and `ef3` land. Dollar amounts stay in the CLI. Rejected: a second efficiency package, and changing the existing **Speed & Efficiency** card. | 2026-12-22, refined 2026-12-25 | [§4.1](#41-shared-read-only-projection-across-cli-http-observatory-and-statusline-d-aimd5) | No |
| <a id="D-AIMD6"></a>`D-AIMD6` | **Designer's decision; the owner may overturn this.** Enforce truthful edge cases on every efficiency surface: zero-landing windows give `no_samples` (never `NaN`/`Inf`), a budget that does not reconcile hides no other metric, partial history is `partial` with `covered_pct`, a cgroup restart ends the segment and removes affected items from risk-zone CPU, non-Git charters report conflict and trunk metrics as `not_applicable`, and an unreadable `telemetry.db` affects only the fields read from it. | 2026-12-22, refined 2026-12-25 | [§4.2](#42-degenerate-cases-charters-and-failure-modes-d-aimd6) | No |

---

## 8. Closing item: settle questions and cut build slices

### Add build slices after settling lane-scaling policy

Operators cannot tell today whether a change in landing rate came from a faster test suite, more lanes, a busy neighbor on the same machine, or merge conflicts. The controller that sets the number of parallel lanes has the same blind spot: it reads pressure for the whole machine, so it backs off when an unrelated jail is busy, and it never rises above a fixed lane count even when a faster test suite frees up CPU. The design for fixing both is written, but two policy choices belong to the owner: whether automatic scaling may go above a saved lane target, and whether to replace today's permissive CPU limits with a small positive pressure target. Once those are answered, the design must record them and be cut into small, ordered build tasks that start by measuring tillr itself.

**Outcomes:**

- The design records the owner's answers and moves to its decided stage, and the operating rulings match any limits those answers change.
- The implementation plan holds small, ordered build tasks for the sampler, the controller, the stored measurements, the landing receipts, the reporting surfaces, and a before-and-after measurement on tillr.
- The roadmap no longer lists the two decisions as open.

**Agent Details:**

- **Ref:** [`OQ-AIMD1`](#OQ-AIMD1), [`OQ-AIMD2`](#OQ-AIMD2), [Section 2](#2-cgroup-scoped-aimd-v2-controller-d-aimd1-d-aimd2), [Section 3](#3-decomposed-load-invariant-telemetry-d-aimd3-d-aimd4), [Section 6](#6-what-done-looks-like), [`cgroup-aimd-and-efficiency-telemetry-plan.md`](./cgroup-aimd-and-efficiency-telemetry-plan.md), and tasks `ef1b`, `ef2` and `ef3` of [`drain-efficiency-metrics-plan.md`](./drain-efficiency-metrics-plan.md).
- **Where:** [`cgroup-aimd-and-efficiency-telemetry.md`](./cgroup-aimd-and-efficiency-telemetry.md), [`cgroup-aimd-and-efficiency-telemetry-plan.md`](./cgroup-aimd-and-efficiency-telemetry-plan.md), [`docs/roadmap.md`](../roadmap.md), and Section 3.8 of [`operating-rulings.md`](../reference/operating-rulings.md#38-time-goodput-decentralized-aimd-lane-control-and-warm-cache-pre-pause-compaction).
- **Verify:** Run `uvx vantage-check` on the four files and `uvx vantage-check index`; expect zero errors and no open question left in the design.

<!-- tillr: item id="item-design-cgroup-aimd-efficiency-slices" seat="design" paths="docs/design/cgroup-aimd-and-efficiency-telemetry.md,docs/design/cgroup-aimd-and-efficiency-telemetry-plan.md,docs/roadmap.md,docs/reference/operating-rulings.md" from="item-idea-74e870c15d" prose="2" -->

- **c1:** The owner's answers to [`OQ-AIMD1`](#OQ-AIMD1) and [`OQ-AIMD2`](#OQ-AIMD2) are written into the body and [Decision Ledger](#7-decision-ledger) of the design, its frontmatter says `status: accepted` and `stage: DECIDED`, and Section 3.8 of the operating rulings is updated if an answer changes its limits.
- **c2:** The implementation plan is accepted and holds small build tasks for the cgroup sampler with its non-cgroup fallback, the AIMD v2 controller, the `drain.cgroup-aimd` samples and counter rollups, the longer `drain.lane-cpu` retention, the heavy-proof start time and single record, the run-start and landing receipts, and the new groups in the existing `tillr-view efficiency` engine, ordered after `ef1b`, `ef2` and `ef3` where they depend on them.
- **c3:** The first build task delivers jail-local sampling and recording end to end, with tests that find the accounting root after the drain has been moved into a `supervisor` cgroup and that report `unavailable` without cgroup v2 instead of reading host-wide pressure.
- **c4:** The telemetry tasks require tests for the evidence rules: `exact` only with counter readings at both endpoints in one continuous segment; `partial` for a nearby sample, a bare bucket edge, a gap or a reset; `estimated` whenever a record is prorated; and `unavailable` with the discrepancy, and no clamped value, when attributed CPU exceeds the jail total. They also require a test where a multi-node attempt that lands first time reports zero rework in CPU, tokens and cost; one where restarted and resumed runs stay in the landed attempt while an earlier refused attempt is rework; and one where a heavy proof inside the window counts in `trunk_shared_cpu_sec`, exactly placed and only once across a drain restart, while an older row with no start time stays unplaced.
- **c5:** The plan includes a measurement task that records a baseline on tillr before auto-tuning is enabled and a follow-up afterwards, before any default is offered to other repositories.
- **c6:** The roadmap no longer lists either question as an open decision and shows the settled build order.
