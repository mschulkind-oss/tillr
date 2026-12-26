---
title: "Cgroup-scoped AIMD v2 and decomposed efficiency telemetry: implementation plan seed"
status: draft
stage: DESIGN
planning-actions: none
updated: 2026-12-25
tags:
  - tillr
  - tillr-drain
  - tillr-view
  - aimd
  - telemetry
  - plan-seed
summary: "Design-phase implementation seed recording code seams, telemetry storage hooks, and traps surfaced while designing cgroup-scoped AIMD v2 and decomposed efficiency telemetry; not a build hand-off until OQ-AIMD1 and OQ-AIMD2 are settled."
next: "Complete against HEAD once cgroup-aimd-and-efficiency-telemetry.md reaches status: accepted, stage: DECIDED (after OQ-AIMD1 and OQ-AIMD2 are ruled)."
depends-on:
  - ./cgroup-aimd-and-efficiency-telemetry.md#OQ-AIMD1
  - ./cgroup-aimd-and-efficiency-telemetry.md#OQ-AIMD2
vantage:
  status-chip: true
---

# Cgroup-scoped AIMD v2 and decomposed efficiency telemetry: implementation plan seed

**Status:** 2026-12-25 — seeded during design and re-checked at `1738d90b`, with the landed-attempt and heavy-proof seams checked at `9b626ddf`; not a hand-off, and incomplete until [`cgroup-aimd-and-efficiency-telemetry.md`](./cgroup-aimd-and-efficiency-telemetry.md) is accepted. Where this seed and the design disagree on behavior, the design wins.

---

## 1. Seams surfaced during design (checked at `1738d90b`)

1. **AIMD controller & jail-local cgroup v2 sampler seams (blocked on [`OQ-AIMD1`](./cgroup-aimd-and-efficiency-telemetry.md#OQ-AIMD1), [`OQ-AIMD2`](./cgroup-aimd-and-efficiency-telemetry.md#OQ-AIMD2)):**
   - Pure controller & signals: [`tools/tillr-drain/internal/aimd/aimd.go`](../../tools/tillr-drain/internal/aimd/aimd.go) (`Config`, `Signals`, `Decision`, `Controller.Classify`, `Controller.Update`) and [`tools/tillr-drain/internal/aimd/aimd_test.go`](../../tools/tillr-drain/internal/aimd/aimd_test.go).
   - Pressure reader to replace/extend: [`tools/tillr-drain/internal/aimd/psi.go`](../../tools/tillr-drain/internal/aimd/psi.go) (`ReadHostPSI`, `ParsePSISomeAvg60`) — currently reads host-wide `/proc/pressure/{cpu,memory}` and collapses availability to one bool.
   - Reusable cgroup v2 discovery & parsing already in tree:
     - `resolveSelfCgroupDir` in [`tools/tillr-drain/internal/procguard/cgroup_pids.go`](../../tools/tillr-drain/internal/procguard/cgroup_pids.go) (with `CgroupMountRoot` / `ProcSelfCgroupPath` overrides on `Loop` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go)).
     - `readCgroupCPUStat` in [`tools/tillr/stallwatch/cpu_linux.go`](../../tools/tillr/stallwatch/cpu_linux.go) (`usage_usec` parsing).
     - `InitProcessPriority` in [`tools/tillr-drain/internal/procguard/process_priority.go`](../../tools/tillr-drain/internal/procguard/process_priority.go), called from [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go), creates the class subgroups and may move the drain into a `supervisor` child. Resolve the jail accounting root before that call.
   - Drain integration & live scale bounds: `Loop.evaluateAIMDWith`, `effectiveOrdinaryLaneLimit`, `effectiveRotationLanes`, and `ScaleTargets` in [`tools/tillr-drain/drain/live_scale.go`](../../tools/tillr-drain/drain/live_scale.go), plus runtime config keys in [`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go).
2. **Tier-2 telemetry sampling, rollups, and event contracts:**
   - Tier-2 schema and rollup maintenance: [`tools/tillr/telemetry/schema.go`](../../tools/tillr/telemetry/schema.go) and `Compact` in [`tools/tillr/telemetry/rollup.go`](../../tools/tillr/telemetry/rollup.go) (add the counter rollup table), `RawRetentionWindow` in [`tools/tillr-drain/internal/telemetrydb/telemetrydb.go`](../../tools/tillr-drain/internal/telemetrydb/telemetrydb.go) (retention is one window for all raw kinds today; `drain.lane-cpu` needs its own), the kind list in [`tools/tillr-drain/internal/telemetrydb/kinds.go`](../../tools/tillr-drain/internal/telemetrydb/kinds.go), and the kind list in [`tools/tillr-store/compact.go`](../../tools/tillr-store/compact.go).
   - Event contract registries (must stay in sync when adding `drain.cgroup-aimd`): [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json), [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt), [`tools/tillr-drain/drain/idle.go`](../../tools/tillr-drain/drain/idle.go) (idle/telemetry classification), and [`tools/tillr/watch/telemetry_source.go`](../../tools/tillr/watch/telemetry_source.go).
3. **Landing & run-start receipt seams:**
   - Landing receipt schema: `Landing` / `LandingKind` (`land.landing`) in [`tools/tillr-land/land/landing.go`](../../tools/tillr-land/land/landing.go) and [`tools/tillr-land/land/schema.go`](../../tools/tillr-land/land/schema.go) — add optional `trunk_commits_elapsed`, `attempt_index`, `jail_cpu_usage_usec`, and `cgroup_id`.
   - Run start & finish spend/timing: `Record` / `Usage` in [`tools/tillr-run/run/apply.go`](../../tools/tillr-run/run/apply.go) and canonical `runs` table in [`tools/tillr-run/schema/ddl/ddl.go`](../../tools/tillr-run/schema/ddl/ddl.go) (note: parent totals already include child runs — do not double-count `child_tokens` or `child_cost_usd`).
   - CPU attribution: `LaneCPUFact` ([`tools/tillr-drain/internal/drainmodel/lane_cpu.go`](../../tools/tillr-drain/internal/drainmodel/lane_cpu.go)), written by `RecordLaneCPU` ([`tools/tillr-drain/internal/storelog/lane_cpu.go`](../../tools/tillr-drain/internal/storelog/lane_cpu.go)), is the only additive source. `FastGateTimingPayload` ([`tools/tillr-drain/internal/gatespans/gate_timing.go`](../../tools/tillr-drain/internal/gatespans/gate_timing.go)) and `HeavyProgressFact` ([`tools/tillr-drain/heavyrun/heavy_progress_events.go`](../../tools/tillr-drain/heavyrun/heavy_progress_events.go)) repeat gate and proof CPU and give per-check detail only.
   - Landed attempt: `AttemptFromRunID` in [`tools/tillr-drain/internal/drainmodel/run_id.go`](../../tools/tillr-drain/internal/drainmodel/run_id.go) holds the item-aware rule. `tools/tillr-view` is a separate module and cannot import that `internal` package. `groupWorkerRuns` in [`tools/tillr-view/item_nodes.go`](../../tools/tillr-view/item_nodes.go) already repeats the rule, including the shortening of long item IDs, so split its parsing step into a helper and call that from the efficiency engine. The engine must also start reading `run_id` from `land.landing` (`efficiencyLandingSQL` in [`tools/tillr-view/efficiency_read.go`](../../tools/tillr-view/efficiency_read.go)), which it does not select today.
   - Heavy-proof record: `HeavyProofDone`, `HeavyProofFace` and the supervisor entry in [`tools/tillr-drain/heavyrun/heavy_proof_supervisor.go`](../../tools/tillr-drain/heavyrun/heavy_proof_supervisor.go), and `settleDetachedHeavyProof` in [`tools/tillr-drain/drain/heavy_loop.go`](../../tools/tillr-drain/drain/heavy_loop.go). Add `started_at_ms` to `HeavyProofDone`, pass it into the `LaneCPUFact`, and move the write to the point where settlement clears the result file. `RecordLaneCPU` then fills `wall_ms` by itself. A result file written by an older supervisor has no start time and must still settle.
4. **Shared efficiency projection & UI/CLI consumer seams:**
   - Engine to extend: `computeEfficiency` and `aggregateEfficiency` in [`tools/tillr-view/efficiency.go`](../../tools/tillr-view/efficiency.go), with [`efficiency_read.go`](../../tools/tillr-view/efficiency_read.go), [`efficiency_buckets.go`](../../tools/tillr-view/efficiency_buckets.go) and [`efficiency_window.go`](../../tools/tillr-view/efficiency_window.go). Task `ef1b` of [`drain-efficiency-metrics-plan.md`](./drain-efficiency-metrics-plan.md) adds the read-only `telemetry.db` snapshot these groups need, so they come after it.
   - CLI: [`tools/tillr-view/efficiency_cli.go`](../../tools/tillr-view/efficiency_cli.go), plus [`tools/tillr-view/running_throughput.go`](../../tools/tillr-view/running_throughput.go) and [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go) for compact live AIMD fields.
   - HTTP and Observatory: `GET /api/v1/efficiency` (task `ef2`) and the **Drain Efficiency** card (task `ef3`) are owned by that plan. Add the new groups to them after they land, and add charts to [`tools/tillr-view/web/src/components/PerformanceView.tsx`](../../tools/tillr-view/web/src/components/PerformanceView.tsx). Leave the **Speed & Efficiency** card alone.

---

## 2. Standing repository traps for the future planner

- **No open SQLite `ReadTx` during cgroup I/O:** [`tools/tillr-drain/drain/checkpoint_retry_test.go`](../../tools/tillr-drain/drain/checkpoint_retry_test.go) asserts PSI reads happen outside store read transactions; keep `CgroupSampler` reads strictly outside `readTx`.
- **Never silently fall back to host-wide `/proc/pressure/cpu`:** Falling back to host-wide CPU PSI re-introduces multi-jail surrender under contention and violates `R-TW-DR2`. When cgroup v2 files are absent, enter `delay-only-no-cgroup` mode explicitly and report cgroup fields as `status: "unavailable"`.
- **Parent run totals already include child runs:** `Usage.cost_usd` and `Usage.tokens` in `runs` already include known child spend; never add `child_cost_usd` / `child_tokens` on top of parent totals. Missing USD cost (`agy`, subscriptions) is unknown, never `$0`.
- **Respect Observatory's [`OQ-OR1`](../reference/observatory-redesign.md#why-its-this-way) no-dollar-price rule:** add new fields to the priceless HTTP field list explicitly, and keep `conflict_tax_usd` and `landed_rework_cost_usd` in the CLI only.
- **Counter resets:** `cpu.stat` `usage_usec` restarts when a cgroup is recreated. Store `cgroup_id` (boot ID, device and inode) with every reading, end the segment when it changes, and leave `risk_zone_jail_cpu_sec` out for items that span the change.
- **High-frequency samples belong in `telemetry.db`, not `state.db` `events`:** Keep `drain.cgroup-aimd` in Tier 2 so core store writes and WAL checkpoints stay flat ([`constant-time-critical-paths.md`](./constant-time-critical-paths.md)). Store elapsed milliseconds, not sample counts.
- **`exact` needs two real readings:** never infer a reading from a nearby sample or a nominal bucket edge, and never interpolate the counter. Test an endpoint one millisecond off a reading, a window aligned to `1h` edges with no reading on them, a mid-window reset, a mid-window gap, and a repeat query over the returned covered interval.
- **Never clamp the CPU budget:** when attributed CPU exceeds the jail total, return `unavailable` with `budget_unreconciled` and the discrepancy. Test it with a step that spent its CPU outside the window but whose prorated share exceeds the counter, and check that no category, remainder or percentage is printed for the budget. Test separately that a reconciling budget with one prorated record is `estimated`.
- **One additive CPU source:** adding `drain.fast-gate-timing` or `drain.heavy-progress` to `drain.lane-cpu` counts gates and proofs twice. Test with a gate that appears in both.
- **An attempt is many runs:** a landing receipt names one run, so comparing run IDs for equality reports every other workflow node as rework. Compare attempt numbers instead. Test these cases, checking CPU, tokens and cost together:
  - a multi-node attempt that lands first time reports zero rework;
  - judge, restarted, failed-over, resumed and graph-revision runs stay in the landed attempt, and `resumed_landed_cpu_sec` holds only the `-r<K>` runs;
  - an earlier refused attempt is rework, including one refused by a merge conflict;
  - an item ID longer than 56 characters, and an item ID that itself contains `-a2-`, map to the right attempt;
  - a receipt with no run ID, or one without an attempt number, sends the item's other CPU to `landed_unsorted_cpu_sec` and marks goodput `lower_bound`.
- **Do not reuse the loose attempt parsers:** `runAttemptFromID` in [`tools/tillr-view/trace_cost.go`](../../tools/tillr-view/trace_cost.go) takes the first `-a<N>` anywhere in the ID, so it misreads an item ID that contains one. `groupWorkerRuns` also invents numbers for run IDs that have none, which suits a display but not the budget. `node_runs` keeps one row per node and loses restarted and resumed runs.
- **Heavy proofs need a start time and a single record:** test that a proof wholly inside the window counts in `trunk_shared_cpu_sec`, exactly placed, with the budget not `estimated`; that a proof crossing the window edge is prorated; that a row without a start time stays in `unplaced_cpu_sec`; and that a drain restart during settlement leaves one record, not two.
- **Hard safety rails vs. soft CPU backoff precedence:** Keep hard memory/I/O rails unconditionally able to step down even when `cpu.pressure some` is low, separated cleanly from soft quality/CPU ease-back per the settled [`OQ-AIMD2`](./cgroup-aimd-and-efficiency-telemetry.md#OQ-AIMD2) ruling.
- **Measure on `tillr` first:** Include a baseline and a post-rollout measurement task on `tillr` itself (`tillr-view efficiency --json`) to calibrate defaults before they reach other repositories.
- **Check `ef1b`, `ef2` and `ef3` at plan time:** confirm which of them have landed before ordering tasks, so nothing in [`drain-efficiency-metrics-plan.md`](./drain-efficiency-metrics-plan.md) is built twice.
