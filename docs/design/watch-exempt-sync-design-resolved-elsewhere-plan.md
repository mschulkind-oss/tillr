---
title: "Exempt sync-design parents resolved by their own child slices from drain-resolved-elsewhere-after-run (TILLR-10) — implementation plan"
status: accepted
stage: BUILT
stage-since: 2026-12-10
updated: 2026-12-10
planning-actions: none
depends-on:
  - watch-exempt-sync-design-resolved-elsewhere.md
summary: "Surveyed at commit ea3ece0250c2 and built on main in 9bf4e592: single-commit build slice (resd1) projecting item.intake_source in tools/tillr/watch and tools/tillr-item/schema, narrowing drain-resolved-elsewhere-after-run.toml, adding targeted tests, and syncing yolo-packs/tillr."
---

# Exempt `sync-design` parents resolved by their own child slices from `drain-resolved-elsewhere-after-run` (TILLR-10) — implementation plan

**Design:** [`watch-exempt-sync-design-resolved-elsewhere.md`](./watch-exempt-sync-design-resolved-elsewhere.md)
**Tree surveyed at:** `ea3ece0250c2` (2026-12-09)

Decisions [`D-RESD1`](./watch-exempt-sync-design-resolved-elsewhere.md#D-RESD1)–[`D-RESD3`](./watch-exempt-sync-design-resolved-elsewhere.md#D-RESD3) are designer's decisions (synthesized from the filed request for Flapboard `TILLR-10`), which the owner may overturn. Task `resd1` landed on `main` in `9bf4e592` (verified against `285e61c74d09`, 2026-12-10).

## Ground truth on HEAD (`ea3ece0250c2`)

- **`tools/tillr/watch/table_readers.go`** defines `ItemRow` (`ItemID`, `State`, `Seat`, `WaitingOn`, `Kind`, `UpdatedAt`, `EventSeq`) and `ItemTableReader`.
- **`tools/tillr-item/schema/watch_reader.go`** implements `ItemTableReader` (`GetItem`, `GetItems`, `ListAllItems`) using `hasItemCol(rd, col)` for optional columns on `items`.
- **`tools/tillr/watch/table_readers_test.go`** defines `testItemTableReader` mirroring `ItemTableReader` for unit tests in `tools/tillr/watch`, using `testHasItemCol(rd, col)` for optional columns.
- **`tools/tillr/watch/tillr_source.go`** maps `ItemRow` into `itemFacts` in `loadAllItems` and `storeFacts.item`, exports `items` entries in `TillrStoreSource.Project`, and resolves `item.*` operands in `tillrRuleFacts.forObservation`.
- **`tools/tillr/watch/rule_schema.go`** and **`tools/tillr/watch/lint_rules.go`** both check the closed `item.*` operand allowlist (`"item.id"`, `"item.state"`, `"item.seat"`, `"item.waiting_on"`, `"item.kind"`).
- **`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`** defines `drain-resolved-elsewhere-after-run` with `match = 'event.kind == "item.update" and event.state == "resolved-elsewhere" and item.state == "resolved-elsewhere"'`.
- **`tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go`**, **`tools/tillr/watch/projections_eval_test.go`**, and **`tools/tillr-item/schema/watch_reader_test.go`** hold the rule, projection, and schema-reader tests.

## Map and traps

- **Both schema and lint allowlists:** `"item.intake_source"` must be added to both `tools/tillr/watch/rule_schema.go` and `tools/tillr/watch/lint_rules.go`; updating only one breaks either rule loading or `tillr watch lint`.
- **Optional column guard:** `tools/tillr-item/schema/watch_reader.go` must guard `intake_source` reads with `hasItemCol(rd, "intake_source")`, and `tools/tillr/watch/table_readers_test.go` must guard them with `testHasItemCol(rd, "intake_source")`, so minimal test schemas that create `items` without `intake_source` continue to pass.
- **Source neutrality:** `tools/tillr/watch` must not import `tillr-item` or `tillr-drain`; keep `TestSourceNeutralCoreFilesHaveZeroTillrImports` passing.
- **Formatting and pack mirror:** Because files under `tools/tillr/`, `tools/tillr-item/`, and `tools/tillr-watch/` change, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

## Tasks

### Task resd1: Project `item.intake_source` and exempt `sync-design` doc-stage completions in `drain-resolved-elsewhere-after-run`

Add `IntakeSource sql.NullString` to `watch.ItemRow` ([`tools/tillr/watch/table_readers.go`](../../tools/tillr/watch/table_readers.go)), populate it in [`tools/tillr-item/schema/watch_reader.go`](../../tools/tillr-item/schema/watch_reader.go) (with `hasItemCol(rd, "intake_source")`) and [`tools/tillr/watch/table_readers_test.go`](../../tools/tillr/watch/table_readers_test.go) (with `testHasItemCol(rd, "intake_source")`), project `item.intake_source` in [`tools/tillr/watch/tillr_source.go`](../../tools/tillr/watch/tillr_source.go) (`itemFacts`, `loadAllItems`, `storeFacts.item`, `TillrStoreSource.Project`, and `tillrRuleFacts.forObservation`), allow `item.intake_source` in [`tools/tillr/watch/rule_schema.go`](../../tools/tillr/watch/rule_schema.go) and [`tools/tillr/watch/lint_rules.go`](../../tools/tillr/watch/lint_rules.go), and update [`tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml`](../../tools/tillr-watch/rules/drain-resolved-elsewhere-after-run.toml) per [Section 2](./watch-exempt-sync-design-resolved-elsewhere.md#2-projection-and-rule-contract) ([`D-RESD1`](./watch-exempt-sync-design-resolved-elsewhere.md#D-RESD1)–[`D-RESD3`](./watch-exempt-sync-design-resolved-elsewhere.md#D-RESD3)). Add tests in [`tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go`](../../tools/tillr-watch/resolved_elsewhere_after_run_rule_test.go), [`tools/tillr/watch/projections_eval_test.go`](../../tools/tillr/watch/projections_eval_test.go), and [`tools/tillr-item/schema/watch_reader_test.go`](../../tools/tillr-item/schema/watch_reader_test.go). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./watch -run 'Test.*Projection|TestSourceNeutralCoreFilesHaveZeroTillrImports|Test.*Lint' && go -C tools/tillr-item test -timeout 60s ./schema -run 'Test.*WatchReader|Test.*ItemTableReader' && go -C tools/tillr-watch test -timeout 60s . -run 'TestResolvedElsewhereAfterRunRule' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `watch.ItemRow` and `ItemTableReader` expose `IntakeSource` guarded by `hasItemCol(rd, "intake_source")` (and `testHasItemCol(rd, "intake_source")` in `table_readers_test.go`), `tools/tillr/watch` projects `item.intake_source` (including in `TillrStoreSource.Project`) and accepts it in both `rule_schema.go` and `lint_rules.go`, and `TestSourceNeutralCoreFilesHaveZeroTillrImports` plus `tools/tillr/watch` and `tools/tillr-item/schema` projection/reader tests pass (including older stores lacking `intake_source`).
  - **c2:** `drain-resolved-elsewhere-after-run.toml` stays quiet when a `sync-design` parent item (`item.intake_source == "sync-design"`) with a prior `run.allocate` is moved to `resolved-elsewhere` by `tillr-item/sync` with `resolves_via` starting with `doc:`.
  - **c3:** `drain-resolved-elsewhere-after-run.toml` still alerts on genuine wasted-run `resolved-elsewhere` transitions (including non-`sync-design` items resolved with `commit:...` or `doc:...`, and `sync-design` items resolved by a non-sync actor or with `commit:...`), `TestResolvedElsewhereAfterRunRule` (including `tillr watch lint`) passes, and `just format` plus `go run -C tools/tillr ./cmd/pack-sync-check` pass.
