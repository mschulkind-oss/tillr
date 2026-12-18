---
title: "Exempt sync-design parents resolved by their own child slices from drain-resolved-elsewhere-after-run (TILLR-10)"
status: accepted
stage: CURRENT
updated: 2026-12-10
tags:
  - tillr
  - watch
  - alerting
  - sync-design
  - design
summary: "Exposes item.intake_source through the source-neutral items projection in tools/tillr/watch and updates drain-resolved-elsewhere-after-run to exempt normal tillr-item/sync doc-stage completions of sync-design parent items while preserving genuine wasted-run alerts. Built on main in 9bf4e592."
depends-on:
  - ../design/tillr-watch.md
  - ../design/tillr-queue-mirrors-designs.md
  - ../design/tillr-intake-paths.md
vantage:
  status-chip: true
---

# Exempt `sync-design` parents resolved by their own child slices from `drain-resolved-elsewhere-after-run` (TILLR-10)

> **Delivered copy.** This is `docs/reference/watch-exempt-sync-design-resolved-elsewhere.md` from this repository at commit `e244d681d4` (2026-12-17), copied into the tillr pack by `just pack-docs`. The [source](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/watch-exempt-sync-design-resolved-elsewhere.md) is authoritative and may be newer. Links to documents that were not delivered point at the repository, and the queue item directives in this copy are inert.

**Status:** 2026-12-10. Built on `main` (`9bf4e592`). Mechanism decisions [`D-RESD1`](#D-RESD1) through [`D-RESD3`](#D-RESD3) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed request for Flapboard `TILLR-10` and existing `tillr/watch` and `tillr-item` seams), not owner rulings; the owner may overturn any of them. The single implementation task `resd1` in [`watch-exempt-sync-design-resolved-elsewhere-plan.md``watch-exempt-sync-design-resolved-elsewhere-plan.md` landed in `9bf4e592`.

> **In short.** Expose the existing `items.intake_source` column as `item.intake_source` in the `items` watch projection (`tools/tillr/watch` + `tools/tillr-item/schema`) and exempt `sync-design` parent items whose `resolved-elsewhere` transition is performed by `tillr-item/sync` with a `doc:` pointer from `drain-resolved-elsewhere-after-run`, while continuing to alert on genuine wasted-run `resolved-elsewhere` transitions.

**Why it matters.** Under [roadmap-mirrored designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md), a `sync-design` parent item (`item-design-<slug>`) runs `design` and `plan` turns (`run.allocate`) to advance its design document to `DECIDED` and write its companion plan, then waits while child `sync-plan` slices build the work. When the final child slice stamps the design document `stage: BUILT` (or `DONE`), `tillr-item sync` normally finishes the parent item as `resolved-elsewhere` (`--resolves-via doc:<path>`, `--by tillr-item/sync`). Because `drain-resolved-elsewhere-after-run` currently matches any `run.allocate` followed within 24 hours by `item.update` (`state == "resolved-elsewhere"`), every fast design-to-build completion triggers a false-positive warning and auto-filed triage item even though zero work was wasted.

**The shape.** Add `IntakeSource sql.NullString` to `watch.ItemRow` ([`tools/tillr/watch/table_readers.go`](../../tillr/watch/table_readers.go)), populate it with a `hasItemCol(rd, "intake_source")` guard in [`tools/tillr-item/schema/watch_reader.go`](../../tillr-item/schema/watch_reader.go), project `item.intake_source` in [`tools/tillr/watch/tillr_source.go`](../../tillr/watch/tillr_source.go), allow `item.intake_source` in [`tools/tillr/watch/rule_schema.go`](../../tillr/watch/rule_schema.go) and [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go), and narrow the `match` predicate in [`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`](../../tillr-watch/rules/drain-resolved-elsewhere-after-run.toml) to exclude `item.intake_source == "sync-design" and event.lifecycle_by == "tillr-item/sync" and event.resolves_via matches "^doc:"`.

**Cost.** Zero new SQLite tables or columns, zero new watch projections or event kinds, and zero new imports in `tools/tillr/watch` (preserving source neutrality).

**Start at [Section 2](#2-projection-and-rule-contract)** — the exact projection seam, rule predicate, and edge cases.

**Needs your ruling:** None. The filed request (`TILLR-10`) defines the false-positive defect and expected exemption, and the projection and predicate choices follow existing `tillr/watch` and `tillr-item` conventions under the [open-question gate](https://github.com/mschulkind-oss/tillr/blob/main/docs/reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-RESD1`](#D-RESD1)–[`D-RESD3`](#D-RESD3) remain open to owner review and overturn.

**Reads with:** [Companion build plan`watch-exempt-sync-design-resolved-elsewhere-plan.md` (`resd1` implementation slice), [the tillr-watch design](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch.md), [roadmap-mirrored designs](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-queue-mirrors-designs.md), and [intake paths](../design/tillr-intake-paths.md) (`intake_source` door column).

---

## 1. Context on HEAD

Verified on `ea3ece0250c2` on 2026-12-09:

1. **Current rule predicate.** [`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`](../../tillr-watch/rules/drain-resolved-elsewhere-after-run.toml) reads `events = ["run.allocate", "item.update"]` and `projections = ["items"]`, matching `after = 'event.kind == "run.allocate"'` and `match = 'event.kind == "item.update" and event.state == "resolved-elsewhere" and item.state == "resolved-elsewhere"'` over a `24h` window with `keep_on_terminal_item = true`.
2. **How `tillr-item sync` finishes `sync-design` parents.** In [`tools/tillr-item/item/sync_design.go`](../../tillr-item/item/sync_design.go), whenever a mirrored design document reaches `vantage.StageRoleBuilt` or `vantage.StageRoleDone`, `tillr-item sync` transitions the unfinished `sync-design` item (`item-design-*` or `item-graduate-*`, both stamped `intake_source = "sync-design"`) via `SetStateWithReceipt` with `toState: "resolved-elsewhere"`, `ResolvesVia: "doc:" + target`, `By: "tillr-item/sync"`, and `Reason: "design stage reached " + role`. `recordLifecycle` in [`tools/tillr-item/item/lifecycle.go`](../../tillr-item/item/lifecycle.go) emits `item.update` carrying `state`, `resolves_via`, `lifecycle_by`, and `lifecycle_reason`.
3. **Current `items` projection seam.** [`tools/tillr/watch/table_readers.go`](../../tillr/watch/table_readers.go) defines `ItemRow` with `ItemID`, `State`, `Seat`, `WaitingOn`, `Kind`, `UpdatedAt`, and `EventSeq` (no `IntakeSource`). [`tools/tillr-item/schema/watch_reader.go`](../../tillr-item/schema/watch_reader.go) implements `ItemTableReader` against `items` using `hasItemCol(rd, col)` guards for optional columns. [`tools/tillr/watch/tillr_source.go`](../../tillr/watch/tillr_source.go) projects `item.id`, `item.state`, `item.seat`, `item.waiting_on`, and `item.kind`, and both [`tools/tillr/watch/rule_schema.go`](../../tillr/watch/rule_schema.go) and [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go) enforce that exact allowlist.
4. **Expression semantics for missing columns.** In [`tools/tillr/watch/expression.go`](../../tillr/watch/expression.go), `compare("==", nil, "sync-design")` evaluates to `false`, so `not (item.intake_source == "sync-design" and ...)` evaluates to `true` on older or minimal stores where `intake_source` is absent or `NULL`.

---

## 2. Projection and rule contract

### 2.1 Project `item.intake_source` through `ItemTableReader` (`D-RESD1`)

- Extend `watch.ItemRow` ([`tools/tillr/watch/table_readers.go`](../../tillr/watch/table_readers.go)) with `IntakeSource sql.NullString`.
- Update `GetItem`, `GetItems`, and `ListAllItems` in [`tools/tillr-item/schema/watch_reader.go`](../../tillr-item/schema/watch_reader.go) (guarded with `hasItemCol(rd, "intake_source")`) and the test double `testItemTableReader` in [`tools/tillr/watch/table_readers_test.go`](../../tillr/watch/table_readers_test.go) (guarded with `testHasItemCol(rd, "intake_source")`) to read `intake_source` when the column exists, leaving `IntakeSource` invalid (`NULL`) on older stores that predate the column.
- Extend `itemFacts`, `loadAllItems`, `storeFacts.item`, `TillrStoreSource.Project`, and `tillrRuleFacts.forObservation` in [`tools/tillr/watch/tillr_source.go`](../../tillr/watch/tillr_source.go) to carry and expose `item.intake_source` whenever `intakeSource.Valid` is true.
- Add `"item.intake_source"` to the `item.*` allowlist in both [`tools/tillr/watch/rule_schema.go`](../../tillr/watch/rule_schema.go) and [`tools/tillr/watch/lint_rules.go`](../../tillr/watch/lint_rules.go) (requiring `reads.projections` to include `"items"` and a non-global `group_by`).
- **Rejected alternatives:**
  - *Matching `event.intake_source == "sync-design"` alone:* `intake_source` is `omitempty` on `itemPayload` and omitted from hand-crafted or legacy `item.update` events, whereas `items.intake_source` is the immutable door column on `items`.
  - *Prefix-matching `item.id matches "^item-design-"` without `item.intake_source`:* relies on ID naming convention instead of the canonical door column and misses `item-graduate-*` items whose `intake_source` is also `"sync-design"`.

### 2.2 Exempt normal `sync-design` doc-stage completion in `drain-resolved-elsewhere-after-run` (`D-RESD2`)

- Update `match` in [`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`](../../tillr-watch/rules/drain-resolved-elsewhere-after-run.toml) to:

```toml
match = 'event.kind == "item.update" and event.state == "resolved-elsewhere" and item.state == "resolved-elsewhere" and not (item.intake_source == "sync-design" and event.lifecycle_by == "tillr-item/sync" and event.resolves_via matches "^doc:")'
```

- Keep `reads.events = ["run.allocate", "item.update"]`, `reads.projections = ["items"]`, `after = 'event.kind == "run.allocate"'`, `window = "24h"`, and `keep_on_terminal_item = true` unchanged.
- Update the top-of-file comment in `drain-resolved-elsewhere-after-run.toml` to document the `sync-design` doc-stage completion exemption alongside the original incident note.
- **What stays exempted vs. what still alerts:**
  - **Exempted (quiet):** A `sync-design` item (`item.intake_source == "sync-design"`) resolved as `resolved-elsewhere` by `tillr-item/sync` with `resolves_via` starting with `doc:` (for example when its final child `sync-plan` slice stamps the parent's `design_doc` `BUILT` or `DONE`).
  - **Still alerts:** Any non-`sync-design` item (`request`, `sync-plan`, `generated`, `split`, or `NULL`/`""` on minimal stores) resolved as `resolved-elsewhere` after a `run.allocate`, even if `resolves_via` starts with `doc:`.
  - **Still alerts:** A `sync-design` item resolved as `resolved-elsewhere` by another actor (such as `tillr-drain` or `operator`) or via a non-doc pointer (such as `commit:<sha>`).
- **Rejected alternative:** Adding cross-item SQL joins to `ItemTableReader` to inspect child `sync-plan` rows, or trying to resolve `doc:<path>` pointers via Git commit timestamps. A `doc:<path>` pointer carries no commit SHA, and a child-row SQL join would fail after a cold `.tillr/state.db` rebuild when historical child rows no longer exist. (For `commit:<sha>` pointers on `charter:git-landing`, pre-transaction Git commit-timestamp comparison is governed separately by [`D-TW-RECT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/resolved-elsewhere-commit-timestamp.md#D-TW-RECT1) and composes orthogonally with this exemption.)

### 2.3 Verification coverage (`D-RESD3`)

- Update [`tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go`](../../tillr-watch/resolved_elsewhere_after_run_rule_test.go) to cover:
  1. An exempted `sync-design` parent (`intake_source = "sync-design"`) with a prior `run.allocate` resolved by `tillr-item/sync` with `resolves_via = "doc:docs/design/..."` staying quiet.
  2. A genuine wasted-run `resolved-elsewhere` alert on a non-`sync-design` item (`intake_source = "request"` and/or `""`) after `run.allocate` still opening, staying open, and clearing on reopen.
  3. A `sync-design` item resolved after `run.allocate` by `tillr-drain` (or with `resolves_via = "commit:..."`) still alerting, and a non-`sync-design` item resolved with `doc:...` still alerting.
  4. `tillr watch lint` passing across all rules and backend policies.
- Add projection and schema-reader tests in [`tools/tillr/watch/projections_eval_test.go`](../../tillr/watch/projections_eval_test.go) and [`tools/tillr-item/schema/watch_reader_test.go`](../../tillr-item/schema/watch_reader_test.go) verifying `item.intake_source` projection, rule schema/lint acceptance, and graceful `NULL` behavior when the `intake_source` column is absent.

---

## 3. State ownership, invariants, and pack mirror

- **Source neutrality:** `tools/tillr/watch` reads `IntakeSource` exclusively through `watch.ItemTableReader` registered by `tools/tillr-item/schema`, keeping `TestSourceNeutralCoreFilesHaveZeroTillrImports` green.
- **Backward compatibility:** Older stores lacking `items.intake_source` return an invalid `sql.NullString`, so `item.intake_source == "sync-design"` evaluates to `false` and existing alert behavior is preserved without a store migration.
- **Pack mirror and formatting:** Because the implementation touches `tools/tillr/`, `tools/tillr-item/`, and `tools/tillr-watch/`, the build commit runs `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](https://github.com/mschulkind-oss/tillr/blob/main/yolo-packs/tillr) mirror in the same commit.

---

## 4. Decision Ledger

All entries below are **designer's decisions** (2026-12-09, synthesized from the filed request for Flapboard `TILLR-10`), not owner rulings; the owner may overturn any entry.

| ID | Decision | Provenance | Basis | Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-RESD1"></a>`D-RESD1` | **Expose `item.intake_source` on the `items` watch projection via `watch.ItemRow` and `ItemTableReader` (guarded by `hasItemCol(rd, "intake_source")`), and allow it in `rule_schema.go` and `lint_rules.go`.** | Designer (from filed request / `TILLR-10`), 2026-12-09 | Gives watch rules durable, source-neutral access to the canonical `items.intake_source` door column with zero schema migration and backward-compatible `NULL` handling on older stores. | Matching `event.intake_source` alone (omitted on legacy/minimal events) or prefix-matching `item.id matches "^item-design-"` (brittle and misses `item-graduate-*`). |
| <a id="D-RESD2"></a>`D-RESD2` | **Exempt `item.intake_source == "sync-design" and event.lifecycle_by == "tillr-item/sync" and event.resolves_via matches "^doc:"` from `drain-resolved-elsewhere-after-run.toml`.** | Designer (from filed request / `TILLR-10`), 2026-12-09 | Matches the exact transition `sync_design.go` writes when a design doc reaches `BUILT`/`DONE` via its child slices while preserving alerts on all non-`sync-design` items and non-sync/commit resolutions. | Cross-item SQL joins for child `sync-plan` rows or resolving `doc:` pointers via Git commits (`doc:` pointers carry no SHA, and child-row joins fail after cold store rebuilds; `commit:<sha>` timestamp comparison is settled separately in [`D-TW-RECT1`](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/tillr-watch/resolved-elsewhere-commit-timestamp.md#D-TW-RECT1)). |
| <a id="D-RESD3"></a>`D-RESD3` | **Verify with targeted tests in `tools/tillr-watch`, `tools/tillr/watch`, and `tools/tillr-item/schema` covering exempted `sync-design` completion, genuine wasted-run alerts, `sync-design` non-sync/commit alerts, and `item.intake_source` projection.** | Designer (from filed request / `TILLR-10`), 2026-12-09 | Locks down both sides of the exemption boundary and confirms `tillr watch lint` and source-neutrality checks pass together. | Testing only the quiet `sync-design` case without testing genuine wasted-run and boundary cases. |
