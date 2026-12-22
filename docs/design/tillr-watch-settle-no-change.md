---
title: "Add --outcome no-change to tillr watch settle ()"
status: accepted
stage: BUILT
stage-since: 2026-12-22
updated: 2026-12-22
tags:
  - tillr
  - watch
  - alerting
  - settlement
  - design
summary: "Records the built --outcome no-change settlement path for tillr watch settle (amending R-AW1 / D-TW64): requires non-empty --by, --cause, and --evidence, rejects --item and external-fix flags, persists outcome = 'no-change' with tracking_item_id = NULL and no alert_item_links row, and renders cleanly in settle and status output."
depends-on:
  - tillr-watch.md
  - ../reference/tillr-watch-alert-workflow.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Add `--outcome no-change` to `tillr watch settle` ()

**Status:** 2026-12-22. Built on `HEAD`; the implementation is present in the current `tools/tillr/watch` and `tools/tillr-watch` trees and their pack mirrors. The policy change - permitting `--outcome no-change` without `--item` when `--by`, `--cause`, and `--evidence` are all non-empty - is recorded from the 2026-12-07 owner ruling on Flapboard `` (as stated in the filed request), amending settled owner ruling [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1) ([`D-TW64`](./tillr-watch.md#D-TW64)). Mechanism decisions [`D-WSNC1`](#D-WSNC1) through [`D-WSNC5`](#D-WSNC5) in the [Decision Ledger](#4-decision-ledger) are designer's decisions (synthesized from the filed request and existing `tillr-watch` settlement paths), not owner rulings; the owner may overturn any of them. The completed implementation task `wsnc1` is retained as historical provenance in [`tillr-watch-settle-no-change-plan.md`](./tillr-watch-settle-no-change-plan.md).

> **In short.** When an operator investigates a watch alert and establishes a known cause that requires neither a rule edit nor a code fix, `tillr watch settle <id> --by <actor> --outcome no-change --cause <text> --evidence <text>` settles the episode without `--item` while durably persisting `investigation_cause`, `investigation_evidence`, `outcome = "no-change"`, and `tracking_item_id = NULL` on `alert_episodes`.

**Why it matters.** Settled owner ruling [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1) ([`D-TW64`](./tillr-watch.md#D-TW64), 2026-11-22) previously restricted alert settlement to `silence`, `fix-rule`, or `fix-fault` (later extended with `external-fix` by [`D-AW14`](../reference/tillr-watch-alert-workflow.md#D-AW14)), leaving no disposition for an investigated alert whose cause is transient host load, an expected one-off operator action, or a benign burst. Operators had to file a dummy queue item or misuse `external-fix`. On 2026-12-07 (Flapboard ``), the owner amended that boundary to allow `--outcome no-change` without `--item` while requiring `--by`, `--cause`, and `--evidence` so every non-filed closure still leaves a durable investigation trail.

**The shape.** Define `OutcomeNoChange = "no-change"` in [`tools/tillr/watch/lifecycle.go`](../../tools/tillr/watch/lifecycle.go), accept it in `CanSettleEpisode` ([`tools/tillr/watch/episode_machine.go`](../../tools/tillr/watch/episode_machine.go)), enforce mandatory `--by`, `--cause`, and `--evidence` via `validateInvestigationFields` while rejecting `--item`, `--link-kind`, `--repo`, `--commit`, `--ref`, and `--reason`, skip queue-item lookup and `alert_item_links` insertion, persist `investigation_cause` and `investigation_evidence` with `tracking_item_id = NULL` in both SQLite and in-memory `Settle`, and format `no-change` output cleanly in [`tools/tillr-watch/lifecycle.go`](../../tools/tillr-watch/lifecycle.go), [`tools/tillr-watch/main.go`](../../tools/tillr-watch/main.go), [`tools/tillr/watch/status.go`](../../tools/tillr/watch/status.go), and [`tools/tillr-watch/status.go`](../../tools/tillr-watch/status.go).

**Cost.** Zero new binaries, zero new SQLite tables or columns (reusing existing `outcome`, `investigation_cause`, `investigation_evidence`, and nullable `tracking_item_id` on `alert_episodes`), and zero changes to `watch_silences` or `alert_item_links`.

**Start at [Section 2](#2-settlement-contract-and-rendering)** - the exact validation rules, persistence semantics, and CLI rendering.

**Needs your ruling:** None. Flapboard `` (owner ruling 2026-12-07) settles the policy amendment to [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1) ([`D-TW64`](./tillr-watch.md#D-TW64)), and the remaining mechanism choices follow existing `tillr-watch` settlement conventions under the [open-question gate](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents); designer's decisions [`D-WSNC1`](#D-WSNC1)–[`D-WSNC5`](#D-WSNC5) remain open to owner review and overturn.

**Reads with:** [Completed companion build plan](./tillr-watch-settle-no-change-plan.md) (`wsnc1` implementation slice), [watch alert workflow reference](../reference/tillr-watch-alert-workflow.md) (`R-AW1`, `D-AW2`, `D-AW5`, `D-AW9`, `D-AW14` - still to be refreshed from this built design during reference graduation), and [the tillr-watch design](./tillr-watch.md) ([Section 6.8](./tillr-watch.md#68-alert-investigation-mandatory-outcomes-tracking-item-links-and-variable-scoped-silences-d-tw64-d-tw65), `D-TW64`).

---

## 1. Context and amendment to `R-AW1` (`D-TW64`)

Verified on `4b411e361b62` on 2026-12-08:

1. **Relationship to `R-AW1` (`D-TW64`).** [`docs/reference/tillr-watch-alert-workflow.md`](../reference/tillr-watch-alert-workflow.md) records settled owner ruling [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1) ([`D-TW64`](./tillr-watch.md#D-TW64), 2026-11-22): every alert gets an investigation and one of three actions (`silence`, `fix-rule`, `fix-fault`), with no "known about, not filed" disposition. Designer decisions [`D-AW2`](../reference/tillr-watch-alert-workflow.md#D-AW2), [`D-AW5`](../reference/tillr-watch-alert-workflow.md#D-AW5), and [`D-AW9`](../reference/tillr-watch-alert-workflow.md#D-AW9) enforced that closed outcome set (later amended by [`D-AW14`](../reference/tillr-watch-alert-workflow.md#D-AW14) for `external-fix`). The 2026-12-07 owner ruling on Flapboard `` amends `R-AW1` (`D-TW64`) and `D-AW2`/`D-AW5`: prose-only `resolve` and unbounded `track` remain retired, and every alert still requires an investigation, but `--outcome no-change` is now an authorized single-instance settlement without `--item` when `--by`, `--cause`, and `--evidence` are all non-empty.
2. **Existing settlement seam.** [`tools/tillr/watch/lifecycle.go`](../../tools/tillr/watch/lifecycle.go) already defines `OutcomeExternalFix = "external-fix"` alongside `fix-rule` and `fix-fault`, validates options in `validateSettleOptions`, enforces idempotency and conflict detection in `checkSettleConflict`, validates investigation fields in `validateInvestigationFields` (rejecting blank values and `"unknown"`), checks queue items in `validateStoreSettleItem`, and executes settlement in both in-memory (`memoryState.settle` in [`tools/tillr/watch/source.go`](../../tools/tillr/watch/source.go)) and SQLite (`Evaluator.Settle`) paths.
3. **Statemap guard and CLI surfaces.** [`tools/tillr/watch/episode_machine.go`](../../tools/tillr/watch/episode_machine.go) checks the outcome allowlist in `CanSettleEpisode`. [`tools/tillr-watch/lifecycle.go`](../../tools/tillr-watch/lifecycle.go) parses `settle` flags and formats `settled (...)` output, [`tools/tillr-watch/main.go`](../../tools/tillr-watch/main.go) holds the `help` usage text, and [`tools/tillr/watch/status.go`](../../tools/tillr/watch/status.go) plus [`tools/tillr-watch/status.go`](../../tools/tillr-watch/status.go) project and render settled episodes.
4. **Reference graduation.** [`docs/reference/tillr-watch-alert-workflow.md`](../reference/tillr-watch-alert-workflow.md) remains a pre-`wsnc1` snapshot. Its `R-AW1` note, outcome table, event/output descriptions, and surface lists are to be refreshed from this built design before this design is graduated and removed.

---

## 2. Settlement contract and rendering

### 2.1 Outcome constant, state machine, and flag validation (`D-WSNC1`, `D-WSNC2`)

- **Outcome constant and state machine (`D-WSNC1`).** Define `const OutcomeNoChange = "no-change"` in [`tools/tillr/watch/lifecycle.go`](../../tools/tillr/watch/lifecycle.go) and accept `OutcomeNoChange` in `CanSettleEpisode` ([`tools/tillr/watch/episode_machine.go`](../../tools/tillr/watch/episode_machine.go)).
  - **Rejected alternative:** Overloading `--outcome external-fix --ref none --reason <text>` or reviving prose-only `tillr watch resolve --reason`. Both were rejected because `external-fix` implies a fix landed outside the local store (misrepresenting benign bursts or one-off operator actions in audits), and reviving `resolve` would bypass the structured `investigation_cause` / `investigation_evidence` contract that `` explicitly requires.
- **Mandatory investigation fields and incompatible-flag rejection (`D-WSNC2`).** In `validateSettleOptions` (`tools/tillr/watch/lifecycle.go`), when `opts.Outcome == OutcomeNoChange`:
  - Reject `--item`, `--link-kind`, `--repo`, `--commit`, `--ref`, and `--reason` before any write.
  - Require non-empty `--by`, `--cause`, and `--evidence` (and reject `"unknown"` cause) via `validateInvestigationFields` on every `no-change` call, even if the episode was previously investigated.
  - Update the invalid-outcome error message to list `fix-rule`, `fix-fault`, `external-fix`, and `no-change`.
  - **Rejected alternative:** Allowing `--outcome no-change` to omit `--cause` and `--evidence` when an episode is already in `settlement_state = "investigated"`, or accepting `--reason` in place of `--cause`/`--evidence`. Both were rejected because the `` request explicitly requires `--by`, `--cause`, and `--evidence` on every `no-change` settlement and explicitly rejects `--reason` as an `external-fix`-only flag.

### 2.2 Persistence, item-lookup bypass, and idempotency (`D-WSNC3`, `D-WSNC4`)

- **No schema migration, `tracking_item_id = NULL`, and no `alert_item_links` row (`D-WSNC3`).**
  - `validateSettleItem` / `validateStoreSettleItem` (SQLite) and `Settle` (in-memory, before `validateSourceSettleItem`) skip queue-item lookup for `OutcomeNoChange`, matching `OutcomeExternalFix`.
  - `NeedsSettleMigration` requires only the existing settlement/tracking/lag-pair columns (`hasSettlementCols && hasTrackingCol && hasLagPairCol`), not `hasExternalCols`.
  - Both SQLite and in-memory `Settle` persist `settlement_state = "settled"`, `outcome = "no-change"`, `tracking_item_id = NULL`, `item_link_kind = NULL`, `investigated_by`, `investigated_at`, `investigation_cause`, `investigation_evidence`, `settled_by`, `settled_at`, `settled_seq`, `settled_fingerprint`, and `settled_lag_pair`, append `watch.alert.investigated` and `watch.alert.settled` (omitting `item_id` from the settled payload), and write no row to `alert_item_links`.
  - **Rejected alternative:** Adding new `no_change_*` columns on `alert_episodes` or writing a synthetic `"none"` row to `alert_item_links`. Both were rejected because `alert_episodes` already carries `investigation_cause` and `investigation_evidence` for the durable explanation, and `alert_item_links` is strictly for real queue items ([`D-AW12`](../reference/tillr-watch-alert-workflow.md#D-AW12)).
- **Idempotency and conflict detection (`D-WSNC4`).** In `checkSettleConflict` (`tools/tillr/watch/lifecycle.go`), extend `episodeAction` (and `readEpisodeAction` / `memoryState.readEpisodeActionLocked`) to read `investigation_cause` and `investigation_evidence` when `hasSettlementCols` is true. Repeating `settle --outcome no-change` on an already-settled episode succeeds idempotently (exit `0`) only when `settled_by`, `outcome`, `investigation_cause`, and `investigation_evidence` all match; any mismatch returns a conflict error naming the existing settlement.
  - **Rejected alternative:** Treating any repeated `no-change` call by the same `--by` actor as idempotent regardless of changed `--cause` or `--evidence`, or rejecting all repeated `no-change` calls. Both were rejected because ignoring changed cause/evidence would silently drop a different explanation, while rejecting identical retries would break the idempotent retry contract shared with `fix-rule`, `fix-fault`, and `external-fix` ([Section 5](../reference/tillr-watch-alert-workflow.md#5-edge-cases-concurrency-and-failure-modes)).

### 2.3 CLI help, settle reply, and status rendering (`D-WSNC5`)

- **Flag help and usage (`tools/tillr-watch/lifecycle.go`, `tools/tillr-watch/main.go`).** Update the `--outcome` flag help in `runEpisode` to list `fix-rule, fix-fault, external-fix or no-change`, and add the `no-change` usage line to `help` in `tools/tillr-watch/main.go`:
  `tillr watch settle ID (--store PATH | --state PATH) --by ACTOR --outcome no-change --cause TEXT --evidence TEXT`
- **Settle output (`tools/tillr-watch/lifecycle.go`).** Format `OutcomeNoChange` cleanly as `alert <id> settled (no-change)` rather than `alert <id> settled (no-change -> )` with a dangling arrow.
- **Status projection and rendering (`tools/tillr/watch/status.go`, `tools/tillr-watch/status.go`).** Populate `alert.Outcome` and `alert.SettledBy` in `ReadStatusWithOptions` when `hasSettlement && alert.Settlement == "settled" && outcome == OutcomeNoChange` (not only for `OutcomeExternalFix`), and render `outcome=no-change settled_by=<jsonString(a.SettledBy)>` in `renderStatus` so settled `no-change` episodes do not print empty external targets or missing outcome metadata.
- **Rejected alternative:** Leaving `settle` output as `settled (no-change -> )` or omitting `outcome=no-change` from `tillr watch status`. Both were rejected because a dangling `-> ` arrow is malformed CLI output and omitting `outcome=no-change` from `status` hides why a settled episode has no `item=...` field.

---

## 3. State ownership, invariants, and verification

- **Single source of truth:** `alert_episodes` owns `outcome`, `investigation_cause`, `investigation_evidence`, `tracking_item_id`, and single-instance watermarks (`settled_seq`, `settled_fingerprint`, `settled_lag_pair`). Both SQLite (`--store` and standalone `--state`) and in-memory (`memoryState`) paths enforce the same rules without importing `tillr-item` or `tillr-drain` ([`D-AW10`](../reference/tillr-watch-alert-workflow.md#D-AW10)).
- **Single-instance reopen invariant:** Settling with `no-change` records the same single-instance watermarks (`settled_seq`, `settled_fingerprint`, `settled_lag_pair`) as other `settle` outcomes; it never silences later instances ([`R-AW5`](../reference/tillr-watch-alert-workflow.md#R-AW5), [`D-AW5`](../reference/tillr-watch-alert-workflow.md#D-AW5)).
- **Pack mirror:** The implementation is synchronized between `tools/tillr/`, `tools/tillr-watch/`, and `yolo-packs/tillr/`.
- **Verification:** On 2026-12-22, `go -C tools/tillr test -timeout 60s ./watch -run 'Test.*Settle|TestSourceNeutralCoreFilesHaveZeroTillrImports'`, `go -C tools/tillr-watch test -timeout 60s . -run 'Test.*Settle|Test.*Lifecycle|Test.*Status'`, and `go run -C tools/tillr ./cmd/pack-sync-check` each exited `0` against the implementation on `HEAD`.

---

## 4. Decision Ledger

The policy amendment to [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1) ([`D-TW64`](./tillr-watch.md#D-TW64)) comes from the 2026-12-07 owner ruling on Flapboard `` as recorded in the filed request. All mechanism entries below are **designer's decisions** (2026-12-08), not owner rulings; the owner may overturn any entry.

| ID | Decision | Provenance | Basis | Rejected |
| :--- | :--- | :--- | :--- | :--- |
| <a id="D-WSNC1"></a>`D-WSNC1` | **Define `OutcomeNoChange = "no-change"` and accept it in `CanSettleEpisode`.** Amends [`R-AW1`](../reference/tillr-watch-alert-workflow.md#R-AW1) ([`D-TW64`](./tillr-watch.md#D-TW64)) and [`D-AW2`](../reference/tillr-watch-alert-workflow.md#D-AW2) per Flapboard `` (owner ruling 2026-12-07). | Designer (from filed request / ``), 2026-12-08 | Gives benign/one-off investigated alerts a first-class single-instance settlement outcome without fabricating queue items. | Overloading `--outcome external-fix --ref none` (misrepresents non-fixes as external fixes) or reviving prose-only `resolve --reason` (bypasses structured investigation fields). |
| <a id="D-WSNC2"></a>`D-WSNC2` | **Require `--by`, `--cause`, and `--evidence` via `validateInvestigationFields` on every `no-change` settle, and reject `--item`, `--link-kind`, `--repo`, `--commit`, `--ref`, and `--reason`.** Amends [`D-AW5`](../reference/tillr-watch-alert-workflow.md#D-AW5) and [`D-AW9`](../reference/tillr-watch-alert-workflow.md#D-AW9) for the `no-change` outcome while keeping `R-AW1`'s mandatory investigation rule intact. | Designer (from filed request / ``), 2026-12-08 | Enforces a non-empty, non-`"unknown"` cause and concrete evidence on every non-item closure and prevents ambiguous flag combinations. | Allowing `no-change` to omit `--cause`/`--evidence` after an earlier `investigate`, or accepting `--reason` in place of `--cause`/`--evidence` (contradicts ``'s explicit flag contract). |
| <a id="D-WSNC3"></a>`D-WSNC3` | **Skip item lookup and `alert_item_links` writes; persist `investigation_cause`/`investigation_evidence` with `outcome = "no-change"` and `tracking_item_id = NULL` on `alert_episodes` in both SQLite and in-memory paths.** | Designer (from filed request), 2026-12-08 | Reuses existing settlement columns with zero schema migration and keeps `alert_item_links` strictly for real queue items ([`D-AW12`](../reference/tillr-watch-alert-workflow.md#D-AW12)). | Adding new `no_change_*` columns to `alert_episodes` (redundant with existing investigation columns) or inserting synthetic `"none"` rows in `alert_item_links`. |
| <a id="D-WSNC4"></a>`D-WSNC4` | **Make `checkSettleConflict` idempotent for `no-change` only when `settled_by`, `outcome`, `investigation_cause`, and `investigation_evidence` all match.** | Designer (from existing settle contract), 2026-12-08 | Preserves idempotent retry parity with `fix-rule`, `fix-fault`, and `external-fix` while refusing conflicting explanations. | Matching only `settled_by` + `outcome` (silently drops conflicting cause/evidence) or rejecting every repeat call (breaks idempotent retries). |
| <a id="D-WSNC5"></a>`D-WSNC5` | **Format `no-change` CLI output as `alert <id> settled (no-change)`, add `no-change` to `help` and `--outcome` flag text, and project/render `outcome=no-change settled_by=...` in `tillr watch status`.** | Designer (from filed request), 2026-12-08 | Avoids a dangling `-> ` target arrow and makes non-item settlements legible in `status` alongside `external-fix`. | Keeping `settled (no-change -> )` with an empty target or omitting `outcome=no-change` from `tillr watch status` output. |
