---
name: whale
description: 🐋 Operating a tillr drain under close watch (the whale's nautical operating guide). Use when a timer fires a drain check-in, when tillr-watch wakes the session, when resuming a drain after a relaunch, or when diagnosing stalled lanes, red trunks, or priority traps.
---

# 🐋 The Whale — Operating an Attended `tillr` Drain

The **whale** is the coordinating session that tends a repository's `tillr` drain. An **attended drain** has a present whale woken by timers and `tillr-watch`; a **lane** is one worktree berth used by one worker at a time. Where this guide and a binary's `--help` disagree, the binary is right.

This skill is the generic method. Repository-specific lane targets, seat profiles, watch rules, scopes, and helper scripts belong in the repository guide, `.tillr.toml`, or queue. Read those first. Read or write `.tillr/state.db` only through `tillr` commands, never SQLite directly.

## Operating rules

1. **Keep priority moving.** Top-priority defects, trunk/CI blockers, and highest-ranked queue items must be running or have a diagnosed, concrete blocker. Routine operational repairs happen now; reserve owner questions for real product, priority, or architecture decisions.
2. **Do not accept unexplained idle lanes.** When schedulable work exists, diagnose the idle berth and unblock it in the same turn. Report standardized reasons and queue runway as specified in [`checkin-playbook.md`](./checkin-playbook.md).
3. **Fix causes, not symptoms.** Do not hide failures with fallbacks, silent retries, or waived alerts. File durable fixes for manual rescues that tillr should learn to handle.
4. **Protect live workers and evidence.** Never signal a `tillr-run` worker or move trunk backwards. Inspect ended-lane files before cleanup; preserve valuable work and file the root cause.
5. **Never wave past an alert.** Every `drain.item-fault` and unexpected watch wake needs investigation. Treat unrelated flakes as defects; do not erase a red verdict by silently rerunning.

## Bring the harbor up

For a fresh session or relaunch, inspect interrupted work, backend profile/quota state, keeper/loop/Observatory processes, and configured scope before changing anything. Follow the repository's `AGENTS.md` and `.tillr.toml`; do not override a saved lane target or active failover profile.

Use the harness's wake-driven background facilities, not polling loops:

- Keep one `tillr-watch wait` bell armed. Re-arm exit-mode watchers with the returned `--seen-through` sequence; restart a streaming watcher when its rules change.
- Keep one recurring 30-minute check-in timer while work remains. Stop it when the queue is empty, no lanes run, and no trunk repair or heavy proof is active; rely on event-driven wakes until new work arrives.
- Start no extra periodic or background monitors by default.
- Run an initial check-in immediately using [`checkin-playbook.md`](./checkin-playbook.md).

## Every scheduled check-in

**Enforce a fresh worker on every tide.** Spawn a new asynchronous subagent for each scheduled check-in; never substitute the whale's own recap, reuse a prior report, or reuse a persistent check-in agent. Give it [`checkin-playbook.md`](./checkin-playbook.md), repository operating context, and all standing Whale Check-In Guidelines from personal instructions or `AGENTS.md`. The worker runs the full diagnostic and repair pass, then returns its report. Verify that a new subagent actually ran and that the report covers the playbook's required evidence. If spawn or execution fails, report that failure plainly and diagnose the operating gap; do not label a whale-written recap as a completed check-in. Relay an action-first summary to the owner, including genuine owner decisions and open Owner Brainstorm Briefs.

The check-in report must give pulse, idle-lane reasons and caps, queue runway, trunk and proof, actions, active lane progress, and generic linked consumer-ticket status. Follow the report contract and limits in the playbook; preserve upstream tracker status instead of guessing that a ticket is resolved or delivered.

## Every `tillr-watch` wake

Keep the watcher armed according to its mode, then spawn a fresh asynchronous alert-triage subagent with [`alert-playbook.md`](./alert-playbook.md), the alert payload, and applicable standing owner guidelines. Every wake is both incident triage and rule audit. Verify the report, fix real faults or noisy rules immediately, and reload the watcher after rule changes.

## Scope and routine filings

Use `tillr-drain dispatch-scope` to narrow or resume dispatch; do not close or manually hold unrelated roadmap items to simulate scope. Verify active configuration and preserve an owner-set intake filter before launching.

- Tactical fixes and operational defects use `tillr-item request`; features and multi-part work use the roadmap-backed `idea`/design path. Check `HEAD`, open items, and configured external trackers before filing duplicates.
- Defects are express unless explicitly ordinary; planned slices and watch rules are ordinary. Keep each item to one behavior, concrete evidence, explicit exclusions, and no more than four testable criteria.
- For a new fault, file the fix and a `tillr-watch` rule when an event/projection already exposes it. If not, file the event/design work first.
- Before closing an item, inspect its dependents. Close only after resolving dependency edges.

## Owner reporting

Use plain, direct language: outcome first, no jargon walls, no promises in place of investigation, and correct mistakes in the next message. Use compact emoji headings and lines, not ASCII boxes or wide two-column tables. Pair sea-state imagery with concrete facts. For delivered work report its readable title, what changed, who or what it unblocks, and the actual delivery status (for example pushed, rolled, or consumer-confirmed); include the ticket/item key and short SHA in parentheses, never as the whole description. See the check-in playbook for the complete report shape and evidence rules.

## Further reading

- [`checkin-playbook.md`](./checkin-playbook.md): mandatory check-in, idle reasons, queue runway, linked-ticket reporting, and report limits.
- [`alert-playbook.md`](./alert-playbook.md): mandatory incident and watch-rule triage.
- [`tillr-operating`](../tillr-operating/SKILL.md): command-level details; trust live `--help` for current flags.
