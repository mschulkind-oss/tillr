---
title: "Periodic run-efficiency and bug-cluster audits - Companion Build Plan"
author: "Agent"
date: 2026-12-22
status: accepted
stage: DECIDED
planning-actions: none
tags: [design, plan, audit, tillr-audit, tillr-watch, scheduled-tasks, efficiency, telemetry]
depends-on:
  - periodic-run-efficiency-and-bug-cluster-audits.md
summary: "Companion build plan for the accepted periodic run-efficiency audit design, covering cycle verification, bounded window selection, a pre-reserved scout handoff, target-routed receipts, and mechanical watch triggering."
vantage:
  status-chip: true
---

# Periodic run-efficiency and bug-cluster audits - Companion Build Plan

**Design:** [`periodic-run-efficiency-and-bug-cluster-audits.md`](./periodic-run-efficiency-and-bug-cluster-audits.md)
**Design dependencies:** [`composable-audit-loops.md`](../reference/composable-audit-loops.md) and [`scheduled-tasks.md`](./scheduled-tasks.md)

The live tree already provides `tillr-audit`, the separate `bug-class-audit` loop, `tillr scout`, and scheduled-item `due_at` / `recur_interval_ms` fields. This plan extends those faces without merging the paid read-only scout into the zero-token `bug-class-audit` clusterer. Autonomous recurrence remains contingent on `st4` in [`scheduled-tasks-plan.md`](./scheduled-tasks-plan.md#task-st4-in-place-recurrence-re-arm-landed--in-queue-schedulerearm-verified-no_change-re-arm-cycle-scoped-retry-history-and-document-block-retention) landing the verified `no_change` re-arm.

## Tasks

### Task pea1: Add the run-efficiency loop contract and atomic single-active-cycle guard

Add `config/tillr/loops/run-efficiency-audit.json` as a strict version-1 `meta-loop` for a charter-agnostic, read-only scout. Model the design's run window (`150` default, bounded to `100..200`), budgets (`25` turns, `$0.50`, `5m`), and self-filing cap (`5`) in the optional loop-config extension, retaining backward-compatible decoding for every existing loop. Declare `window_metrics`, `findings_packet`, and `routing_receipts` with `on_violation: refuse-close`, and implement run-efficiency-specific validation without requiring their fields in other loops.

Make the verifier distinguish an automated actionable cycle from a manual zero-run invocation: normal automated windows require at least one analyzed terminal run, while a manual invocation on a fresh store may close once it records `runs_analyzed: 0`, `outcome: "no-change"`, `no_change_reason: "no completed runs in window"`, and produces the verified `loop.cycle.closed` outcome `no-change`. Extend `loops.StartCycle` so the same `WriteTx` checks and inserts the sole open cycle for a `loop_id`; a concurrent loser receives typed `cycle-already-open` with the winner's `cycle_id`. A closed or escalated cycle must not block the next one. Close writes the loop ID and verified `outcome` into `loop.cycle.closed`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `config/tillr/loops/run-efficiency-audit.json` loads strictly, attaches with `charters: ["*"]`, remains separate from `bug-class-audit`, references a tracked scout playbook, and names `window_metrics`, `findings_packet`, and `routing_receipts` with the field sets from [the design's mechanical checkpoints](./periodic-run-efficiency-and-bug-cluster-audits.md#34-mechanical-checkpoints-verified-by-tillr-audit).
  - **c2:** Loop-config parsing validates every run window and budget default, rejects a window outside `100..200`, non-positive ceilings/self-file cap, and an invalid budget duration, while existing loop JSON continues to decode without new required fields.
  - **c3:** A concurrent pair of `StartCycle` calls for one loop permits exactly one open row and the loser receives `cycle-already-open` naming that row; later starts remain possible after close or escalation, and a matching successful close emits `loop.cycle.closed` with the loop ID and `outcome`.
  - **c4:** `VerifyCycle` and `CloseCycle` refuse missing/malformed evidence, automated `runs_analyzed: 0`, an empty findings packet without `no_change_reason`, or actionable findings lacking quantitative evidence, dedupe keys, or receipts. A manual zero-run fresh-store invocation can close only with the documented zero-run `no-change` reason and a verified `loop.cycle.closed` `no-change` receipt; this exception does not weaken the automated-window rule.
  - **c5:** Receipt verification accepts a degraded-but-durable route only under the normalization rules implemented by `pea3`; failed filing/sinks cannot satisfy close merely by naming a failure status, and `recorded-in-brief` must point to the durable brief entry retained for the finding.

### Task pea2: Build bounded window metrics and the pre-reserved read-only scout launcher

Add `tillr-audit window --loop run-efficiency-audit` and its discovery schema entry. Derive one deterministic, immutable window snapshot in the store/view layer, not the command parser. At cycle reservation, choose terminal runs available before the reservation snapshot. When a prior verified close exists, the lower bound is exclusive of that receipt's `window_end_run_id` (and its persisted terminal-run ordering watermark); only later terminal runs enter the next window. A normal first cycle instead bounds from store start, and an existing store with `>= 150` historical runs selects the trailing adoption baseline of at most `200`, so an old store cannot scan its entire history. The configured window size defaults to `150`; if the lower bound yields only `20..149` runs, analyze all available runs, and never fabricate 100 runs merely to reach the nominal minimum. Continue to cap a lagging window at the latest `200`.

Aggregate run/attempt churn, timeout tails, `resolved-elsewhere`, projected-versus-live mismatch, repeated alert/fault shapes, and `bug-class-audit` clusters. Extract trace summary logic into an importable `tools/tillr-trace` package for shared spend/cache/turn/hotspot rollups. Emit canonical JSON with explicit bounds and `runs_analyzed`; missing trace data remains a degraded store-backed result with `trace_unavailable: true`.

Add `tillr-audit run-efficiency` as the launcher for watch and scheduled playbooks. It performs the `< 20` preflight, then calls `StartCycle` and reserves the cycle before launching any paid model. It passes the returned `cycle_id` to the scout as an already-open binding. The scout therefore starts at `window`; it must not invoke `start` and must not receive a prose instruction that asks for a second reservation. Forward the loop budgets through `tillr-cli`/`tillr-run`, preserve the open/no-close state on exhaustion, and report the ceiling deterministically.

- **After:** pea1
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `tillr-audit window` opens the established store/view boundary read-only, snapshots terminal runs in deterministic run order, excludes all runs through the previous verified close's `window_end_run_id`, includes no run outside the reservation snapshot, returns both bounds and `runs_analyzed`, and writes no store row, event, item, cycle, or repository file.
  - **c2:** With no prior cycle, the window starts at store start; a store with at least `150` historical runs on adoption analyzes only the trailing `200` cap. With a prior close, the prior end watermark is excluded and later runs are selected; a time-triggered `20..99`-run window is valid rather than padded, while a lag of more than `200` uses the latest `200`.
  - **c3:** The JSON output contains every required `window_metrics` field, plus an explicit `trace_unavailable` flag. It aggregates shared trace summaries, churn, timeout tails, `resolved-elsewhere`, lease/live mismatches, and clustered alert/fault/bug-class shapes without dumping full transcripts.
  - **c4:** Missing trace data is non-fatal: store metrics remain complete, `trace_unavailable` is true, and the playbook requires a `scope: "self"` finding (unless deduped) for the telemetry gap. The scout reads `bug-class-audit` output and uses only read/record CLI faces.
  - **c5:** The tracked playbook is reachable from loop `prose` and says the launcher reserves the cycle. The launcher passes `cycle_id`; tests prove the scout uses that ID for `window -> record -> verify -> close`, never calls `start`, and never launches another scout after the single-active-cycle refusal.
  - **c6:** The launcher short-circuits below `20` runs without a paid model. Otherwise it reserves before launch, enforces turn/spend/wall bounds in the actual process, leaves the cycle open and the watch alert uncleared on any exhausted ceiling, and proves a stricter backend-policy cap wins.

### Task pea3: Route findings and normalize durable receipts for close verification

Implement the target router in an internal `tools/tillr` loop package and expose only a CLI boundary. `tillr-audit route` accepts a canonical packet, ranks findings deterministically, deduplicates against landed work/open local items/external search results, and writes routing evidence through `tillr` faces. A `scope: "self"` finding may append to a matching item or file at most five new items; overflow and filing failures become durable brief entries. Add strict `[audit.external_sink]` settings and invoke the configured command with canonical version-1 JSON, a positive timeout, and a single validated receipt.

Keep the sink's response and the verifier's close contract distinct. Normalize successful `filed` and `commented` responses directly. Store external `already-open` as a close-valid `recorded-in-brief` action when the existing destination and `external_id` are identified, and store external `skipped` as the same action with its skip diagnostic; both must have durable brief entries so none of the quantitative evidence is lost. Normalize `filing-failed` and `sink-failed` to `action: "recorded-in-brief"`, retain the original failure in `status`/diagnostic fields, and require a matching durable brief record. Thus a failure status alone never satisfies close, while the fallback evidence does. Expose these entries through `tillr-view audits` and the Observatory panel without tracker-specific symbols in core.

- **After:** pea2
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** The router validates scope, target project, dedupe key, summary, and quantitative evidence; checks recent `HEAD` and open local work before mutation; emits exactly one normalized receipt for each actionable finding; and appends to a duplicate self item instead of creating another.
  - **c2:** At most five new self items are filed per cycle, each with the canonical dedupe key. Overflow and filing failure remain in `routing_receipts` and a durable audit brief entry; the failure is non-fatal only after that fallback is recorded.
  - **c3:** `[audit.external_sink]` accepts only an explicit `command` argv array and positive duration, passes version-1 JSON on stdin, enforces timeout, and validates documented receipt status, destination, and optional identifier/URL fields.
  - **c4:** External `already-open` normalizes to a close-valid `recorded-in-brief` receipt tied to the destination/external ID and durable evidence entry; external `skipped`, unconfigured sink, `sink-failed`, and local `filing-failed` likewise normalize to `recorded-in-brief`. `CloseCycle` rejects each such receipt unless the brief record exists, and accepts it when that record plus the rest of the audit verifies.
  - **c5:** No tracker brand appears in tillr-core code or package names. `tillr-view audits` and the Observatory Audit Loops panel render filed, commented, overflow, `already-open`, `skipped`, `filing-failed`, and `sink-failed` findings with scope, target, dedupe key, evidence, destination, and durable receipt status through read-only faces.

### Task pea4: Fire, clear, and autonomously execute the due audit

Add the `audit_run_lag:<loop-id>` projection and the shipped `run-efficiency-audit-due` rule. The projection counts terminal runs whose finish time is strictly after the latest verified cycle's close timestamp (from store start when none exists), exposes `runs_since_close` and `hours_since_close`, and never resets on `tillr-watch settle` or an unverified event. Keep this close-time boundary distinct from the reservation-time upper watermark used by `pea2` to freeze the next scout window: runs finishing after reservation but before verified close remain eligible for a later window while contributing zero to watch lag at close. Selection is still bounded by the configured trailing cap, so newer runs may displace some intervening runs. Ship the `150`-run or `24h`/`20`-run thresholds and retain the active episode across missing/failed close paths. Landing the watch projection and rule is allowed before `st4`, but no autonomous recurring-item playbook is complete or enabled until `st4` has landed.

After that prerequisite, add the recurring-item playbook/example. The scheduled launcher performs the same `20`-run preflight and invokes the pre-reserving `run-efficiency` launcher only when work exists. A concurrent watch wake and schedule receive one cycle: the losing `StartCycle` sees `cycle-already-open`, yields, and does not launch a second paid scout.

- **After:** pea3
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** The projection accepts only a valid loop slug, reads inside the store transaction, and reports completed-run count plus elapsed hours from the latest verified close timestamp; no prior close uses store start, and the existing-store adoption case reaches the `150`-run trigger and the `200`-run scout cap from `pea2`. It does not use the reservation window's upper watermark as the watch-lag boundary.
  - **c2:** The rule fires on `150` runs or `24h` with at least `20` runs, uses global grouping and the documented guidance, and rejects a clear from `settle`, a wrong loop ID, or an event lacking the matching verified closed row.
  - **c3:** Ordinary settle, failed verification, an exhausted scout, and any non-closing path leave both lag and alert active. A matching verified close with `findings-routed` or `no-change` starts lag at that close timestamp, resets `runs_since_close` to runs finished after close, and clears the episode on the next evaluation.
  - **c4:** Focused coverage reserves a cycle, finishes runs after its immutable reservation watermark but before the verified close, then proves the close resets watch lag to zero and the next scout window keeps those intervening runs eligible, selecting them only when they fit within the configured trailing cap. Newer runs may displace them from that bounded selection. Later runs finishing after close accrue normally toward the next reminder.
  - **c5:** After `st4` lands, an integration test proves a recurring audit item below `20` runs produces verified `RESULT: no_change`, creates no edit/commit, and re-arms in place without launching a model; at `20` or more it executes the same CLI cycle and closes with the watch receipt.
  - **c6:** Simultaneous watch and schedule launch yields one reserved cycle and one paid scout. The loser consumes the typed `cycle-already-open` refusal, does not call `start` again, and the winner's scout receives and uses the reserved `cycle_id`.

## Build invariants

- Every task touching `tools/tillr*`, `config/tillr/`, or packed sources includes matching [`yolo-packs/tillr`](../../yolo-packs/tillr/) updates produced by `just pack-sync` in the same commit.
- The scout is read-only at the seat and process boundary. Durable mutations use `tillr-audit`, `tillr-item`, or the configured external sink; no agent brief or external hook opens SQLite directly.
- Each task adds narrow `-run` tests for its behavior. Whole-package/repository regression suites remain for the landing gate rather than becoming companion-plan criteria.
