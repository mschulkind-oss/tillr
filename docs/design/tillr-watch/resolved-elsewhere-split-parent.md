---
title: "Exempt completed split parents from drain-resolved-elsewhere-after-run"
author: "Agent"
date: 2026-12-09
updated: 2026-12-22
status: accepted
stage: BUILT
stage-since: 2026-12-22
tags: [tillr, watch, drain, splits, projections, design]
summary: "Expose boolean item.split_parts_landed on the items watch projection across ItemRow, ItemTableReader implementations, TillrStoreSource, checkProjectionOperands, and lintRuleExpr, and add `and not item.split_parts_landed` to drain-resolved-elsewhere-after-run so completed split parents closed as resolved-elsewhere do not fire false-positive warning episodes while ordinary items still alert."
next: "No build work remains; the owner may review or overturn D-TW-RESP1."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW2
  - ../tillr-watch.md#D-TW5
  - ../tillr-watch.md#D-TW50
  - ../tillr-watch.md#D-TW73
  - ./decision-record-files.md#R-TW-DR1
  - ./decision-record-files.md#R-TW-DR2
  - ./decision-record-files.md#D-TW-DR1
related:
  - ./resolved-elsewhere-split-parent-plan.md
vantage:
  status-chip: true
---

# Exempt completed split parents from `drain-resolved-elsewhere-after-run`

**Status:** Built on `main` (verified on 2026-12-22 at `3537bed9b836829a43a22f16795490721fc858ee`). Commit `71edb4b65dc9e17f983845c894fca75ff8d14d37` implements [`D-TW-RESP1`](#D-TW-RESP1) across the watch projection, all three item table readers, the shipped rule, tests, and pack mirrors. On 2026-12-22, the targeted projection, rule, table-reader, and pack-sync checks all passed (`go -C tools/tillr test -timeout 60s ./watch -run 'Test.*Projection|TestLint'`, `go -C tools/tillr-watch test -timeout 60s . -run '^TestResolvedElsewhereAfterRunRule$'`, `go -C tools/tillr-item test -timeout 60s ./schema -run '^TestItemTableReader'`, and `go run -C tools/tillr ./cmd/pack-sync-check`). **MEASURED:** completed split parents open no alert, while incomplete split parents and ordinary items still open one. **UNMEASURED:** none for the decided contract. Per owner ruling [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) and [`D-TW-DR1`](./decision-record-files.md#D-TW-DR1), this standalone decision record remains in its own file under `docs/design/tillr-watch/` with zero edits to [`../tillr-watch.md`](../tillr-watch.md).

> **In short.** When a filed request is split into parts after an initial worker run and all of its required unreplaced split parts subsequently reach `landed`, closing the split parent as `resolved-elsewhere` within 24 hours of its prior `run.allocate` triggers false-positive `drain-resolved-elsewhere-after-run` warning episodes ([`D-TW73`](../tillr-watch.md#D-TW73)) that waste triage runs investigating completed splits. Exposing a boolean `item.split_parts_landed` operand on the existing `items` projection and adding `and not item.split_parts_landed` to `drain-resolved-elsewhere-after-run`'s `when.match` skips completed split parents while still alerting on ordinary items resolved elsewhere after dispatch and on split parents closed before all required parts land.

**Why it matters.** A completed split parent is supposed to close as `resolved-elsewhere` once its required split parts land. Firing `drain-resolved-elsewhere-after-run` on that normal completion creates noisy warning episodes that violate owner ruling [`D-TW73`](../tillr-watch.md#D-TW73) ("no rule or alert text calls a firing alarm 'expected'") and dispatch unnecessary triage work.

**The shape.** Add `SplitPartsLanded bool` to `watch.ItemRow` ([`tools/tillr/watch/table_readers.go`](../../../tools/tillr/watch/table_readers.go)), compute it in each `ItemTableReader` from `item_splits` and `items`, expose `"item.split_parts_landed"` through `TillrStoreSource` ([`tools/tillr/watch/tillr_source.go`](../../../tools/tillr/watch/tillr_source.go)), allow it in `checkProjectionOperands` ([`tools/tillr/watch/rule_schema.go`](../../../tools/tillr/watch/rule_schema.go)) and `lintRuleExpr` ([`tools/tillr/watch/lint_rules.go`](../../../tools/tillr/watch/lint_rules.go)), and append `and not item.split_parts_landed` to `when.match` in [`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`](../../../tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml) ([Section 2](#2-projection-operand-and-rule-contract-d-tw-resp1)).

**Cost.** Zero schema migrations, zero new projections, and zero new event kinds: one boolean field on `watch.ItemRow`, one operand in the `items` projection allowlist and evaluator, one clause in `drain-resolved-elsewhere-after-run.toml`, updates to the three `ItemTableReader` implementations, `just pack-sync` mirrors, and unit plus rule tests.

**Start at [Section 2](#2-projection-operand-and-rule-contract-d-tw-resp1)** for the exact `item.split_parts_landed` semantics, code surfaces, and rule contract.

**Needs your ruling:** None. Owner rulings [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1), [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2), [`D-TW2`](../tillr-watch.md#D-TW2), [`D-TW5`](../tillr-watch.md#D-TW5), [`D-TW50`](../tillr-watch.md#D-TW50), and [`D-TW73`](../tillr-watch.md#D-TW73) are settled; [`D-TW-RESP1`](#D-TW-RESP1) is the designer's decision from a filed operator request and may be overturned by the owner.

**Reads with:** [`../tillr-watch.md`](../tillr-watch.md) (watch architecture and expression language), [`./decision-record-files.md`](./decision-record-files.md) (standalone watch decision record rules), and [`./resolved-elsewhere-split-parent-plan.md`](./resolved-elsewhere-split-parent-plan.md) (companion build plan).

---

## 1. Problem, Existing Facts, and Governing Rulings

### 1.1 Facts at the decision baseline and built seam

1. **Rule at the decision baseline (`fe9e33b78abd`):** [`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`](../../../tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml) used `pattern = "predicate_match"`, `group_by = "item_id"`, `reads.events = ["run.allocate", "item.update"]`, `reads.projections = ["items"]`, `window = "24h"`, `keep_on_terminal_item = true`, `after = 'event.kind == "run.allocate"'`, and `match = 'event.kind == "item.update" and event.state == "resolved-elsewhere" and item.state == "resolved-elsewhere"'`. It had no sync-design or completed-split-parent exemption and no `drain.fixer-proved` handling.
2. **Later rule at the built seam:** Before `71edb4b65dc9e17f983845c894fca75ff8d14d37`, intervening changes added a composite item/fixer subject `group_by`, `drain.fixer-proved` to `reads.events`, `clear_when` handling for fixer proof, and sync-design exemptions in `match`. The split-parent build retained those later behaviors and appended `not item.split_parts_landed`; the current predicate therefore is the longer expression recorded in [Section 2.2](#22-shipped-rule-update-toolstillr-watchrulesdrain-resolved-elsewhere-after-runtoml).
3. **Baseline `items` projection operands:** Both `checkProjectionOperands` ([`tools/tillr/watch/rule_schema.go`](../../../tools/tillr/watch/rule_schema.go)) and `lintRuleExpr` ([`tools/tillr/watch/lint_rules.go`](../../../tools/tillr/watch/lint_rules.go)) accepted only `"item.id"`, `"item.state"`, `"item.seat"`, `"item.waiting_on"`, and `"item.kind"` under the `items` projection (plus `item.fixer_proved(...)` under `fixer_checks`). No split-parent completion operand existed at the design baseline; the build added `"item.split_parts_landed"`.
4. **Where `items` projection rows are read:** `tools/tillr/watch` never embeds SQL against `tillr-item`'s tables; instead it reads through `watch.ItemTableReader` ([`tools/tillr/watch/table_readers.go`](../../../tools/tillr/watch/table_readers.go)), implemented in three places:
   - `watchItemTableReader` in [`tools/tillr-watch/store_tables.go`](../../../tools/tillr-watch/store_tables.go),
   - `itemTableReader` in [`tools/tillr-item/schema/watch_reader.go`](../../../tools/tillr-item/schema/watch_reader.go) (which [`tools/tillr-view/watch_tables.go`](../../../tools/tillr-view/watch_tables.go) also registers via `import _ "github.com/mschulkind-oss/tillr-item/schema"`), and
   - `testItemTableReader` in [`tools/tillr/watch/table_readers_test.go`](../../../tools/tillr/watch/table_readers_test.go).
5. **How split parts are stored and derived:** Filed splits live in `item_splits(parent_id, statement)` ([`tools/tillr-item/schema/schema.go`](../../../tools/tillr-item/schema/schema.go)). Each `statement` JSON holds `parts[]` with `label`, `required` (`*bool`), and `replaced_by` (`[]string`). As established by `SplitPartID` ([`tools/tillr-item/item/split.go`](../../../tools/tillr-item/item/split.go)) and `requiredSplitPartIDs` ([`tools/tillr/statepartition/snapshot.go`](../../../tools/tillr/statepartition/snapshot.go)), an active required part is one where `required != nil && *required && len(replaced_by) == 0`, and its deterministic item ID is `"item-part-" + fmt.Sprintf("%x", sha256.Sum256([]byte(parentID + "\x00" + label)))`.
6. **Boolean negation in watch expressions:** In [`tools/tillr/watch/expression.go`](../../../tools/tillr/watch/expression.go), `(*parser).not` evaluates `!truth(arg(v))` where `truth` returns `b` for `bool` and `false` for `nil`. Therefore `not item.split_parts_landed` evaluates to `false` when `item.split_parts_landed` is `true`, and `true` when it is `false` or absent.

### 1.2 Governing owner rulings

- [`R-TW-DR1`](./decision-record-files.md#R-TW-DR1) (`2026-11-25`, `"ok, so save that"`): standalone file under `docs/design/tillr-watch/` with zero edits to [`../tillr-watch.md`](../tillr-watch.md).
- [`R-TW-DR2`](./decision-record-files.md#R-TW-DR2) (`2026-11-16`, `"Explicitly, we NEVER want fallbacks anywhere in this project."`): no heuristic or string-matching fallback on `resolves_via` or `lifecycle_reason`.
- [`D-TW73`](../tillr-watch.md#D-TW73) (`2026-11-22`, `"I never want alerts for expected conditions."`): fix the rule predicate so expected split-parent completion never fires an alert, and never label a firing alert as expected in guidance.

Everything in [`D-TW-RESP1`](#D-TW-RESP1) is **the designer's decision from a filed operator request - not an owner ruling - and the owner may overturn any part of it**.

---

## 2. Projection Operand and Rule Contract ([`D-TW-RESP1`](#D-TW-RESP1))

*Designer's decision (from a filed operator request); the owner may overturn any part of this section.*

### 2.1 `item.split_parts_landed` operand on the `items` projection

1. **Definition (`bool`):** For an item `parentID`, `item.split_parts_landed` is `true` if and only if:
   - the `item_splits` table exists in the store and contains a row for `parent_id = parentID`,
   - decoding `statement` yields at least one active required part (`required != nil && *required && len(replaced_by) == 0`), and
   - every active required part's deterministic item ID (`"item-part-" + sha256(parentID + "\x00" + label)` hex) exists in `items` with `state == "landed"`.

   In all other cases - non-split items, stores without an `item_splits` table, split parents with zero active required parts, or split parents where any active required part is missing or in a state other than `"landed"` - `item.split_parts_landed` is `false`. Optional parts (`required == false`) and superseded parts (`len(replaced_by) > 0`) do not block `item.split_parts_landed` from being `true`.

2. **Watch core surfaces (`tools/tillr/watch/`):**
   - `watch.ItemRow` ([`tools/tillr/watch/table_readers.go`](../../../tools/tillr/watch/table_readers.go)): add `SplitPartsLanded bool`.
   - `itemFacts`, `loadAllItems`, `(*storeFacts).item`, `(*TillrStoreSource).Project`, and `(tillrRuleFacts).forObservation` ([`tools/tillr/watch/tillr_source.go`](../../../tools/tillr/watch/tillr_source.go)): carry `splitPartsLanded bool` from `ItemRow.SplitPartsLanded`, populate `entry["item.split_parts_landed"] = f.value.splitPartsLanded` in `(*TillrStoreSource).Project`, and return `item.splitPartsLanded` for `"item.split_parts_landed"` in `forObservation`.
   - `checkProjectionOperands` ([`tools/tillr/watch/rule_schema.go`](../../../tools/tillr/watch/rule_schema.go)): register `"item.split_parts_landed"` alongside `"item.id"`, `"item.state"`, `"item.seat"`, `"item.waiting_on"`, and `"item.kind"` (requiring `reads.projections` to include `"items"` and a non-global `group_by`).
   - `lintRuleExpr` ([`tools/tillr/watch/lint_rules.go`](../../../tools/tillr/watch/lint_rules.go)): register `"item.split_parts_landed"` alongside `"item.id"`, `"item.state"`, `"item.seat"`, `"item.waiting_on"`, and `"item.kind"`.

3. **`ItemTableReader` implementations:**
   - Update `GetItem`, `GetItems`, and `ListAllItems` in `watchItemTableReader` ([`tools/tillr-watch/store_tables.go`](../../../tools/tillr-watch/store_tables.go)), `itemTableReader` ([`tools/tillr-item/schema/watch_reader.go`](../../../tools/tillr-item/schema/watch_reader.go)), and `testItemTableReader` ([`tools/tillr/watch/table_readers_test.go`](../../../tools/tillr/watch/table_readers_test.go)) to populate `ItemRow.SplitPartsLanded` according to the definition above, treating a missing `item_splits` table as `false` without error.

### 2.2 Shipped rule update (`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`)

Update `when.match` to:

```toml
match = 'event.kind == "item.update" and event.state == "resolved-elsewhere" and item.state == "resolved-elsewhere" and not item.split_parts_landed and not (item.intake_source == "sync-design" and ((event.lifecycle_by == "tillr-item/sync" and event.resolves_via matches "^doc:") or (event.lifecycle_by == "drain" and event.resolves_via matches "^commit:")))'
```

Keep `id`, `scope`, `severity`, `[rule.reads]`, `when.group_by`, `when.pattern`, `when.after`, `when.window`, `when.keep_on_terminal_item`, `[rule.guidance]` (compliant with [`D-TW73`](../tillr-watch.md#D-TW73)), and `[rule.delivery]` unchanged.

### 2.3 Required tests and pack mirror

1. **Watch projection and lint tests (`tools/tillr/watch/projections_eval_test.go`):** Verify `item.split_parts_landed` passes schema/lint validation, evaluates `true` when all active required split parts are `landed` (including when replaced or optional parts exist), evaluates `false` when any active required part is not `landed` or when `item_splits` is absent, and is exposed in `(*TillrStoreSource).Project`.
2. **Shipped rule tests (`tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go`):** Extend `TestResolvedElsewhereAfterRunRule` to verify:
   - a completed split parent (all active required parts `landed`) moved to `resolved-elsewhere` within 24h of `run.allocate` opens `0` alerts;
   - an incomplete split parent (at least one active required part not `landed`) moved to `resolved-elsewhere` within 24h of `run.allocate` still opens `1` warning alert;
   - an ordinary non-split item moved to `resolved-elsewhere` within 24h of `run.allocate` still opens `1` warning alert.
3. **Pack mirror:** Run `just pack-sync` and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

---

## 3. Rejected Alternatives

1. **Matching `event.resolves_via` or `event.lifecycle_reason` strings in `when.match`:** Rejected because free-form strings or pointer prefixes are weaker than the authoritative `item_splits` + `items` store state and could misclassify an incomplete split parent or an ordinary item whose reason mentions a split ([`R-TW-DR2`](./decision-record-files.md#R-TW-DR2)).
2. **Adding a separate `item_splits` projection name to `reads.projections`:** Rejected because the requested behavior is a single boolean property of the subject item already read via the `items` projection; adding a second projection would expand rule boilerplate without benefit.
3. **Suppressing all split parents regardless of whether their parts landed:** Rejected because closing a split parent as `resolved-elsewhere` after a worker ran when its required parts did *not* land is genuinely unexpected and should still alert.

---

## 4. Decision Ledger

| ID | Decision | Date / Authority | Sections | Built? |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-TW-RESP1"></a>**[`D-TW-RESP1`](#D-TW-RESP1)** | **Designer's decision (from a filed operator request); the owner may overturn this.** Expose boolean `item.split_parts_landed` on the `items` watch projection via `watch.ItemRow.SplitPartsLanded` (`tools/tillr/watch/table_readers.go`), `TillrStoreSource` (`tools/tillr/watch/tillr_source.go`), `checkProjectionOperands` (`tools/tillr/watch/rule_schema.go`), `lintRuleExpr` (`tools/tillr/watch/lint_rules.go`), and the three `ItemTableReader` implementations (`watchItemTableReader`, `itemTableReader`, `testItemTableReader`), returning `true` iff `item_splits` has a row for the item with at least one active required part (`required == true` and empty `replaced_by`) and every active required part's `items.state == "landed"`; update `tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml` `when.match` to include `and not item.split_parts_landed` while keeping `reads`, `window`, `keep_on_terminal_item`, and [`D-TW73`](../tillr-watch.md#D-TW73)-compliant guidance unchanged. **Rejected:** string matching on `resolves_via`/`lifecycle_reason`, a separate `item_splits` projection, and exempting incomplete split parents. | 2026-12-09, designer, from a filed operator request | [Section 1](#1-problem-existing-facts-and-governing-rulings), [Section 2](#2-projection-operand-and-rule-contract-d-tw-resp1), [Section 3](#3-rejected-alternatives) | Yes (`71edb4b65dc9e17f983845c894fca75ff8d14d37`) |
