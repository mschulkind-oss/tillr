---
title: "Collapse repeat watch episodes, pause reminders during active fixes, and keep resolved history off the live wake channel"
author: "Agent"
date: 2026-12-01
status: accepted
stage: BUILT
stage-since: 2026-12-04
tags: [tillr, watch, alerting, deduplication, reminders, lifecycle, design]
summary: "Deduplicate repeat episodes per (rule_id, subject_key) by reopening the existing unsettled episode in place, pause unsettled-alert reminders while a linked fix item is actively progressing with immediate re-wake on block, stall, close, or post-landing recurrence, and route resolved uninvestigated episodes into auto-filed queue items so every alert is investigated while coalescing live wakes into a single owner-level batch."
next: "Graduate to docs/reference/ once ready (all four slices built: B1 in 69e749ef, B2 in 91f14b0b, B3 in 1b914bca, B4 in 654675cb; OQ-TWAF1 and OQ-TWAF2 are settled)."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW5
  - ../tillr-watch.md#D-TW63
  - ../tillr-watch.md#D-TW66
  - ../../reference/tillr-watch-alert-workflow.md
  - ../../reference/tillr-watch-alert-workflow.md#R-AW1
  - ../../reference/tillr-watch-alert-workflow.md#R-AW4
  - ../../reference/tillr-watch-alert-workflow.md#R-AW5
  - ../../reference/tillr-watch-alert-workflow.md#R-AW6
  - ../../reference/tillr-watch-alert-workflow.md#OQ-AW1
  - ../../reference/tillr-watch-alert-workflow.md#OQ-AW2
  - ../../reference/tillr-watch-alert-workflow.md#D-AW5
  - ../../reference/tillr-watch-alert-workflow.md#D-AW6
  - ../../reference/tillr-watch-alert-workflow.md#D-AW15
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#R-TW-DR2
  - ./decision-record-files.md#D-TW-DR1
  - ./windowed-ack-reopen.md#D-TW-WAR1
  - ./settled-fingerprint-reopen.md#D-TW-SFR3
related:
  - ../../reference/tillr-item-states.md
  - ../tillr-utility-contracts/tillr-watch.md
vantage:
  status-chip: true
---

# Collapse repeat watch episodes, pause reminders during active fixes, and keep resolved history off the live wake channel

**Status:** 2026-12-04, verified at `aff5bc68`. All four build slices are built on `main`. Slice `B1` ([`D-TW-AF1`](#D-TW-AF1)) is built in `69e749ef` (`occurrence_count` on `alert_episodes`, `planOpenOrReuse` in [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go) and [`tools/tillr/watch/source.go`](../../../tools/tillr/watch/source.go), and `status`/Observatory surfacing). Slice `B2` ([`D-TW-AF2`](#D-TW-AF2), [`OQ-TWAF1`](#OQ-TWAF1)) is built in `91f14b0b` (`quiet_wake_cause` and `evaluateItemQuietState` in [`tools/tillr/watch/quiet.go`](../../../tools/tillr/watch/quiet.go)). Slice `B3` ([`D-TW-AF3`](#D-TW-AF3), [`D-TW-AF4`](#D-TW-AF4)) is built in `1b914bca` (`last_reminder_batch_at` in [`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go), the `live_unsettled` / `historical_unsettled` split and `--include-resolved`, and the live-only `unsettled-watch-alerts` alarm in [`tools/tillr-drain/alarms/unsettled_watch_alerts.go`](../../../tools/tillr-drain/alarms/unsettled_watch_alerts.go)). Slice `B4` ([`D-TW-AF5`](#D-TW-AF5), [`OQ-TWAF2`](#OQ-TWAF2)) is built in `654675cb` (auto-settlement in [`tools/tillr/watch/autosettle.go`](../../../tools/tillr/watch/autosettle.go), and queue routing of uninvestigated resolved episodes through [`tools/tillr/watch/autofile.go`](../../../tools/tillr/watch/autofile.go) and [`tools/tillr-drain/internal/alertroute/route.go`](../../../tools/tillr-drain/internal/alertroute/route.go)). MEASURED on 2026-12-04 at `aff5bc68`: `go -C tools/tillr test ./watch` with `-run` naming every test in `quiet_test.go`, `reminder_batch_test.go` and `autosettle_test.go` passes, and `go -C tools/tillr-drain test ./internal/alertroute` passes. Per owner ruling [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1), this standalone record amends [`D-TW5`](../tillr-watch.md#D-TW5), [`D-AW5`](../../reference/tillr-watch-alert-workflow.md#D-AW5), and [`D-AW6`](../../reference/tillr-watch-alert-workflow.md#D-AW6) backward-only with zero edits to [`../tillr-watch.md`](../tillr-watch.md) or any existing file under `docs/design/tillr-watch/`.

> **In short.** Alert fatigue in `tillr-watch` comes from three compounding flaws: spawning a fresh unsettled `alert_id` every time an intermittent condition clears and re-fires, firing reminders for alerts already linked to an active open fix item, and waking `tillr watch wait` on staggered per-episode timers for resolved historical episodes. Reusing one unsettled episode per `(rule_id, subject_key)`, pausing reminders while a linked fix item is actively progressing with immediate re-wake on stall/block/close/post-landing recurrence, and reserving live `wait` wakes for coalesced actionable conditions keeps audit history intact while restoring the whale's trust in every wake.

**Why it matters.** On 2026-12-01, 95 unsettled alerts accumulated (80 already investigated and resolved; 34 from `fast-gate-run-slow` and `fast-gate-median-slow` alone), producing staggered 2–3 minute `UNSETTLED` reminder wakes that trained the coordinating whale session to dismiss watch wakes on sight.

**The shape.** Three cooperating mechanisms — in-place unsettled episode reuse ([§2](#2-episode-deduplication-per-rule_id-subject_key-d-tw-af1)), item-linked reminder quiet periods with deterministic re-wake triggers ([§3](#3-item-linked-quiet-period-and-exact-re-wake-triggers-d-tw-af2-oq-twaf1)), and strict separation of live `wait` wakes from resolved historical settlement state with owner-level reminder batching ([§4](#4-lifecycle-transitions-for-resolved-historical-alerts-and-coalesced-reminders-d-tw-af3d-tw-af5-oq-twaf2)).

**Cost.** Two additive columns on `alert_episodes` (`occurrence_count`, `quiet_wake_cause`), one column on `foreground_delivery` (`last_reminder_batch_at`), item-activity read queries during reminder evaluation, and four build slices ([§6](#6-follow-on-build-slices), all built). Zero changes to rule TOML syntax and zero loss of historical `alert_episodes` rows or `watch.alert.*` events.

**Start at [§2](#2-episode-deduplication-per-rule_id-subject_key-d-tw-af1)** for deduplication, [§3](#3-item-linked-quiet-period-and-exact-re-wake-triggers-d-tw-af2-oq-twaf1) for fix-linked quiet periods and re-wake triggers, and [§4](#4-lifecycle-transitions-for-resolved-historical-alerts-and-coalesced-reminders-d-tw-af3d-tw-af5-oq-twaf2) for resolved-episode lifecycle transitions.

**Needs your ruling:** None — [`OQ-TWAF1`](#OQ-TWAF1) and [`OQ-TWAF2`](#OQ-TWAF2) are settled.

**Reads with:** [`../tillr-watch.md`](../tillr-watch.md) (baseline episode state machine [`D-TW5`](../tillr-watch.md#D-TW5)), [`../../reference/tillr-watch-alert-workflow.md`](../../reference/tillr-watch-alert-workflow.md) (owner rulings [`R-AW1`](../../reference/tillr-watch-alert-workflow.md#R-AW1)–[`R-AW6`](../../reference/tillr-watch-alert-workflow.md#R-AW6), [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), [`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2), and [`D-AW15`](../../reference/tillr-watch-alert-workflow.md#D-AW15)), [`./windowed-ack-reopen.md`](./windowed-ack-reopen.md) (`ack` reopen on rolling windows), [`./settled-fingerprint-reopen.md`](./settled-fingerprint-reopen.md) (fingerprinted `settle` reopen), and [`../../reference/tillr-item-states.md`](../../reference/tillr-item-states.md) (the six stored item states under `git-landing`).

---

## 1. The 2026-12-01 Reminder Storm, Code Seams, and Authority Boundary

### 1.1 Measured failure mode and the three code seams at `76198a1a66e8`

On 2026-12-01, an attended drain accumulated **95 unsettled alerts**: **80** were already investigated and in `state = 'resolved'`, and **34** came from [`fast-gate-run-slow` and `fast-gate-median-slow`](../../../tools/tillr-watch/rules/fast-gate-slow.toml) alone. Even though `DefaultUnsettledRemindAfter` is `15m`, those 95 unsettled rows woke `tillr watch wait` every **2–3 minutes**, desensitizing the coordinating whale session.

Three code seams at `76198a1a66e8` combine to create that storm:

1. **Unbounded episode proliferation after `condition-cleared` ([`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/source.go`](../../../tools/tillr/watch/source.go)):** `alert_episodes_one_active` enforces uniqueness on `(rule_id, subject_key) WHERE state != 'resolved'`. Whenever an intermittent rule — such as `fast-gate-run-slow` (`window = "1h"`, `group_by = "slowest_check"`), `fast-gate-median-slow` (`window = "24h"`), or [`trunk-proof-lag`](../../../tools/tillr-watch/rules/trunk-proof-lag.toml) (`lag_behind`) — clears briefly, `reconcile` sets `state = 'resolved'` while `settlement_state` remains unsettled per [`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2). On the next match, `reconcile` sees no active row and calls `(episodeChanges).open`, which inserts a brand-new `alert_id` with `episode_num = previous + 1`, leaving the prior unsettled row behind.
2. **No item-linked quiet period or stall/block awareness ([`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go), [`tools/tillr/watch/eval.go`](../../../tools/tillr/watch/eval.go), [`tools/tillr/watch/source.go`](../../../tools/tillr/watch/source.go)):** Linking an alert to a fix item via `tillr item request --alert <id>` writes `alert_item_links` (`relation = 'filed'`) without pausing `UnsettledReminders`. Even after `tillr watch settle --outcome fix-fault|fix-rule --item <id>`, any rule without `when.fingerprint` reopens on the very next matching event (`newest.Seq > settled_seq`) via `reopenSettledOpenItem`, resetting `settlement_state = 'uninvestigated'` and restarting reminders while the fix item is actively `in-queue`. Conversely, `itemTerminalChecker` inspects only terminal states (`landed`, `resolved-elsewhere`, `closed`) and never detects when a linked fix item transitions to `blocked` or stalls in `in-queue`.
3. **Resolved historical episodes and staggered per-episode reminders ([`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go), [`tools/tillr-watch/wait.go`](../../../tools/tillr-watch/wait.go), [`tools/tillr-drain/alarms/unsettled_watch_alerts.go`](../../../tools/tillr-drain/alarms/unsettled_watch_alerts.go)):** `UnsettledReminders` queries `WHERE COALESCE(NULLIF(a.settlement_state, ''), 'uninvestigated') <> 'settled'` without excluding `state = 'resolved'` (except unescalated triage-routed rules). Because each episode tracks its own `last_reminded_at` independently, `N` unsettled episodes staggered across a 15-minute window wake `wait` roughly every `15m / N`.

### 1.2 Standing owner rulings versus designer decisions

Six standing owner rulings bound this design and are not silently overwritten:

- **[`R-AW1`](../../reference/tillr-watch-alert-workflow.md#R-AW1) (2026-11-22):** Every alert gets an investigation and an action (`silence`, `fix-rule`, `fix-fault`, plus designer amendment `D-AW14` `external-fix`); no "known about, not filed" dismissal.
- **[`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4) (2026-11-23):** `ack` covers one instance only and never ignores later instances.
- **[`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5) & [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) (2026-11-23):** Continuing suppression is parameterized, linked to an open queue item, and carries an explicit bound (`--until` or `--until-change`) — no standing silence.
- **[`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2) (2026-11-23):** An episode that resolves on its own stays unsettled until investigated and given an outcome.
- **[`R-AW6`](../../reference/tillr-watch-alert-workflow.md#R-AW6) (2026-11-22):** Alerts, their status, when they fired, and linked items are visible in the Observatory; no separate action log.
- **[`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) & [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2):** Standalone decision record with zero shared watch-doc edits, and no silent fallbacks.

**Authority split:** [`D-TW-AF1`](#D-TW-AF1) through [`D-TW-AF5`](#D-TW-AF5) are designer decisions answering the 2026-12-01 operator request that work within those rulings (and may be overturned by the owner). The two policy choices that touch [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1) and [`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2) directly are settled by owner rulings in [`OQ-TWAF1`](#OQ-TWAF1) and [`OQ-TWAF2`](#OQ-TWAF2).

---

## 2. Episode Deduplication per `(rule_id, subject_key)` ([`D-TW-AF1`](#D-TW-AF1))

*Designer's decision ([`D-TW-AF1`](#D-TW-AF1)) from the 2026-12-01 operator request, amending [`D-TW5`](../tillr-watch.md#D-TW5) backward-only; not an owner ruling, and the owner may overturn it.*

### 2.1 Invariant: at most one unsettled episode per `(rule_id, subject_key)`

Today, `alert_episodes` guarantees at most one *non-resolved* episode per `(rule_id, subject_key)`. [`D-TW-AF1`](#D-TW-AF1) tightens the evaluator's opening rule so that **an ongoing or intermittent condition never spawns a second unsettled `alert_id` for the same `(rule_id, subject_key)`**.

Define two pure helper decisions inside reconciliation (`tools/tillr/watch/eval.go` and `tools/tillr/watch/source.go`), kept separate from SQLite writes:

- **Input:** the latest episode row `prev` for `(rule_id, subject_key)` ordered by `episode_num DESC LIMIT 1` (already queried by `(episodeChanges).open`), the firing `condition`, `newest` observation, `Rule`, and `silences`.
- **Decision (`planOpenOrReuse`):**
  1. If `prev` exists AND `isSuppressiveResolutionReason(r.When, prev.resolvedReason)` AND `newest.Seq <= prev.resolvedSeq`: **skip** (unchanged existing guard for item-terminal suppression).
  2. If `prev` exists AND `prev.state == "resolved"` AND `prev.settlementState != "settled"` AND `!isSuppressiveResolutionReason(r.When, prev.resolvedReason)`: **reuse `prev` in place** (do not insert a new row).
  3. Otherwise (no `prev`, or `prev.settlementState == "settled"`, or `prev` was suppressed by a terminal subject item and a newer observation arrived after `resolved_seq`): **open a new episode** with `episode_num = prev.episodeNum + 1` and a new `alert_id` (opening directly as `silenced` + `settled` if an active `watch_silences` row matches, as today).

### 2.2 In-place reuse semantics and occurrence history

When `planOpenOrReuse` selects **reuse `prev` in place**, the effectful write transaction performs one atomic update on `prev.alert_id` and appends `watch.alert.reopened`:

| Field / Event | Value on in-place reuse (`recurred-after-clear`) | Why |
| :--- | :--- | :--- |
| `alert_id`, `episode_num`, `opened_seq`, `opened_at` | **Preserved** | Keeps one stable tracked alert and preserves all `alert_item_links` rows keyed by `alert_id`. |
| `occurrence_count` *(new `INTEGER NOT NULL DEFAULT 1`)* | `occurrence_count + 1` | Records how many distinct clear-and-re-fire cycles this tracked alert has spanned. |
| `state` | `'silenced'` if an active `watch_silences` row matches `(rule_id, vars_json)`, else `'open'` | Respects active variable-scoped silences without waking ([`R-AW5`](../../reference/tillr-watch-alert-workflow.md#R-AW5)). |
| `resolved_seq`, `resolved_at`, `resolved_reason` | Cleared (`NULL`) | Episode is live again and subject to `alert_episodes_one_active`. |
| `last_observed_seq`, `last_observed_at`, `observation_count`, `condition_fingerprint`, `bundle_json`, `variables_json` | Updated from `newest` and `c`; `observation_count = observation_count + 1` | Captures current firing evidence while retaining cumulative observation count. |
| `settlement_state` | If active silence matches: `'settled'` (`outcome = 'silence'`, linked to silence); else if `'investigating'`: reset to `'uninvestigated'` and clear `acked_*` ([`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4)); else (`'uninvestigated'` or `'investigated'`): **preserved** | Never discards a recorded investigation (`investigated_by`, `investigation_cause`, `investigation_evidence`) or existing `tracking_item_id`, while ensuring a prior single-instance `ack` never mutes a new occurrence. |
| `unsettled_at` | Preserved if non-`NULL`, else `now` | Preserves true age of the unsettled condition. |
| `last_reminded_at` | Cleared (`NULL`) when transitioning to `'open'` | Allows fresh delivery via `Pending` without an immediate duplicate reminder. |
| Stored event | `watch.alert.reopened` with `{"cause": "recurred-after-clear", "occurrence_count": <n>, "reopened_seq": <newest.Seq>}` (plus `"state": "silenced", "silence_id": <id>` when silenced) | Preserves complete per-occurrence audit trail in `events` and Observatory `#/alert/<id>` ([`R-AW6`](../../reference/tillr-watch-alert-workflow.md#R-AW6)). |

### 2.3 Existing duplicate rows and concurrency

- **Existing duplicate backlog on upgrade:** No historical `alert_episodes` rows are deleted on migration (preserving foreign-key links in `alert_item_links` and `events`). On the next firing of `(rule_id, subject_key)`, `planOpenOrReuse` reuses the **highest `episode_num`** unsettled row. Older resolved unsettled rows for the same `(rule_id, subject_key)` never wake `tillr watch wait` under [`D-TW-AF3`](#D-TW-AF3) and are surfaced only as historical audit rows (and collapsed in `tillr watch status --unsettled` behind the newest episode's `historical_duplicates` count, while remaining individually inspectable in Observatory `#/alert/<id>`).
- **Concurrency and one-writer rule:** `Evaluator.EvaluateRules` is the sole writer of episode open/reuse transitions, serialized inside one SQLite write transaction (`Store.WriteTx` / `State.WriteState`) and guarded by `alert_episodes_one_active`. If two processes race on the same store, SQLite serializes the write transactions; the second pass observes the reopened row as active (`state != 'resolved'`) and takes the normal update path instead of inserting a duplicate.

---

## 3. Item-Linked Quiet Period and Exact Re-Wake Triggers ([`D-TW-AF2`](#D-TW-AF2), [`OQ-TWAF1`](#OQ-TWAF1))

*Designer's decision ([`D-TW-AF2`](#D-TW-AF2)) from the 2026-12-01 operator request, bounded by owner ruling [`OQ-TWAF1`](#OQ-TWAF1) where it interacts with [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1); `D-TW-AF2` is not an owner ruling, and the owner may overturn it.*

### 3.1 Which alerts enter a fix-linked quiet period

An episode `ep` is **item-linked** when it has a linked local fix item — either `ep.tracking_item_id` is non-empty, OR `alert_item_links` contains at least one row for `ep.alert_id` with `relation IN ('filed', 'fix-fault', 'fix-rule', 'silence')`. When multiple items are linked to one episode, the **governing fix item** is `ep.tracking_item_id` if non-empty, otherwise the most recently linked row in `alert_item_links` (`ORDER BY linked_at DESC, event_seq DESC LIMIT 1`).

While the governing fix item is **actively progressing** ([§3.2](#32-pure-predicate-and-exact-re-wake-triggers)):

1. **Live reminder wakes are paused:** `UnsettledReminders` excludes `ep` so `tillr watch wait` does not wake the whale on `UNSETTLED` reminders.
2. **Repeat-instance reopen on item-linked `settle` is paused while the fix is active:** On a rule without `when.fingerprint` whose episode is already `settlement_state == 'settled'` with `outcome IN ('fix-fault', 'fix-rule')` and an active governing fix item, later matching observations refresh `last_observed_seq`, `observation_count`, and `bundle_json` quietly instead of calling `reopenSettledOpenItem` on every event — **except** when a re-wake trigger in [§3.2](#32-pure-predicate-and-exact-re-wake-triggers) fires.
3. **Nothing is hidden:** `tillr watch status`, `tillr watch status --unsettled`, and Observatory `#/alerts` continue showing the episode with its linked item ID, current item state, and `quiet_until` / `quiet_reason="active-fix-item"` metadata ([`R-AW6`](../../reference/tillr-watch-alert-workflow.md#R-AW6)).
4. **Standalone `--state` mode (`D-AW10`):** When no `items` table exists (standalone watch state file without a `tillr` store), item liveness cannot be observed, so the item-linked quiet period **never activates** (no silent fallback, [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2)); standalone users continue using explicit `watch_silences`.

### 3.2 Pure predicate and exact re-wake triggers

On every evaluation and reminder pass, a pure function `evaluateItemQuietState(item, activeLease, lastActivityAt, ep, now, cfg)` classifies the governing fix item against the six stored states of `git-landing` ([`../../reference/tillr-item-states.md`](../../reference/tillr-item-states.md)):

| Governing fix item condition | Quiet active? | Immediate re-wake trigger (`quiet_wake_cause`) | Effect on episode and `wait` |
| :--- | :--- | :--- | :--- |
| **`state == 'in-queue'`** AND (`hasActiveLease` OR `now - lastActivityAt < fix_stall_after`) | **Yes** | None | Reminders paused; `reopenSettledOpenItem` paused; observations still counted. |
| **`state == 'in-queue'`** AND `!hasActiveLease` AND `now - lastActivityAt >= fix_stall_after` *(default `fix_stall_after = 2h`)* | **No** | `linked-item-stalled` | Quiet period ends immediately; if episode is `open`, emits immediate wake with item ID and idle duration. |
| **`state == 'blocked'`** | **No** | `linked-item-blocked` | Quiet period ends immediately; emits immediate wake naming `item_id` and stored `waiting_on` metadata. |
| **`state == 'not-started'`** AND `now - itemUpdatedAt >= unqueued_grace` *(default `unqueued_grace = 10m`)* | **No** | `linked-item-not-started` | Quiet period ends; wakes whale because the linked fix was never queued for the drain. |
| **`state == 'closed'`** | **No** | `linked-item-closed` | Quiet period ends immediately; if firing, reopens as `open` / `uninvestigated` (`recurred-after-item-closed`, matching [`D-AW15`](../../reference/tillr-watch-alert-workflow.md#D-AW15)). |
| **`state IN ('landed', 'resolved-elsewhere')`** AND condition **still firing** on a post-landing observation (`newest.Seq > item.event_seq`, or post-landing window satisfied per [`D-TW-WAR1`](./windowed-ack-reopen.md#D-TW-WAR1), or changed fingerprint per [`D-TW-SFR3`](./settled-fingerprint-reopen.md#D-TW-SFR3)) | **No** | `recurred-after-item-<state>` | Quiet period ends immediately; reopens episode as `open` / `uninvestigated` with `cause = "recurred-after-item-<state>"` and wakes `wait` immediately. |
| **`state IN ('landed', 'resolved-elsewhere')`** AND condition **cleared** (or only pre-landing observations remain in window) | **No** (no wake needed) | None | Pre-landing observations stay covered under [`D-AW15`](../../reference/tillr-watch-alert-workflow.md#D-AW15); if `resolved` and `investigated`, auto-settles under [`D-TW-AF5`](#D-TW-AF5). |
| **Item row missing from `items`** | **No** | `linked-item-missing` | Quiet period ends immediately; wakes whale (`recurred-after-item-missing`). |

**Exact definitions of inputs to `evaluateItemQuietState`:**

- **`hasActiveLease`:** `true` when `runs` (or the active run lease table in `.tillr/state.db`) holds a live non-expired lease for `item_id`.
- **`lastActivityAt`:** `max(items.updated_at, max(events.ts WHERE object_id = item_id))` across item, run, gate, and landing events for `item_id`.
- **Defaults with units:** `fix_stall_after = 2h` (configurable via watch settings or CLI flag `--fix-stall-after <duration>`); `unqueued_grace = 10m` (allows `tillr item request --alert` followed by immediate queueing without a spurious wake). Per owner ruling [`OQ-TWAF1`](#OQ-TWAF1), no separate wall-clock quiet ceiling applies while the governing fix item remains actively `in-queue`; explicit `--until` bounds remain on `watch_silences`.
- **One-shot wake transition:** When `quiet_wake_cause` transitions from `""` to a non-empty cause (for example, `linked-item-blocked` or `linked-item-stalled`) on an `open` episode, the evaluator records `quiet_wake_cause` on `alert_episodes`, clears `last_reminded_at`, and appends `watch.alert.reopened` with `{"cause": <quiet_wake_cause>, "item_id": <item_id>, "item_state": <state>}` so `Pending` wakes `tillr watch wait` immediately rather than waiting for the next reminder tick. If the item returns to active `in-queue` (unblocked or new run started), `quiet_wake_cause` clears back to `""` and the quiet period resumes cleanly.

---

## 4. Lifecycle Transitions for Resolved Historical Alerts and Coalesced Reminders ([`D-TW-AF3`](#D-TW-AF3)–[`D-TW-AF5`](#D-TW-AF5), [`OQ-TWAF2`](#OQ-TWAF2))

*Designer's decisions ([`D-TW-AF3`](#D-TW-AF3)–[`D-TW-AF5`](#D-TW-AF5)) from the 2026-12-01 operator request, amending [`D-AW6`](../../reference/tillr-watch-alert-workflow.md#D-AW6) backward-only and bounded by owner rulings [`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2) and [`OQ-TWAF2`](#OQ-TWAF2); `D-TW-AF3`–`D-TW-AF5` are not owner rulings, and the owner may overturn them.*

### 4.1 Complete episode lifecycle and live-wake boundary

The core fix for the 80-alert resolved backlog is separating **condition & settlement state** (audit truth) from **live wake eligibility** (what interrupts the whale via `tillr watch wait`):

```mermaid
stateDiagram-v2
    [*] --> Open_Unsettled: opened (live wake = YES)
    Open_Unsettled --> Open_Quiet: linked to active open fix item (live wake = PAUSED)
    Open_Quiet --> Open_Unsettled: item blocks / stalls / closes / post-landing recurrence (live wake = YES)
    Open_Unsettled --> Open_Settled: silence or settle (live wake = NO)
    Open_Quiet --> Open_Settled: silence or settle (live wake = NO)
    Open_Unsettled --> Resolved_Unsettled: condition-cleared / rule-changed / item-terminal (live wake = NO)
    Open_Quiet --> Resolved_Unsettled: condition-cleared while fix open (live wake = NO)
    Open_Settled --> Resolved_Settled: condition-cleared (live wake = NO)
    Resolved_Unsettled --> Open_Unsettled: condition fires again -> reuse same alert_id, occurrence_count++ (live wake = YES)
    Resolved_Unsettled --> Resolved_Settled: manual settle OR linked fix item lands when investigated (D-TW-AF5)
    Resolved_Settled --> [*]: terminal audit record (new firing opens episode_num + 1)
```

### 4.2 Resolved historical episodes never wake `tillr watch wait` ([`D-TW-AF3`](#D-TW-AF3))

1. **`UnsettledReminders` filter ([`tools/tillr/watch/delivery.go`](../../../tools/tillr/watch/delivery.go)):** Add `AND a.state <> 'resolved'` unconditionally to the reminder query. A resolved episode (`condition-cleared`, `rule-changed`, or `item-<terminal>`) is **never** emitted as an `UNSETTLED` wake in `tillr watch wait` — even if it was escalated to `operator-session` before resolving.
2. **If the condition matters again, it wakes automatically:** Because [`D-TW-AF1`](#D-TW-AF1) reopens the resolved unsettled episode in place whenever the condition fires again, a live recurrence immediately transitions `state` back to `'open'` and emits `watch.alert.reopened` (`cause = "recurred-after-clear"`), waking `wait` via `Pending`.
3. **Audit history and read surfaces stay truthful ([`R-AW6`](../../reference/tillr-watch-alert-workflow.md#R-AW6), [`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2)):**
   - **Observatory (`#/alerts`, `#/alert/<id>`):** Unchanged audit retention — every resolved episode, its transition events, and its `alert_item_links` remain visible. Default ledger filters keep live open/unsettled alerts at the top, with resolved historical unsettled rows clearly badged as `resolved (historical)`.
   - **`tillr watch status` ([`tools/tillr/watch/status.go`](../../../tools/tillr/watch/status.go)):** Summary splits `unsettled` into `live_unsettled=<n>` (`state != 'resolved'`) and `historical_unsettled=<m>` (`state == 'resolved'`). `tillr watch status --unsettled` lists live unsettled alerts by default and prints a one-line footer (`historical_unsettled=<m>; pass --include-resolved to list`) when `m > 0`.
   - **`tillr drain why` ([`tools/tillr-drain/alarms/unsettled_watch_alerts.go`](../../../tools/tillr-drain/alarms/unsettled_watch_alerts.go)):** Raises the `unsettled-watch-alerts` standing alarm **only** when `live_unsettled > 0` (excluding episodes in an active fix-linked quiet period under [`D-TW-AF2`](#D-TW-AF2)), so 80 resolved historical alerts no longer drown real drain alarms in `tillr drain why`. When `live_unsettled == 0` and `historical_unsettled > 0`, `tillr drain why` shows no blocking alarm (the count remains in `tillr watch status` and Observatory).

### 4.3 Owner-level coalesced reminder batching ([`D-TW-AF4`](#D-TW-AF4))

Even with only live `state = 'open'` unsettled alerts eligible, per-episode `last_reminded_at` timers still stagger wakes across time whenever multiple rules fire at different minutes.

- **Single owner-level batch timer:** Add `last_reminder_batch_at INTEGER` to `foreground_delivery` (`tools/tillr/watch/eval.go`, `tools/tillr/watch/delivery.go`).
- **Trigger rule:** `UnsettledReminders(ctx, owner, remindAfter)` checks `now - last_reminder_batch_at < remindAfter` (default `remindAfter = 15m`) **first**. If the owner's batch cooldown has not elapsed, it returns `nil` (zero wakes). Once `remindAfter` has elapsed since the owner's last reminder batch, it returns **all** currently eligible live unsettled episodes (not silenced, not in an active fix-linked quiet period, not `resolved`, not `escalated_to == 'owner'`, not already pending in `Pending`) in a single coalesced batch, and `MarkReminded` stamps `last_reminder_batch_at = now` on `foreground_delivery` alongside `last_reminded_at` on the emitted episodes.
- **Immediate wakes remain immediate:** Brand-new alerts (`watch.alert.opened`), recurrences (`watch.alert.reopened` including `recurred-after-clear`, `linked-item-blocked`, `linked-item-stalled`, `linked-item-closed`, `recurred-after-item-landed`), and escalations (`watch.alert.escalated`) continue waking `tillr watch wait` immediately via `Pending` without waiting for `last_reminder_batch_at`.

### 4.4 Auto-settling resolved investigated episodes when their linked fix lands ([`D-TW-AF5`](#D-TW-AF5))

Under [`R-AW1`](../../reference/tillr-watch-alert-workflow.md#R-AW1) and [`D-AW15`](../../reference/tillr-watch-alert-workflow.md#D-AW15), an episode that already has **both** a recorded investigation (`settlement_state == 'investigated'`) **and** a linked local fix item (`tracking_item_id` or `alert_item_links` with `relation IN ('filed', 'fix-fault', 'fix-rule')`) has already satisfied every requirement of investigation and action.

- **Transition:** During `EvaluateRules` reconciliation, whenever a `state == 'resolved'`, `settlement_state == 'investigated'` episode has a governing linked fix item that has reached a non-closed terminal state (`landed` or `resolved-elsewhere`), the evaluator transitions the episode to `settlement_state = 'settled'`, `outcome = <fix-rule if link relation is fix-rule else fix-fault>`, `settled_by = 'evaluator'`, `settled_at = now`, `settled_seq = max(last_observed_seq, item.event_seq)`, and appends `watch.alert.settled` (`by: "evaluator"`, `item_id`, `item_state`).
- **Boundary:** If the episode was **never investigated** (`settlement_state IN ('uninvestigated', 'investigating')`), or has **no linked fix item**, or its linked item **closed without landing**, the evaluator does **not** auto-settle it — preserving [`R-AW1`](../../reference/tillr-watch-alert-workflow.md#R-AW1) and [`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2). Per owner ruling [`OQ-TWAF2`](#OQ-TWAF2), uninvestigated resolved episodes are never auto-archived and are not parked in a dead ledger: every raised alert is routed into an auto-filed deduplicated queue item so investigation is forced on the active queue, and settles when that item completes.

---

## 5. Edge Cases, Concurrency, Failure Modes, and Forbidden Behaviors

| Case | Specified behavior |
| :--- | :--- |
| **Degenerate inputs (zero alerts, empty `alert_item_links`, missing columns on unmigrated store)** | Zero live unsettled alerts returns `nil` reminders with zero writes. Read-only callers (`status`, `drain why`, `UnsettledReminders`) check column existence via `alertEpisodesHasColumn` / `pragma_table_info` and degrade cleanly to prior defaults on pre-migration stores without migrating on read. |
| **Multiple items linked to one alert** | Governing fix item is `tracking_item_id` if set, else the newest row in `alert_item_links` (`ORDER BY linked_at DESC, event_seq DESC LIMIT 1`). All earlier links remain intact in `alert_item_links`. |
| **Fix item unblocks or resumes after `linked-item-blocked` / `linked-item-stalled` wake** | On the next pass where `evaluateItemQuietState` returns active `in-queue`, `quiet_wake_cause` resets to `""` and reminders pause again without clearing investigation or links. |
| **Episode resolves while in an active fix-linked quiet period** | `state` transitions to `'resolved'` (`condition-cleared`); live wake stays off (`D-TW-AF3`). If the fix item later lands and the episode was investigated, `D-TW-AF5` auto-settles it. If the condition fires again before landing, `D-TW-AF1` reuses the same `alert_id` and re-enters the quiet period while the fix item remains active (or wakes immediately if the fix item stalled/blocked/closed). |
| **Store busy (`SQLITE_BUSY`) during `MarkReminded` or `EvaluateRules`** | Existing `retryOnBusy` exponential backoff (`50ms` to `500ms`) in `tools/tillr-watch/wait.go` retries until deadline; failure never silently drops `seen_seq` or marks an episode settled. |
| **Two `wait` processes or concurrent `settle` + `EvaluateRules`** | All state mutations run inside single SQLite write transactions. `Evaluator.EvaluateRules` is the sole writer of `occurrence_count`, `quiet_wake_cause`, and auto-settlement; `MarkReminded` is the sole writer of `last_reminder_batch_at`. |
| **Forbidden behaviors** | Never delete historical `alert_episodes` rows or `watch.alert.*` events; never suppress an immediate wake for a brand-new `opened` / `reopened` alert behind `last_reminder_batch_at`; never activate item-linked quiet periods in standalone `--state` mode where item liveness is unobservable ([`R-TW-DR2`](./decision-record-files.md#R-TW-DR2)); never auto-settle an uninvestigated episode ([`R-AW1`](../../reference/tillr-watch-alert-workflow.md#R-AW1)); never let `ack` mute a later occurrence ([`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4)). |

---

## 6. Follow-On Build Slices

Per [`landing-principles.md` §15](../landing-principles.md#15-land-the-smallest-functional-change), implementation lands in four focused slices, each with unit and integration tests plus `just pack-sync`:

| Slice | Scope | Waits on | Observable done criteria |
| :--- | :--- | :--- | :--- |
| **`B1`** | **Episode deduplication (`D-TW-AF1`):** add `occurrence_count` column on `alert_episodes`; update `(episodeChanges).open` (`tools/tillr/watch/eval.go`) and `openEpisode` (`tools/tillr/watch/source.go`) to reuse the latest resolved unsettled episode in place with `cause = "recurred-after-clear"`; preserve `investigation_*` and `alert_item_links`; surface `occurrence_count` in `status` and Observatory (`tillr-view/alerts.go`). | Built (`69e749ef`) | Tests show a rule clearing and re-firing 10 times while unsettled keeps **one** `alert_id` with `occurrence_count = 10` and full `resolved` / `reopened` event history; settling then re-firing opens `episode_num + 1`. |
| **`B2`** | **Item-linked quiet period and re-wake triggers (`D-TW-AF2`, [`OQ-TWAF1`](#OQ-TWAF1)):** add `quiet_wake_cause` column; implement pure `evaluateItemQuietState` reading `items`, active run leases, and latest item event timestamp (`fix_stall_after = 2h`, `unqueued_grace = 10m`) with no separate wall-clock ceiling; pause `UnsettledReminders` and `reopenSettledOpenItem` while active; emit immediate `watch.alert.reopened` wakes on `linked-item-blocked`, `linked-item-stalled`, `linked-item-not-started`, `linked-item-closed`, `linked-item-missing`, and post-landing recurrence. | Built (`91f14b0b`) | Tests verify zero reminders while linked fix is actively `in-queue`, immediate wake when fix transitions to `blocked`, `closed`, `not-started` past grace, `in-queue` idle past `fix_stall_after`, or `landed` with post-landing firing, and no quiet activation in standalone `--state` mode. |
| **`B3`** | **Resolved-episode wake suppression and coalesced reminder batching (`D-TW-AF3`, `D-TW-AF4`):** exclude `state = 'resolved'` from `UnsettledReminders`; add `last_reminder_batch_at` on `foreground_delivery` for single-batch owner reminders; split `live_unsettled` vs `historical_unsettled` in `tillr watch status` (`--include-resolved`) and restrict `unsettled-watch-alerts` in `tools/tillr-drain/alarms/unsettled_watch_alerts.go` to live actionable alerts. | Built (`1b914bca`) | Tests verify 50 resolved unsettled alerts produce zero `wait` reminders and zero `unsettled-watch-alerts` alarms while remaining visible in `status --unsettled --include-resolved` and Observatory; 5 staggered live open alerts emit in one coalesced batch per `unsettled_remind_after` interval. |
| **`B4`** | **Resolved-episode forced investigation via auto-filed items and auto-settlement on fix landing (`D-TW-AF5`, [`OQ-TWAF2`](#OQ-TWAF2)):** never auto-archive uninvestigated resolved episodes into a dead dumping ground; ensure every uninvestigated resolved episode is linked to an auto-filed deduplicated investigation/fix item on the active queue so investigation is forced, and auto-settle `resolved + investigated` episodes when their governing linked fix item reaches `landed` or `resolved-elsewhere`. | Built (`654675cb`) | Tests verify `resolved + investigated` episode linked to a `landed` item transitions to `settled` with `watch.alert.settled` (`by = "evaluator"`), while uninvestigated resolved episodes without a linked item route onto the active queue rather than silently accumulating in a dead ledger. |

---

## Open Questions

None — all open questions are settled in the [Decision Ledger](#decision-ledger) below.

---

## Decision Ledger

Standing owner rulings [`R-AW1`](../../reference/tillr-watch-alert-workflow.md#R-AW1)–[`R-AW6`](../../reference/tillr-watch-alert-workflow.md#R-AW6), [`OQ-AW1`](../../reference/tillr-watch-alert-workflow.md#OQ-AW1), [`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2), [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), and [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2) remain in force, along with owner rulings [`OQ-TWAF1`](#OQ-TWAF1) and [`OQ-TWAF2`](#OQ-TWAF2) below. Every `D-TW-AF` row below is a designer decision answering the 2026-12-01 operator request, not an owner ruling, and the owner may overturn any of them.

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="OQ-TWAF1"></a>[`OQ-TWAF1`](#OQ-TWAF1) | **Owner ruling (Option A).** Rely on item liveness (`fix_stall_after = 2h` plus immediate re-wake on block, close, or post-landing recurrence) without a separate wall-clock ceiling, keeping explicit `--until` bounds on `watch_silences`. | 2026-12-01, owner | [§3](#3-item-linked-quiet-period-and-exact-re-wake-triggers-d-tw-af2-oq-twaf1), [§6](#6-follow-on-build-slices) | No |
| <a id="OQ-TWAF2"></a>[`OQ-TWAF2`](#OQ-TWAF2) | **Owner ruling.** Never auto-archive uninvestigated resolved episodes and do not park them in a dead dumping ground; every raised alert must still be investigated by routing it into an auto-filed deduplicated queue item (forcing investigation on the active queue) and settling when that item completes. | 2026-12-01, owner | [§4.4](#44-auto-settling-resolved-investigated-episodes-when-their-linked-fix-lands-d-tw-af5), [§6](#6-follow-on-build-slices) | No |
| <a id="D-TW-AF1"></a>**D-TW-AF1** | **Designer's decision from a 2026-12-01 operator request (not an owner ruling; the owner may overturn it).** Deduplicate repeat episodes per `(rule_id, subject_key)` by reusing the latest `resolved` unsettled episode in place (`state = 'open'` or `'silenced'`, `occurrence_count++`, `watch.alert.reopened` with `cause = "recurred-after-clear"`, preserving `alert_id`, `investigation_*`, `tracking_item_id`, and `alert_item_links`, while resetting `investigating` / `acked_*` per [`R-AW4`](../../reference/tillr-watch-alert-workflow.md#R-AW4)), opening `episode_num + 1` only when no prior episode exists or the prior episode is `settled`. | 2026-12-01, designer | [§2](#2-episode-deduplication-per-rule_id-subject_key-d-tw-af1) | Yes (`69e749ef`) |
| <a id="D-TW-AF2"></a>**D-TW-AF2** | **Designer's decision from a 2026-12-01 operator request, bounded by [OQ-TWAF1](#OQ-TWAF1) (not an owner ruling; the owner may overturn it).** Pause `UnsettledReminders` and `reopenSettledOpenItem` while an alert's governing linked fix item is actively `in-queue` (live run lease or activity within `fix_stall_after = 2h`), and emit an immediate `watch.alert.reopened` wake on `linked-item-blocked`, `linked-item-stalled`, `linked-item-not-started` (past `10m` grace), `linked-item-closed`, `linked-item-missing`, or post-landing recurrence (`recurred-after-item-<state>`), disabled in standalone `--state` mode where item liveness is unobservable. | 2026-12-01, designer | [§3](#3-item-linked-quiet-period-and-exact-re-wake-triggers-d-tw-af2-oq-twaf1) | No |
| <a id="D-TW-AF3"></a>**D-TW-AF3** | **Designer's decision from a 2026-12-01 operator request, within [`OQ-AW2`](../../reference/tillr-watch-alert-workflow.md#OQ-AW2) (not an owner ruling; the owner may overturn it).** Exclude `state = 'resolved'` episodes from `UnsettledReminders` so resolved historical alerts never wake `tillr watch wait`, split `live_unsettled` from `historical_unsettled` in `tillr watch status` (`--include-resolved` to list historical rows), and restrict `unsettled-watch-alerts` in `tillr drain why` to live actionable alerts while preserving full audit history in `alert_episodes` and Observatory. | 2026-12-01, designer | [§4.2](#42-resolved-historical-episodes-never-wake-tillr-watch-wait-d-tw-af3) | No |
| <a id="D-TW-AF4"></a>**D-TW-AF4** | **Designer's decision from a 2026-12-01 operator request (not an owner ruling; the owner may overturn it).** Coalesce live `UNSETTLED` reminders per owner using `last_reminder_batch_at` on `foreground_delivery` so all due live unsettled episodes are delivered together once per `unsettled_remind_after` interval (`15m` default) instead of staggering wakes across individual episodes, while keeping immediate `Pending` wakes for new `opened`, `reopened`, and `escalated` notices. | 2026-12-01, designer | [§4.3](#43-owner-level-coalesced-reminder-batching-d-tw-af4) | No |
| <a id="D-TW-AF5"></a>**D-TW-AF5** | **Designer's decision from a 2026-12-01 operator request, within [`R-AW1`](../../reference/tillr-watch-alert-workflow.md#R-AW1) and [`D-AW15`](../../reference/tillr-watch-alert-workflow.md#D-AW15) (not an owner ruling; the owner may overturn it).** Auto-settle `state = 'resolved'`, `settlement_state = 'investigated'` episodes (`by = 'evaluator'`, `watch.alert.settled`) when their governing linked fix item reaches a non-closed terminal state (`landed` or `resolved-elsewhere`), leaving uninvestigated or closed-item episodes unsettled. | 2026-12-01, designer | [§4.4](#44-auto-settling-resolved-investigated-episodes-when-their-linked-fix-lands-d-tw-af5) | No |
