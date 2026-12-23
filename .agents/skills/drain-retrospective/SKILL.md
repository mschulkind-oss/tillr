---
name: drain-retrospective
description: Use when auditing an overnight or multi-hour tillr drain run ("what's going on, what went right, what went wrong, how healthy is it") to produce an honest prose verdict, an interpretable 6-bucket spend/time rework waterfall, root-cause stall diagnoses, and 1-line owner unblocks via parallel cold scouts.
---

# Drain Retrospective — Honest Verdict & Parallel Scout Playbook

Use this skill whenever the owner asks for a deep-dive retrospective on a multi-hour or overnight `tillr` drain run, asks whether the drain actually performed well, or needs to diagnose why throughput dropped or lanes stalled.

## Core Principles

1. **Never diagnose inline in a long-lived session.** Fan out parallel, cold, read-only `scout` subagents (same model/effort across the fan-out so prompt caches share) and synthesize their findings into one crisp, prose-first report.
2. **Never report a bare "goodput %" as a standalone verdict.** Raw landed-item spend % is uninterpretable because it lumps together healthy in-flight work, hidden rework on landed items, parked split/design waits, and true waste. Always decompose **both dollars and agent wall-hours** into the 6-bucket waterfall below.
3. **Never call a degraded drain healthy.** If trunk is red, ordinary lanes are `0/N` with ready work queued, or live alarms are unsettled, say so in the opening sentence even if earlier hours had high throughput ("A Tale of Two Regimes").
4. **Separate scaling caps from admission holds.** A capacity floor (`--min-lanes`) or AIMD cap of 10 does not mean work is admitted; always check `drain.slot-idle`, `drain.capacity`, active holds, and fixer state.
5. **Lead with plain-English work names** (raw `item-*` IDs in parentheses) and end with exact, actionable 1-line fixes/unblocks.

## The 6-Scout Parallel Fan-Out

Pick the time window (e.g., last roll/launch timestamp `T0` → `now`) and launch these **6 read-only scouts in parallel** (all strictly read-only: no `.tillr/state.db`, Git, or process mutations; prepend the jail durable `bin` directory to `PATH` (the `jail-mechanics` skill gives its location) and strip `.yolo/bin/launch`):

### Scout 1 — Stall, Admission & Fixer Diagnosis
- Live snapshot: `tillr-view statusline`, running loop PID + `vcs.revision` vs. `HEAD`, `df -h /tmp`, 2s `/sys/fs/cgroup/cpu.stat` `effective_cores_used` + `cpu.pressure` + `memory.pressure`.
- Chronological timeline around any throughput cliff or `0/N` ordinary-lane episode.
- Exact admission refusals (`drain.slot-idle`, `drain.capacity`, `tillr-drain why`, `pass.go` hold reasons) — distinguish AIMD cap collapse from placement/slot-accounting bugs (`ReasonNoLane` with free slots) or policy/repair holds.
- Active red trunk checks & any stuck/held trunk fixer (check `holds` for uncleared `stage-failed` / `item-fault` holds that keep absorbing new red attachments without running).

### Scout 2 — Heavy-Proof & Infrastructure Fault Trace
- Inspect all `drain.heavy-fault` events in the window (first, latest, distinct guard tokens vs. repeated single guard).
- Check whether retained checkouts, cleanup markers, or live descendant PIDs exist.
- Trace the failing code path (e.g., `tools/tillr-drain/heavyrun/heavy_supervisor.go`) and recent commits to separate new regressions from pre-existing failure modes and missing diagnostic evidence.

### Scout 3 — Interpretable 6-Bucket Spend & Wall-Time Waterfall
Remember `.tillr/state.db` timestamps (`ts`, `started_at`, `finished_at`) are **Unix ms integers** and run spend is `COALESCE(usage_cost_usd, 0) + COALESCE(child_cost_usd, 0)`.

Partition **every run** overlapping `[T0, now]` into mutually exclusive buckets (reporting **$ spend, % of spend, agent wall-hours, run count, distinct item IDs** for each):

| Bucket | Definition |
|---|---|
| **A. Clean first-pass final landers** | Items with a final landing in-window, 1 work/worker run, and 0 conflict/retry/verify failures (`$/clean-item` baseline). |
| **B. Other final landers (rework + baseline)** | Split into proven rework tax (build retries, conflict answers, verify/gate failures, review rejections) vs. baseline delivery. |
| **C. Healthy in-flight / still-queued** | Items currently `in-queue` or `running` with no observed fault hold or run failure (**not waste**). |
| **D1. Parked on split closure & design waits** | Blocked items waiting on split-parent closure or owner/design answers (often the #1 money sink). |
| **D2. True stranded / faulted / owner waits** | `item-fault`, `trunk-red`, settlement failures, abandoned/reclaimed runs. |
| **D3. Alert triage & resolved-elsewhere** | Alert-linked triage (often cheap in $, expensive in wall-hours) and closed/already-landed rows. |
| **E. Trunk repair fixers** | Count of fixers, % proved green, final-landed vs. `resolved-elsewhere`, total spend & wall-hours, median handoff-to-proof time. |
| **F. Unattached overhead (`item_id IS NULL`)** | Scouts, triage, classify without an attached item. |

Also compute:
- **Seat asymmetry:** wall-time share vs. dollar share per seat (`build` vs. `design` vs. `review` vs. `triage`).
- **Flow-health ratios:** first-pass clean land rate (%), median runs per landed item, median/p90 freshly-built lead time, clean-apply rate (`0` `land.conflict`), and **net queue burn** (final landings vs. new additions/split children).

### Scout 4 — Top Spend-Sink Audit (Usually `design` / `conflict-answer@v1`)
- Top 15 items by spend in the dominant cost seat/workflow: plain-English title, ID, run count, `$`, current state, and whether repeats hit the same conflict ID or unchanged candidate tree.
- Before/after `$/hr` comparison around any recently landed dedup/parking commits.
- Deep-read 2–3 top spenders to explain *why* they looped (e.g., prose-rephrased reviewer findings on an unchanged tree, seat/split requests routed to design, split-criteria validation failures) and recommend 2–3 high-ROI cuts.

### Scout 5 — Stuck Priority-Item Unblock Brief
- For every blocked high-priority item or live alarm, read its exact `waiting_on`, `holds`, open question, and latest verdict.
- Check whether the blocking premise is already stale on `HEAD` (e.g., doc/statemap drift already fixed, owner ruling already landed).
- Return a **2-line blocker + 1-line owner decision/command** for each item.

### Scout 6 — Whale, Planner CPU, `/tmp` & Roll Freshness Retrospective
- Locate the active whale session / duty delivery log (`duty` decisions, urgent escalations, safety-net fires).
- Query `.tillr/telemetry.db` (`drain.loop-pass` `phases_ms.plan`, `drain.process-cpu`) for median/p90 `plan` wall time and loop lifetime CPU%.
- Pull `/tmp` high-water marks (count of samples >80%, peak %, any `ENOSPC`) and compare installed binary `vcs.revision` / mtime against `HEAD`.

## Output Structure (Prose-First Master Report)

Synthesize all 6 scouts into one scannable report:
1. **Honest Verdict (2–4 sentences):** Plain-English regime summary (what flew vs. what broke, and live health status).
2. **Decomposed Waterfall Table + Flow Ratios:** The 6-bucket table, seat time-vs-dollar asymmetry, first-pass rate, repair success rate, and net queue burn.
3. **Concrete Root-Cause Bugs (numbered):** Each stall/fault with exact file/line/event evidence (never guess).
4. **Top Spend Leak & Mitigation:** Where the money actually went and how to cut it.
5. **What Actually Worked:** Verify recent fixes with before/after measurements.
6. **Exact Immediate Action Plan:** Non-overlapping surgical fixes + 1-line queue unblocks ready for owner green-light.
