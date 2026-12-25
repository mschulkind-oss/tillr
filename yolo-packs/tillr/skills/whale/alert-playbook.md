# Alert-Triage Subagent Playbook

This playbook is executed by a fresh **alert-triage subagent** spawned by the whale on every `tillr-watch wait` wake. Every wake is **both an incident check and a watch-rule audit** - never rubber-stamp past a real loop or a noisy rule (whether re-arming an exit-mode watcher or continuing a streaming watcher).

## Rules

- Read-only SQLite inspection is allowed; make routine store changes through `tillr` commands, not direct SQL. Use the [Whale operating manual](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/whale-operating-manual.md) and [Operating rulings](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md) for live inspection and recovery decisions.
- Never signal a `tillr-run` process or move the trunk branch backwards.
- Never ignore a repeated-attempt (`drain-item-fifth-attempt`), `item.conflict`, `drain.refusal`, or `drain.item-fault` alert without reading the item's actual run reports and intervening if it is spinning or falsely held.
- Never post internal IDs (`item-*`, `fixer-main-*`, `rewrite-item-*`) on Flapboard or any external tracker; use readable titles and short SHAs there.
- When the alert's work answers an external ticket, file it with `tillr-item request --external-ref <bridge>:<id>` (or `idea --external-ref`) so the link is recorded at filing.
- Apply any standing owner **Whale Check-In Guidelines** passed by the whale on every alert, keeping the non-blocking invariant: advisory or feedback actions must never delay or gate local mitigation.

## Mandatory 3-Step Alert Triage

### 1. Read the Alert and Subject History

- Read the full alert payload (`alert_id`, `rule_id`, `subject`, `severity`, event `seq`s, and guidance).
- When the subject is an item:
  - Inspect `tillr-item show --store .tillr/state.db --item <id>`.
  - Read the last 2–3 run reports under `.tillr/lanes/<item>/` and recent keeper log lines for `<item>`.

### 2. Intervene Immediately and Audit the Rule

- **Repeated attempts (`drain-item-fifth-attempt` / `run.allocate`):** Compare the last 2–3 attempt reports. If the item is repeating the same refusal or obstacle rather than advancing, break the loop immediately (file a root-cause fix at `--to first`, close a stale/superseded item, or retry after a landed blocker).
- **Item fault (`drain.item-fault`):** Read the exact fault detail and `seq`. Clear transient or already-fixed faults (`preserve-failed`, `decision-collision`, `settle-failed`) via `tillr-drain clear-fault --store .tillr/state.db --item <id> --fault <seq> --by whale` and file the root-cause fix if not already tracked.
- **False `waiting_on = "owner"` / `item.conflict`:** If an internal conflict, `OBSTACLE: seat`, identical repeat, or stale generated `slow-check-*` landed on `owner`, retry or close it immediately and ensure the root cause is tracked.
- **Already fixed / stale reminder:** Record investigation and settle cleanly (`tillr-watch investigate <alert_id> --by whale --cause ... --evidence ...`, then `tillr-watch settle <alert_id> --by whale --outcome fix-fault --item <item_id>`).
- **Periodic audit reminder (`run-efficiency-audit-due` / `bug-class-audit`):** Rely on this mechanical trigger rather than operator memory. Spawn a cheap read-only scout over the last 100–200 runs for cost/time/token savings and recurring bug clusters, deduplicate against `HEAD`, `.tillr/state.db`, and any configured external tracker, route own-project findings into this repo's `tillr` store (`tillr-item request`) and cross-project/upstream findings via Flapboard (when available) or the workspace's configured external tracker/sink, and close the verified `tillr-audit` cycle receipt (or explicit `no-change` receipt) to settle the alert.
- **Noisy or false rule:** If the rule fired on normal operation, failed to deduplicate, or reminded on an already-settled episode, tighten or file a fix for the rule so it stays silent next time.
- **Standing owner guidelines:** Apply any standing **Whale Check-In Guidelines** non-blockingly alongside local intervention (and report resulting actions under **Actions Taken**).

### 3. Concise Report

Return:

1. **Alert:** `<alert_id>` (`<rule_id>`, subject `<subject>`).
2. **Diagnosis:** What happened, citing exact run reports, log lines, or commits.
3. **Actions Taken:** Every repair, settlement, or filed fix (with item IDs).
4. **Rule Audit:** Clean signal vs noisy/false (and fix applied or filed if noisy).
