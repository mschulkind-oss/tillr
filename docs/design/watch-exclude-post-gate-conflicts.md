---
title: "Exclude post-gate review objections from drain-repeated-item-conflicts"
status: accepted
stage: BUILT
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - watch
  - alerting
  - post-gate
  - design
summary: "Built in f2fff9d5: drain-repeated-item-conflicts excludes routine post-gate review objections routed to design while preserving item.conflict event recording and counting other conflicts, with rule-level regression coverage and the pack mirror updated."
depends-on:
  - tillr-watch.md
  - ../reference/tillr-watch/repeated-item-conflicts-distinct-id.md
vantage:
  status-chip: true
---

# Exclude post-gate review objections from `drain-repeated-item-conflicts`

**Status:** Built on `main` in `f2fff9d5` on 2026-12-15 and re-audited on 2026-12-22 at `3537bed9b836829a43a22f16795490721fc858ee`. The shipped rule, its regression test, and the [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror implement [`D-WPG1`](#D-WPG1) through [`D-WPG3`](#D-WPG3); the companion [`watch-exclude-post-gate-conflicts-plan.md`](./watch-exclude-post-gate-conflicts-plan.md) has no remaining work. Those decisions are designer's decisions (synthesized from the filed operator request and existing [`tools/tillr-watch`](../../tools/tillr-watch/) and [`tools/tillr-drain`](../../tools/tillr-drain/) contracts), not owner rulings; the owner may overturn any of them. **UNMEASURED:** the audit verifies rule-level behavior, not a live production alert episode.

> **In short.** `stagePostGateDesignerRepair` in `tools/tillr-drain` routes routine post-gate review objections to the design seat by raising an `item.conflict` event with `conflict_id` prefixed by `post-gate-` and `waiting_on = "design"`. Excluding `event.conflict_id matches "^post-gate-" and event.waiting_on == "design"` in `tools/tillr-watch/rules/drain-repeated-item-conflicts.toml` stops a routine post-gate review handoff from combining with a single worker obstacle to fire a false `drain-repeated-item-conflicts` alert, while keeping the append-only conflict log truthful and continuing to alert on genuinely repeated worker obstacles or non-`design` post-gate escalations.

**Why it matters.** `drain-repeated-item-conflicts` ([`D-TW51`](./tillr-watch.md#D-TW51), amended by [`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)) exists to catch an item bouncing repeatedly between build obstacles and design answers because its request words are broken. When an item hits one worker obstacle (for example `OBSTACLE: definition` -> `design`), is repaired, passes the gate, and then receives a routine post-gate review objection routed back to `design` (`post-gate-<run_id>-<short_sha>`), the rule currently counts both as distinct raised conflicts and fires a false warning alert even while the drain is already queuing the design seat to repair the review findings.

**The shape.** Narrow `match` under `[rule.when]` in [`tools/tillr-watch/rules/drain-repeated-item-conflicts.toml`](../../tools/tillr-watch/rules/drain-repeated-item-conflicts.toml) by adding `not (event.conflict_id matches "^post-gate-" and event.waiting_on == "design")`, update the rule's header comment, add unit tests in [`tools/tillr-watch/repeated_item_conflicts_rule_test.go`](../../tools/tillr-watch/repeated_item_conflicts_rule_test.go), and sync the [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror via `just pack-sync`.

**Cost.** One predicate clause and comment update in one TOML rule file, targeted unit tests in one existing test file, and a `just pack-sync` mirror update. Zero changes to `tools/tillr-drain`, `tools/tillr-item`, `tools/tillr/watch`, or store schemas.

**Start at [Section 2](#2-rule-predicate-exclusion-and-scope-d-wpg1-d-wpg2)** - the exact `match` predicate, why `waiting_on == "design"` is coupled with `^post-gate-`, and why the drain's conflict event recording stays untouched.

**Needs your ruling:** None. Under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), the filed request and existing `tillr-watch` / `tillr-drain` contracts settle every behavioral boundary; designer's decisions [`D-WPG1`](#D-WPG1)–[`D-WPG3`](#D-WPG3) remain open to owner review and overturn.

**Reads with:** [Companion build plan](./watch-exclude-post-gate-conflicts-plan.md) (`wpg1` implementation slice), [the tillr-watch design](./tillr-watch.md) ([Section 5.8](./tillr-watch.md#58-repeated-itemconflict-events-on-one-item-d-tw51), `D-TW51`), and [Distinct `conflict_id` counting in `drain-repeated-item-conflicts`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md) (`D-TW-RIC1`).

---

## 1. Diagnosis

Verified on `8d715a30c7de` on 2026-12-09 across [`tools/tillr-watch/rules/drain-repeated-item-conflicts.toml`](../../tools/tillr-watch/rules/drain-repeated-item-conflicts.toml), [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), and [`tools/tillr/watch/expression.go`](../../tools/tillr/watch/expression.go):

1. **Routine post-gate designer handoffs reuse `item.conflict` with a `post-gate-` prefix.** In `stagePostGateDesignerRepair` (`tools/tillr-drain/drain/judge_landing.go`), when post-gate review returns designer-first objections on a worker item (`postGateDesignerStaged`), the drain constructs:
   `item.Conflict{ConflictID: "post-gate-" + c.RunID + "-" + shortSHA(c.HeadSHA), ItemID: c.ItemID, RunID: c.RunID, Text: text, BlockedCriteria: []string{}, WaitingOn: "design", Status: "raised"}`
   and persists it via `saveBlockConflict`, which appends an `item.conflict` event with `status: "raised"`, `waiting_on: "design"`, and `conflict_id: "post-gate-..."`.
2. **`drain-repeated-item-conflicts` counts all raised `item.conflict` events indiscriminately.** Its current `[rule.when]` in [`tools/tillr-watch/rules/drain-repeated-item-conflicts.toml`](../../tools/tillr-watch/rules/drain-repeated-item-conflicts.toml) is:
   `match = 'event.status == "raised" and item.state != charter.closed and item.state not in charter.finished'`
   with `distinct_by = "conflict_id"`, `threshold = 2`, and `window = "24h"`.
3. **False alert on one worker obstacle plus one post-gate review objection.** Because `conflict-<run_id>` (from a worker `OBSTACLE: definition` -> `design`) and `post-gate-<run_id>-<short_sha>` (from post-gate review objections -> `design`) carry two distinct `conflict_id` values both with `status == "raised"` within 24 hours, the rule reaches `threshold = 2` and opens a `drain-repeated-item-conflicts` alert even though the item hit only one worker obstacle and the drain is already queuing the design seat to repair the post-gate review findings.
4. **Expression engine support.** [`tools/tillr/watch/expression.go`](../../tools/tillr/watch/expression.go) already supports `not (...)`, `and`, `==`, and RE2 `matches` (used by shipped rules such as [`tools/tillr-watch/rules/drain-repeated-step-dispatches.toml`](../../tools/tillr-watch/rules/drain-repeated-step-dispatches.toml) and [`tools/tillr-watch/rules/drain-fixer-held-new-attempt.toml`](../../tools/tillr-watch/rules/drain-fixer-held-new-attempt.toml)). When `event.conflict_id` is absent or non-string, `event.conflict_id matches "^post-gate-"` evaluates to `false`, so `not (event.conflict_id matches "^post-gate-" and event.waiting_on == "design")` evaluates to `true` without dropping events that omit those fields.

---

## 2. Rule predicate exclusion and scope (`D-WPG1`, `D-WPG2`)

### 2.1 Narrow `match` in `drain-repeated-item-conflicts.toml` (`D-WPG1`)

Amend [`D-TW51`](./tillr-watch.md#D-TW51) (and [`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)) backward-only - with zero edits to [`tillr-watch.md`](./tillr-watch.md) - by updating `match` under `[rule.when]` in [`tools/tillr-watch/rules/drain-repeated-item-conflicts.toml`](../../tools/tillr-watch/rules/drain-repeated-item-conflicts.toml) to:

```toml
match = 'event.status == "raised" and not (event.conflict_id matches "^post-gate-" and event.waiting_on == "design") and item.state != charter.closed and item.state not in charter.finished'
```

All other fields in `drain-repeated-item-conflicts.toml` (`id`, `scope`, `severity`, `[rule.reads]`, `group_by`, `pattern`, `distinct_by`, `threshold`, `window`, `[rule.guidance]`, `[rule.delivery]`) stay unchanged; the header comment notes the exclusion of routine post-gate review objections routed to `design`.

**Why both conditions (`^post-gate-` and `waiting_on == "design"`):**
- `stagePostGateDesignerRepair` is the sole producer of `post-gate-*` conflicts and always sets `WaitingOn: "design"`.
- Requiring `event.waiting_on == "design"` ensures that only routine designer-bound post-gate review objections are excluded; if a `post-gate-*` conflict is ever raised targeting another actor (such as `"owner"` or `"whale"`), it is still counted by the rule.
- **Rejected alternative:** Excluding all `event.conflict_id matches "^post-gate-"` regardless of `waiting_on` was rejected because it would silently drop non-routine `post-gate-*` escalations that do not route to the design seat.

### 2.2 Keep `stagePostGateDesignerRepair` event recording truthful (`D-WPG2`)

Leave `stagePostGateDesignerRepair` in [`tools/tillr-drain/drain/judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go) unchanged so `item.conflict` continues recording the designer repair handoff truthfully in the store. Filtering in the watch rule matches the store-truthfulness precedent established in [`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1).

- **Rejected alternative:** Introducing a separate event kind or suppressing `item.conflict` writes in `stagePostGateDesignerRepair` was rejected because the conflict lifecycle and `conflict-answer@v1` dispatch path depend on the persisted `item.conflict` record, and the alert false positive is purely a watch-rule classification boundary.

---

## 3. Verification, invariants, and rollout (`D-WPG3`)

- **Single cohesive slice (`wpg1`):** All implementation edits live in [`tools/tillr-watch/rules/drain-repeated-item-conflicts.toml`](../../tools/tillr-watch/rules/drain-repeated-item-conflicts.toml) and [`tools/tillr-watch/repeated_item_conflicts_rule_test.go`](../../tools/tillr-watch/repeated_item_conflicts_rule_test.go), plus the synced [`yolo-packs/tillr/`](../../yolo-packs/tillr/) mirror produced by `just pack-sync`.
- **Invariants verified by unit tests in `tools/tillr-watch/repeated_item_conflicts_rule_test.go`:**
  1. One raised worker obstacle (`conflict-*`, `waiting_on == "design"`) plus one raised post-gate review objection (`post-gate-*`, `waiting_on == "design"`) within 24 hours on an open item opens **zero** alerts and records **zero** episodes.
  2. Two distinct raised post-gate review objections (`post-gate-*`, `waiting_on == "design"`) within 24 hours on an open item open **zero** alerts.
  3. A raised `post-gate-*` conflict with `waiting_on != "design"` (for example `"owner"`) combined with a raised worker obstacle within 24 hours on an open item **does** open a `drain-repeated-item-conflicts` alert.
  4. Two distinct raised non-post-gate worker obstacles within 24 hours on an open item continue to open a `drain-repeated-item-conflicts` alert (existing behavior preserved).
- **Rule definition digest:** Because `definitionHash` in `tools/tillr/watch` hashes `[rule.when].match`, reloading the updated TOML updates the rule's definition digest cleanly without affecting other rules.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (synthesized from the filed operator request and existing `tools/tillr-watch` and `tools/tillr-drain` contracts on 2026-12-09), not owner rulings. The owner may overturn any entry.

| ID | Decision | Rejected alternative | Provenance | Basis | Built |
| :--- | :--- | :--- | :--- | :--- | :--- |
| <a id="D-WPG1"></a>`D-WPG1` | **Amend [`D-TW51`](./tillr-watch.md#D-TW51) ([`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1)) backward-only by adding `not (event.conflict_id matches "^post-gate-" and event.waiting_on == "design")` to `[rule.when].match` in [`tools/tillr-watch/rules/drain-repeated-item-conflicts.toml`](../../tools/tillr-watch/rules/drain-repeated-item-conflicts.toml).** | Excluding all `event.conflict_id matches "^post-gate-"` regardless of `waiting_on`. | Designer (from filed operator request), 2026-12-09 | Matches `stagePostGateDesignerRepair` (`ConflictID: "post-gate-..."`, `WaitingOn: "design"`) and prevents false alerts from routine post-gate review handoffs while preserving alerts on non-`design` post-gate escalations. | Yes (`f2fff9d5`) |
| <a id="D-WPG2"></a>`D-WPG2` | **Keep `stagePostGateDesignerRepair` and `item.conflict` event recording unchanged in `tools/tillr-drain`; perform the exclusion solely in the watch rule.** | Suppressing `item.conflict` emission or inventing a parallel event kind for post-gate designer handoffs. | Designer (from filed operator request), 2026-12-09 | Preserves store truthfulness and `conflict-answer@v1` dispatch mechanics, following [`D-TW-RIC1`](../reference/tillr-watch/repeated-item-conflicts-distinct-id.md#D-TW-RIC1). | Yes (`f2fff9d5`; no drain edit) |
| <a id="D-WPG3"></a>`D-WPG3` | **Deliver as one trunk-green slice (`wpg1`) updating `drain-repeated-item-conflicts.toml`, adding regression cases to `tools/tillr-watch/repeated_item_conflicts_rule_test.go`, and syncing `yolo-packs/tillr/` with `just pack-sync`.** | Modifying `tools/tillr/watch` engine code or splitting rule edit and tests across commits. | Designer (from filed operator request), 2026-12-09 | The expression engine already supports `not (...)` and `matches`, so the rule change, unit tests, and pack mirror belong in one atomic commit. | Yes (`f2fff9d5`) |
