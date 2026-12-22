---
title: "Build plan: Exempt completed split parents from drain-resolved-elsewhere-after-run"
author: "Agent"
date: 2026-12-09
updated: 2026-12-22
status: accepted
stage: BUILT
stage-since: 2026-12-22
planning-actions: none
tags: [tillr, watch, drain, splits, plan]
summary: "Companion build plan for resolved-elsewhere-split-parent.md: expose item.split_parts_landed on the items watch projection, update drain-resolved-elsewhere-after-run.toml, sync pack mirrors, and add projection and rule tests."
depends-on:
  - ../tillr-watch.md
  - ../tillr-watch.md#D-TW73
  - ./resolved-elsewhere-split-parent.md
  - ./resolved-elsewhere-split-parent.md#D-TW-RESP1
vantage:
  status-chip: true
---

# Build plan: Exempt completed split parents from `drain-resolved-elsewhere-after-run`

Companion build plan for [Exempt completed split parents from `drain-resolved-elsewhere-after-run`](./resolved-elsewhere-split-parent.md) ([`D-TW-RESP1`](./resolved-elsewhere-split-parent.md#D-TW-RESP1)). Every task boundary, verification command, and criterion here is a designer decision (from a filed operator request), not an owner ruling, and the owner may overturn any of them.

**Status:** All tasks are built by `71edb4b65dc9e17f983845c894fca75ff8d14d37` and verified at `3537bed9b836829a43a22f16795490721fc858ee` on 2026-12-22. This plan and its parent design are `stage: BUILT`; the targeted projection, shipped-rule, item-reader, and pack-sync commands recorded in the parent design all passed. No planning actions or build tasks remain.

---

## Tasks

### Task t1: Expose `item.split_parts_landed` and exempt completed split parents in `drain-resolved-elsewhere-after-run`

Implement [`D-TW-RESP1`](./resolved-elsewhere-split-parent.md#D-TW-RESP1) ([Section 2](./resolved-elsewhere-split-parent.md#2-projection-operand-and-rule-contract-d-tw-resp1)) in one build delivery across `tools/tillr/watch/`, `tools/tillr-watch/`, and `tools/tillr-item/schema/`:

- Add `SplitPartsLanded bool` to `watch.ItemRow` ([`tools/tillr/watch/table_readers.go`](../../../tools/tillr/watch/table_readers.go)), thread it through `itemFacts`, `loadAllItems`, `(*storeFacts).item`, `(*TillrStoreSource).Project`, and `(tillrRuleFacts).forObservation` ([`tools/tillr/watch/tillr_source.go`](../../../tools/tillr/watch/tillr_source.go)), and allow `"item.split_parts_landed"` in `checkProjectionOperands` ([`tools/tillr/watch/rule_schema.go`](../../../tools/tillr/watch/rule_schema.go)) and `lintRuleExpr` ([`tools/tillr/watch/lint_rules.go`](../../../tools/tillr/watch/lint_rules.go)).
- Populate `SplitPartsLanded` in `GetItem`, `GetItems`, and `ListAllItems` across `watchItemTableReader` ([`tools/tillr-watch/store_tables.go`](../../../tools/tillr-watch/store_tables.go)), `itemTableReader` ([`tools/tillr-item/schema/watch_reader.go`](../../../tools/tillr-item/schema/watch_reader.go)), and `testItemTableReader` ([`tools/tillr/watch/table_readers_test.go`](../../../tools/tillr/watch/table_readers_test.go)), returning `false` without error when `item_splits` is absent.
- Update `when.match` in [`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`](../../../tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml) to include `and not item.split_parts_landed`, keeping `reads`, `window`, `keep_on_terminal_item`, delivery, and [`D-TW73`](../tillr-watch.md#D-TW73)-compliant guidance intact.
- Add tests in [`tools/tillr/watch/projections_eval_test.go`](../../../tools/tillr/watch/projections_eval_test.go) and [`tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go`](../../../tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go), run `just format`, and run `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./watch -run 'Test.*Projection|TestLint' && go -C tools/tillr-watch test -timeout 60s . -run '^TestResolvedElsewhereAfterRunRule$' && go -C tools/tillr-item test -timeout 60s ./schema -run '^TestItemTableReader' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `item.split_parts_landed` is exposed as a boolean operand on the `items` projection (`checkProjectionOperands`, `lintRuleExpr`, `TillrStoreSource`, and all three `ItemTableReader` implementations), returning `true` iff `item_splits` has a row for the item with at least one active required part (`required == true`, empty `replaced_by`) and all active required parts have `items.state == "landed"`, and `false` otherwise (including when `item_splits` is absent).
  - **c2:** `tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml` updates `when.match` to include `and not item.split_parts_landed` without altering `reads`, `window`, `keep_on_terminal_item`, or [`D-TW73`](../tillr-watch.md#D-TW73)-compliant guidance, and `tillr watch lint` passes.
  - **c3:** Tests in `tools/tillr/watch/projections_eval_test.go` and `tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go` cover completed split parents (0 alerts), incomplete split parents (1 alert), and ordinary non-split items (1 alert), and `just pack-sync` matches the pack mirror.
