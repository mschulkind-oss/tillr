---
title: "Fold watch episodes that share one cause into one record"
author: "Agent"
date: 2026-12-25
status: accepted
stage: DECIDED
stage-since: 2026-12-25
tags: [tillr, watch, drain, episodes, design]
summary: "A watch rule may name cause fields in when.fold_by. Its subjects are judged separately, then those with equal causal fingerprints share one episode that resolves when none of them holds. drain-item-fault uses it first, on a new cause field of the drain.item-fault event."
next: "Build D-TW-FBC1: the fold_by key, the fold in both reconciliation paths, the cause field on drain.item-fault, and the drain-item-fault rule change."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW5
  - ../tillr-watch.md#D-TW13
  - ../tillr-watch.md#D-TW63
  - ../tillr-watch.md#D-TW64
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#D-TW-DR1
  - ../../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1
vantage:
  status-chip: true
---

# Fold watch episodes that share one cause into one record

**Status:** Decided 2026-12-25; not built. Checked at `6a0f82933f63`: the `drain-item-fault` rule has no `fold_by` key, and `Hold` in [`read.go`](../../../tools/tillr-drain/faults/read.go) has no `cause` field.

> **In short.** When one fault hits five items, `drain-item-fault` opens five episodes. A rule may instead name the fields that identify a cause, and items stopped by the same cause then share one episode.

**Needs your ruling:** None. This is the designer's decision, answering an operator request of 2026-12-25. It is not an owner ruling, and the owner may overturn it.

**Reads with:** [the watch design](../tillr-watch.md) (episodes and rules) and [the deduplication reference](../../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md) (what repeats do today).

---

## 1. The gap

An *episode* is the stored record of one alert, from the time it opens until it is settled. Under [`D-TW-AF1`](../../reference/tillr-watch/alert-dedup-and-reminder-lifecycle.md#D-TW-AF1), a repeat reuses the unsettled episode for the same rule and subject.

The `drain-item-fault` rule groups by item and reason, so nothing joins two items stopped by one fault. The existing condition fingerprint does not help: it reports that one episode changed shape, and never joins two episodes.

## 2. One episode for one cause (`D-TW-FBC1`)

A **causal fingerprint** *(coined here)* is a SHA-256 over the rule ID and the values of the fields a rule names in the new optional key `when.fold_by`. The values come from each subject's newest matching event. It identifies a cause, not an item or an episode.

1. **Judge first, then fold.** Each `group_by` subject is judged alone, as today: pattern, window, `clear_when`, projections, and the finished-item check of [`D-TW63`](../tillr-watch.md#D-TW63). The subjects that still hold are then grouped by causal fingerprint. Each group is reconciled as one condition whose `subject_key` is `cause:<fingerprint>`, so one unresolved episode for each rule and subject ([`D-TW5`](../tillr-watch.md#D-TW5)) still holds. Groups are derived again on each pass, with no membership table ([`D-TW13`](../tillr-watch.md#D-TW13)).
2. **One item clearing does not end the alert.** A clearing event removes only its own item. The episode resolves when no subject in the group holds.
3. **The alert says whom it covers.** The rule's variables and the evidence bundle carry the cause fields, the number of subjects, and their sorted keys. If the list would push the bundle past its 8,192-byte limit, the list is cut and the full count stays. `observation_count` and `occurrence_count` keep their meanings.
4. **Settling does not change.** A subject that joins later is a new observation, and reopens a settled episode wherever a repeat does today. A silence matches the cause fields and keeps the bounds of [`D-TW64`](../tillr-watch.md#D-TW64).
5. **An unknown cause never folds.** When a `fold_by` field is missing or empty, that subject keeps its own episode.
6. **Adding the key is a rule change.** It resolves that rule's open per-subject episodes as any rule change does. History is not rewritten.

### 2.1 First rule: `drain-item-fault`

`drain-item-fault` gets `fold_by = ["cause"]`. The drain adds `cause` to the `drain.item-fault` event: the hold reason plus the masked detail digest that `routineHoldCauseSuffix` in [`item_fault.go`](../../../tools/tillr-drain/drain/item_fault.go) already computes for repair items. That digest masks item IDs, run IDs, hashes, and numbers. When the detail is empty, `cause` is empty and rule 5 applies.

Older events have no `cause`, so they do not fold. Other rules do not change.

### 2.2 What the build adds

- `fold_by` in the rule loader and in the `lint` and `rule` commands.
- The fold in both the SQLite and the in-memory reconciliation in `tools/tillr/watch`.
- The `cause` field on the event, and the `drain-item-fault` rule change.
- Tests for each of these:
  - two items with one cause give one episode, and two causes give two;
  - one item clears while the other still holds, and the episode stays open;
  - both clear and one returns;
  - a finished item leaves its group;
  - a new item joins a settled episode;
  - an empty cause stays separate.

## 3. Rejected alternatives

| Alternative | Why not |
| :--- | :--- |
| Set `group_by = "cause"` alone | One item's clearing event would end the alert for the others. |
| Keep one row for each subject and hide the extras | The records still repeat, and each still needs settling. |
| Fold across rules | Two rules can need different remedies for the same words. |

## 4. Decision Ledger

| ID | Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TW-FBC1"></a>D-TW-FBC1 | **Designer's decision, from an operator request; not an owner ruling, and the owner may overturn it.** A rule may name cause fields in `when.fold_by`. Subjects are judged separately, and those that hold with equal causal fingerprints share one episode, which resolves when none holds. A missing or empty field never folds. `drain-item-fault` uses it first, on a new `cause` field. | 2026-12-25 | [§2](#2-one-episode-for-one-cause-d-tw-fbc1) | no |
