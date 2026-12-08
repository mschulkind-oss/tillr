---
title: "Add --outcome no-change to tillr watch settle (TILLR-13) — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-08
planning-actions: none
depends-on:
  - tillr-watch-settle-no-change.md
summary: "Surveyed at commit 4b411e361b62: single-commit build slice (wsnc1) implementing --outcome no-change across tools/tillr/watch and tools/tillr-watch with unit and CLI tests and pack-sync mirror, with zero open-question waits."
---

# Add `--outcome no-change` to `tillr watch settle` (TILLR-13) — implementation plan

**Design:** [`tillr-watch-settle-no-change.md`](./tillr-watch-settle-no-change.md)
**Tree surveyed at:** `4b411e361b62` (2026-12-08)

The policy amendment to [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1) ([`D-TW64`](./tillr-watch.md#D-TW64)) comes from Flapboard `TILLR-13` (owner ruling 2026-12-07, as recorded in the filed request). Mechanism decisions [`D-WSNC1`](./tillr-watch-settle-no-change.md#D-WSNC1)–[`D-WSNC5`](./tillr-watch-settle-no-change.md#D-WSNC5) are designer's decisions, which the owner may overturn. Task `wsnc1` waits on zero open questions.

## Ground truth on HEAD (`4b411e361b62`)

- **`tools/tillr/watch/lifecycle.go`** defines `OutcomeExternalFix = "external-fix"`, `validateSettleOptions`, `validateExternalSettleOptions`, `checkSettleConflict`, `validateSettleItem`, `validateStoreSettleItem`, `validateInvestigationFields`, `NeedsSettleMigration`, `readEpisodeAction`, and `Evaluator.Settle` (in-memory and SQLite paths).
- **`tools/tillr/watch/episode_machine.go`** checks `in.Outcome` in `CanSettleEpisode` against `"fix-rule"`, `"fix-fault"`, and `OutcomeExternalFix`.
- **`tools/tillr/watch/source.go`** implements `memoryState.settle` (currently always writing `"item_id": opts.ItemID` in the settled event body) and `memoryState.readEpisodeActionLocked`.
- **`tools/tillr/watch/status.go`** currently populates `alert.Outcome` and `alert.SettledBy` only for `OutcomeExternalFix` in `ReadStatusWithOptions`.
- **`tools/tillr-watch/lifecycle.go`**, **`tools/tillr-watch/main.go`**, and **`tools/tillr-watch/status.go`** parse `settle` flags, hold the `help` text, format `settled (<outcome> -> <target>)`, and render status lines.
- **Test files:** [`tools/tillr/watch/settlement_test.go`](../../tools/tillr/watch/settlement_test.go), [`tools/tillr-watch/settlement_test.go`](../../tools/tillr-watch/settlement_test.go), and [`tools/tillr-watch/lifecycle_test.go`](../../tools/tillr-watch/lifecycle_test.go) exist and cover `fix-rule`, `fix-fault`, and `external-fix`.

## Map and traps

- **Both paths and idempotency:** Keep SQLite (`Evaluator.Settle`) and in-memory (`memoryState.settle`) behavior aligned: omit `item_id` from `watch.alert.settled` for `OutcomeNoChange`, write no `alert_item_links` row, and read `investigation_cause`/`investigation_evidence` into `episodeAction` so `checkSettleConflict` compares them on repeated `no-change` calls.
- **Source neutrality:** `tools/tillr/watch` must not import `tillr-item` or `tillr-drain` ([`D-AW10`](../reference/tillr-watch-alert-workflow.md#D-AW10)).
- **Formatting and pack mirror:** Because Go files under `tools/tillr/` and `tools/tillr-watch/` change, run `just format` (after `git add`) and `just pack-sync`, committing the synced [`yolo-packs/tillr`](../../yolo-packs/tillr/) mirror in the same commit, and verify with `go run -C tools/tillr ./cmd/pack-sync-check`.

## Tasks

### Task wsnc1: Implement `--outcome no-change` in `tools/tillr/watch` and `tools/tillr-watch` with unit and CLI tests

Implement `OutcomeNoChange = "no-change"` across [`tools/tillr/watch/lifecycle.go`](../../tools/tillr/watch/lifecycle.go), [`tools/tillr/watch/episode_machine.go`](../../tools/tillr/watch/episode_machine.go), [`tools/tillr/watch/source.go`](../../tools/tillr/watch/source.go), [`tools/tillr/watch/status.go`](../../tools/tillr/watch/status.go), [`tools/tillr-watch/lifecycle.go`](../../tools/tillr-watch/lifecycle.go), [`tools/tillr-watch/main.go`](../../tools/tillr-watch/main.go), and [`tools/tillr-watch/status.go`](../../tools/tillr-watch/status.go) per [Section 2](./tillr-watch-settle-no-change.md#2-settlement-contract-and-rendering) ([`D-WSNC1`](./tillr-watch-settle-no-change.md#D-WSNC1)–[`D-WSNC5`](./tillr-watch-settle-no-change.md#D-WSNC5)). Add unit and CLI tests in [`tools/tillr/watch/settlement_test.go`](../../tools/tillr/watch/settlement_test.go), [`tools/tillr-watch/settlement_test.go`](../../tools/tillr-watch/settlement_test.go), and [`tools/tillr-watch/lifecycle_test.go`](../../tools/tillr-watch/lifecycle_test.go). Run `just format` and `just pack-sync` before committing.

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test -timeout 60s ./watch -run 'Test.*Settle|TestSourceNeutralCoreFilesHaveZeroTillrImports' && go -C tools/tillr-watch test -timeout 60s . -run 'Test.*Settle|Test.*Lifecycle|Test.*Status' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `tillr watch settle --outcome no-change` succeeds without `--item` when `--by`, `--cause`, and `--evidence` are all non-empty (and cause is not `"unknown"`), persisting `outcome = "no-change"`, `investigation_cause`, `investigation_evidence`, and `tracking_item_id = NULL` on `alert_episodes` with no `alert_item_links` row in both SQLite and in-memory paths.
  - **c2:** `tillr watch settle --outcome no-change` rejects missing/empty `--by`, `--cause`, or `--evidence` (and `--cause unknown`) as well as incompatible flags (`--item`, `--link-kind`, `--repo`, `--commit`, `--ref`, `--reason`), and `checkSettleConflict` treats identical retries as idempotent while rejecting conflicting retries.
  - **c3:** `tillr watch settle --outcome no-change` prints `alert <id> settled (no-change)`, `tillr watch --help` and `--outcome` flag help document `no-change`, `tillr watch status` renders settled `no-change` episodes cleanly, and all targeted unit/CLI tests plus `just format` and `go run -C tools/tillr ./cmd/pack-sync-check` pass.
