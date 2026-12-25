---
title: "Condition-cleared dead-man alarms: companion implementation plan seed"
status: draft
stage: DESIGN
owner: mschulkind
created: 2026-12-23
updated: 2026-12-25
next: "Convert into concrete file-fenced build tasks once OQ-DMA1, OQ-DMA2, and OQ-DMA3 are settled"
depends_on:
  - docs/design/condition-cleared-dead-man-alarms.md
---

# Condition-cleared dead-man alarms: companion implementation plan seed

Companion plan seed for [Condition-cleared dead-man alarms](./condition-cleared-dead-man-alarms.md) (`item-idea-2931b88182`). Slice 2 waits on [`OQ-DMA1`](./condition-cleared-dead-man-alarms.md#OQ-DMA1) (whether to amend [`OQ-WO2`](../reference/whale-operating-model-and-alert-escalation.md#OQ-WO2) for Rung 3 hard human escalation and whale lockout, or preserve it with repeating high-severity Rung 2 wakes and badges) and [`OQ-DMA2`](./condition-cleared-dead-man-alarms.md#OQ-DMA2) (cold-recovery subagent enforcement). Slice 4 waits on [`OQ-DMA3`](./condition-cleared-dead-man-alarms.md#OQ-DMA3) (per-episode non-owner silence cap, the cycle clock during a silence, and `--by owner` override policy). Once all three settle, the `design` seat converts this seed into concrete file-fenced build items matching the recorded owner answers.

## 1. Planned Five-Slice Dependency Order

| Slice | Title | Primary write fence | Depends on |
| :--- | :--- | :--- | :--- |
| **S1 (`dma1`)** | `alert_class` (`one-shot` vs `live-condition`), `guidance.short_summary`, snooze-not-settle lifecycle in `Evaluator.Settle`/`Snooze`, refusal of `no-change` on active live conditions, exemption from the quiet period in `quiet.go`, the matching states and guards in `watch-episode.sm`, and sustained `recovery_hold` hysteresis | `tools/tillr/watch/`, `tools/tillr-watch/` | None |
| **S2 (`dma2`)** | Cycle-keyed `alert_escalations` (`PRIMARY KEY (alert_id, rung, attempt)`), `cycle_due_ms` and `snooze_count` auto-re-fire with the current `attempt` (cap in the separate `max_whale_cycles`) and live-condition payload, one non-owner snooze per attempt, cold-recovery handling per settled [`OQ-DMA2`](./condition-cleared-dead-man-alarms.md#OQ-DMA2), and post-cap policy per settled [`OQ-DMA1`](./condition-cleared-dead-man-alarms.md#OQ-DMA1) (Rung 3 human escalation + whale re-snooze lockout only if Option A/B; high-severity repeating Rung 2 + badge if Option C) | `tools/tillr/watch/`, `tools/tillr-watch/` | `dma1`, [`OQ-DMA1`](./condition-cleared-dead-man-alarms.md#OQ-DMA1), [`OQ-DMA2`](./condition-cleared-dead-man-alarms.md#OQ-DMA2) |
| **S3 (`dma3`)** | Producer-independent read-only Go projections (`host_fs:<path>` via `syscall.Statfs`, `loop_liveness`), the core `live-condition` TOML rules (`host-tmp-free-warn`/`critical`, `drain-zero-landings` and its `-critical` level, `drain-zero-lanes-with-work`, `trunk-red-no-active-fixer`), and condition groups per [`D-DMA7`](./condition-cleared-dead-man-alarms.md#D-DMA7): `host-tmp-space-low` joins the `/tmp` group and `drain-tmp-usage-high` is retired | `tools/tillr/watch/`, `tools/tillr-watch/`, and `tools/tillr-drain/internal/telemetry/` (to share the free-space arithmetic) | `dma1`, `dma2`, and `dh3` from the [disk headroom plan](./disk-headroom-and-enospc-alerts-plan.md#task-dh3-alert-on-low-tmp-and-enospc-including-on-a-full-disk) |
| **S4 (`dma4`)** | Bounded visible silence hardening (`--fix` alias, required TTL on the existing auto-lift, silences never reset `snooze_count`, per-episode non-owner silence budget, cycle-clock contract with muted wake records, and `--by owner` override boundary per settled [`OQ-DMA3`](./condition-cleared-dead-man-alarms.md#OQ-DMA3)) and owner-only `enabled = false` guard in `watch.RuleStore` | `tools/tillr/watch/`, `tools/tillr-watch/` | `dma1`, `dma2`, `dma3`, [`OQ-DMA3`](./condition-cleared-dead-man-alarms.md#OQ-DMA3) |
| **S5 (`dma5`)** | Plain-English `tillr-view statusline` alert & silence rendering (`⚠ /tmp 8% free (+2) · 1 silenced`) with synthetic `unsettled-watch-alerts` deduplication, the extended `tillr-view alerts --json`, Observatory Pulse & `/alerts` snoozed/escalated + Active Silences UI (matching settled [`OQ-DMA1`](./condition-cleared-dead-man-alarms.md#OQ-DMA1) banner labels), and Pi popup integration (`item-idea-31c93e33e1`) | `tools/tillr-view/`, `tools/tillr-view/web/`, `yolo-packs/tillr/files/extensions/` | `dma1`, `dma2`, `dma3`, `dma4`, and `dh4` from the [disk headroom plan](./disk-headroom-and-enospc-alerts-plan.md#task-dh4-show-headroom-in-the-statusline-and-observatory) |

S1 to S4 all write `tools/tillr/watch/`, so they land one at a time, in order. S3 follows S2 because a condition group hands the S2 cycle clock from one rule to another. S4 follows S3 because a silence pauses that clock only while its rule leads the group.

## 2. Seams and Repository Traps for the Planner

- **Three existing count contracts:** `tools/tillr-view/statusline.go` currently counts `alarms.Read` (where `tools/tillr-drain/alarms/unsettled_watch_alerts.go` folds all qualifying watch episodes into one `unsettled-watch-alerts` drain alarm), while `control_room.go` counts live unsettled `alert_episodes` and `alerts.go` counts all non-resolved episodes. S5 must strip the synthetic `unsettled-watch-alerts` bridge when ranking individual watch episodes beside non-watch drain alarms so counts never double-count.
- **Standalone `--state` parity:** `tools/tillr/watch/state_sqlite.go` mirrors `alert_episodes`, `watch_silences`, and `alert_escalations` DDL for standalone `--state` mode; S1, S2, and S4 must update both `eval.go`/`escalation.go` and `state_sqlite.go` in lockstep (including `cycle_due_ms`, `non_owner_silence_count` and `non_owner_silence_total_ms`).
- **The escalation key needs a table rebuild:** SQLite cannot alter a primary key. S2 rebuilds `alert_escalations` and copies existing rows as delivered `attempt = 1` rows, in both store modes.
- **Silenced episodes are skipped today:** a silence marks its episode `settled`, and `planEscalations` leaves settled episodes out. If [`OQ-DMA3`](./condition-cleared-dead-man-alarms.md#OQ-DMA3) settles on Option C, S4 must keep silenced `live-condition` episodes in that scan or their cycles are never counted.
- **The episode state machine is generated:** change [`watch-episode.sm`](../../tools/tillr/watch/watch-episode.sm) and regenerate `zz_generated_transitions.go`; do not edit the generated file.
- **Liveness rule lint guard:** `isLivenessRule` in `tools/tillr/watch/lint_rules.go` enforces `remediation = "escalate"` on loop/store/trunk liveness rules; extend it in S1/S3 so every `alert_class = "live-condition"` rule is mechanically verified to declare `remediation = "escalate"` and actionable `guidance.do`/`short_summary`.
- **Severity has three values:** the validators in `rules.go` and `lint_rules.go` accept only `info`, `warning` and `high`. Where the design says `critical`, write `high`. A rule has one severity, so each level is its own rule in a condition group.
- **Shipped rule counts are pinned:** [`triage_cutover_test.go`](../../tools/tillr-watch/triage_cutover_test.go) lists every shipped rule and its remediation. S3 adds rules and retires `drain-tmp-usage-high`, so recount after `dh3` lands.
- **Free-space arithmetic is shared:** `dh1` puts it in `tools/tillr-drain/internal/telemetry/`, which `tillr-watch` cannot import. S3 moves it to `tools/tillr` and points both callers there. Do not write a second version.
- **`host-tmp-space-low` keeps its own clearing test:** it clears on the first recovered sample, as `dh3` tests. The group's `recovery_hold` protects the failed-cycle count, so add no hold to that rule.
- **The direct alert path stays outside the group:** the waiter prints a direct alert without reading a database ([`D-DH6`](./disk-headroom-and-enospc-alerts.md#D-DH6)). Do not add a group check to it.
- **Keep [`OQ-TWEFR1`](./tillr-watch/external-fix-reopen.md#OQ-TWEFR1) independent:** S4's false-positive silences always bind an open local rule-fix item (`--fix <item>`), strictly respecting `R-AW5` and [`OQ-AW1`](../reference/tillr-watch-alert-workflow.md#OQ-AW1); do not alter `--outcome external-fix` behavior until [`OQ-TWEFR1`](./tillr-watch/external-fix-reopen.md#OQ-TWEFR1) is ruled.
- **Zero-direct-SQLite Pi extension contract:** S5's Pi popup alerts view must shell out exclusively to `tillr-view alerts --store <path> --json` and preserve `fetchStatusline`, `parseStatuslineOutput`, and `formatStatuslineWidget` in `yolo-packs/tillr/files/extensions/tillr-status.ts`.
- **Required regression tests across S1–S5:**
  - `settle --outcome fix-fault` on an active `live-condition` alarm enters a bounded snooze rather than hiding the episode.
  - `settle --outcome no-change` on an active `live-condition` alarm is refused with exit code `2`.
  - A linked fix item with a live lease does not keep a `live-condition` episode quiet past its snooze.
  - A 10-second flap across the `/tmp` 50% threshold does not clear the episode or reset `snooze_count` or `non_owner_silence_count`.
  - Three successive wakes carry `attempt` `1`, `2`, `3` in the event payload, each equal to its `alert_escalations` row, while `max_whale_cycles` stays constant.
  - A second non-owner snooze on the same attempt is refused, and a wake nobody answers comes due after `30m` as one failed cycle.
  - Each re-fire applies the settled [`OQ-DMA2`](./condition-cleared-dead-man-alarms.md#OQ-DMA2) cold-recovery rule; exceeding cap `N` exercises the settled [`OQ-DMA1`](./condition-cleared-dead-man-alarms.md#OQ-DMA1) outcome (Rung 3 promotion + non-owner snooze/silence lockout under Option A/B, or repeating high-severity Rung 2 + escalated badge under Option C).
  - Filing and lifting a silence never resets `snooze_count`; chaining non-owner silences past the settled [`OQ-DMA3`](./condition-cleared-dead-man-alarms.md#OQ-DMA3) budget is refused while `--by owner` override succeeds.
  - Under [`OQ-DMA3`](./condition-cleared-dead-man-alarms.md#OQ-DMA3) Option A or B: no cycle is counted while the silence is active, and lifting it counts exactly one.
  - Under [`OQ-DMA3`](./condition-cleared-dead-man-alarms.md#OQ-DMA3) Option C: with a silence covering two due times, `snooze_count` rises by one at each of them and no whale wake is sent. Lifting it delivers one wake with the recorded attempt and leaves `snooze_count` unchanged. A lift before any cycle came due sends nothing and counts nothing.
  - Under [`OQ-DMA3`](./condition-cleared-dead-man-alarms.md#OQ-DMA3) Option C with [`OQ-DMA1`](./condition-cleared-dead-man-alarms.md#OQ-DMA1) Option A or B: the human page goes out at the due time that passes the cap, while the silence is still active, and is not sent again on lift.
  - `/tmp` drops from 60% to 5% free: `host-tmp-free-critical` wakes the whale once, and the drain sample that then opens `host-tmp-space-low` sends no second wake. If the first wake reported 20%, opening `host-tmp-space-low` does send one.
  - `/tmp` gets worse during a snooze: the new lead wakes the whale once with the current attempt, and the due time and `snooze_count` do not change. When it recovers to a milder level, that level keeps the count and sends nothing until the cycle comes due.
  - With only `host-tmp-free-warn` silenced, `host-tmp-free-critical` still wakes the whale and its cycles still count. Lifting the silence then counts nothing.
  - `settle` on an open `host-tmp-space-low` starts a snooze, and `settle` on a covered rule is refused with the lead's name.
  - `drain-host-no-space` still wakes the whale while the `/tmp` group is open, and its notice names the group's lead.
  - With all three `/tmp` rules open, the footer counts one alert and leaves out the `tmp LOW` label while the badge names `/tmp`.
  - `rule tune --by whale --set enabled=false` is refused while `--by owner` succeeds.
  - Closing a silence's `--fix` item without landing lifts the silence immediately (`item-closed`).
  - `statusline` renders `⚠ /tmp 8% free (+2) · 1 silenced` and still renders `1 silenced` when active alerts equal `0`.
