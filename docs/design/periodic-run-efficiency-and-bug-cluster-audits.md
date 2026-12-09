---
title: "Periodic run-efficiency and bug-cluster audits: mechanical reminders, cheap scout passes, and target-routed findings"
status: in-review
stage: DESIGN
updated: 2026-12-09
tags: [design, audit, tillr-audit, tillr-watch, scheduled-tasks, efficiency, telemetry]
summary: "Specifies a built-in periodic Run-Efficiency and Bug-Cluster Audit on composable-audit-loops (tillr-audit), triggered mechanically by tillr-watch (never operator memory) and executable autonomously via scheduled-tasks (st4), using a cheap read-only scout to route self-repo findings to tillr-item and cross-project findings through a pluggable external sink with zero Flapboard coupling in tillr core."
next: "Rule OQ-PEA1 through OQ-PEA4 (trigger cadence, unattended self-filing authority, external-sink contract, and unification with bug-class-audit) so this design can move to DECIDED."
depends-on:
  - ./composable-audit-loops.md
  - ./scheduled-tasks.md
vantage:
  status-chip: true
---

# Periodic run-efficiency and bug-cluster audits

**Status:** 2026-12-09. Nothing built. Codebase claims verified against commit `30037513`.

> **In short.** Periodic audits over the last 100 to 200 runs consistently uncover the largest cost and latency wins in a live drain, yet today they happen only when a person or coordinating session remembers to run them. Pairing a mechanical `tillr-watch` trigger with a bounded read-only scout loop on `tillr-audit`, autonomous recurrence via `scheduled-tasks`, and a pluggable external-finding sink turns ad-hoc retrospective sweeps into a closed-loop operational habit with zero tracker-specific coupling in `tillr` core.

**Why it matters.** Unattended and attended drains accumulate silent spend leaks (such as bash hot spots, unbounded triage turns, timeout tails, and retry churn) that per-item gates never catch because each individual run looks locally valid.

**The shape.** Four cooperating pieces: a `tillr-watch` due-ness rule (`run-efficiency-audit-due`) that settles only on a verified `loop.cycle.closed` receipt, an optional recurring `scheduled-tasks` item (`st4`) for whale-free drains, a bounded read-only `run-efficiency-audit` loop config under `config/tillr/loops/`, and a generic target router separating `scope: "self"` (`tillr-item`) from `scope: "external"` (pluggable external-finding sink).

**Cost.** Adds one `tillr-watch` rule and projection, one `config/tillr/loops/run-efficiency-audit.json` config, one optional external-sink hook contract in `.tillr.toml`, and a small read-only scout spend (capped at `$0.50` per cycle) every 150 runs or 24 active hours.

**Start at:** [Section 2](#2-mechanical-trigger-never-rely-on-whale-memory) for the watch rule and `scheduled-tasks` duality, then [Section 4](#4-generic-target-routed-findings-with-zero-tracker-coupling) for target routing.

**Needs your ruling:** [`OQ-PEA1`](#OQ-PEA1), [`OQ-PEA2`](#OQ-PEA2), [`OQ-PEA3`](#OQ-PEA3), [`OQ-PEA4`](#OQ-PEA4).

**Reads with:** [Composable audit and meta-loops](./composable-audit-loops.md) (`tillr-audit` verifier, `audit_cycles` receipts, and `bug-class-audit`), [Scheduled tasks](./scheduled-tasks.md) and [Scheduled tasks plan](./scheduled-tasks-plan.md) (`st4` in-place `--every` recurrence and `no_change` re-arm), [Operating rulings](../reference/operating-rulings.md) (whale optionality and Principle Zero), [Adaptive model routing and cache preservation](./adaptive-model-routing-and-cache-preservation.md) (`tillr-trace` efficiency rollups), and [the roadmap](../tillr/roadmap.md) (priority placement).

---

## 1. Problem and motivation

Per-item checks verify whether one patch builds and passes tests. They cannot see fleet-level waste that spans dozens of runs.

Recent manual audits over trailing windows of 100 to 200 completed runs, executed by a single cheap read-only **scout** (a low-cost, read-only subagent that inspects traces and store summaries without editing files; defined in [What a designer reads itself and what goes to scouts](./tillr-designer-scouts.md)), exposed six concrete drains on time and quota that no per-item gate caught:

1. **Worker bash hot spots:** 37% of total worker bash time went to repeatedly grepping `.tillr/` state and lane directories.
2. **Unbounded classification loops:** 31% of dispatches landed in unbounded 100-turn `classify` runs.
3. **Evaluation timeout tails:** 80-minute evaluation-seat timeout tails stalled berths long after useful work had stopped.
4. **Retry and ping-pong churn:** Items cycling through attempts `a22` to `a25` burned repeated tokens without converging.
5. **Wasted `resolved-elsewhere` runs:** 183 runs executed on work that had already been resolved on another path.
6. **Phantom live-run counters:** Stale `runs_live` projections misreported active berth occupancy.

Each of these defects was obvious once a cheap scout looked across 100 to 200 runs at once. The structural failure is not detection difficulty; it is **trigger reliability**. When audits depend on **the whale** (the coordinating AI session operating `tillr` on the owner's behalf; defined in [Authority, not approval](../reference/authority-not-approval.md#terms)) or a human remembering to ask for one, busy weeks skip audits right when fleet waste is highest.

This design applies Principle Zero (enforce operational invariants mechanically rather than relying on memory or prose reminders) to fleet efficiency and recurring bug-cluster audits.

---

## 2. Mechanical trigger: never rely on whale memory

Two complementary mechanisms ensure the audit runs on time whether a whale session is attached or the drain is running unattended. Both paths converge on the same durable receipt in `.tillr/state.db`.

```mermaid
flowchart TD
    Runs["Completed runs (run.finish)<br/>and elapsed wall clock"] --> Watch["tillr-watch rule:<br/>run-efficiency-audit-due"]
    Watch -->|"Attended drain:<br/>wakes whale"| Whale["Whale spawns cheap<br/>read-only scout"]
    Sched["scheduled-tasks item (st4):<br/>--due +24h --every 24h"] -->|"Unattended drain:<br/>no whale attached"| Drain["Drain dispatches read-only<br/>scout item"]
    Whale --> Audit["tillr-audit start / record / verify / close<br/>(loop_id: run-efficiency-audit)"]
    Drain --> Audit
    Audit --> Receipt["Verified loop.cycle.closed receipt<br/>in audit_cycles + events"]
    Receipt -->|"Clears alert &<br/>resets counters"| Watch
```

### 2.1 `tillr-watch` rule (`run-efficiency-audit-due`)

A shipped rule at `tools/tillr-watch/rules/run-efficiency-audit-due.toml` tracks how many runs have completed and how much time has elapsed since the last verified `run-efficiency-audit` cycle closed.

The rule reads a store projection `audit_run_lag:run-efficiency-audit` (computed from `runs` finished after the latest `audit_cycles` row with `loop_id = "run-efficiency-audit"` and `state = "closed"`, or from store start if none exists) alongside `run.finish` and `loop.cycle.closed` events.

The rule fires when **either** condition holds:

1. **Run-volume threshold:** `completed_runs_since_last >= N` (default `150` completed runs).
2. **Time-with-activity threshold:** `hours_since_last >= T` (default `24` hours) **and** `completed_runs_since_last >= min_runs` (default `20` completed runs).

The `min_runs` floor prevents idle repositories from firing empty reminders overnight or over weekends. When fewer than `20` runs have finished since the last closed audit, the clock threshold stays silent.

```toml
# Sketch of tools/tillr-watch/rules/run-efficiency-audit-due.toml
[[rule]]
id = "run-efficiency-audit-due"
scope = "core"
severity = "info"
thresholds = { max_runs = 150, max_hours = 24, min_runs = 20 }

[rule.reads]
events = ["run.finish", "loop.cycle.closed"]
projections = ["audit_run_lag:run-efficiency-audit"]

[rule.when]
group_by = "global"
pattern = "predicate_match"
match = 'lag.runs_since_close >= threshold.max_runs or (lag.hours_since_close >= threshold.max_hours and lag.runs_since_close >= threshold.min_runs)'
clear_when = 'event.kind == "loop.cycle.closed" and event.loop_id == "run-efficiency-audit"'

[rule.guidance]
summary = "Run-efficiency and bug-cluster audit is due ({{lag.runs_since_close}} runs completed over {{lag.hours_since_close}}h since the last verified cycle)."
check = ["Run tillr-view audits --loop run-efficiency-audit to inspect the last cycle receipt and trailing window."]
do = ["Spawn a cheap read-only scout over the last 100 to 200 runs, route deduplicated findings, and close the cycle via tillr-audit close."]

[rule.delivery]
remediation = "escalate"
receiver = "operator-session"
```

### 2.2 Settling requires a verified `audit_cycles` receipt

The `run-efficiency-audit-due` episode clears **only** when `tillr-audit close` succeeds for `loop_id = "run-efficiency-audit"`, writing a `closed` row in `audit_cycles` and emitting `loop.cycle.closed` with an explicit outcome (`"findings-routed"` or `"no-change"`).

- Running `tillr-watch settle` without a closing `loop.cycle.closed` receipt is rejected for this rule (or immediately re-opens on the next projection evaluation because `lag.runs_since_close` has not reset).
- Abandoning an opened cycle without satisfying postconditions fires the existing `loop-cycle-unverified` rule from [Composable audit and meta-loops](./composable-audit-loops.md#5-observatory-and-tillr-watch-integration).
- When the scout finds zero new actionable issues, it still records its `window_metrics` evidence and an explicit `no_change_reason` before calling `tillr-audit close`, producing a valid `no-change` receipt that resets both the run counter and the elapsed clock.

### 2.3 Autonomous execution when no whale is attached (`scheduled-tasks` `st4`)

Under [Operating rulings](../reference/operating-rulings.md), the whale is optional: an unattended drain must still run periodic audits without waiting for a coordinating session to wake up.

Once `st4` (in-place `landed -> in-queue` recurrence and verified `no_change` re-arm in [Scheduled tasks](./scheduled-tasks.md#53-re-arming-in-place-and-the-transition-the-machine-is-missing) and [Scheduled tasks plan](./scheduled-tasks-plan.md)) lands, a repository can schedule the audit as a recurring queue item:

```sh
tillr item request --store .tillr/state.db \
  --title "Periodic run-efficiency and bug-cluster audit" \
  --due +24h --every 24h --by whale
```

When the due time arrives in an unattended drain:

1. The drain dispatches the item onto a read-only scout seat.
2. The scout checks `audit_run_lag:run-efficiency-audit`. If fewer than `min_runs` (`20`) completed since the last closed cycle, the scout exits immediately with verified `RESULT: no_change` so `st4` re-arms `due_at = completed_at + 24h` at near-zero cost.
3. Otherwise, the scout runs the exact same `tillr-audit start -> record -> verify -> close` flow, routes findings, and finishes with verified `RESULT: no_change` (no repository code diff is produced).
4. Because `tillr-audit close` emits `loop.cycle.closed` for `run-efficiency-audit`, the `tillr-watch` rule resets automatically. If a whale later attaches, it sees a fresh receipt and does not duplicate the audit.

---

## 3. Cheap read-only scout audit

The audit loop is declared at `config/tillr/loops/run-efficiency-audit.json`, following the schema in [Composable audit and meta-loops](./composable-audit-loops.md#2-pluggable-loop-configuration-configtillrloopsjson) with `"charters": ["*"]`.

### 3.1 Bounded budget and read-only posture

The audit must pay for itself many times over. To prevent the auditor itself from becoming a spend leak, every cycle enforces hard bounds:

- **Seat:** `scout` (cheap, fast model configured in the active backend policy).
- **Tools:** Read-only inspection and `tillr` / `tillr-trace` / `tillr-view` / `tillr-audit` read/record CLI faces only. No file edits, no worktree mutations, and no direct SQLite access.
- **Turn ceiling:** `25` turns default.
- **Spend ceiling:** `$0.50` USD default per cycle.
- **Soft wall-clock budget:** `5m` default.
- **Window size:** Trailing `N` completed runs (`150` default, clamped to `[100, 200]` when overridden manually).

### 3.2 Inputs inspected

The scout reads four structured summaries over the trailing run window rather than raw full transcripts:

1. **Trace spend and tool hot spots (`tillr-trace`):** Per-run token spend, prompt-cache hit rate, wall time, turn counts, and aggregated tool-call duration by command prefix (catching bash hot spots such as `.tillr/` grep loops and slow test invocations).
2. **Store run and dispatch metrics (`tillr-view` / `tillr-audit`):** Attempt counts per item (flagging `>= 4`-attempt churn and `a22`-style ping-pong), seat timeout tails (`run.model-timeout`), refusal reasons, `resolved-elsewhere` spend after run start, and mismatches between projected `runs_live` and active worker leases.
3. **Failure-shape and alert clusters:** Repeated `alert_episodes`, `drain.item-fault` sequences, and `bug-class-audit` structural failure shapes across the same window.
4. **Existing open work for deduplication:** Open items in `.tillr/state.db` (`tillr-item list`), recent landed commit subjects on `HEAD`, and (when an external sink supports search) open tickets in target external projects.

### 3.3 Deduplication rules

Duplicate findings erode trust faster than missed ones. Every candidate finding must carry a deterministic **dedupe key** *(coined here: a canonical tuple `(scope, target_project, failure_shape_slug)` derived from the root cause rather than an individual run ID)*.

Before routing any finding:

1. **Check `HEAD`:** If a commit landed after the affected runs already fixed the root cause, record the finding as `disposition: "already-fixed"` with the commit SHA and do not file.
2. **Check open local items (`scope: "self"`):** If an open `tillr` item matches the dedupe key or root cause, append the new quantitative evidence (wasted runs, tokens, or wall minutes in this window) as a note/comment instead of creating a second item (`disposition: "deduped-comment"`).
3. **Check open external tickets (`scope: "external"`):** If the configured external sink supports search and returns an open ticket matching the dedupe key, append the new evidence to that ticket (`disposition: "deduped-comment"`) rather than opening a duplicate.

### 3.4 Mechanical checkpoints verified by `tillr-audit`

`tillr-audit close` refuses to close the cycle (`on_violation: "refuse-close"`) unless all three evidence artifacts are recorded and valid:

| Evidence kind | Required fields | Verified postcondition |
| :--- | :--- | :--- |
| `window_metrics` | `window_start_run_id`, `window_end_run_id`, `runs_analyzed`, `total_spend_usd`, `top_bash_hotspots`, `timeout_count`, `churn_items` | `runs_analyzed > 0` and covers the trailing window since the previous closed cycle (or bounded cap `200`). |
| `findings_packet` | `outcome` (`"findings-routed"` or `"no-change"`), `findings[]` (each with `scope`, `target_project`, `dedupe_key`, `summary`, `evidence`, `estimated_savings`, `disposition`), `no_change_reason` (required when `findings` is empty) | Either every finding has a valid `scope`, non-empty quantitative `evidence`, and non-empty `dedupe_key`, or `outcome == "no-change"` with a non-empty `no_change_reason`. |
| `routing_receipts` | `receipts[]` (mapping each actionable finding's `dedupe_key` to `action`, `destination`, `external_id`, `status`) | Every actionable finding in `findings_packet` has a matching receipt (`filed`, `commented`, `proposed`, or `recorded-in-brief`). |

---

## 4. Generic target-routed findings with zero tracker coupling

A `tillr` audit frequently uncovers two distinct classes of defects: issues inside the repository being drained (a flaky test, a noisy check, a bloated agent brief) and issues in upstream tools or infrastructure (`tillr` itself, `yolo-jail`, `vantage`, `dotfiles`, or a third-party dependency).

`tillr` core must remain strictly tracker-agnostic. **Flapboard, GitHub Issues, Jira, and Linear must never appear in `tillr` core binaries or Go packages.** Instead, every finding declares a `scope` and routes through a generic boundary:

| Finding `scope` | Meaning | Default destination | Deduplication |
| :--- | :--- | :--- | :--- |
| `"self"` | Defect, slow check, brief, or efficiency win in the current repository | Local store via `tillr-item request` (or staged in audit brief per [`OQ-PEA2`](#OQ-PEA2)) | Searches open items in `.tillr/state.db` and recent `HEAD` commits |
| `"external"` | Defect or feature request belonging to another project (`target_project`, e.g., `tillr`, `yolo-jail`, `vantage`, `dotfiles`) | Optional **external-finding sink** *(coined here: a workspace- or pack-configured command hook or adapter that consumes a canonical finding JSON payload and returns a routing receipt)*; falls back to durable audit brief and Observatory panel when unconfigured | Delegated to the external sink when configured; otherwise keyed by `dedupe_key` in `audit_evidence` |

### 4.1 Pluggable external-finding sink contract

A workspace or pack opts into external routing by declaring a sink command (configuration surface ruled in [`OQ-PEA3`](#OQ-PEA3)). For example, in `.tillr.toml`:

```toml
[audit.external_sink]
command = ["tillr-external-sink-flapboard"]
timeout = "30s"
```

When the auditor routes an `external` finding, `tillr-audit` (or the whale orchestrator) invokes the configured command with one canonical JSON object on `stdin`:

```json
{
  "version": 1,
  "cycle_id": "cycle-20261209-01",
  "dedupe_key": "external:yolo-jail:tmp-overlay-stall",
  "target_project": "yolo-jail",
  "title": "Tmp overlay stall adds 40s latency to parallel test runs",
  "summary": "18 of 150 runs hit >30s stat latency on /tmp during parallel Go tests.",
  "evidence": {
    "runs_affected": 18,
    "runs_analyzed": 150,
    "estimated_savings": "12m wall time per 150 runs",
    "sample_run_ids": ["run-1041", "run-1088"]
  },
  "severity": "warning"
}
```

The sink command writes one JSON receipt to `stdout` and exits `0`:

```json
{
  "status": "filed",
  "destination": "flapboard:yolo-jail",
  "external_id": "fb-4821",
  "url": ""
}
```

Valid `status` values are `"filed"`, `"commented"`, `"already-open"`, or `"skipped"`.

- **When Flapboard is hooked up (e.g., via `yolo-packs`):** The Flapboard adapter script searches open tickets for `target_project`, deduplicates against `dedupe_key` and title, files a new ticket or appends a comment via the `flapboard` CLI, and returns the receipt.
- **When no external sink is configured:** `tillr` does not error or drop the finding. It records `status: "recorded-in-brief"`, `destination: "observatory"`, and surfaces the finding in `tillr-view audits` and the structured audit brief so the operator can file it manually or wire a sink later.
- **When the external sink fails (non-zero exit, timeout, or invalid JSON):** The finding is not lost. `tillr-audit` records `status: "sink-failed"` with the stderr diagnostic, degrades the finding to the audit brief and Observatory panel, and emits a warning so the operator fixes the sink without blocking the cycle receipt.

---

## 5. Failure modes, concurrency, defaults, and invariants

### 5.1 Degenerate inputs and edge cases

| Case | Behavior |
| :--- | :--- |
| **Zero completed runs (fresh store)** | `run-efficiency-audit-due` stays silent (`0 < min_runs`). Manual invocation records `runs_analyzed: 0` with `outcome: "no-change"` and `no_change_reason: "no completed runs in window"`. |
| **Idle repository (`>= 24h`, `< 20` runs)** | Watch rule stays silent. Autonomous `st4` item exits with `RESULT: no_change` and re-arms `+24h` without invoking the scout model. |
| **Missing or empty `tillr-trace` directory** | Scout degrades gracefully to `.tillr/state.db` run/attempt/alert metrics, flags `trace_unavailable: true` in `window_metrics`, and notes missing trace telemetry as a `scope: "self"` finding. |
| **Zero actionable findings** | Scout records `window_metrics` and `findings_packet` with `outcome: "no-change"` and an explicit `no_change_reason`, then closes the cycle so counters reset. |
| **Large finding burst (`> 5` findings in one cycle)** | Scout ranks findings by estimated token/wall-time savings and caps auto-filed `scope: "self"` items at `5` per cycle (remaining findings are recorded in the brief for the next cycle). |

### 5.2 Concurrency and single-writer boundaries

- **Single active cycle per `loop_id`:** `tillr-audit start` acquires the store transaction lock and refuses to open a second `open` cycle for `run-efficiency-audit` while one is already `open` (returning `cycle-already-open` with the active `cycle_id`). If both a whale wake and an autonomous `st4` scheduled item trigger at the same instant, the second caller sees the active cycle and yields without duplicating scout spend.
- **One writer per state surface:** Only `tillr-audit` writes `audit_cycles` and `audit_evidence`. Only `tillr-item` writes `items`. Only the configured external sink writes to external trackers. The scout never mutates repository files or SQLite directly.

### 5.3 Defaults with units

| Knob | Default | Unit | Notes |
| :--- | :--- | :--- | :--- |
| `max_runs` | `150` | completed runs | Fires `run-efficiency-audit-due` regardless of elapsed time (subject to [`OQ-PEA1`](#OQ-PEA1)) |
| `max_hours` | `24` | hours | Fires when elapsed time reaches `24h` and `runs_since_close >= min_runs` (subject to [`OQ-PEA1`](#OQ-PEA1)) |
| `min_runs` | `20` | completed runs | Idle-repo floor preventing empty time-based alerts |
| `scout.max_turns` | `25` | turns | Hard turn ceiling for the read-only scout |
| `scout.max_spend_usd` | `0.50` | USD | Hard spend ceiling per audit cycle |
| `scout.soft_wall_budget` | `5` | minutes | Soft wall-clock target for scout completion |
| `max_auto_filed_self` | `5` | items per cycle | Prevents a noisy audit from flooding the local queue |
| `external_sink.timeout` | `30` | seconds | Per-finding timeout when invoking the external sink command |

### 5.4 Forbidden behaviors

1. **Never rely on prose memory to schedule audits.** The watch rule (and `st4` item in unattended mode) is the sole trigger.
2. **Never import or hardcode Flapboard (or any specific external tracker) inside `tillr` core.** All external tracker integration lives behind the pluggable external-finding sink.
3. **Never let the audit scout edit repository files or bypass `tillr` CLI faces.**
4. **Never file duplicate items or tickets without running the deduplication check first.**
5. **Never spam idle repositories** where fewer than `min_runs` completed since the last closed audit.

### 5.5 What done looks like

An operator can verify the built system through four concrete behaviors:

1. After `150` completed runs (or `24h` with `>= 20` runs) without a closed `run-efficiency-audit` cycle, `tillr-watch` fires `run-efficiency-audit-due`; settling it without a verified `loop.cycle.closed` receipt is refused.
2. Running the read-only scout records `window_metrics`, `findings_packet`, and `routing_receipts`, closes the cycle via `tillr-audit close`, and immediately clears the watch alert.
3. A `scope: "self"` finding creates or appends to one deduplicated `tillr` item; a `scope: "external"` finding routes through the configured external sink (or lands cleanly in `tillr-view audits` when no sink is configured).
4. In an unattended drain with `st4` enabled, the recurring audit item runs on schedule, re-arms via verified `no_change`, and resets `run-efficiency-audit-due` with zero whale intervention.

---

## 6. Open questions

1. 💬 **OQ-PEA1: What should the default trigger thresholds be for `run-efficiency-audit-due`?**

   Firing too often wastes scout tokens on small sample sizes; firing too rarely lets a 30% spend leak run for days before anyone notices.

   - **Option A (`150` runs or `24h` with `>= 20` runs):** Matches the 100 to 200 run window where recent audits had high signal while guaranteeing a daily sweep on active repos and silence on idle ones.
   - **Option B (`100` runs or `12h` with `>= 15` runs):** Faster detection during heavy drains at roughly 1.5x to 2x scout spend.
   - **Option C (`250` runs or `48h` with `>= 30` runs):** Lowest audit overhead, but leaves regressions running up to two days.

   <!-- vantage: question id=OQ-PEA1 leaning="Option A: 150 runs or 24h with a 20-run activity floor matches the proven 100 to 200 run signal window while keeping idle repositories silent." -->

   _Leaning:_ Option A: 150 runs or 24h with a 20-run activity floor matches the proven 100 to 200 run signal window while keeping idle repositories silent.

   **Answer:**
   > _(empty, fill in when decided)_

2. 💬 **OQ-PEA2: During unattended runs, should `scope: "self"` findings auto-file `tillr-item request` items or stage in an audit brief first?**

   When a whale is present, it can review scout findings before filing. When a drain runs unattended via `st4`, the scout must either file deduplicated items directly or wait for human review.

   - **Option A (auto-file deduplicated `request` items, capped at 5 per cycle):** Turns efficiency wins into immediate queue work with zero human bottleneck; cap and dedupe prevent queue floods.
   - **Option B (stage in Observatory audit brief until whale or owner approves):** Zero risk of low-value items entering the queue, but efficiency fixes wait until someone checks the brief.

   <!-- vantage: question id=OQ-PEA2 leaning="Option A: auto-filing deduplicated request items capped at 5 per cycle lets unattended drains close the loop on efficiency regressions without waiting for a human." -->

   _Leaning:_ Option A: auto-filing deduplicated request items capped at 5 per cycle lets unattended drains close the loop on efficiency regressions without waiting for a human.

   **Answer:**
   > _(empty, fill in when decided)_

3. 💬 **OQ-PEA3: How should workspaces configure the pluggable external-finding sink?**

   `tillr` core stays tracker-agnostic, so workspaces need one clean way to attach an adapter such as Flapboard or GitHub Issues without coupling Go core to any tracker.

   - **Option A (stdin/stdout JSON command hook in `.tillr.toml` under `[audit.external_sink]`):** Matches existing `tillr` hook conventions, works with any script or pack binary, and needs zero plugin discovery magic.
   - **Option B (pack-discovered executable on `PATH` named `tillr-finding-sink-<name>`):** Zero per-repo config once a pack is installed, but adds implicit `PATH` coupling.

   <!-- vantage: question id=OQ-PEA3 leaning="Option A: declaring the external sink command explicitly in .tillr.toml keeps routing inspectable, hermetic, and consistent with existing tillr hooks." -->

   _Leaning:_ Option A: declaring the external sink command explicitly in .tillr.toml keeps routing inspectable, hermetic, and consistent with existing tillr hooks.

   **Answer:**
   > _(empty, fill in when decided)_

4. 💬 **OQ-PEA4: Should `run-efficiency-audit` merge with `bug-class-audit` into one combined periodic scout loop or stay a separate loop?**

   Both loops inspect the same trailing window of runs, alerts, and failure shapes. Keeping them separate allows independent cadences; merging them halves scout context-loading cost and produces one unified audit receipt.

   - **Option A (unify into one periodic scout loop that emits both efficiency findings and Owner Brainstorm Briefs):** One trigger, one scout pass, one receipt, and zero duplicate trace scanning.
   - **Option B (keep `run-efficiency-audit` and `bug-class-audit` as two separate loops):** Cleaner separation between tactical cost findings and owner-level structural briefs, at the cost of two triggers and two scans.

   <!-- vantage: question id=OQ-PEA4 leaning="Option A: unifying both checks into one periodic scout pass avoids scanning the same 150 runs twice while still routing tactical findings and Owner Brainstorm Briefs to their respective outputs." -->

   _Leaning:_ Option A: unifying both checks into one periodic scout pass avoids scanning the same 150 runs twice while still routing tactical findings and Owner Brainstorm Briefs to their respective outputs.

   **Answer:**
   > _(empty, fill in when decided)_

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| [`OQ-PEA1`](#OQ-PEA1) | **Open (awaits owner decision).** Default `run-efficiency-audit-due` trigger thresholds (`150` runs or `24h` with `>= 20` runs vs. tighter or looser cadence). | Open | [Section 2.1](#21-tillr-watch-rule-run-efficiency-audit-due) | Unbuilt |
| [`OQ-PEA2`](#OQ-PEA2) | **Open (awaits owner decision).** Whether unattended `scope: "self"` findings auto-file deduplicated `tillr-item request` items (capped at 5 per cycle) or stage in an audit brief for approval. | Open | [Section 4](#4-generic-target-routed-findings-with-zero-tracker-coupling) | Unbuilt |
| [`OQ-PEA3`](#OQ-PEA3) | **Open (awaits owner decision).** External-finding sink configuration surface (`.tillr.toml` `[audit.external_sink]` command hook vs. `PATH`-discovered pack binary). | Open | [Section 4.1](#41-pluggable-external-finding-sink-contract) | Unbuilt |
| [`OQ-PEA4`](#OQ-PEA4) | **Open (awaits owner decision).** Whether to unify `run-efficiency-audit` and `bug-class-audit` into one combined periodic scout loop or keep two separate loops. | Open | [Section 3](#3-cheap-read-only-scout-audit) | Unbuilt |
