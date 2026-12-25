---
title: "Condition-cleared dead-man alarms, human-readable alert surfacing, bounded visible silences, and whale re-escalation"
status: draft
stage: DESIGN
owner: mschulkind
created: 2026-12-23
updated: 2026-12-25
next: "Owner settles OQ-DMA1, OQ-DMA2, and OQ-DMA3; then the design seat cuts the slices into build items matching the recorded answers"
depends_on:
  - docs/design/tillr-watch.md
  - docs/design/alarm-responders.md
  - docs/design/observatory-control-room.md
  - docs/reference/whale-operating-model-and-alert-escalation.md
  - docs/reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md
  - docs/design/disk-headroom-and-enospc-alerts.md
design-audit:
  content-sha256: "6bebf25ad34add342151c2be0f9b9509bc059c7933368e9459f0838d218eb215"
  open-oqs:
    - OQ-DMA1
    - OQ-DMA2
    - OQ-DMA3
---

# Condition-cleared dead-man alarms, human-readable alert surfacing, bounded visible silences, and whale re-escalation

> **In short.** Split `tillr-watch` rules into **one-shot incident alerts** and **live-condition (dead-man) alarms**. A live-condition alarm cannot be settled away while the machine stays broken. Linking a fix item only snoozes it, and each failed recovery cycle wakes the whale again with a higher attempt number. Whether repeated failure then pages the human is [`OQ-DMA1`](#OQ-DMA1), and how far a non-owner silence may hold escalation back is [`OQ-DMA3`](#OQ-DMA3). Permanent rule disable is reserved to `--by owner`, and the opaque `⚠ 6 alarms` footer becomes a plain-English alert summary everywhere.

**Why it matters.** Today, `tillr-watch settle --outcome fix-fault --item <id>` marks an alert settled even while the machine is still wedged: `/tmp` full, zero landings for hours, zero active lanes, or trunk red with no active fixer. `statusline`, Observatory `/alerts`, and reminders leave settled episodes out, so the whale (the agent operating the drain) can link a fix item and go quiet while delivery stays stalled. The human sees only a count (`⚠ 6 alarms`) or nothing at all. Recovery pressure must be mechanical rather than prose in `SKILL.md`, and live faults and active silences must be visible in plain English.

**The shape.** Five slices, checked against the tree at `0842e8647f35`:

- **Alert classes and snooze-not-settle lifecycle:** Add a closed `alert_class` (`"one-shot"` default vs. `"live-condition"`) to `Rule`. An active `live-condition` episode refuses permanent settlement, turns fix linking into a bounded snooze, is exempt from the open-ended quiet period behind a linked fix item, and clears only when the condition has recovered and stayed recovered.
- **Mechanical whale re-escalation:** Give each recovery cycle its own escalation record, so every cycle that ends with the condition still broken wakes the whale again with the live-condition payload and the current attempt number. Cold-recovery enforcement awaits [`OQ-DMA2`](#OQ-DMA2). What happens past the cap `N` awaits [`OQ-DMA1`](#OQ-DMA1).
- **Producer-independent live-condition rules:** Ship four core dead-man rules: `/tmp` free space (`< 50%` warn, `< 25%` critical), `0` landings in `60m` with queued work, `0/N` ordinary lanes or a stopped loop with actionable work, and trunk red `> 2h` with no active fixer. The `/tmp` rules join the `host-tmp-space-low` rule from the [disk headroom design](./disk-headroom-and-enospc-alerts.md) in one group, so one full `/tmp` does not wake the whale three times ([Section 4.1](#41-one-tmp-problem-one-wake-coexisting-with-the-disk-headroom-design-d-dma7)).
- **Bounded visible silences and owner-only disable:** Add a `--fix` alias on `tillr-watch silence`, require a TTL, keep every active silence visible as `N silenced`, never reset the failed-cycle count, and reserve `enabled = false` to `--by owner`. The non-owner silence budget awaits [`OQ-DMA3`](#OQ-DMA3).
- **Plain-English alert surfacing everywhere:** Upgrade `tillr-view statusline` from `⚠ 6 alarms` to `⚠ /tmp 8% free (+2) · 1 silenced`, show snoozed and escalated episodes and active silences on Observatory Pulse and `/alerts`, and extend the existing `tillr-view alerts --json` for the Pi popup overlay (`item-idea-31c93e33e1`).

**Origin.** Saved idea [`item-idea-2931b88182`](../ideas/item-idea-2931b88182.txt) (2026-12-22), coordinating with `item-idea-31c93e33e1` on the Pi popup alert list and keeping [`OQ-TWEFR1`](./tillr-watch/external-fix-reopen.md#OQ-TWEFR1) (`external-fix` settlement) independent.

**Needs your ruling:** Three open owner questions.

- [`OQ-DMA1`](#OQ-DMA1): whether to amend [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) so `live-condition` alarms page the human and refuse further whale snoozes after `N` failed cycles, even while a whale is attached.
- [`OQ-DMA2`](#OQ-DMA2): how mechanically to enforce a fresh cold recovery subagent on each re-fire.
- [`OQ-DMA3`](#OQ-DMA3): how many silences a non-owner may file per episode, whether they pause escalation, and what only the owner may override.

Every other mechanism below (`D-DMA1` through `D-DMA7`) is a **designer decision that the owner may overturn**.

---

## 1. Ground Truth on `0842e864` and Failure Modes to Close

Read from the tree at `0842e8647f3571e1ed86273c4e29b1efd82ebd79` on 2026-12-25. The watch, alarm, statusline and Pi extension code cited here is unchanged through `19d9c1348b18`. Most watch plumbing already exists in [`tools/tillr/watch/`](../../tools/tillr/watch/), while seven specific gaps create the silent-wedge failure mode:

1. **`settle` hides live broken conditions.** `Evaluator.Settle` in [`tools/tillr/watch/lifecycle.go`](../../tools/tillr/watch/lifecycle.go) sets `settlement_state = 'settled'` without checking whether the condition is still firing. Both `readUnsettledWatchAlertsFrom` ([`tools/tillr-drain/alarms/unsettled_watch_alerts.go`](../../tools/tillr-drain/alarms/unsettled_watch_alerts.go)) and `readControlRoomAlertsDataFrom` ([`tools/tillr-view/control_room.go`](../../tools/tillr-view/control_room.go)) leave settled episodes out. Linking a fix item via `settle` therefore removes an active `/tmp` or stalled-drain alarm from Observatory `/alerts`, `statusline`, and reminders while the fault stays open.
2. **An active fix item keeps an alarm quiet with no time limit.** `evaluateItemQuietState` in [`tools/tillr/watch/quiet.go`](../../tools/tillr/watch/quiet.go) pauses reminders for as long as the linked fix item is `in-queue` with a live lease or activity in the last `2h`. That is owner ruling [`OQ-TWAF1`](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF1). It suits an incident, but a wedged machine can stay wedged for hours behind a busy fix item.
3. **Rung 2 escalation fires at most once per episode.** `alertEscalationsDDL` in [`tools/tillr/watch/escalation.go`](../../tools/tillr/watch/escalation.go) defines `PRIMARY KEY (alert_id, rung)` with `INSERT OR IGNORE`, and nothing in the package counts snoozes or recovery attempts (`rg -n "attempt_count|snooze" tools/tillr/watch` returns nothing). Once Rung 2 wakes `operator-session`, `tillr-watch` cannot wake the whale again as `attempt #2` or `#3`. [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) also prevents Rung 3 human escalation whenever a whale is attached and has acknowledged or investigated the episode.
4. **Core dead-man rules are missing, or go blind when the drain loop wedges.** From the rules under [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/):
   - `drain-tmp-usage-high.toml` fires on raw bytes used (`tmpfs_bytes = 2147483648`, `disk_bytes = 8589934592`) after 10 consecutive `drain.tmp-usage` samples. It ignores percent free, and the samples stop if `tillr-drain` wedges.
   - `drain-loop-no-pass.toml` watches for a missing pass and never looks at queued work, landings or lanes. It arms only after an earlier `drain.loop-pass` event, so a loop that never starts never fires it. `drain-slot-idle.toml` needs a `drain.slot-idle` event from a live loop. Neither covers zero landings in `60m` with queued work, or zero ordinary lanes with actionable work.
   - `trunk-red-no-repair.toml` fires after `10m` and clears while `trunk_repair.active` holds. That test reads the repair item's state, not whether a fixer run is live, so a queued repair that nobody is running keeps it clear.
5. **Permanent rule disable is not restricted to `--by owner`.** `RuleStore.Tune` and `RuleStore.Add` in [`tools/tillr/watch/rule_store.go`](../../tools/tillr/watch/rule_store.go) accept any non-empty `--by` actor for `enabled = false`.
6. **Silences are missing from the screens people look at, and nothing caps repeats.** The raw ledger (`/internals/alerts`) and `tillr-view alerts --json` already list active silences. `statusline.go`, the control-room data in `control_room.go`, and the `/alerts` screen it feeds (`AlertsHandlingPage`) do not, so `/alerts` can say *"all watch checks are clear"* while silences are active. `Silence` in [`tools/tillr/watch/silences.go`](../../tools/tillr/watch/silences.go) sets no maximum duration and no limit on successive silences.
7. **The footer badge names nothing.** `tools/tillr-view/statusline.go` sets `out.Alarms = len(activeAlarms)`, where the drain folds all qualifying unsettled watch episodes into one `unsettled-watch-alerts` alarm. `formatAlarmBadge` prints only `⚠ 6 alarms`, never what is broken.

---

## 2. Two Alert Classes and Condition-Cleared Lifecycle (`D-DMA1`)

*Designer decision (2026-12-23, revised 2026-12-25; owner may overturn).*

Add one closed `alert_class` field at the root of `[rule]` in [`tools/tillr/watch/rules.go`](../../tools/tillr/watch/rules.go) and persist it on `alert_episodes`:

| `alert_class` | Default? | Examples | Effect of `settle` / fix linking | How `state` resolves |
| :--- | :--- | :--- | :--- | :--- |
| **`"one-shot"`** | Yes (backward-compatible default for all existing rules) | `gate-fail-then-pass`, `drain-resolved-elsewhere-after-run`, `land-squash-conflict` | Existing contract unchanged: `settle --outcome fix-fault\|fix-rule\|external-fix\|no-change` marks `settlement_state = 'settled'` ([`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1), [`D-TW64`](./tillr-watch.md#D-TW64); [`OQ-TWEFR1`](./tillr-watch/external-fix-reopen.md#OQ-TWEFR1) untouched). | Condition clears or single-instance settlement completes. |
| **`"live-condition"`** | Explicit on dead-man / health-absence rules | `/tmp` free low, `0` landings in `60m`, `0/N` lanes or stopped loop with work, trunk red `> 2h` without active fixer | **Cannot be permanently settled while `state != 'resolved'`.** Linking a fix item records `tracking_item_id` and `investigation_cause`/`evidence`, sets `settlement_state = 'investigated'`, and enters a **bounded snooze** (`snooze_until_ms = now + ttl`). Calling `settle --outcome no-change` while the condition is still active is **refused** with guidance to fix the live fault or file a bounded false-positive silence. | **Clears ONLY when the live condition actually recovers** (`state = 'resolved'`, `resolved_reason = 'condition-cleared'`). |

### Lifecycle invariants

- **A linked fix item buys a bounded snooze, never open-ended quiet:** For `live-condition` episodes this narrows [`OQ-TWAF1`](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF1), which lets an actively worked fix item hold an alert quiet with no wall-clock limit. The later owner words are explicit (saved idea, 2026-12-22): *"Linking a fix item only **snoozes** the alarm for a bounded TTL (e.g., 30–60m)."* `evaluateItemQuietState` therefore never returns quiet for a `live-condition` episode. [`OQ-TWAF1`](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF1) is unchanged for `one-shot` alerts.
- **Investigation obligation survives auto-recovery:** Respecting [Operating Rulings Section 3.3](../reference/operating-rulings.md), if a `live-condition` alarm recovers before anyone investigated it (`settlement_state == 'uninvestigated'`), `state` becomes `'resolved'` and the live footer clears, while the unresolved investigation still routes into a deduplicated post-mortem queue item. Once the condition has cleared, ordinary post-incident `settle` (`fix-fault`, `fix-rule`, `no-change`) works normally.
- **Anti-flapping hysteresis and sustained-recovery hold:** Every `live-condition` rule declares a recovery threshold apart from its firing threshold (for example, `/tmp` warns `< 50%` and clears `>= 55%`; critical `< 25%` and clears `>= 30%`) plus a rule-level `recovery_hold` (default `5m` or `3` consecutive healthy samples). If the condition flaps back within `recovery_hold`, the episode reopens in place **without resetting `snooze_count` or `non_owner_silence_count`**, so a brief bounce resets neither the escalation ladder nor the non-owner silence budget. The one exception is `host-tmp-space-low`, which keeps the clearing test it already has; its condition group holds the counts instead ([Section 4.1](#41-one-tmp-problem-one-wake-coexisting-with-the-disk-headroom-design-d-dma7)).
- **Actionable responder on every rule:** Per [Operating Rulings Section 3.10](../reference/operating-rulings.md) and [Alarm responders](./alarm-responders.md), every `live-condition` rule sets `delivery.remediation = "escalate"` (enforced by `isLivenessRule` in `tools/tillr/watch/lint_rules.go`) and non-empty `guidance.check`, `guidance.do`, and `guidance.short_summary` naming a concrete recovery action, never *"wait for recovery."*
- **The state machine changes in its spec first:** [`tools/tillr/watch/watch-episode.sm`](../../tools/tillr/watch/watch-episode.sm) is the verified transition graph for episodes. The snoozed state, the cycle-due transition, and the class guards on `hold` and `settle` go there, and `zz_generated_transitions.go` is regenerated from it.

---

## 3. Mechanical Whale Re-Escalation and Conditional Post-Cap Escalation (`D-DMA2`)

*Designer decision (2026-12-23, revised 2026-12-25; owner may overturn) for the cycle-keyed schema and Rung 2 re-fires. Post-cap Rung 3 promotion and whale re-snooze lockout are **conditional on [`OQ-DMA1`](#OQ-DMA1)**; cold-subagent enforcement on re-fire is **conditional on [`OQ-DMA2`](#OQ-DMA2)**.*

### 3.1 Schema Extensions

Extend `alert_episodes` ([`tools/tillr/watch/eval.go`](../../tools/tillr/watch/eval.go)) and `alert_escalations` ([`tools/tillr/watch/escalation.go`](../../tools/tillr/watch/escalation.go)):

- On `alert_episodes`, add columns (backward-compatible, checked with `alertEpisodesHasColumn`): `alert_class TEXT NOT NULL DEFAULT 'one-shot'`, `snooze_until_ms INTEGER`, `cycle_due_ms INTEGER`, `snooze_count INTEGER NOT NULL DEFAULT 0`, `non_owner_silence_count INTEGER NOT NULL DEFAULT 0`, `non_owner_silence_total_ms INTEGER NOT NULL DEFAULT 0`, `last_recovery_run_id TEXT`, `last_escalated_at INTEGER`, `human_escalated_at INTEGER` (set only when Rung 3 fires).
- On `alert_escalations`, widen the key from `(alert_id, rung)` to `(alert_id, rung, attempt)`, and add `delivered_at INTEGER` and `muted_by_silence_id TEXT`. SQLite cannot alter a primary key, so the migration rebuilds the table and copies existing rows as delivered `attempt = 1` rows. One attempt still records at most one row per rung, and each later attempt gets its own.

### 3.2 Recovery Cycles, Auto-Re-Fire, and Conditional Post-Cap State Machine

A **recovery cycle** (coined here) is the time the whale has to clear the condition after one wake. The cycle comes **due** at `cycle_due_ms`. `snooze_count` counts the cycles that failed, meaning they ended with the condition still broken, and the current attempt is always `snooze_count + 1`.

```mermaid
stateDiagram-v2
    [*] --> ActiveRung2: Live condition fires (attempt #1)
    ActiveRung2 --> Snoozed: Whale links fix item + bounded TTL (30-60m)
    ActiveRung2 --> CycleDue: 30m pass with no snooze and condition still broken
    Snoozed --> CycleDue: Snooze ends and condition still broken
    ActiveRung2 --> Silenced: Bounded false-positive silence (within OQ-DMA3 budget)
    Snoozed --> Silenced: Bounded false-positive silence (within OQ-DMA3 budget)
    Silenced --> CycleDue: Silence lifts and condition still broken (OQ-DMA3 Option A or B)
    Silenced --> CycleDue: Cycle comes due during the silence, wake muted (OQ-DMA3 Option C)
    CycleDue --> ActiveRung2: attempt <= N, wake whale with the new attempt (OQ-DMA2)
    CycleDue --> Silenced: attempt <= N while a silence is active (OQ-DMA3 Option C)
    CycleDue --> HumanEscalated: attempt > N (only if OQ-DMA1 settles Option A or B)
    CycleDue --> ActiveRung2: attempt > N (OQ-DMA1 Option C, high-severity Rung 2 + badge)
    ActiveRung2 --> Resolved: Live condition recovers (sustained hysteresis)
    Snoozed --> Resolved: Live condition recovers (sustained hysteresis)
    Silenced --> Resolved: Live condition recovers (sustained hysteresis)
    HumanEscalated --> Resolved: Live condition recovers
```

1. **Initial fire (`attempt #1`):** A `live-condition` rule fires and immediately promotes to Rung 2 (`operator-session`), waking the whale with the structured live-condition payload (current metric values, threshold, duration broken, top culprit or queue state, and concrete remedy commands). Every wake starts a cycle with `cycle_due_ms = now + 30m`, so ignoring a wake fails the cycle just as an expired snooze does.
2. **Bounded snooze (`tillr-watch snooze <id>` or `settle --item <id>` on an active `live-condition` episode):** Accepts `--by <actor>`, `--item <fix-id>`, and `--until <ttl>` (default `30m`, hard max `60m` for non-owner actors). Records `snooze_until_ms`, moves `cycle_due_ms` to the same time, keeps `state = 'open'` (shown as `Snoozed`), and pauses Rung 2 reminders until then. **A non-owner gets one snooze per attempt.** Extending or replacing a running snooze is refused, because it would push the due time out without counting a failed cycle.
3. **Cycle due (`attempt #2`, `#3`, ...):** When `now >= cycle_due_ms` and the live condition has **not** cleared, `Evaluator.planEscalations` increments `snooze_count` once. The new attempt is `snooze_count + 1`: `2` at the first re-fire, `3` at the second. How a silence affects this clock depends on [`OQ-DMA3`](#OQ-DMA3) and is set out in [Section 5](#5-false-positive-handling-bounded-visible-silences-anti-bypass-cap-and-owner-only-disable-d-dma4).
   - **While `attempt <= N`** (or for all attempts if [`OQ-DMA1`](#OQ-DMA1) declines a hard cap): inserts `(alert_id, 2, attempt)` into `alert_escalations`, starts the next cycle, appends a fresh `watch.alert.escalated` event, and wakes `operator-session` immediately, bypassing `last_reminder_batch_at`. The event carries:
     - `attempt`: **the current attempt, never the cap**, so successive wakes carry `1`, `2`, `3`. It equals the `attempt` in the matching `alert_escalations` row;
     - `max_whale_cycles`: the cap `N`, as a separate field, left out when [`OQ-DMA1`](#OQ-DMA1) settles on no cap;
     - `previous_item_id`, `previous_item_state`, and a live-condition snapshot;
     - cold-recovery handling per [`OQ-DMA2`](#OQ-DMA2): a wake directive plus re-snooze attestation under Option A, an advisory directive under Option B, or a daemon-dispatched recovery run under Option C.
   - **When `attempt > N`, conditional on [`OQ-DMA1`](#OQ-DMA1):**
     - **If [`OQ-DMA1`](#OQ-DMA1) settles on Option A (`N = 3`) or Option B (`N = 2`):** promotes to **Rung 3 Hard Human Escalation** (`escalated_to = 'owner'`, `human_escalated_at = now`), inserts `(alert_id, 3, attempt)` into `alert_escalations`, dispatches `notify.DispatchOwnerEscalation` (`ValidateOwnerEscalationNotice` with live measurements, failed attempts summary, and concrete options), renders a red `OWNER:` escalation banner in `statusline` and Observatory, and **rejects further non-owner snoozes and non-owner silences** until the condition recovers or `--by owner` intervenes. No further cycles are counted after Rung 3.
     - **If [`OQ-DMA1`](#OQ-DMA1) settles on Option C (preserve [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) while a whale is attached):** omits Rung 3 promotion and whale re-snooze lockout when a whale is attached; continues emitting repeating high-severity Rung 2 wakes (`attempt #4`, `#5`...) with an escalated warning badge in `statusline` and Observatory, and records the explicit non-implementation rationale for Rung 3 whale lockout in the accepted design document.

---

## 4. Core Live-Condition / Dead-Man Rules (`D-DMA3`)

*Designer decision (2026-12-23, revised 2026-12-25; owner may overturn). The `/tmp` thresholds of 50% and 25% come from the saved idea.*

Because a wedged drain loop or 100%-full `/tmp` can stop `tillr-drain` from emitting events, `tillr-watch` must detect dead-man conditions **without relying solely on `tillr-drain` to stay alive**. Add two small, strictly read-only Go projections inside `tools/tillr/watch/`. They are built-in reads, so they do not need the configured command probe that [`OQ-GW2`](./general-agent-watch.md#OQ-GW2) covers:

1. **`host_fs:<path>` projection:** Calls `syscall.Statfs` directly in Go (returning `fs_total_bytes`, `fs_avail_bytes`, `fs_free_pct`, `fstype`), enriched with the latest `drain.tmp-usage` `top_writer` when a recent sample exists (`<= 5m`). Free-space history comes from the `drain.disk-headroom` sample of the [disk headroom design](./disk-headroom-and-enospc-alerts.md#D-DH1), so `drain.tmp-usage` needs no new fields.
2. **`loop_liveness` projection:** Reads loop lock/heartbeat PID liveness (matching `populateWorkersFromOS` / `isLoopHealthyForEscalation`), intentional pause state (`stop_reason == "paused"`), `ordinary_running`, `ordinary_target`, and actionable ready/in-queue item count (excluding items blocked on owner `OQ-*` or unsatisfied dependencies).

Ship four `alert_class = "live-condition"` rules under [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/):

| Rule ID | Condition & thresholds | Hysteresis / Clear | Short footer summary |
| :--- | :--- | :--- | :--- |
| **`host-tmp-free-warn`** / **`host-tmp-free-critical`** | `/tmp` free space `< 50%` (`warning`) and `< 25%` (`critical`) via `host_fs:/tmp` (superseding raw-byte-only `drain-tmp-usage-high` while preserving `top_writer` evidence from `drain.tmp-usage`). | Clears at `>= 55%` (warn) / `>= 30%` (critical) sustained for `recovery_hold = 3m`. | `/tmp {{fs_free_pct}}% free` |
| **`drain-zero-landings`** | `0` `land.landing` (`result == "landed"`) events in trailing `60m` while `>= 1` actionable (unblocked, admitted) item exists and loop is not intentionally paused (`warning` at `60m`, `critical` at `120m`). | Clears on next `land.landing` (`result == "landed"`), intentional owner pause, or actionable queue reaching `0`. | `0 landings {{age}}` |
| **`drain-zero-lanes-with-work`** | `ordinary_running == 0` OR drain loop process dead/stopped while `>= 1` actionable admitted ordinary item exists and loop is not intentionally paused, sustained for `>= 5m` (cold-start safe: no prior `drain.loop-pass` needed to arm). | Clears when `ordinary_running >= 1`, intentional owner pause, or actionable queue reaching `0`. | `0/{{target_lanes}} lanes ({{age}})` or `loop stopped ({{age}})` |
| **`trunk-red-no-active-fixer`** | Latest trunk heavy proof is `red` (or `refs/tillr/green` behind red tip) for `> 2h` AND `0` active running/dispatched `fixer-main-*` / `heavy-repair-*` / `revert-main-*` runs exist. | Clears when trunk proves `green` OR an active fixer run is running and progressing (re-arms if the fixer stops/blocks while trunk stays red). | `trunk red {{age}}, no fixer` |

`trunk-red-no-active-fixer` sits beside the shipped `trunk-red-no-repair`. The shipped rule reports after `10m` that no repair item is active; the new one reports after `2h` that no fixer run is live, even when a repair item is queued.

**Severity names.** `critical` in this document means `severity = "high"`: the rule validator in [`rules.go`](../../tools/tillr/watch/rules.go) accepts only `info`, `warning` and `high`. A rule has one severity, so the `120m` level of `drain-zero-landings` is a second rule, `drain-zero-landings-critical`, in the same condition group ([Section 4.1](#41-one-tmp-problem-one-wake-coexisting-with-the-disk-headroom-design-d-dma7)).

### 4.1 One `/tmp` problem, one wake: coexisting with the disk headroom design (`D-DMA7`)

*Designer decision (2026-12-25; owner may overturn).*

The accepted [disk headroom design](./disk-headroom-and-enospc-alerts.md) also alerts on `/tmp`. Nothing in it is built yet. Its rule `host-tmp-space-low` ([`D-DH2`](./disk-headroom-and-enospc-alerts.md#D-DH2)) fires on the drain's first sample below 1 GiB or 10% free. Its rule `drain-host-no-space` ([`D-DH5`](./disk-headroom-and-enospc-alerts.md#D-DH5)) fires when a gate, heavy proof or lane staging fails because a disk is full. Without a link between the designs, one full `/tmp` would open three low-space alarms and wake the whale for each.

All the thresholds stay. The saved idea sets 50% and 25%, and `D-DH2` sets the floor below them:

| Level | Rule | Fires when `/tmp` has | Read by | Role |
| :--- | :--- | :--- | :--- | :--- |
| 1 | `host-tmp-free-warn` | less than 50% free | `tillr-watch`, directly | Early warning |
| 2 | `host-tmp-free-critical` | less than 25% free | `tillr-watch`, directly, so it works when the drain is dead | Critical |
| 3 | `host-tmp-space-low` | less than 1 GiB or 10% free | the drain's `drain.disk-headroom` sample | Nearly full; writes are about to fail |

**Condition group** (coined here): a set of `live-condition` rules that measure the same fault at different levels. Each rule in the group declares the group's name and its own level. The worst open rule is the **lead** (coined here). The rules below it are **covered**: they stay open and listed, but send nothing.

1. **One clock per group.** Only the lead has a running recovery cycle. When the lead changes, the new lead takes over the failed-cycle count, due time, snooze and silence counts. Getting worse, or slightly better, therefore never restarts the escalation ladder. The group starts from zero only after every rule in it has been clear for `recovery_hold`.
2. **Getting worse wakes the whale once.** A worse rule that takes the lead wakes the whale at once with the current attempt number, even during a snooze. The due time does not move. A milder rule that takes the lead back sends nothing until the cycle comes due.
3. **No second wake for the same reading.** A new lead skips that wake if the group already sent one in the last five minutes that reported free space below the new lead's own threshold. This covers a sudden fill: the watch reads 5% and wakes the whale, then the drain's next sample, up to 60 seconds later, opens `host-tmp-space-low` without a second wake. If the first wake reported 20%, the whale is woken again.
4. **A silence covers only the rule it names.** It pauses the group's clock, where [`OQ-DMA3`](#OQ-DMA3) allows that, only while its rule is the lead. If a worse rule takes over, that rule wakes the whale and the clock resumes with the time it had left. When the silence lifts, it counts as a failed cycle only if its rule leads at that moment. Silencing the 50% warning therefore cannot hide a full disk.
5. **Settling works on the lead.** A snooze, silence or `settle` aimed at a covered alarm is refused, and the refusal names the lead.

**What this changes in the disk headroom design.** The thresholds, the first-sample trigger, the receiver and the clearing test of [`D-DH2`](./disk-headroom-and-enospc-alerts.md#D-DH2) stay as written. Two things are added, both designer's decisions:

- `host-tmp-space-low` becomes a `live-condition` rule at level 3. Otherwise `settle` could still hide the worst `/tmp` alarm. On a small `/tmp`, less than 1 GiB can be more than 25% free, so level 2 would not be there to back it up.
- Its wake is skipped in the single case in rule 3, when the whale has just been told the same thing.

**What stays separate.**

- **`drain-host-no-space` is not in the group.** It reports that a specific piece of work failed, possibly on the workspace disk rather than `/tmp`. It stays a one-shot incident with its own wake. When the `/tmp` group is open, its notice names the group's lead so the whale treats both as one repair.
- **Direct alerts are never skipped.** When the disk is too full to store an event, [`D-DH6`](./disk-headroom-and-enospc-alerts.md#D-DH6) prints the alert without reading a database, so it cannot check the group. The whale may then see one repeat, which that design already accepts.
- **`drain-tmp-usage-high` is retired** when the group ships, because levels 1 and 2 replace it. The `drain.tmp-usage` sample stays and keeps naming the largest writers.

**One way to measure.** The `host_fs` projection computes free space exactly as [`D-DH1`](./disk-headroom-and-enospc-alerts.md#D-DH1) does: blocks an unprivileged process can use, and a whole-number percentage rounded down. `tillr-watch` cannot import `tillr-drain`, so the arithmetic moves to the shared `tools/tillr` module and both use it. Each wake records its free bytes and percentage under the same two names, which is what rule 3 compares.

---

## 5. False-Positive Handling: Bounded, Visible Silences, Anti-Bypass Cap, and Owner-Only Disable (`D-DMA4`)

*Designer decision (2026-12-23, revised 2026-12-25; owner may overturn) for the `--fix` alias, the required TTL, visibility, and owner-only `enabled = false`. The per-episode non-owner silence budget, its effect on the cycle clock, and the owner-override policy are **conditional on [`OQ-DMA3`](#OQ-DMA3)**.*

False-positive live-condition rules are bugs in [`tools/tillr-watch/rules/`](../../tools/tillr-watch/rules/) and must be fixed via a tracked rule-fix item rather than hidden. Build directly on the existing `watch_silences` table ([`tools/tillr/watch/silences.go`](../../tools/tillr/watch/silences.go)) and standing rules [`R-AW5`](../reference/tillr-watch-alert-workflow.md#R-AW5) and [`OQ-AW1`](../reference/tillr-watch-alert-workflow.md#OQ-AW1):

1. **Ergonomic `--fix` alias:** Accept `--fix <item>` as a first-class alias for `--item <item>` on `tillr-watch silence` so `tillr-watch silence <id|--rule ID> --by <actor> --until <ttl> --fix <item> --reason <why>` works verbatim alongside existing `--item`. Keep `tillr-triage` prohibited from creating silences ([`R-AT7`](../reference/tillr-alert-triage-seat.md#R-AT7)).
2. **Bounded TTL for `live-condition` silences, on the existing auto-lift:**
   - Require explicit `--until <ttl>` on `live-condition` rules (disallowing unbounded `--until-change`-only silences) with a hard non-owner maximum TTL of `24h`.
   - Keep the auto-lift that `evaluateAutoLift` already performs, on whichever comes first: the TTL ends (`silence-expired`), the linked rule-fix item lands (`item-landed`, which re-evaluates the updated rule), or that item ends or disappears without landing (`item-closed`, `item-resolved-elsewhere`, `item-missing`). No new lift reasons are needed.
3. **Interaction with escalation:** Filing or lifting a silence **never** resets `snooze_count` and **never** clears an active Rung 3 human escalation. What the silence does to the cycle clock from [Section 3.2](#32-recovery-cycles-auto-re-fire-and-conditional-post-cap-state-machine) depends on the answer to [`OQ-DMA3`](#OQ-DMA3):

   | [`OQ-DMA3`](#OQ-DMA3) answer | While a non-owner silence is active | When it lifts and the condition is still broken |
   | :--- | :--- | :--- |
   | **Option A or B** | The clock is paused. No cycle comes due, `snooze_count` does not change, and nothing is sent. | The silence counts as **one** failed cycle: `snooze_count` goes up by one, and the episode re-fires at once as the next attempt, or goes to Rung 3 if that attempt is past the cap and [`OQ-DMA1`](#OQ-DMA1) allows it. |
   | **Option C** | The clock **keeps running**; only the whale's wake is muted. Each cycle comes due on schedule: `snooze_count` goes up by one, the `alert_escalations` row is written at the due time with `muted_by_silence_id` set and `delivered_at` empty, and the next `30m` cycle starts. If that attempt is past the cap and [`OQ-DMA1`](#OQ-DMA1) settled on Option A or B, the Rung 3 row is written and the human is paged **at that moment**, despite the silence. | The lift counts **no** cycle. If the newest Rung 2 wake was muted, it is delivered once, with the attempt number already recorded, and `delivered_at` is filled in; older muted wakes are not replayed. If no wake was muted, nothing is sent and the current cycle comes due at its own time. If Rung 3 has already fired, the whale is not woken again. |

   For rules in a condition group, the table applies while the silenced rule is the group's lead ([Section 4.1](#41-one-tmp-problem-one-wake-coexisting-with-the-disk-headroom-design-d-dma7), rule 4).

   Four rules complete the contract:
   - **Silenced episodes stay in the escalation scan under Option C.** Today a silence marks its episode `settled`, and `planEscalations` skips settled episodes, so without this change the muted cycles would never be counted.
   - **An owner's silence pauses the clock under every option** and lifts as in the Option A row. Only the owner can hold back a human page.
   - **No chaining to defer escalation (conditional on [`OQ-DMA3`](#OQ-DMA3)).** Under the designer's leaning (Option A), each unbroken `live-condition` episode tracks `non_owner_silence_count`, preserved across brief flaps within `recovery_hold`, and allows **at most 1 non-owner silence (`<= 24h`)**. Later non-owner silences on that episode are refused.
   - **After Rung 3, new non-owner silences are refused** under every option, when [`OQ-DMA1`](#OQ-DMA1) enables Rung 3.
4. **Permanent rule disable reserved to `--by owner`:** Enforce in `watch.RuleStore.Tune` and `watch.RuleStore.Add` ([`tools/tillr/watch/rule_store.go`](../../tools/tillr/watch/rule_store.go)) that setting `enabled = false` (or adding an override that disables an enabled rule) returns a clear refusal error unless `strings.TrimSpace(by) == "owner"`.
5. **Always visible (`N silenced`):** Silencing suppresses notifications during the TTL, **never** visibility. Active silences remain counted and listed in `tillr-view statusline`, Observatory Pulse and `/alerts`, `tillr-view alerts --json`, and the Pi popup dialog.
6. **Independence from [`OQ-TWEFR1`](./tillr-watch/external-fix-reopen.md#OQ-TWEFR1):** Because every false-positive silence links an open local queue item (`--fix <item>`), it strictly obeys `R-AW5` and [`OQ-AW1`](../reference/tillr-watch-alert-workflow.md#OQ-AW1) and does not pre-empt [`OQ-TWEFR1`](./tillr-watch/external-fix-reopen.md#OQ-TWEFR1) (which governs `external-fix` settlements lacking a local queue item).

---

## 6. Human-Readable Alert Surfacing Everywhere (`D-DMA5`, `D-DMA6`)

*Designer decision (2026-12-23, revised 2026-12-25; owner may overturn).*

### 6.1 Cross-Agent Footer (`tillr-view statusline`, `D-DMA5`)

Upgrade [`tools/tillr-view/statusline.go`](../../tools/tillr-view/statusline.go) so every agent and shell footer (Pi `tillr-status.ts`, Claude Code hooks, terminal prompts) spells out the highest-priority live fault in plain English instead of opaque `⚠ 6 alarms`:

- **Short summary template:** Add optional `short_summary` under `[rule.guidance]` in `tools/tillr/watch/rules.go` (interpolating the same template variables as `summary`, defaulting deterministically to `plainAlertSummary` so all existing rules render cleanly).
- **Single deduplicated priority ranker:** Merge active watch `alert_episodes` with non-watch drain `Alarm` objects from `alarms.Read`, explicitly excluding the synthetic `unsettled-watch-alerts` aggregate alarm so watch episodes are never double-counted. An episode takes part while `state != 'resolved'`, snoozed or not. An active silence takes it out of the ranking, except that only an owner's silence hides an episode that has reached Rung 3. Rank by:
  1. Rung 3 owner-escalated `live-condition` alarms (when Rung 3 applies under [`OQ-DMA1`](#OQ-DMA1); under Option C, post-cap repeating Rung 2 `live-condition` alarms occupy this top slot),
  2. Active (unsnoozed) `critical` `live-condition` alarms,
  3. Active `warning` `live-condition` alarms,
  4. Active drain infrastructure/quota alarms (with plain-English short phrase per alarm kind),
  5. Active `one-shot` unsettled watch alerts,
  6. Snoozed `live-condition` alarms (shown in full lists and as lowest-rank fallback when nothing unsnoozed is firing, so a snoozed broken machine never looks "all clear").
  Ties break by oldest `opened_at` / `since`. A condition group ([Section 4.1](#41-one-tmp-problem-one-wake-coexisting-with-the-disk-headroom-design-d-dma7)) takes one place, held by its lead, so three open `/tmp` rules never read as three faults.
- **Footer formatting (`formatAlarmBadge`):**
  - 1 active alert: `⚠ /tmp 8% free` (or `⚠ 0 landings 60m`)
  - Multiple active alerts: `⚠ /tmp 8% free (+2)`
  - Post-cap escalation active: `⚠ OWNER: /tmp 8% free (+2)` (painted red when [`OQ-DMA1`](#OQ-DMA1) enables Rung 3; or `⚠ /tmp 8% free (#4, +2)` painted red if [`OQ-DMA1`](#OQ-DMA1) settles on Option C)
  - Only snoozed live-condition alert(s) remain open: `⚠ /tmp 8% free (snoozed #1)`, where the number is the current attempt (never silently omitted while the condition is still broken)
  - Active silences (`silenced_count > 0`): append ` · 1 silenced` (or `N silenced`, painted yellow), displayed **even when active alert count is `0`** so bounded silences are never invisible.
  - The footer already prints `⚠ LOOP STOPPED` when no live loop owns the store. While it does, leave the `loop stopped` phrase out of the badge and show the next-ranked alert, so the same fault is not named twice.
  - The disk headroom design adds a `tmp LOW …` label to the same line ([`D-DH3`](./disk-headroom-and-enospc-alerts.md#D-DH3)). Leave that label out while the badge itself names `/tmp`. Show it whenever the badge names something else or the watch is not running. The `disk LOW …` label and the JSON `disk_headroom` field do not change.
  - Cap `short_summary` to `28` visible columns (`fitStatuslineWidth` handles narrower terminals cleanly).
- **Backward-compatible JSON:** Keep existing `alarms` integer field on `statuslinePayload` and add `top_alert`, `active_alert_count`, `snoozed_alert_count`, and `silenced_count`.

### 6.2 Observatory (`/`, `/alerts`, `/internals/alerts`) and Pi Popup Dialog (`D-DMA6`)

- **Shared read-only projection & CLI (`tillr-view alerts --json`):**
  - Extend the existing read-only **`tillr-view alerts --store <path> [--json]`** face, which already lists episodes and active silences, so it shares one Go projection with `GET /api/v1/control-room` (`data.alerts`) and `GET /api/v1/alerts`. Observatory, Pi, Claude Code, and shells then render identical plain-English alerts and active silences with zero direct SQLite access from extensions.
  - Extend `controlRoomAlertRow` (`tools/tillr-view/control_room.go`) to include `alert_class`, `short_summary`, `opened_at_ms`, `snooze_until_ms`, `snooze_count`, `max_whale_cycles`, `escalation_rung`, `escalated_to`, and add `active_silences[]` (`silence_id`, `rule_id`, `short_summary`, `reason`, `tracking_item_id`, `tracking_item_title`, `tracking_item_state`, `created_by`, `silence_until_ms`) to `controlRoomAlerts`.
  - Keep `live-condition` episodes visible in `controlRoomAlerts` as long as `state != 'resolved'`, even when snoozed (`handling_status: "Snoozed"`), post-cap escalated (`handling_status: "Owner escalated"` under [`OQ-DMA1`](#OQ-DMA1) Options A/B or `"Repeated escalation"` under Option C), or silenced (`active_silences[]`).
- **Observatory Pulse (`Home.tsx`) & Alerts (`/alerts`, `AlertsPage.tsx`):**
  - Pulse Alerts card upgrades to show the top plain-English alert phrase, counts for `Escalated`, `Active`, `Snoozed`, `Unhandled`, and a visible `N silenced` badge whenever `active_silences.length > 0`.
  - `/alerts` (`AlertsHandlingPage`) displays:
    - **Escalated & Live Conditions** (plain-English summary, broken-since duration, attempt counter `attempt #2 of 3`, snooze expiry countdown when snoozed, linked fix item with state, and responder action),
    - **One-Shot Incidents** (preserving existing `Being fixed` / `Fix queued` / `Triaging` / `Unhandled` rows), and
    - **Active Silences (`N silenced`)** (rule, reason, linked rule-fix item link & state, creator, and countdown to auto-expiry).
- **Pi popup dialog (`item-idea-31c93e33e1` coordination):**
  - Shells out exclusively to `tillr-view alerts --store <path> --json` (preserving the zero-direct-SQLite boundary of `yolo-packs/tillr/files/extensions/tillr-status.ts`).
  - Integrates as an **Alerts & Silences** section/tab inside the interactive Pi TUI overlay from `item-idea-31c93e33e1` (showing plain-English live alerts, broken-since age, snooze/attempt count, linked fix item, and active silences without polluting the transcript). If Slice 5 lands before `item-idea-31c93e33e1`, it exposes the same read-only overlay panel cleanly under the existing `TillrPiStatusHost` inspector seam so zero throwaway UI is written.

---

## 7. Failure Modes, Concurrency, and What Done Looks Like

| Condition | Truthful behavior (zero silent fallback) |
| :--- | :--- |
| Drain loop crashes or `/tmp` hits 100% and halts event emission | `host_fs:/tmp` (`syscall.Statfs`) and `loop_liveness` run inside `tillr-watch` independently of `tillr-drain` events, firing critical alarms even on a dead loop. |
| `/tmp` falls through 50%, 25% and 10% within a minute | One wake if the first reading was already below 10%. Otherwise one wake each time a worse level is first reported. All levels share one failed-cycle count. |
| `/tmp` keeps filling while its warning is snoozed or silenced | The worse level takes the lead and wakes the whale once. The failed-cycle count and due time carry over. |
| Whale calls `settle --outcome fix-fault --item X` on an open `live-condition` alarm | Does **not** permanently hide the alarm; links item `X` and starts a bounded snooze (`snooze_until_ms`), keeping the episode visible as `Snoozed` and auto-re-firing on expiry if still broken. |
| Whale calls `settle --outcome no-change` on an open `live-condition` alarm | Refused with exit code `2` and guidance to recover the live fault or file a bounded false-positive silence (`--until --fix --reason`). |
| Linked fix item is leased and busy for hours while the machine stays wedged | The snooze still ends at its TTL and the alarm re-fires; the quiet period behind an active fix item does not apply to `live-condition` episodes. |
| Whale keeps extending one snooze, or ignores a wake | A second snooze on the same attempt is refused. An ignored wake comes due after `30m` and counts as a failed cycle. |
| Non-owner chains a second silence to avoid escalation | Refused once the per-episode non-owner silence budget from [`OQ-DMA3`](#OQ-DMA3) is exhausted; silences never reset `snooze_count` and never clear an active Rung 3 escalation. |
| A cycle comes due during a non-owner silence, and [`OQ-DMA3`](#OQ-DMA3) settled on Option C | The failed cycle is recorded at its due time, and any human page it triggers is sent then. Only the whale's wake is muted. Lifting the silence delivers the newest muted wake with its recorded attempt and does not increment `snooze_count` again. |
| Non-owner actor runs `tillr-watch rule tune RULE --by whale --set enabled=false` | Refused by `RuleStore.Tune` with an explicit owner-only error. |
| Condition flaps across threshold for 10 seconds | Hysteresis + `recovery_hold` prevent spurious clear/reset; both `snooze_count` and `non_owner_silence_count` are preserved across flaps so neither cap can be evaded. |
| Rule-fix item linked to a silence closes without landing | Silence lifts automatically (`item-closed`) and the alarm re-surfaces under the lift rules in [Section 5](#5-false-positive-handling-bounded-visible-silences-anti-bypass-cap-and-owner-only-disable-d-dma4), with `snooze_count` never reset. |
| All live alerts are silenced (`0` active, `2` silenced) | Footer still shows `2 silenced`; Pulse and `/alerts` still render the Active Silences table, never reporting *"all clear"* silently. |
| Concurrent watch ticks or statusline reads | Single SQLite write transaction for escalation/snooze/silence transitions (the `alert_escalations` key `(alert_id, rung, attempt)` and `delivered_at` prevent a second wake for the same attempt); all `tillr-view` reads remain strictly read-only (`store.OpenRead`). |

**What done looks like:**

1. A broken live condition (`/tmp < 25%` free, `0` landings in `60m` with queued work, `0/N` lanes or stopped loop with actionable work, or trunk red `> 2h` with no active fixer) cannot be permanently silenced by `settle`. Linking a fix item only snoozes it for a bounded TTL, even while that item is being worked. Each failed cycle re-fires with its own attempt number (`2`, then `3`) and the live-condition payload, enforcing cold recovery per settled [`OQ-DMA2`](#OQ-DMA2). Post-cap behavior matches settled [`OQ-DMA1`](#OQ-DMA1): Rung 3 hard human escalation with whale re-snooze lockout under Options A/B, or high-severity repeating Rung 2 wakes and escalated badges with documented deferral under Option C.
2. False-positive silences (`--until <ttl> --fix <item> --reason <why>`) remain visible (`N silenced`) in `statusline`, Observatory, and Pi, and auto-expire on TTL or dead fix item. They obey the settled non-owner cap, cycle-clock behavior and owner-override policy from [`OQ-DMA3`](#OQ-DMA3), and each failed cycle is counted exactly once. Permanent `enabled = false` is refused unless `--by owner`.
3. `tillr-view statusline` renders plain-English top alerts (such as `⚠ /tmp 8% free (+2) · 1 silenced`) identically across Pi, Claude Code, and shells, and Observatory `/alerts` + the Pi popup show the full plain-English alert list with broken-since age, attempt/snooze counts, linked fix items, and active silences.

---

## 8. Open Questions

1. <a id="OQ-DMA1"></a>💬 **[`OQ-DMA1`](#OQ-DMA1)** — Should `live-condition` alarms amend [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) to trigger Rung 3 hard human escalation and refuse further whale re-snoozes after `N` failed recovery cycles even while a whale is attached, and what default cycle cap `N` and snooze TTL should apply?

   - **Option A:** Amend [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) strictly for `alert_class = "live-condition"` alarms: default snooze TTL `30m` (non-owner cap `60m`), auto-re-fire into the whale on expiry (`attempt #2`, `#3`), and after **`N = 3`** failed whale snooze/recovery cycles promote to Rung 3 hard human escalation (`escalated_to = 'owner'`, prominent `OWNER:` footer/Observatory banner, `notify.DispatchOwnerEscalation`) and **refuse further non-owner re-snoozes** until the condition recovers or `--by owner` intervenes. Keep [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) unchanged for `one-shot` alerts. *Pros:* directly eliminates infinite whale re-snoozing on a wedged machine while giving the whale three genuine recovery attempts (about 90 minutes to 4.5 hours in total) before paging the human. *Cons:* narrows [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2)'s "don't escalate while whale is attached" rule for live-condition alarms.
   - **Option B:** Same amendment to [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) for `live-condition` alarms, with a tighter cap of **`N = 2`** failed cycles (`30m` default / `60m` max snooze TTL) before Rung 3 hard human escalation and whale re-snooze lockout. *Pros:* surfaces stubborn machine wedges to the human faster (about 1 to 3 hours). *Cons:* higher chance of paging the human when a legitimate heavy fix takes two cycles to land.
   - **Option C:** Preserve [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) verbatim (never escalate to Rung 3 or lock out re-snoozing while an attached whale is actively linking fix items); instead keep escalating visually at Rung 2 (`attempt #2`, `#3`, ...) with a bold footer/Observatory warning badge and defer Rung 3 whale lockout explicitly. *Pros:* zero amendment to [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2). *Cons:* leaves open the exact infinite-whale-re-snooze failure mode the saved idea aims to eliminate.

   <!-- vantage: question id=OQ-DMA1 leaning="Option A: amend OQ-WO2 for live-condition alarms only with N = 3 failed cycles (30m default / 60m max snooze TTL) and whale re-snooze lockout after Rung 3, giving genuine recovery headroom while mechanically stopping infinite snooze loops." -->

   _Leaning:_ Option A: amend [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) for `live-condition` alarms only with `N = 3` failed cycles (`30m` default / `60m` max snooze TTL) and whale re-snooze lockout after Rung 3, giving genuine recovery headroom while mechanically stopping infinite snooze loops.

   **Answer:**
   > _(empty, fill in when decided)_

2. <a id="OQ-DMA2"></a>💬 **[`OQ-DMA2`](#OQ-DMA2)** — When a `live-condition` recovery cycle fails and the alarm re-fires (`attempt >= 2`), how mechanically should `tillr` enforce spawning a fresh cold recovery subagent?

   - **Option A:** **Structured wake directive plus mechanical re-snooze attestation.** `watch.alert.escalated` (`attempt >= 2`) carries the live-condition payload and an explicit directive to launch a fresh cold recovery subagent, AND `tillr-watch` refuses a repeat non-owner snooze unless `--recovery-run <id>` (or fresh post-snooze `--evidence` distinct from the prior attempt) is supplied. This keeps `tillr-watch` strictly passive (no subagent spawning inside the watcher) while preventing blind rubber-stamp re-snoozing. *Pros:* clean separation of observation (`tillr-watch`) and execution (whale harness), yet mechanically blocks zero-effort re-snoozes. *Cons:* relies on the whale harness honoring the cold-subagent instruction rather than launching the process from `tillr-watch`.
   - **Option B:** **Wake directive only (advisory).** Embed the live-condition payload and cold-subagent instruction in `watch.alert.escalated`, allowing repeat snoozes with only `--item` up to cap `N`. *Pros:* minimal CLI surface. *Cons:* relies partly on prose compliance until cap `N` triggers human escalation.
   - **Option C:** **Mechanical auto-spawn inside `tillr-drain` / `tillr-watch`.** On a failed cycle, automatically launch a fresh cold recovery worker run (`SeatMechanic` or dedicated recovery seat) with the live-condition payload, waking the whale/owner only when that recovery run finishes without clearing the condition. *Pros:* guarantees a fresh cold subagent runs even if the whale is distracted. *Cons:* cannot work when `tillr-drain` itself is the wedged/dead process (the exact dead-man case!) and couples `tillr-watch` to backend execution policy.

   <!-- vantage: question id=OQ-DMA2 leaning="Option A: keep tillr-watch passive and dead-loop-resilient by embedding the live-condition cold-subagent directive in Rung 2 wakes and requiring fresh recovery attestation on repeat snoozes." -->

   _Leaning:_ Option A: keep `tillr-watch` passive and dead-loop-resilient by embedding the live-condition cold-subagent directive in Rung 2 wakes and requiring fresh recovery attestation on repeat snoozes.

   **Answer:**
   > _(empty, fill in when decided)_

3. <a id="OQ-DMA3"></a>💬 **[`OQ-DMA3`](#OQ-DMA3)** — How should bounded false-positive silences interact with `live-condition` escalation caps, and which silence overrides belong exclusively to `--by owner`?

   - **Option A:** **Single non-owner silence budget per unbroken episode (`<= 24h`) plus strict owner override.** A non-owner silence pauses the cycle clock (never resetting `snooze_count`), counts an expired or closed-unlanded silence as a failed cycle on re-fire, allows **at most 1 non-owner silence (`<= 24h`) per unbroken episode** (preserved across `recovery_hold` flaps), and is **refused once Rung 3 human escalation is active** (if enabled under [`OQ-DMA1`](#OQ-DMA1)). **Only `--by owner`** may renew or extend a silence past that cap, silence an already Rung-3-escalated episode, specify a TTL beyond `24h`, or permanently disable the rule (`enabled = false`). *Pros:* lets the whale silence a genuine false positive once while its rule-fix lands, yet mechanically closes the snooze-to-silence-chaining bypass. *Cons:* if a legitimate rule-fix takes longer than `24h`, the owner must approve an extension.
   - **Option B:** **Bounded multi-silence cumulative budget (`<= 24h` total, at most 2 silences) for non-owners.** Allow a non-owner up to 2 bounded silences per unbroken episode only when each links a distinct open rule-fix item and cumulative non-owner silence duration stays `<= 24h` (still pausing the cycle clock, never resetting `snooze_count`, and refused once Rung 3 is active); any extension past `24h` or 2 silences requires `--by owner`. *Pros:* accommodates a split or superseded rule-fix within a single 24h window. *Cons:* slightly wider non-owner suppression surface than Option A.
   - **Option C:** **Non-owner silences mute the whale's Rung 2 wakes only and never delay a human page.** Non-owner silences still require `--until <= 24h --fix <item> --reason <why>`, but the cycle clock keeps running underneath. Each due cycle is counted and recorded on schedule, and any human page it triggers (if enabled under [`OQ-DMA1`](#OQ-DMA1)) goes out at that time. Lifting the silence delivers the newest muted wake and does not count its cycle again. Only `--by owner` may hold back the human page or extend past `24h`. *Pros:* zero possibility of a non-owner deferring a human page. *Cons:* a genuine false positive still pages the human once the cap is passed, as soon as about 90 minutes after it fires with `N = 3`, unless the owner silences it.

   <!-- vantage: question id=OQ-DMA3 leaning="Option A: allow at most 1 non-owner bounded silence (<= 24h) per unbroken live-condition episode without ever resetting snooze_count, refuse non-owner silences once Rung 3 fires, and reserve all extensions and overrides strictly to --by owner." -->

   _Leaning:_ Option A: allow at most 1 non-owner bounded silence (`<= 24h`) per unbroken `live-condition` episode without ever resetting `snooze_count`, refuse non-owner silences once Rung 3 fires, and reserve all extensions and overrides strictly to `--by owner`.

   **Answer:**
   > _(empty, fill in when decided)_

---

## Decision Ledger

| ID | Decision | Origin / Status | Rationale |
| :--- | :--- | :--- | :--- |
| <a id="D-DMA1"></a>`D-DMA1` | Closed `alert_class` (`"one-shot"` default vs. `"live-condition"`): refuse permanent settlement/`no-change` on active `live-condition` episodes, turn fix linking into bounded snooze, exempt these episodes from the open-ended quiet period of [`OQ-TWAF1`](../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#OQ-TWAF1), clear only on sustained `condition-cleared` with hysteresis, and preserve Ruling 3.3 investigation routing ([Section 2](#2-two-alert-classes-and-condition-cleared-lifecycle-d-dma1)) | Designer decision (2026-12-23, revised 2026-12-25; owner may overturn). The bounded snooze itself is the owner's words of 2026-12-22, quoted in [Section 2](#2-two-alert-classes-and-condition-cleared-lifecycle-d-dma1). | Closes the silent-wedge hole where `settle` or a busy fix item hid active broken conditions while keeping all existing one-shot rules backward-compatible. |
| <a id="D-DMA2"></a>`D-DMA2` | Cycle-keyed `alert_escalations` (`PRIMARY KEY (alert_id, rung, attempt)`) plus `cycle_due_ms`/`snooze_until_ms`/`snooze_count` columns. Every wake starts a `30m` cycle, a non-owner gets one snooze per attempt, each failed cycle counts once, and each Rung 2 re-fire carries the current attempt with the cap in a separate field. Post-cap Rung 3 promotion/lockout and cold-recovery enforcement remain conditional on [`OQ-DMA1`](#OQ-DMA1) and [`OQ-DMA2`](#OQ-DMA2) ([Section 3](#3-mechanical-whale-re-escalation-and-conditional-post-cap-escalation-d-dma2)) | Designer decision (2026-12-23, revised 2026-12-25; owner may overturn) | Preserves per-attempt idempotency while overcoming the single-fire `(alert_id, rung)` limit, and leaves no way to stall the count by extending a snooze or ignoring a wake, without prejudging open policy rulings. |
| <a id="D-DMA3"></a>`D-DMA3` | Producer-independent read-only Go projections (`host_fs:<path>` via `syscall.Statfs` and `loop_liveness`) backing the four core `live-condition` rules (`host-tmp-free-warn`/`critical`, `drain-zero-landings`, `drain-zero-lanes-with-work`, `trunk-red-no-active-fixer`) ([Section 4](#4-core-live-condition--dead-man-rules-d-dma3)) | Designer decision (2026-12-23, revised 2026-12-25; owner may overturn) | Ensures dead-man alarms fire even when `tillr-drain` is dead or `/tmp` is 100% full, without needing the configured command probe of [`OQ-GW2`](./general-agent-watch.md#OQ-GW2). |
| <a id="D-DMA4"></a>`D-DMA4` | `--fix` alias on `tillr-watch silence`, a required TTL on the existing auto-lift, silences never reset `snooze_count`, a cycle-clock contract for each [`OQ-DMA3`](#OQ-DMA3) option, owner-only `enabled = false` guard in `RuleStore`, and mandatory visibility (`N silenced`) while keeping [`OQ-TWEFR1`](./tillr-watch/external-fix-reopen.md#OQ-TWEFR1) independent; per-episode non-owner silence budget and owner-override policy remain conditional on [`OQ-DMA3`](#OQ-DMA3) ([Section 5](#5-false-positive-handling-bounded-visible-silences-anti-bypass-cap-and-owner-only-disable-d-dma4)) | Designer decision (2026-12-23, revised 2026-12-25; owner may overturn) | Eliminates invisible silences, `snooze_count` resets, and unauthorized rule disabling while preserving `R-AW5` and [`OQ-AW1`](../reference/tillr-watch-alert-workflow.md#OQ-AW1). |
| <a id="D-DMA5"></a>`D-DMA5` | Rule `guidance.short_summary`, single deduplicated priority ranker (excluding the synthetic `unsettled-watch-alerts` wrapper), and plain-English `tillr-view statusline` formatting (`⚠ /tmp 8% free (+2) · 1 silenced`) ([Section 6.1](#61-cross-agent-footer-tillr-view-statusline-d-dma5)) | Designer decision (2026-12-23, revised 2026-12-25; owner may overturn) | Replaces opaque `⚠ 6 alarms` across Pi, Claude Code, and shells with exact human-readable fault text and zero double-counting. |
| <a id="D-DMA6"></a>`D-DMA6` | Extended read-only `tillr-view alerts --json` CLI and Control Room `/alerts` + Pulse projection surfacing snoozed/escalated `live-condition` rows and `active_silences[]`, wired into Observatory and the Pi popup overlay (`item-idea-31c93e33e1`) ([Section 6.2](#62-observatory--alerts-internalsalerts-and-pi-popup-dialog-d-dma6)) | Designer decision (2026-12-23, revised 2026-12-25; owner may overturn) | Keeps Observatory, `statusline`, and Pi popup consistent from one read-only projection with zero direct SQLite access from extensions. |
| <a id="D-DMA7"></a>`D-DMA7` | One condition group for `/tmp`: `host-tmp-free-warn` (50%), `host-tmp-free-critical` (25%) and `host-tmp-space-low` (1 GiB or 10%, from [`D-DH2`](./disk-headroom-and-enospc-alerts.md#D-DH2)). Only the worst open rule wakes the whale, and all three share one failed-cycle count. `drain-host-no-space` stays a separate incident ([Section 4.1](#41-one-tmp-problem-one-wake-coexisting-with-the-disk-headroom-design-d-dma7)) | Designer decision (2026-12-25; owner may overturn) | Keeps every threshold from both designs without waking the whale several times for one full disk, and stops a worsening fault from restarting its escalation count. |
| [`OQ-DMA1`](#OQ-DMA1) | Amending [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) for `live-condition` Rung 3 hard human escalation, cycle cap `N`, and whale re-snooze lockout (vs. preserving [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) with repeating high-severity Rung 2 wakes and badges) | Open (awaits owner; designer leaning Option A) | Directly refines standing ruling [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) and sets the escalation policy when an attached whale fails repeated recovery cycles. |
| [`OQ-DMA2`](#OQ-DMA2) | Mechanical enforcement of fresh cold recovery subagent on each re-fire (attestation vs. advisory vs. daemon auto-spawn) | Open (awaits owner; designer leaning Option A) | Genuine architecture and authority policy call between passive observation and automated worker launch. |
| [`OQ-DMA3`](#OQ-DMA3) | Per-episode silence cap for other actors and cycle clock (`1` silence `<= 24h` vs. cumulative `<= 24h`/2 silences, both pausing the clock, vs. muting Rung 2 wakes while the clock runs) and the override boundary | Open (awaits owner; designer leaning Option A) | Prevents replacing snoozes with chained silences to defer human escalation while defining explicit override authority. |

---

## 9. Closing Item Block

### Add build slices for condition-cleared dead-man alarms

- **Theme:** Watching & Alerts

When the drain loop wedges or `/tmp` fills up today, the coordinating agent can link a fix item through alert settlement and go quiet while the machine is still broken. Operators see only an opaque alarm count in the footer and no sign of active silences. The design for closing that gap is written, but three choices belong to the owner: what happens after repeated failed recoveries, how a fresh recovery agent is enforced, and how far a silence may hold escalation back. Once the owner answers, this design-seat follow-up records those exact rulings, documents any declined capability as explicitly deferred, updates the companion plan, and emits five small, file-fenced build items matching the settled policy.

**Outcomes:**

- Fold the owner's recorded rulings on all three open questions into the design, documenting an explicit deferral for any proposed escalation or lockout behavior the owner declines, and advance the document to accepted status.
- Emit five ordered, testable build items carrying provenance from the saved idea and implementing the exact policy the owner chose across alert classes, re-escalation, dead-man rules, bounded visible silences, and plain-English surfacing.
- Update the companion implementation plan and clear the roadmap's open-decision hold in the same commit.

**Agent Details:**

- **Ref:** [Section 2](#2-two-alert-classes-and-condition-cleared-lifecycle-d-dma1) through [Section 8](#8-open-questions) and [the companion plan seed](./condition-cleared-dead-man-alarms-plan.md).
- **Where:** `docs/design/condition-cleared-dead-man-alarms.md`, `docs/design/condition-cleared-dead-man-alarms-plan.md`, and `docs/roadmap.md`.
- **Verify:** Run `uvx vantage-check` on all touched Markdown documents, commit, then run `sh tools/gate/provenance.sh <base> HEAD` (it reads committed revisions, and `<base>` is the commit the work started from). Confirm each emitted build item carries `from="item-idea-2931b88182"`, path fences that are disjoint or ordered by `blocked_by`, and unit/integration tests matching the recorded answers to [`OQ-DMA1`](#OQ-DMA1), [`OQ-DMA2`](#OQ-DMA2), and [`OQ-DMA3`](#OQ-DMA3) (covering re-fires with distinct attempt numbers, each failed cycle counted exactly once across a silence, hysteresis anti-flapping, silence-cannot-bypass-escalation enforcement, owner-only `enabled=false`, silence visibility, and deduplicated footer formatting).

<!-- tillr: item id="item-design-dead-man-alarms-slices" seat="design" from="item-idea-2931b88182" paths="docs/design/condition-cleared-dead-man-alarms.md,docs/design/condition-cleared-dead-man-alarms-plan.md,docs/roadmap.md" prose="2" -->

- **c1:** [`OQ-DMA1`](#OQ-DMA1), [`OQ-DMA2`](#OQ-DMA2), and [`OQ-DMA3`](#OQ-DMA3) are settled in the [Decision Ledger](#decision-ledger) with the owner's words quoted and dated, folded into the body sections (recording an explicit deferral rationale for any requested behavior the owner declines, such as Rung 3 whale lockout if [`OQ-DMA1`](#OQ-DMA1) chooses Option C), and the frontmatter transitions to `status: accepted` and `stage: DECIDED`.
- **c2:** Five build-seat item blocks carrying `from="item-idea-2931b88182"` are added in dependency order matching the recorded owner rulings: (S1) `alert_class`, snooze-not-settle lifecycle, and the exemption from the open-ended quiet period, (S2) cycle-keyed whale re-escalation, with the current attempt in every wake, implementing the settled [`OQ-DMA1`](#OQ-DMA1) post-cap behavior (Rung 3 promotion and whale re-snooze lockout only if the owner chooses Option A or B; repeating high-severity Rung 2 wakes and escalated badges with documented deferral of Rung 3 lockout if the owner chooses Option C) and the settled [`OQ-DMA2`](#OQ-DMA2) cold-recovery policy, (S3) the four producer-independent dead-man conditions (`host_fs:/tmp`, `drain-zero-landings`, `drain-zero-lanes-with-work`, `trunk-red-no-active-fixer`) and the `/tmp` condition group that [`D-DMA7`](#D-DMA7) shares with `host-tmp-space-low` from the [disk headroom design](./disk-headroom-and-enospc-alerts.md), ordered after that design's rule task `dh3`, (S4) bounded visible silences (`--fix`, required TTL, preserved `snooze_count`, and the settled [`OQ-DMA3`](#OQ-DMA3) silence budget, cycle-clock contract and owner-override policy) plus owner-only rule disable, and (S5) plain-English alert surfacing across `tillr-view statusline`, Observatory Pulse and `/alerts`, `tillr-view alerts --json`, and the Pi popup overlay.
- **c3:** [The companion plan](./condition-cleared-dead-man-alarms-plan.md) is updated in the same commit with concrete file-fenced tasks and targeted verification commands aligned to the settled [`OQ-DMA1`](#OQ-DMA1), [`OQ-DMA2`](#OQ-DMA2), and [`OQ-DMA3`](#OQ-DMA3) rulings, including regression tests for anti-flapping hysteresis, the settled post-cap behavior, distinct attempt numbers in successive wakes, silence anti-chaining and preserved `snooze_count`, no second count when a silence lifts under [`OQ-DMA3`](#OQ-DMA3) Option C, silence auto-lift on unlanded close, a single wake and a shared failed-cycle count across the three `/tmp` levels, owner-only disable refusal, and deduplicated `statusline` rendering.
- **c4:** [The tillr roadmap](../roadmap.md) clears the open-decision row for this design, `uvx vantage-check` passes with zero errors on all touched documents, and `sh tools/gate/provenance.sh <base> HEAD` exits 0.
