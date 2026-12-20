---
title: "Alert episode deduplication, item-linked quiet periods, and reminder lifecycle"
status: accepted
stage: CURRENT
verified: 2026-12-04
verified_commit: cc29822fde6f8f8ebfab45a8e70e1d0294072e88
covers:
  - tools/tillr/watch/eval.go
  - tools/tillr/watch/source.go
  - tools/tillr/watch/quiet.go
  - tools/tillr/watch/delivery.go
  - tools/tillr/watch/status.go
  - tools/tillr/watch/state_sqlite.go
  - tools/tillr/watch/autosettle.go
  - tools/tillr/watch/autofile.go
  - tools/tillr-watch/main.go
  - tools/tillr-watch/status.go
  - tools/tillr-watch/wait.go
  - tools/tillr-drain/alarms/unsettled_watch_alerts.go
  - tools/tillr-drain/internal/alertroute/route.go
  - tools/tillr-drain/drain/alert_triage.go
  - tools/tillr-view/alerts.go
  - tools/tillr-view/web/src/components/AlertsPage.tsx
  - tools/tillr-view/web/src/models/types.ts
tags:
  - tillr
  - watch
  - alerting
  - deduplication
  - reminders
  - lifecycle
  - reference
summary: "How tillr-watch deduplicates repeat unsettled episodes per (rule_id, subject_key) in place, pauses reminders and repeat-instance reopens while a governing linked fix item is actively in-queue with immediate re-wake on stall, block, close, missing item, or post-landing recurrence, excludes resolved history from live wakes while coalescing owner-level reminders, auto-settles resolved investigated episodes when their linked fix lands, and routes uninvestigated resolved episodes into deduplicated queue items."
related:
  - ../tillr-watch-alert-workflow.md
  - ../tillr-item-states.md
  - ../../design/tillr-watch.md
  - ../../design/tillr-watch/decision-record-files.md
  - ../../design/tillr-watch/windowed-ack-reopen.md
  - ../../design/tillr-watch/settled-fingerprint-reopen.md
  - ../whale-operating-model-and-alert-escalation.md
vantage:
  status-chip: true
---

# Alert episode deduplication, item-linked quiet periods, and reminder lifecycle

**Status:** Verified 2026-12-04 against `cc29822fde6f8f8ebfab45a8e70e1d0294072e88` (built across `69e749ef`, `91f14b0b`, `1b914bca`, and `654675cb`). Owner rulings [`OQ-TWAF1`](#OQ-TWAF1) and [`OQ-TWAF2`](#OQ-TWAF2) and designer decisions [`D-TW-AF1`](#D-TW-AF1)–[`D-TW-AF5`](#D-TW-AF5) (open to owner overturn) are preserved in [Why it's this way](#6-why-its-this-way).

`tillr-watch` keeps the live wake channel focused on actionable conditions without deleting historical alert records. Repeat clear-and-re-fire cycles for an unsettled `(rule_id, subject_key)` reuse the existing episode in place rather than opening duplicate `alert_id` rows; alerts linked to an actively progressing fix item pause reminders and repeat-instance reopens while re-waking immediately if the fix blocks, stalls, closes, goes missing, or fails to prevent recurrence after landing; resolved historical episodes stay off `tillr watch wait` and the `unsettled-watch-alerts` drain alarm while live reminders coalesce into one batch per owner; investigated resolved episodes auto-settle when their linked fix lands; and uninvestigated resolved episodes without a linked item route onto the active queue so every raised alert is investigated.

| Component | Lives in |
| :--- | :--- |
| In-place unsettled episode reuse (`planOpenOrReuse`, `occurrence_count`) | [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/source.go`](../../../tools/tillr/watch/source.go), [`tools/tillr/watch/state_sqlite.go`](../../../tools/tillr/watch/state_sqlite.go) |
| Item-linked quiet classifier (`evaluateItemQuietState`, `AlertQuietActive`, `governingFixItemID`, `quiet_wake_cause`) | [`tools/tillr/watch/quiet.go`](../../../tools/tillr/watch/quiet.go), [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go) |
| Owner-level coalesced reminders and resolved-episode exclusion (`UnsettledReminders`, `MarkReminded`, `last_reminder_batch_at`) | [`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go), [`tools/tillr/watch/state_sqlite.go`](../../../tools/tillr/watch/state_sqlite.go), [`tools/tillr-watch/wait.go`](../../../tools/tillr-watch/wait.go) |
| Status split (`live_unsettled` / `historical_unsettled` / `historical_duplicates`), `--include-resolved`, `--fix-stall-after`, and Observatory ledger | [`tools/tillr/watch/status.go`](../../../tools/tillr/watch/status.go), [`tools/tillr-watch/main.go`](../../../tools/tillr-watch/main.go), [`tools/tillr-watch/status.go`](../../../tools/tillr-watch/status.go), [`tools/tillr-view/alerts.go`](../../../tools/tillr-view/alerts.go), [`tools/tillr-view/web/src/components/AlertsPage.tsx`](../../../tools/tillr-view/web/src/components/AlertsPage.tsx), [`tools/tillr-view/web/src/models/types.ts`](../../../tools/tillr-view/web/src/models/types.ts) |
| Live-only `unsettled-watch-alerts` drain alarm | [`tools/tillr-drain/alarms/unsettled_watch_alerts.go`](../../../tools/tillr-drain/alarms/unsettled_watch_alerts.go) |
| Auto-settlement of resolved investigated episodes (`autoSettleInvestigated`) | [`tools/tillr/watch/autosettle.go`](../../../tools/tillr/watch/autosettle.go), [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go) |
| Queue routing of uninvestigated resolved episodes (`ReadUnroutedResolvedEpisodes`, `alertroute.Route`) | [`tools/tillr/watch/autofile.go`](../../../tools/tillr/watch/autofile.go), [`tools/tillr-drain/internal/alertroute/route.go`](../../../tools/tillr-drain/internal/alertroute/route.go), [`tools/tillr-drain/drain/alert_triage.go`](../../../tools/tillr-drain/drain/alert_triage.go) |

**Reads with:** [`tillr-watch.md`](../../design/tillr-watch.md) (baseline episode state machine [`D-TW5`](../../design/tillr-watch.md#D-TW5)), [`tillr-watch-alert-workflow.md`](../tillr-watch-alert-workflow.md) (standing owner rulings [`R-AW1`](../tillr-watch-alert-workflow.md#R-AW1)–[`R-AW6`](../tillr-watch-alert-workflow.md#R-AW6), [`OQ-AW1`](../tillr-watch-alert-workflow.md#OQ-AW1), [`OQ-AW2`](../tillr-watch-alert-workflow.md#OQ-AW2), and [`D-AW15`](../tillr-watch-alert-workflow.md#D-AW15)), [`windowed-ack-reopen.md`](../../design/tillr-watch/windowed-ack-reopen.md) (`ack` reopen on rolling windows), [`settled-fingerprint-reopen.md`](../../design/tillr-watch/settled-fingerprint-reopen.md) (fingerprinted `settle` reopen), and [`tillr-item-states.md`](../tillr-item-states.md) (the six stored item states under `git-landing`).

**Words.** Four terms govern this lifecycle:

- **Governing fix item:** the local queue item that controls an alert's quiet period and auto-settlement - `alert_episodes.tracking_item_id` when non-empty, otherwise the newest row in `alert_item_links` (`ORDER BY linked_at DESC, event_seq DESC LIMIT 1`) matching the applicable relation set (`governingFixItemID` in [`quiet.go`](../../../tools/tillr/watch/quiet.go)).
- **Live unsettled alert:** an `alert_episodes` row with `settlement_state <> 'settled'` and `state <> 'resolved'`.
- **Historical unsettled alert:** an `alert_episodes` row with `settlement_state <> 'settled'` and `state == 'resolved'`.
- **Quiet period:** the pause on `UnsettledReminders` and `reopenSettledOpenItem` while an alert's governing fix item is actively progressing in `in-queue` (`QuietReasonActiveFixItem = "active-fix-item"`).

---

## 1. Episode deduplication per `(rule_id, subject_key)` ([`D-TW-AF1`](#D-TW-AF1))

`alert_episodes_one_active` enforces uniqueness on `(rule_id, subject_key) WHERE state != 'resolved'`. On top of that schema invariant, reconciliation prevents an intermittent condition from spawning duplicate unsettled `alert_id` rows whenever it clears and re-fires.

### 1.1 Opening and in-place reuse (`planOpenOrReuse`)

Both SQLite reconciliation (`(episodeChanges).open` in [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go)) and in-memory reconciliation ([`tools/tillr/watch/source.go`](../../../tools/tillr/watch/source.go)) call the pure decision helper `planOpenOrReuse(prev, r, newest, varsJSON, silences)` with the latest episode row `prev` for `(rule_id, subject_key)` (`ORDER BY episode_num DESC LIMIT 1`):

1. **Skip:** if `prev` exists, `isSuppressiveResolutionReason(r.When, prev.resolvedReason)` is true, and `newest.Seq <= prev.resolvedSeq`, reconciliation skips opening (preserving item-terminal suppression).
2. **Reuse `prev` in place:** if `prev` exists, `prev.state == "resolved"`, `prev.settlementState != "settled"`, and `!isSuppressiveResolutionReason(r.When, prev.resolvedReason)`, reconciliation reuses `prev.alert_id` in place instead of inserting a new row.
3. **Open a new episode:** otherwise (no `prev`, `prev.settlementState == "settled"`, or a newer observation arrived after a suppressive item-terminal resolution), reconciliation inserts a new row with `episode_num = prev.episodeNum + 1` and a fresh `alert_id` (opening directly as `silenced` + `settled` when an active `watch_silences` row matches).

### 1.2 In-place reuse mutations and occurrence history

When `planOpenOrReuse` selects reuse in place, the write transaction updates `prev.alert_id` atomically and appends `watch.alert.reopened`:

| Field / Event | Value on in-place reuse (`recurred-after-clear`) | Effect |
| :--- | :--- | :--- |
| `alert_id`, `episode_num`, `opened_seq`, `opened_at` | Preserved | Keeps one stable tracked alert and preserves all `alert_item_links` rows keyed by `alert_id`. |
| `occurrence_count` (`INTEGER NOT NULL DEFAULT 1`) | `occurrence_count + 1` | Counts distinct clear-and-re-fire cycles spanned by this tracked alert. |
| `state` | `'silenced'` if an active `watch_silences` row matches `(rule_id, vars_json)`, else `'open'` | Respects active variable-scoped silences without waking ([`R-AW5`](../tillr-watch-alert-workflow.md#R-AW5)). |
| `resolved_seq`, `resolved_at`, `resolved_reason` | Cleared (`NULL`) | Marks the episode live again under `alert_episodes_one_active`. |
| `last_observed_seq`, `last_observed_at`, `observation_count`, `condition_fingerprint`, `bundle_json`, `variables_json` | Updated from `newest` and firing condition; `observation_count = observation_count + 1` | Captures current firing evidence while retaining cumulative observation count. |
| `settlement_state` | `'settled'` (`outcome = 'silence'`) if silenced; reset to `'uninvestigated'` with `acked_*` cleared if `'investigating'` ([`R-AW4`](../tillr-watch-alert-workflow.md#R-AW4)); preserved if `'uninvestigated'` or `'investigated'` | Retains recorded investigation (`investigated_by`, `investigation_cause`, `investigation_evidence`) and `tracking_item_id`, while ensuring a prior single-instance `ack` never mutes a recurrence. |
| `unsettled_at` | Preserved if non-`NULL`, else `now` | Retains true age of the unsettled condition. |
| `last_reminded_at` | Cleared (`NULL`) when transitioning to `'open'` | Allows fresh delivery via `Pending` without an immediate duplicate reminder. |
| Stored event | `watch.alert.reopened` with `cause: "recurred-after-clear"`, `occurrence_count`, and `reopened_seq` (plus `state: "silenced"` and `silence_id` when silenced) | Preserves the full per-occurrence audit trail in `events` and Observatory `#/alert/<id>` ([`R-AW6`](../tillr-watch-alert-workflow.md#R-AW6)). |

Pre-upgrade duplicate unsettled rows for the same `(rule_id, subject_key)` are never deleted. `planOpenOrReuse` reuses the highest-`episode_num` unsettled row on the next firing, and older resolved unsettled rows are counted in `historical_duplicates` in `tillr watch status` ([`tools/tillr/watch/status.go`](../../../tools/tillr/watch/status.go)) while remaining individually inspectable in Observatory.

---

## 2. Item-linked quiet period and re-wake triggers ([`D-TW-AF2`](#D-TW-AF2), [`OQ-TWAF1`](#OQ-TWAF1))

An episode is item-linked when `governingFixItemID` ([`tools/tillr/watch/quiet.go`](../../../tools/tillr/watch/quiet.go)) returns a non-empty `item_id` - `tracking_item_id` if set, otherwise the newest row in `alert_item_links` with `relation IN ('filed', 'fix-fault', 'fix-rule', 'silence')`.

### 2.1 Behavior while quiet is active

While `evaluateItemQuietState` reports `QuietActive == true`:

1. **`UnsettledReminders` pauses:** [`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go) excludes the episode from reminder wakes.
2. **Repeat-instance reopen on item-linked `settle` pauses:** on a rule without `when.fingerprint` whose episode is already `settled` with `outcome IN ('fix-fault', 'fix-rule')` and an active governing fix item, later matching observations refresh `last_observed_seq`, `observation_count`, and `bundle_json` quietly instead of calling `reopenSettledOpenItem`.
3. **Read surfaces stay transparent:** `tillr watch status`, `tillr watch status --unsettled`, and Observatory (`tools/tillr-view/alerts.go`) surface the linked item ID, item state, and quiet/re-wake metadata ([`R-AW6`](../tillr-watch-alert-workflow.md#R-AW6)).
4. **Standalone `--state` mode stays explicit:** when no `items` table exists, `AlertQuietActive` returns `false` so item-linked quiet periods never activate without observable item liveness ([`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2)); standalone users rely on explicit `watch_silences`.

### 2.2 Pure classifier (`evaluateItemQuietState`) and re-wake triggers

`evaluateItemQuietState(item, activeLease, lastActivityAt, ep, now, cfg)` in [`tools/tillr/watch/quiet.go`](../../../tools/tillr/watch/quiet.go) classifies the governing fix item against all six stored `git-landing` item states ([`tillr-item-states.md`](../tillr-item-states.md)) plus missing items:

| Governing fix item condition | `QuietActive` | `WakeCause` (`quiet_wake_cause`) | Effect on episode and `wait` |
| :--- | :--- | :--- | :--- |
| `state == "in-queue"` and (`activeLease` or `now - lastActivityAt < FixStallAfter`) | `true` | `""` | Reminders and `reopenSettledOpenItem` paused; observations still counted. |
| `state == "in-queue"` and `!activeLease` and `now - lastActivityAt >= FixStallAfter` | `false` | `"linked-item-stalled"` | Ends quiet immediately; emits one-shot `watch.alert.reopened` with item ID and idle duration. |
| `state == "blocked"` and `waiting_on` JSON names waiter `design`, and (`activeLease` or `now - lastActivityAt < FixStallAfter`) | `true` | `""` | Quiet while the automated design seat works the item; reminders paused. |
| `state == "blocked"` and `waiting_on` JSON names waiter `design`, and no active lease and `now - lastActivityAt >= FixStallAfter` | `false` | `"linked-item-stalled"` | Ends quiet; emits one-shot `watch.alert.reopened` with item ID and idle duration. |
| `state == "blocked"` otherwise (waiter `owner`, empty, or non-JSON) | `false` | `"linked-item-blocked"` | Ends quiet immediately; emits one-shot `watch.alert.reopened` naming `item_id` and `waiting_on`. |
| `state == "not-started"` and `now - item.UpdatedAt < UnqueuedGrace` | `false` | Preserves prior `quiet_wake_cause` | Grace period for `tillr item request --alert` before queueing; does not emit a wake. |
| `state == "not-started"` and `now - item.UpdatedAt >= UnqueuedGrace` | `false` | `"linked-item-not-started"` | Ends quiet; wakes because the linked fix was never queued. |
| `state == "closed"` | `false` | `"linked-item-closed"` | Ends quiet immediately; if firing, reopens as `open` / `uninvestigated` ([`D-AW15`](../tillr-watch-alert-workflow.md#D-AW15)). |
| `state` in `("landed", "resolved-elsewhere")` and `ConditionFiring && PostLandingRecurrence` | `false` | `"recurred-after-item-" + state` | Ends quiet immediately; reopens as `open` / `uninvestigated` and wakes `wait`. |
| `state` in `("landed", "resolved-elsewhere")` and not post-landing firing | `false` | `""` | Pre-landing observations remain covered under [`D-AW15`](../tillr-watch-alert-workflow.md#D-AW15); if `resolved` and `investigated`, auto-settles under [Section 3.3](#33-auto-settlement-and-forced-investigation-of-resolved-episodes-d-tw-af5-oq-twaf2). |
| `!item.Exists` (item row missing) | `false` | `"linked-item-missing"` | Ends quiet immediately; emits one-shot `watch.alert.reopened`. |

`activeLease` is true when a live non-expired run lease exists for `item_id`, and `lastActivityAt` is `max(items.updated_at, max(events.ts WHERE object_id = item_id))`. Per [`OQ-TWAF1`](#OQ-TWAF1), no separate wall-clock quiet ceiling applies while the governing fix item remains actively `in-queue`; explicit `--until` bounds remain on `watch_silences`.

**One-shot transition and resume:** when `quiet_wake_cause` transitions from `""` to a non-empty cause on an `open` episode (`ShouldEmitWake == true`), the evaluator stores `quiet_wake_cause`, clears `last_reminded_at`, and appends `watch.alert.reopened` (`cause`, `item_id`, `item_state`) so `Pending` wakes `tillr watch wait` immediately. When the linked item returns to active `in-queue`, `quiet_wake_cause` clears back to `""` and the quiet period resumes without clearing investigation metadata or links.

---

## 3. Resolved-history lifecycle, coalesced reminders, and forced investigation ([`D-TW-AF3`](#D-TW-AF3)–[`D-TW-AF5`](#D-TW-AF5), [`OQ-TWAF2`](#OQ-TWAF2))

Condition and settlement state (audit truth) are decoupled from live wake eligibility (what interrupts `tillr watch wait`):

```mermaid
stateDiagram-v2
    [*] --> Open_Unsettled: opened (live wake = YES)
    Open_Unsettled --> Open_Quiet: linked to active in-queue fix item (live wake = PAUSED)
    Open_Quiet --> Open_Unsettled: item blocks / stalls / closes / missing / post-landing recurrence (live wake = YES)
    Open_Unsettled --> Open_Settled: silence or settle (live wake = NO)
    Open_Quiet --> Open_Settled: silence or settle (live wake = NO)
    Open_Unsettled --> Resolved_Unsettled: condition-cleared / rule-changed / item-terminal (live wake = NO)
    Open_Quiet --> Resolved_Unsettled: condition-cleared while fix open (live wake = NO)
    Open_Settled --> Resolved_Settled: condition-cleared (live wake = NO)
    Resolved_Unsettled --> Open_Unsettled: condition fires again -> reuse alert_id, occurrence_count++ (live wake = YES)
    Resolved_Unsettled --> Resolved_Settled: manual settle OR linked fix lands when investigated (D-TW-AF5)
    Resolved_Settled --> [*]: terminal audit record (new firing opens episode_num + 1)
```

### 3.1 Resolved historical episodes stay off live wakes ([`D-TW-AF3`](#D-TW-AF3))

- **`UnsettledReminders` ([`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go)):** excludes `state = 'resolved'` unconditionally, even for episodes previously escalated to `operator-session`. If the condition fires again, [Section 1](#1-episode-deduplication-per-rule_id-subject_key-d-tw-af1) reopens the same `alert_id` to `open` and wakes `wait` immediately via `Pending`.
- **`tillr watch status` ([`tools/tillr/watch/status.go`](../../../tools/tillr/watch/status.go), [`tools/tillr-watch/status.go`](../../../tools/tillr-watch/status.go)):** splits unsettled counts into `live_unsettled` (`state != 'resolved'`) and `historical_unsettled` (`state == 'resolved'`). `tillr watch status --unsettled` lists only live unsettled alerts by default and prints `<m> historical unsettled alert(s) hidden (resolved); add --include-resolved to list them` when `m > 0`; passing `--include-resolved` lists resolved unsettled rows as well.
- **Observatory ([`tools/tillr-view/alerts.go`](../../../tools/tillr-view/alerts.go), [`AlertsPage.tsx`](../../../tools/tillr-view/web/src/components/AlertsPage.tsx)):** retains every resolved episode, its transition events, and its `alert_item_links`, reporting both `live_unsettled` and `historical_unsettled` and badging resolved unsettled rows as historical.
- **`tillr drain why` ([`tools/tillr-drain/alarms/unsettled_watch_alerts.go`](../../../tools/tillr-drain/alarms/unsettled_watch_alerts.go)):** raises `unsettled-watch-alerts` only when at least one `state <> 'resolved'` unsettled episode is not paused behind an active linked fix item (`watch.AlertQuietActive` is false), excluding episodes with active triage runs or `escalated_to = 'owner'`.

### 3.2 Owner-level coalesced reminder batching ([`D-TW-AF4`](#D-TW-AF4))

`foreground_delivery` (in `.tillr/state.db`, registered in [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go)) and `delivery_cursors` (in standalone state databases, [`tools/tillr/watch/state_sqlite.go`](../../../tools/tillr/watch/state_sqlite.go)) store one owner-level timestamp `last_reminder_batch_at INTEGER`:

- `UnsettledReminders(ctx, owner, remindAfter)` checks `now - last_reminder_batch_at < remindAfter` first. Before `remindAfter` elapses, it returns `nil`. Once `remindAfter` elapses, it returns all currently eligible live unsettled episodes (not `resolved`, not silenced, not in an active fix-linked quiet period, not `escalated_to = 'owner'`, not already pending) in one coalesced batch.
- `MarkReminded` stamps `last_reminder_batch_at = now` on the delivery table alongside `last_reminded_at` on the emitted episodes.
- Immediate `Pending` notices (`watch.alert.opened`, `watch.alert.reopened`, and `watch.alert.escalated`) bypass `last_reminder_batch_at` and wake `tillr watch wait` immediately.

### 3.3 Auto-settlement and forced investigation of resolved episodes ([`D-TW-AF5`](#D-TW-AF5), [`OQ-TWAF2`](#OQ-TWAF2))

Two cooperating mechanisms ensure resolved episodes neither accumulate forever nor disappear uninvestigated:

1. **Auto-settlement when investigated and fix lands (`autoSettleInvestigated` in [`tools/tillr/watch/autosettle.go`](../../../tools/tillr/watch/autosettle.go)):** during `EvaluateRules` reconciliation, any episode with `state = 'resolved'`, `settlement_state = 'investigated'`, and a governing linked fix item (`tracking_item_id`, or newest `alert_item_links` row with `relation IN ('filed', 'fix-fault', 'fix-rule')`) in terminal state `landed` or `resolved-elsewhere` transitions to `settlement_state = 'settled'`, `outcome = 'fix-rule'` (if the link relation is `'fix-rule'`) or `'fix-fault'`, `settled_by = 'evaluator'`, `settled_at = now`, `settled_seq = max(last_observed_seq, item.event_seq)`, and appends `watch.alert.settled` (`by: "evaluator"`, `item_id`, `item_state`). Episodes that are `uninvestigated` or `investigating`, have no linked fix item, or whose linked item ended `closed` are never auto-settled ([`R-AW1`](../tillr-watch-alert-workflow.md#R-AW1), [`OQ-AW2`](../tillr-watch-alert-workflow.md#OQ-AW2)).
2. **Forced investigation on the active queue (`ReadUnroutedResolvedEpisodes` in [`tools/tillr/watch/autofile.go`](../../../tools/tillr/watch/autofile.go) and `alertroute.Route` in [`tools/tillr-drain/internal/alertroute/route.go`](../../../tools/tillr-drain/internal/alertroute/route.go)):** preserving `tillr-watch` as purely observational ([`R-AW2`](../tillr-watch-alert-workflow.md#R-AW2)) and `tillr-drain` as the queue writer, each drain pass ([`tools/tillr-drain/drain/alert_triage.go`](../../../tools/tillr-drain/drain/alert_triage.go)) reads resolved, `uninvestigated` episodes with no `tracking_item_id`, no `filed`/`fix-fault`/`fix-rule` link, and no triage claim or outcome (`triage_state = 'untriaged'`, `active_triage_run_id IS NULL`). Skipping rules owned by a triage seat, `alertroute.Route` files up to `MaxPerPass` (`10`) deduplicated `SeatBuild` (`single-worker@v1`) items per pass with `dedup_key = "alert-investigate:" + alert_id` and `Alerts: []string{ep.AlertID}` so the worker investigates, records `tillr watch investigate`, and fixes the fault; once that item lands, `autoSettleInvestigated` settles the alert.

---

## 4. Concurrency, pre-migration reads, and invariants

- **Single-writer boundaries:** `Evaluator.EvaluateRules` is the sole writer of `occurrence_count`, `quiet_wake_cause`, and auto-settlement inside a single SQLite write transaction; `MarkReminded` is the sole writer of `last_reminder_batch_at`; `tillr-drain` (`alertroute.Route`) is the sole writer of auto-filed investigation items.
- **Pre-migration read safety:** read-only callers (`status`, `UnsettledReminders`, `unsettled-watch-alerts`, `ReadUnroutedResolvedEpisodes`) check column existence via `alertEpisodesHasColumn` / `tableHasColumn` / `pragma_table_info` and degrade cleanly on pre-migration stores without migrating on read.
- **Preserved invariants:** historical `alert_episodes` rows and `watch.alert.*` events are never deleted; immediate `Pending` wakes (`opened`, `reopened`, `escalated`) never wait on `last_reminder_batch_at`; item-linked quiet periods never activate in standalone `--state` mode; uninvestigated or closed-item episodes are never auto-settled or silently archived; and single-instance `ack` never mutes a later occurrence ([`R-AW4`](../tillr-watch-alert-workflow.md#R-AW4)).

---

## 5. Current values

Verified at `cc29822fde6f8f8ebfab45a8e70e1d0294072e88`.

| Setting / Schema element | Value | Defined in |
| :--- | :--- | :--- |
| `DefaultFixStallAfter` (`--fix-stall-after`) | `2h` | [`tools/tillr/watch/quiet.go`](../../../tools/tillr/watch/quiet.go), [`tools/tillr-watch/main.go`](../../../tools/tillr-watch/main.go) |
| `DefaultUnqueuedGrace` | `10m` | [`tools/tillr/watch/quiet.go`](../../../tools/tillr/watch/quiet.go) |
| `DefaultUnsettledRemindAfter` | `15m` | [`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go) |
| `QuietReasonActiveFixItem` | `"active-fix-item"` | [`tools/tillr/watch/quiet.go`](../../../tools/tillr/watch/quiet.go) |
| `alert_episodes.occurrence_count` | `INTEGER NOT NULL DEFAULT 1` | [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/state_sqlite.go`](../../../tools/tillr/watch/state_sqlite.go) |
| `alert_episodes.quiet_wake_cause` | `TEXT` | [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/state_sqlite.go`](../../../tools/tillr/watch/state_sqlite.go) |
| `foreground_delivery.last_reminder_batch_at` / `delivery_cursors.last_reminder_batch_at` | `INTEGER` (Unix ms) | [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/state_sqlite.go`](../../../tools/tillr/watch/state_sqlite.go) |
| `alertroute.MaxPerPass` | `10` | [`tools/tillr-drain/internal/alertroute/route.go`](../../../tools/tillr-drain/internal/alertroute/route.go) |
| `alertroute.DedupKey(alertID)` | `"alert-investigate:" + alertID` | [`tools/tillr-drain/internal/alertroute/route.go`](../../../tools/tillr-drain/internal/alertroute/route.go) |

---

## 6. Why it's this way

**Provenance.** Standing owner rulings [`R-AW1`](../tillr-watch-alert-workflow.md#R-AW1)–[`R-AW6`](../tillr-watch-alert-workflow.md#R-AW6), [`OQ-AW1`](../tillr-watch-alert-workflow.md#OQ-AW1), [`OQ-AW2`](../tillr-watch-alert-workflow.md#OQ-AW2), [`R-TW-DR1`](../../design/tillr-watch/decision-record-files.md#R-TW-DR1), and [`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2) remain in force, along with owner rulings [`OQ-TWAF1`](#OQ-TWAF1) and [`OQ-TWAF2`](#OQ-TWAF2) below. Every `D-TW-AF` entry is a designer decision answering the 2026-12-01 operator request, not an owner ruling, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Where | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-TWAF1"></a>[`OQ-TWAF1`](#OQ-TWAF1) | **Owner ruling (Option A).** Rely on item liveness (`fix_stall_after = 2h` plus immediate re-wake on block, close, or post-landing recurrence) without a separate wall-clock ceiling, keeping explicit `--until` bounds on `watch_silences`. | 2026-12-01, owner | [Section 2](#2-item-linked-quiet-period-and-re-wake-triggers-d-tw-af2-oq-twaf1) | Yes (`91f14b0b`) |
| <a id="OQ-TWAF2"></a>[`OQ-TWAF2`](#OQ-TWAF2) | **Owner ruling.** Never auto-archive uninvestigated resolved episodes and do not park them in a dead dumping ground; every raised alert must still be investigated by routing it into an auto-filed deduplicated queue item (forcing investigation on the active queue) and settling when that item completes. | 2026-12-01, owner | [Section 3.3](#33-auto-settlement-and-forced-investigation-of-resolved-episodes-d-tw-af5-oq-twaf2) | Yes (`654675cb`) |
| <a id="D-TW-AF1"></a>**D-TW-AF1** | **Designer's decision from a 2026-12-01 operator request (not an owner ruling; the owner may overturn it).** Deduplicate repeat episodes per `(rule_id, subject_key)` by reusing the latest `resolved` unsettled episode in place (`state = 'open'` or `'silenced'`, `occurrence_count++`, `watch.alert.reopened` with `cause = "recurred-after-clear"`, preserving `alert_id`, `investigation_*`, `tracking_item_id`, and `alert_item_links`, while resetting `investigating` / `acked_*` per [`R-AW4`](../tillr-watch-alert-workflow.md#R-AW4)), opening `episode_num + 1` only when no prior episode exists or the prior episode is `settled`. | 2026-12-01, designer | [Section 1](#1-episode-deduplication-per-rule_id-subject_key-d-tw-af1) | Yes (`69e749ef`) |
| <a id="D-TW-AF2"></a>**D-TW-AF2** | **Designer's decision from a 2026-12-01 operator request, bounded by [`OQ-TWAF1`](#OQ-TWAF1) (not an owner ruling; the owner may overturn it).** Pause `UnsettledReminders` and `reopenSettledOpenItem` while an alert's governing linked fix item is actively `in-queue` (live run lease or activity within `fix_stall_after = 2h`), and emit an immediate `watch.alert.reopened` wake on `linked-item-blocked`, `linked-item-stalled`, `linked-item-not-started` (past `10m` grace), `linked-item-closed`, `linked-item-missing`, or post-landing recurrence (`recurred-after-item-<state>`), disabled in standalone `--state` mode where item liveness is unobservable. | 2026-12-01, designer | [Section 2](#2-item-linked-quiet-period-and-re-wake-triggers-d-tw-af2-oq-twaf1) | Yes (`91f14b0b`) |
| <a id="D-TW-AF3"></a>**D-TW-AF3** | **Designer's decision from a 2026-12-01 operator request, within [`OQ-AW2`](../tillr-watch-alert-workflow.md#OQ-AW2) (not an owner ruling; the owner may overturn it).** Exclude `state = 'resolved'` episodes from `UnsettledReminders` so resolved historical alerts never wake `tillr watch wait`, split `live_unsettled` from `historical_unsettled` in `tillr watch status` (`--include-resolved` to list historical rows), and restrict `unsettled-watch-alerts` in `tillr drain why` to live actionable alerts while preserving full audit history in `alert_episodes` and Observatory. | 2026-12-01, designer | [Section 3.1](#31-resolved-historical-episodes-stay-off-live-wakes-d-tw-af3) | Yes (`1b914bca`) |
| <a id="D-TW-AF4"></a>**D-TW-AF4** | **Designer's decision from a 2026-12-01 operator request (not an owner ruling; the owner may overturn it).** Coalesce live `UNSETTLED` reminders per owner using `last_reminder_batch_at` on `foreground_delivery` so all due live unsettled episodes are delivered together once per `unsettled_remind_after` interval (`15m` default) instead of staggering wakes across individual episodes, while keeping immediate `Pending` wakes for new `opened`, `reopened`, and `escalated` notices. | 2026-12-01, designer | [Section 3.2](#32-owner-level-coalesced-reminder-batching-d-tw-af4) | Yes (`1b914bca`) |
| <a id="D-TW-AF5"></a>**D-TW-AF5** | **Designer's decision from a 2026-12-01 operator request, within [`R-AW1`](../tillr-watch-alert-workflow.md#R-AW1) and [`D-AW15`](../tillr-watch-alert-workflow.md#D-AW15) (not an owner ruling; the owner may overturn it).** Auto-settle `state = 'resolved'`, `settlement_state = 'investigated'` episodes (`by = 'evaluator'`, `watch.alert.settled`) when their governing linked fix item reaches a non-closed terminal state (`landed` or `resolved-elsewhere`), leaving uninvestigated or closed-item episodes unsettled. | 2026-12-01, designer | [Section 3.3](#33-auto-settlement-and-forced-investigation-of-resolved-episodes-d-tw-af5-oq-twaf2) | Yes (`654675cb`) |
