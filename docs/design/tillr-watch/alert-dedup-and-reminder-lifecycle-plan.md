---
title: "Collapse Repeat Watch Episodes, Pause Reminders During Active Fixes, and Keep Resolved History Off the Live Wake Channel — Companion Build Plan"
author: "Agent"
date: 2026-12-02
status: accepted
stage: BUILT
stage-since: 2026-12-04
tags: [design, tillr, watch, alerting, deduplication, reminders, lifecycle, plan]
depends-on:
  - alert-dedup-and-reminder-lifecycle.md
  - ../tillr-watch.md
planning-actions: none
summary: "Companion build plan for alert-dedup-and-reminder-lifecycle.md declaring four concrete build tasks, all built (b1 in 69e749ef, b2 in 91f14b0b, b3 in 1b914bca, b4 in 654675cb), with zero open questions."
vantage:
  status-chip: true
---

# Collapse Repeat Watch Episodes, Pause Reminders During Active Fixes, and Keep Resolved History Off the Live Wake Channel — Companion Build Plan

**Design:** [`alert-dedup-and-reminder-lifecycle.md`](./alert-dedup-and-reminder-lifecycle.md) | **Design stamped at:** `9a1f558953affde260870f396d47bba0a3b9af84`

## Tasks

### Task b1: Deduplicate repeat watch episodes per `(rule_id, subject_key)` in place

Implement [`D-TW-AF1`](./alert-dedup-and-reminder-lifecycle.md#D-TW-AF1) ([§2](./alert-dedup-and-reminder-lifecycle.md#2-episode-deduplication-per-rule_id-subject_key-d-tw-af1)) across [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/source.go`](../../../tools/tillr/watch/source.go), [`tools/tillr/watch/status.go`](../../../tools/tillr/watch/status.go), [`tools/tillr-watch/status.go`](../../../tools/tillr-watch/status.go), and [`tools/tillr-view/alerts.go`](../../../tools/tillr-view/alerts.go). Add the additive `occurrence_count INTEGER NOT NULL DEFAULT 1` column on `alert_episodes`, introduce a pure `planOpenOrReuse` decision helper, update `(episodeChanges).open` and `memoryState` episode opening to reuse the highest-`episode_num` `resolved` unsettled episode in place on repeat firing with `watch.alert.reopened` (`cause = "recurred-after-clear"`), preserve `alert_id`, `episode_num`, `opened_seq`, `opened_at`, `investigation_*`, `tracking_item_id`, and `alert_item_links`, reset `investigating` / `acked_*` per [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4), handle existing duplicate rows without deleting history, and surface `occurrence_count` (and `historical_duplicates` in `status`) in `tillr watch status` and Observatory.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch && go -C tools/tillr-watch test . -run 'TestStatus|TestSettlement|TestUnsettled' && go -C tools/tillr-view test . -run '^TestAlerts' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `alert_episodes` gains `occurrence_count INTEGER NOT NULL DEFAULT 1` via additive migration, and read-only callers guard reads with `alertEpisodesHasColumn` so pre-migration stores degrade cleanly without migrating on read.
  - **c2:** A pure `planOpenOrReuse` helper drives both SQLite (`(episodeChanges).open` in `tools/tillr/watch/eval.go`) and in-memory (`tools/tillr/watch/source.go`) reconciliation: when the latest episode for `(rule_id, subject_key)` is `state = 'resolved'`, `settlement_state <> 'settled'`, and not resolved by a suppressive item-terminal reason, reconciliation reuses that row in place (`occurrence_count = occurrence_count + 1`, clears `resolved_*` and `last_reminded_at`, updates `last_observed_*`, `observation_count`, `condition_fingerprint`, `bundle_json`, `variables_json`, preserves `investigation_*` and `tracking_item_id`, resets `investigating` to `uninvestigated` and clears `acked_*`, and appends `watch.alert.reopened` with `cause = "recurred-after-clear"` and `occurrence_count`), opening `episode_num + 1` only when no prior episode exists, the prior episode is `settled`, or a newer observation arrived after a suppressive item-terminal resolution.
  - **c3:** `tillr watch status` and Observatory (`tools/tillr-view/alerts.go`) surface `occurrence_count`, and pre-upgrade duplicate unsettled rows for the same `(rule_id, subject_key)` are retained without deletion (with `historical_duplicates` surfaced in `status`).
  - **c4:** Unit and integration tests verify a rule clearing and re-firing 10 times while unsettled keeps one `alert_id` with `occurrence_count = 10` and complete `resolved`/`reopened` event history, an `acked` episode resets on recurrence, settling then re-firing opens `episode_num + 1`, and `just format` and `just pack-sync` pass.

### Task b2: Pause reminders and repeat-instance reopens during active linked fix items with immediate re-wake triggers

Implement [`D-TW-AF2`](./alert-dedup-and-reminder-lifecycle.md#D-TW-AF2) and owner ruling [`OQ-TWAF1`](./alert-dedup-and-reminder-lifecycle.md#OQ-TWAF1) ([§3](./alert-dedup-and-reminder-lifecycle.md#3-item-linked-quiet-period-and-exact-re-wake-triggers-d-tw-af2-oq-twaf1)) across [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go), [`tools/tillr/watch/source.go`](../../../tools/tillr/watch/source.go), [`tools/tillr/watch/status.go`](../../../tools/tillr/watch/status.go), [`tools/tillr-watch/wait.go`](../../../tools/tillr-watch/wait.go), and [`tools/tillr-view/alerts.go`](../../../tools/tillr-view/alerts.go). Add the additive `quiet_wake_cause` column on `alert_episodes`, implement the pure `evaluateItemQuietState(item, activeLease, lastActivityAt, ep, now, cfg)` classifier (`fix_stall_after = 2h` default configurable via `--fix-stall-after` / watch settings, `unqueued_grace = 10m` default, and no separate wall-clock ceiling per [`OQ-TWAF1`](./alert-dedup-and-reminder-lifecycle.md#OQ-TWAF1)), pause `UnsettledReminders` and `reopenSettledOpenItem` while the governing linked fix item (`tracking_item_id`, else newest `alert_item_links` row with `relation IN ('filed', 'fix-fault', 'fix-rule', 'silence')`) is actively `in-queue`, emit one-shot immediate `watch.alert.reopened` wakes on `linked-item-blocked`, `linked-item-stalled`, `linked-item-not-started`, `linked-item-closed`, `linked-item-missing`, and `recurred-after-item-<state>`, clear `quiet_wake_cause` when the item resumes active `in-queue`, surface quiet metadata in `status` and Observatory, and keep item-linked quiet periods disabled in standalone `--state` mode where no `items` table exists.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** b1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch && go -C tools/tillr-watch test . -run 'TestStatus|TestSettlement|TestUnsettled|TestWake|TestState' && go -C tools/tillr-view test . -run '^TestAlerts' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `alert_episodes` gains the additive `quiet_wake_cause` column (guarded via `alertEpisodesHasColumn` on read-only paths), and a pure `evaluateItemQuietState` function classifies governing fix items against all six stored `git-landing` item states plus missing items using live run leases, `lastActivityAt = max(items.updated_at, max(events.ts WHERE object_id = item_id))`, `fix_stall_after = 2h` (configurable), and `unqueued_grace = 10m`, with no separate wall-clock ceiling.
  - **c2:** While `evaluateItemQuietState` reports quiet active (`in-queue` with an active lease or recent activity within `fix_stall_after`), `UnsettledReminders` excludes the episode and `reopenSettledOpenItem` refreshes `last_observed_seq`, `observation_count`, and `bundle_json` quietly without reopening; standalone `--state` mode never activates the item-linked quiet period.
  - **c3:** On transition from `quiet_wake_cause == ""` to any re-wake cause (`linked-item-blocked`, `linked-item-stalled`, `linked-item-not-started`, `linked-item-closed`, `linked-item-missing`, or `recurred-after-item-<state>`), the evaluator records `quiet_wake_cause`, clears `last_reminded_at`, and appends `watch.alert.reopened` (`cause`, `item_id`, `item_state`) so `Pending` wakes `tillr watch wait` immediately; resuming active `in-queue` clears `quiet_wake_cause` back to `""`.
  - **c4:** `tillr watch status` and Observatory expose the linked item ID, item state, and quiet/re-wake metadata; tests cover active `in-queue` silence, every re-wake trigger, resume after unblock/restart, and standalone `--state` non-activation; `just format` and `just pack-sync` pass.

### Task b3: Exclude resolved historical episodes from live wakes and coalesce owner-level reminders

Implement [`D-TW-AF3`](./alert-dedup-and-reminder-lifecycle.md#D-TW-AF3) and [`D-TW-AF4`](./alert-dedup-and-reminder-lifecycle.md#D-TW-AF4) ([§4.2](./alert-dedup-and-reminder-lifecycle.md#42-resolved-historical-episodes-never-wake-tillr-watch-wait-d-tw-af3) and [§4.3](./alert-dedup-and-reminder-lifecycle.md#43-owner-level-coalesced-reminder-batching-d-tw-af4)) across [`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go), [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/status.go`](../../../tools/tillr/watch/status.go), [`tools/tillr-watch/status.go`](../../../tools/tillr-watch/status.go), [`tools/tillr-watch/wait.go`](../../../tools/tillr-watch/wait.go), [`tools/tillr-drain/alarms/unsettled_watch_alerts.go`](../../../tools/tillr-drain/alarms/unsettled_watch_alerts.go), and [`tools/tillr-view/alerts.go`](../../../tools/tillr-view/alerts.go). Exclude `state = 'resolved'` unconditionally from `UnsettledReminders`, add `last_reminder_batch_at INTEGER` on `foreground_delivery` so `UnsettledReminders` coalesces all eligible live unsettled alerts for an owner into one batch per `remindAfter` interval while keeping immediate `Pending` wakes (`opened`, `reopened`, `escalated`) unthrottled, split `live_unsettled` from `historical_unsettled` in `tillr watch status` (adding `--include-resolved` on `status --unsettled`), and restrict the `unsettled-watch-alerts` alarm in `tillr-drain` to live actionable (non-resolved, non-quiet) alerts.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** b2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch && go -C tools/tillr-watch test . -run 'TestStatus|TestUnsettled|TestWake' && go -C tools/tillr-drain test ./alarms -run '^TestUnsettledWatchAlerts' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-view test . -run '^TestAlerts' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `UnsettledReminders` excludes `state = 'resolved'` unconditionally (even for episodes previously escalated to `operator-session`), and enforces a single owner-level `last_reminder_batch_at` cooldown on `foreground_delivery` (returning `nil` before `remindAfter` elapses, returning all eligible live unsettled episodes together once `remindAfter` elapses, and stamping `last_reminder_batch_at` in `MarkReminded`), while immediate `Pending` notices (`opened`, `reopened`, `escalated`) bypass `last_reminder_batch_at`.
  - **c2:** `tillr watch status` splits unsettled counts into `live_unsettled` and `historical_unsettled`, `tillr watch status --unsettled` lists only live unsettled alerts by default with a one-line footer when `historical_unsettled > 0` (`--include-resolved` lists historical rows too), and Observatory keeps full audit history with resolved unsettled rows clearly distinguished from live alerts.
  - **c3:** `tools/tillr-drain/alarms/unsettled_watch_alerts.go` raises `unsettled-watch-alerts` only when `live_unsettled > 0` (excluding `state = 'resolved'` and episodes in an active fix-linked quiet period under `D-TW-AF2`), keeping `tools/tillr-drain` `TestArchitecture` green.
  - **c4:** Tests verify 50 resolved unsettled alerts produce zero `wait` reminders and zero `unsettled-watch-alerts` alarms while remaining visible in `status --unsettled --include-resolved` and Observatory, and 5 staggered live open alerts emit in one coalesced batch per `unsettled_remind_after` interval; `just format` and `just pack-sync` pass.

### Task b4: Route uninvestigated resolved episodes into auto-filed deduplicated queue items and auto-settle investigated episodes when their fix lands

Implement [`D-TW-AF5`](./alert-dedup-and-reminder-lifecycle.md#D-TW-AF5) and owner ruling [`OQ-TWAF2`](./alert-dedup-and-reminder-lifecycle.md#OQ-TWAF2) ([§4.4](./alert-dedup-and-reminder-lifecycle.md#44-auto-settling-resolved-investigated-episodes-when-their-linked-fix-lands-d-tw-af5) and [§6](./alert-dedup-and-reminder-lifecycle.md#6-follow-on-build-slices)) across [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/links.go`](../../../tools/tillr/watch/links.go), and the alert-to-item routing path in `tools/tillr-drain` (respecting `TestArchitecture`: new code in an `internal/<pkg>` package, no new domain `.go` file in `tools/tillr-drain/drain/`). Auto-settle `state = 'resolved'`, `settlement_state = 'investigated'` episodes when their governing linked fix item reaches `landed` or `resolved-elsewhere` (`settled_by = 'evaluator'`, `watch.alert.settled`), never auto-settle uninvestigated or closed-item episodes, and ensure uninvestigated resolved episodes without a linked item are never silently archived into a dead ledger by routing them into an auto-filed deduplicated investigation/fix item on the active queue so every raised alert is investigated and settles when its item completes.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** b3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./watch && go -C tools/tillr-watch test . -run 'TestSettlement|TestUnsettled' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** During `Evaluator.EvaluateRules` reconciliation, any episode with `state == 'resolved'`, `settlement_state == 'investigated'`, and a governing linked fix item (`tracking_item_id` or `alert_item_links` with `relation IN ('filed', 'fix-fault', 'fix-rule')`) in terminal state `landed` or `resolved-elsewhere` transitions to `settlement_state = 'settled'`, `outcome = 'fix-rule'` (if link relation is `fix-rule`) or `'fix-fault'`, `settled_by = 'evaluator'`, `settled_at = now`, `settled_seq = max(last_observed_seq, item.event_seq)`, and appends `watch.alert.settled` (`by: "evaluator"`, `item_id`, `item_state`).
  - **c2:** Episodes that are `uninvestigated` or `investigating`, have no linked fix item, or whose linked item ended `closed` are never auto-settled or auto-archived ([`R-AW1`](../../reference/tillr-watch-alert-workflow.md#R-AW1), [`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2), [`OQ-TWAF2`](./alert-dedup-and-reminder-lifecycle.md#OQ-TWAF2)).
  - **c3:** Uninvestigated resolved episodes without a linked item are routed into an auto-filed deduplicated investigation/fix queue item linked to the alert (preserving `tillr-watch` as purely observational and keeping `tillr-drain` as the queue writer under `TestArchitecture`) so every raised alert is forced onto the active queue and settles when that item completes.
  - **c4:** Unit and integration tests verify auto-settlement for `resolved + investigated` episodes on `landed` and `resolved-elsewhere`, refusal to auto-settle `uninvestigated` or `closed`-item episodes, and deduplicated auto-filing for uninvestigated resolved episodes without a linked item; `TestArchitecture`, `just format`, and `just pack-sync` pass.
