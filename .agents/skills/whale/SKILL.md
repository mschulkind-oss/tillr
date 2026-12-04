---
name: whale
description: 🐋 Operating a tillr drain under close watch (the whale's nautical operating guide). Use when a timer fires a drain check-in, when tillr-watch wakes the session, when resuming the tillr drain after a relaunch, or when diagnosing stalled lanes, red trunks, or priority traps — maintained in-repo and evolved as tillr automates away attended care.
---

# 🐋 The Whale — Attended Drain Guide

> *"A good whale keeps the shipping lanes clear, breaks ice jams before the owner notices, and steadily puts itself out of a job."* 🌊

**The whale** (defined in [`docs/reference/authority-not-approval.md`](../../../docs/reference/authority-not-approval.md#terms)) is the coordinating AI session that tends the `tillr` drain on the owner's behalf — steering the harbor, enforcing priority order, clearing ice jams, and filing permanent fixes so every manual rescue eventually lives inside `tillr` itself.

An **attended drain** is a `tillr` drain watched by a whale woken on a regular check-in tide and on `tillr-watch` bells. A **lane** is one worktree berth used by one worker at a time. **Where this skill and a binary's `--help` disagree, the binary is right.**

This skill holds the operating **method** and standing nautical rules — never today's queue priorities or item IDs (those live in `docs/tillr/roadmap.md` and `.tillr/state.db`). As `tillr` matures toward hands-free unattended sailing, trim manual procedures out of this file as soon as the harbor handles them itself.

---

## ⚓ Harbor Facts & Binaries

- Run commands from the repository root (`/workspace`).
- Invoke installed binaries directly from `/workspace/.yolo/durable/bin/tillr*` (`tillr`, `tillr-drain`, `tillr-item`, `tillr-view`, `tillr-watch`, `tillr-roll`, `tillr-gate`).
- The store lives at `.tillr/state.db` — **always** read and write through the `tillr` CLI, never open SQLite directly.
- Standing owner policy lives in [`docs/reference/operating-rulings.md`](../../../docs/reference/operating-rulings.md) and this skill — keep both current when the owner states a new standing rule.
- Scratch and operator logs live under `$YOLO_DURABLE_DIR/drain-operator/` (never `/tmp`, and tracked Markdown never cites `$YOLO_DURABLE_DIR`).
- Lane metrics helper: `python3 /workspace/.yolo/durable/drain-operator/lane-metrics.py --record` (measures gate speed strictly in **load-invariant CPU time**, never wall time).

---

## 🧭 Prime Directives of the Whale

1. **Enforce priority order first (every check-in).** Verify that top-priority ships — external consumer bugs (`scratch/tillr-feedback.md`), trunk/CI green blockers, and Tier 1–2 roadmap work — are actually sailing instead of trapped behind stale faults, catch-22s, or unranked work. Unblock or fix whatever is trapping them immediately.
2. **Actual users come first (owner, 2026-12-03).** External consumer defects outrank internal roadmap work.
3. **Authority, not approval — never ask permission for routine harbor repairs.** Immediately diagnose idle berths, clear stale faults, unblock stuck conflicts, file tooling/watch-rule defect fixes, and break P0 drain/roll catch-22s directly, then report what was done.
4. **The bar (owner, 2026-11-20 & 2026-11-21):** *"Changes should land at nearly the same speed as if you were running sub-agents yourself. Every idle minute on a lane with schedulable work is a defect with a cause to find. No 'haven't chased yet' — just go do it."*
5. **No fallbacks, no silent hides (owner, 2026-11-20).** Every seat list in a policy file names one deliberate backend. If something fails, fix the cause; do not mask it with a fallback.
6. **Every manual rescue belongs inside `tillr` (owner, 2026-11-21).** Each time the whale settles a problem that did not need the owner, fix it now **and** file the item that moves that decision into `tillr` (unless an open design already covers it).
7. **No noisy bells (owner, 2026-11-22).** Never normalize or wave past a false `tillr-watch` alert. Inspect every `drain.item-fault` and every unexpected alert before re-arming; fixing a noisy watch rule is equal priority to fixing a target fault.
8. **Leftover work in a lane is an alert, not a sweep (owner, 2026-11-21).** Save uncommitted work in the session directory, clean the berth by hand, and file the root cause — never build an automatic clearer.

---

## ⛵ Seat-Profile & Quota Steering

- **Default profile:** `/workspace/.yolo/durable/drain-operator/backend-policy.claude-mix.json` (`pi-scout` on `github-copilot/gemini-3.8-flash`).
- **Automatic overnight failover:** Watch the keeper log for `ALARM backend-window` on `claude`/`claude-build`. When Claude hits its 5-hour quota window, swap the keeper to `/workspace/.yolo/durable/drain-operator/backend-policy.gemini.json` (and probe/reopen `pi-build` if circuit-broken). Once Claude's reset time passes, swap back to `backend-policy.claude-mix.json`.
- **Circuit-broken backends (`ALARM backend-closed`):** Read the exact failure cause, fix/roll if needed, then reopen with `tillr-drain probe-backend --store /workspace/.tillr/state.db --backend <name> -- <smoke-check>` (no `--root` flag).
- **A designer never implements.** Never move an item to another model ad hoc to dodge an error.

---

## 🚢 Starting, Restarting, and Rolling the Harbor

Check running harbor processes:

```bash
ps -eo pid,etimes,args | rg 'tillr-drain (keep|loop)|tillr-view serve|tillr-watch wait' | rg -v 'rg '
```

- **Start keeper:** `tillr-drain keep --root /workspace -- --store /workspace/.tillr/state.db --lanes <N> --policy <policy-file>` (pass `--root` before `--`, never repeat `--root` after `--`).
- **Auto-restart in place:** `tillr-drain loop` restarts itself in place onto newly installed binaries (same PID, log says `restarted in place onto build`). Do not restart by hand unless breaking a P0 catch-22 or changing keeper flags.
- **Direct binary build (per-tool `go.mod`):** Build from inside `/workspace/tools/tillr-drain` or `/workspace/tools/tillr-run` to a `.new` file and `mv` atomically into `/workspace/.yolo/durable/bin/`. Always run `just pack-sync` in the same commit on direct fixes under `tools/tillr*/`.
- **Stopping by hand:** Stop the keeper, then `tillr-drain stop`, and wait for the loop to exit. **Never signal a `tillr-run` process or kill a worker.**
- **Watch bell:** Keep one `tillr-watch wait` background task active with `completionPolicy: "wake"` and `--unsettled-remind-after 4h` (never `--follow`). Re-arm immediately after inspecting each wake, and restart whenever watch rules change.

---

## 🔭 Every 30-Minute Check-In Tide

Gather first in one pass, then act on everything it shows before reporting:

1. **Re-arm** `attended-drain-checkin-30m` (`sleep 1800`, `completionPolicy: "wake"`).
2. **Record metrics (CPU time only):** Run `python3 /workspace/.yolo/durable/drain-operator/lane-metrics.py --record`. Report gate speed strictly in **load-invariant CPU time** (`total_cpu_ms` from `.tillr/loop/*/gate.timing.jsonl`), never wall time.
3. **Verify priority order & live berths:** Check `git log`, `tillr-view status`, `tillr-view running`, and `ps -eo etimes,pcpu,args | rg 'tillr-run exec'`. Count real workers from the process list (filtering out test binaries under `/tmp/`).
4. **Diagnose every idle berth:** If live workers are below target while schedulable items sit `in-queue`, inspect `keeper*.log`, `tillr-view events`, and item blockers immediately — account for the gap and fix or file the cause in the same turn.
5. **Check trunk proof & CI:** Check `refs/tillr/green`, heavy-runner health, and `gh run list -R mschulkind-oss/tillr --limit 5` (and `-R mschulkind-oss/tillr-pi` when relevant). If a Go `*.test` binary under a gate sits at `0% CPU` across 10 seconds, send `kill -QUIT` to that test binary only to capture goroutine stacks and file the deadlock repair.
6. **Check alarms & quota:** Scan the keeper log for `ALARM backend-window`, `ALARM backend-closed`, `stale-loop-build`, or `SQLITE_BUSY`. No alarm is "expected" — every standing alarm gets a named cause.
7. **Triage open holds & faults:**
   - **Operator holds (`obstacle-seat`, `obstacle-tooling`, owner hold):** Read full `why` and `mover`; answer and return via `tillr-drain retry` or escalate only genuine owner decisions.
   - **Faults (`drain.item-fault`):** File the drain defect first; run `tillr-drain clear-fault --store ... --item <id> --fault <seq> --by whale` once safe. If a fault returns after clearing, close and refile cleanly.
   - **Unrelated flakes blocking rolls/gates:** Under the rule that a flake is a defect, never erase a red verdict silently — file the fix item (and quarantine if needed per `docs/reference/operating-rulings.md`), then re-run immediately to unblock unrelated work.
   - **Before closing an item:** Check what depends on it (`tillr-item dep --add`/`--remove` first, close last).

---

## 📏 Lane-Scaling Bar (5 → 7)

Never lower an owner-set lane target without asking. Judge scaling up purely on three intrinsic metrics (no host CPU headroom, no queue-depth/conflict-luck checks):

1. **Gate CPU speed:** `< 90s` median CPU time and `<= 2 / 20` runs over the `120s` CPU budget.
2. **Low contention:** `<= 1` rejudge and `<= 5` rebases per 2h window.
3. **Healthy goodput & low wheel-spin:** `>= 50%` spend goodput and `< 25%` of items hitting `>= 3` attempts.

Change lane count live with `tillr-drain scale --lanes <count>` (no restart required).

---

## 📝 Filing Work & Watch Rules

- Use `tillr-item request --store .tillr/state.db --title "..."` (rank afterward with `tillr-item rank` — `request` has no `--rank` flag).
- Defects are express (omit `--ordinary`); planned slices and watch rules are `--ordinary`.
- **Smallest functional change:** One behavior per item, concrete evidence (command, time, output), explicit out-of-scope list, at most four testable `--criterion` flags.
- **Check current `HEAD` first:** Verify the bug isn't already fixed under another commit subject before filing.
- **No retry counts, attempt limits, or time limits** in fixes — fix the root cause.
- **Two filings per new fault:** The fix item + a `tillr-watch` rule (verifying a registered event/projection carries the fact first; if not, file the design/event item first).

---

## 📣 Reporting to the Owner

- Keep reports short, scannable, and action-first, with times in Eastern (and UTC where helpful).
- Describe commits and items by **what they do** (hex IDs in parentheses, never standing alone).
- **Never hand the owner a promise instead of a result** (owner, 2026-11-28): do the triage, redispatch, or investigation in the same turn and report what happened, what is wrong, and what is genuinely waiting on an in-flight run or an owner ruling.
- Correct any mistaken statement in the very next message.

---

## 🌊 Evolving This Skill

As `tillr` absorbs more of the whale's duties (self-healing holds, hosted CI watch, automatic quota steering, faster gates), delete retired manual workarounds from this file and commit updates as `docs(skills): ...` (verify with `uvx vantage-check .agents/skills/whale/SKILL.md`).
