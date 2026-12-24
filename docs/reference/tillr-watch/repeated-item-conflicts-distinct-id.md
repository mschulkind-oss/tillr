---
title: "Distinct conflict_id counting in drain-repeated-item-conflicts"
status: accepted
stage: CURRENT
verified: 2026-12-11
verified_commit: fa2e8b44ac425e397600b0a8e792e9bace57778f
covers:
  - tools/tillr-watch/rules/drain-repeated-item-conflicts.toml
  - tools/tillr-item/item/conflict.go
  - tools/tillr-drain/internal/desk/design_retry.go
  - tools/tillr/watch/pattern.go
  - tools/tillr/watch/rules.go
  - tools/tillr/watch/lint_rules.go
tags: [tillr, watch, alerting, drain, conflict, retry, reference]
summary: "How drain-repeated-item-conflicts counts distinct raised conflict_id values per open item in a 24-hour window while item.conflict preserves every append-only conflict state transition."
vantage:
  status-chip: true
---

# Distinct `conflict_id` counting in `drain-repeated-item-conflicts`

**Status:** Verified 2026-12-11 against `fa2e8b44ac425e397600b0a8e792e9bace57778f`. Design decision [`D-TW-RIC1`](#D-TW-RIC1) is an operator-request and designer ruling; the owner may overturn it.

The `drain-repeated-item-conflicts` watch rule detects when an open queue item raises two or more distinct conflicts within a rolling 24-hour window. Because `item.conflict` is an append-only state-transition stream (`raised -> awaiting -> owner -> raised`), re-raising an existing conflict with `tillr drain retry` or after an unanswered design turn appends another `status == "raised"` event carrying the same `conflict_id`. Setting `distinct_by = "conflict_id"` on `drain-repeated-item-conflicts` keeps the store transition log truthful while counting each `conflict_id` at most once inside the window.

| Component | Lives in |
| :--- | :--- |
| Conflict event persistence (`RecordConflict`, `ReadConflicts`, `ReadConflictsForItems`) | `tools/tillr-item/item` |
| Design retry re-raise (`AuthorizeDesignRetry`) | `tools/tillr-drain/internal/desk` |
| Other single-conflict re-raise paths (`reportedBlock`, `settleDesignStatement`, `settleUnansweredDesignRuns`, unlaunched-claim rollback) | `tools/tillr-drain/drain` |
| Rule definition (`drain-repeated-item-conflicts`) | `tools/tillr-watch/rules` |
| `distinct_by` loading, linting, hashing, and evaluation (`loadDistinctBy`, `lintDistinctBy`, `definitionHash`, `condition.observe`) | `tools/tillr/watch` |
| End-to-end retry re-raise coverage (`TestDrainRepeatedItemConflictsRuleCountsDistinctConflictIDsAcrossRetryReraise`) | `tools/tillr-drain` |
| Rule-level unit coverage (`TestDrainRepeatedItemConflictsRule`) | `tools/tillr-watch` |

**Reads with:** [`tillr-watch.md`](../../design/tillr-watch.md) (baseline rule [`D-TW51`](../../design/tillr-watch.md#D-TW51), `distinct_by` [`D-TW76`](../../design/tillr-watch.md#D-TW76), and [`D-TW73`](../../design/tillr-watch.md#D-TW73)), [`decision-record-files.md`](../../design/tillr-watch/decision-record-files.md) ([`R-TW-DR1`](../../design/tillr-watch/decision-record-files.md#R-TW-DR1), [`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2)), [`tillr-judge-and-lifecycle.md`](../tillr-judge-and-lifecycle.md#43-how-a-design-runs-ending-moves-its-conflict-d-jl9), and [`windowed-ack-reopen.md`](../../design/tillr-watch/windowed-ack-reopen.md#D-TW-WAR1).

---

## 1. Invariants and scope boundaries

Four invariants govern how conflict re-raises are persisted and counted:

1. **Append-only conflict log stays truthful.** Every real conflict state transition - including `owner -> raised` or `whale -> raised` when `tillr drain retry` delivers a revised instruction - appends an `item.conflict` event under the existing `conflict_id` via `RecordConflict` (`tools/tillr-item/item`).
2. **Count distinct conflicts, not raw `raised` transitions.** `drain-repeated-item-conflicts` uses `distinct_by = "conflict_id"` on `count_in_window` so re-raising a single unresolved conflict never increments the item's conflict count past one.
3. **No fallback paths or dual schemas.** Conflict identity is expressed directly by `conflict_id` on `item.conflict` payloads without a parallel table, suppression flag, or fallback key ([`R-TW-DR2`](../../design/tillr-watch/decision-record-files.md#R-TW-DR2)).
4. **Diagnostic guidance only.** The watch rule executes no remedies ([`OQ-TW2`](../../design/tillr-watch.md#OQ-TW2)) and does not fire on expected retry handoffs ([`D-TW73`](../../design/tillr-watch.md#D-TW73)).

### What this mechanism does not cover

- **Post-gate review objection filtering:** Excluding routine `post-gate-*` designer-repair conflicts from `drain-repeated-item-conflicts` is tracked separately in [`watch-exclude-post-gate-conflicts.md`](../../design/watch-exclude-post-gate-conflicts.md).
- **Squash-conflict alerting:** `land-squash-conflict` and `land-repeated-squash-conflicts` (`tools/tillr-watch/rules`) own landing merge conflicts; `drain-repeated-item-conflicts` reads only `item.conflict`.
- **Alert remediation:** Investigating and settling opened episodes follows [`tillr-watch-alert-workflow.md`](../tillr-watch-alert-workflow.md) and [`tillr-alert-triage-seat.md`](../tillr-alert-triage-seat.md).

---

## 2. How conflict transitions and `distinct_by` counting work

### 2.1 Append-only `item.conflict` transitions and re-raises

In `tools/tillr-item/item`, `events` is the sole persistence for conflicts:

- `ReadConflicts` and `ReadConflictsForItems` replay `item.conflict` events in sequence order and overwrite each item's map entry with the latest payload so callers always see the current state of the item's conflict.
- `RecordConflict` rejects empty `ConflictID` values at write time, skips byte-identical no-op repeats, updates `items.state` and `waiting_on` in the same transaction when no independent wait stands, and appends the `item.conflict` event.

When an operator or owner delivers a revised instruction via `tillr drain retry`, `AuthorizeDesignRetry` (`tools/tillr-drain/internal/desk`) appends the revised text to `Conflict.Text`, sets `Status = "raised"`, `WaitingOn = "design"`, and `DesignRunID = ""`, calls `item.RecordConflict` under the **same** `ConflictID`, and records `drain.retry.design` with `ReraisesConflict` set to that `ConflictID`. Other single-conflict re-raise paths in `tools/tillr-drain/drain` - unanswered design turns (`settleUnansweredDesignRuns`), missing-actor objections (`reportedBlock`), removed-block settlements (`settleDesignStatement`), and unlaunched-claim rollbacks - likewise append `status = "raised"` transitions under the existing `ConflictID`.

> [!WARNING]
> Do not suppress `item.RecordConflict` in `AuthorizeDesignRetry` or mint a fresh `ConflictID` on retry. Suppressing the append leaves `ReadConflicts` stuck on `status = "owner"` or `"whale"`, causing the planner to keep holding the item instead of dispatching `design` and hiding the revised instruction from `conflict.json`. Minting a new `ConflictID` falsifies the conflict's provenance and makes `drain-repeated-item-conflicts` double-count a single unresolved conflict.

### 2.2 Deduplication and window semantics in `drain-repeated-item-conflicts`

The `count_in_window` pattern in `tools/tillr/watch` supports `distinct_by` across rule loading (`loadDistinctBy`), linting (`lintDistinctBy`), digest hashing (`definitionHash`), and evaluation (`condition.observe`):

- **Guaranteed non-empty key:** Because `RecordConflict` refuses empty `ConflictID` values, every `item.conflict` event carries a non-empty `conflict_id`, keeping evaluation `Skipped == 0`.
- **Single-conflict deduplication and timestamp refresh:** When `distinct_by = "conflict_id"` is set, `condition.observe` removes any earlier retained observation with the same `conflict_id` before appending the newer `status == "raised"` observation. Re-raising one conflict via `tillr drain retry` or an unanswered design turn keeps the retained count at one (below the alert threshold) while refreshing that conflict's window timestamp to its latest `raised` event and preserving post-acknowledgement counting ([`windowed-ack-reopen.md`](../../design/tillr-watch/windowed-ack-reopen.md#D-TW-WAR1)).
- **Distinct conflicts alert on open items:** Raising a second distinct `conflict_id` on the same open item (not in `charter.closed` or `charter.finished`) within the rolling window reaches the threshold and opens an alert episode routed to triage.
- **Test boundary:** End-to-end coverage exercising real `item.RecordConflict`, `run.Apply`, and `drain.AuthorizeRetry` producers against the shipped TOML rule lives in `tools/tillr-drain` so `tools/tillr-watch` does not link drain or item producers; rule-level unit coverage lives in `tools/tillr-watch`.

---

## 3. Current values

Verified at `fa2e8b44ac425e397600b0a8e792e9bace57778f`. The prose above explains what each setting is for; this table holds the concrete values.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Rule `id` | `"drain-repeated-item-conflicts"` | `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` |
| `scope` / `severity` | `"core"` / `"warning"` | `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` |
| `reads.events` | `["item.conflict"]` | `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` |
| `reads.projections` | `["items", "charter"]` | `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` |
| `group_by` / `pattern` | `"item_id"` / `"count_in_window"` | `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` |
| `match` | `'event.status == "raised" and not (event.conflict_id matches "^post-gate-" and event.waiting_on == "design") and not (event.obstacle_kind == "seat" and event.waiting_on == "design") and item.state != charter.closed and item.state not in charter.finished'` | `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` |
| `distinct_by` | `"conflict_id"` | `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` |
| `threshold` / `window` | `2` / `"24h"` | `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` |
| `delivery.remediation` / `delivery.receiver` | `"auto-item"` / `"triage"` | `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` |

---

## 4. Why it's this way

This operator-request and designer decision explains the choice a maintainer might otherwise undo; the owner may overturn it.

| ID | Ruling |
| :--- | :--- |
| <a id="D-TW-RIC1"></a>**[D-TW-RIC1](#D-TW-RIC1)** | Deduplicate `drain-repeated-item-conflicts` with `distinct_by = "conflict_id"` (`count_in_window`, [`D-TW76`](../../design/tillr-watch.md#D-TW76)) rather than suppressing `item.RecordConflict` or minting a new `conflict_id` in `AuthorizeDesignRetry`, so the append-only `item.conflict` transition log stays truthful across `tillr drain retry` and unanswered design re-raises while counting each distinct conflict once in 24 hours. |
