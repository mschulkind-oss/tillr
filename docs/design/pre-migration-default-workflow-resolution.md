---
title: "Resolve pre-migration default-workflow filed requests to the active charter default"
status: accepted
stage: DECIDED
stage-since: 2026-12-17
updated: 2026-12-17
tags:
  - tillr
  - drain
  - item
  - workflows
  - charter
  - design
summary: "Separates default-derived filing workflows on CLI requests from explicit workflow pins by recording request_words.workflow_explicit (mirroring seat_explicit), resolving un-pinned queued filed requests whose stored workflow defaulted to single-worker@v1 to the active charter default workflow (such as work-then-judge@v1) while preserving explicit block opt-outs and in-flight selections, and extending existing tillr item edit --workflow to update workflow_explicit while guarding ClearWorkflowSelection on in-progress items."
depends-on:
  - tillr-plan-step-and-seat-selection.md
  - ../reference/tillr-item-graphs.md
  - ../reference/tillr-request-amendment.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Resolve pre-migration default-workflow filed requests to the active charter default

**Status:** 2026-12-17. Decided; nothing specified in [`D-PMW1`](#D-PMW1)–[`D-PMW3`](#D-PMW3) is built yet (verified on `6e0c0d43342d`). All three decisions in the [Decision Ledger](#6-decision-ledger) are the designer's engineering decisions from an operator request, not owner rulings; the owner may overturn any of them.

> **In short.** Under owner ruling [`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1) (landed in `fdb11592`), `tillr item request` removed `--workflow` and always derives a request's workflow from defaults at filing time, yet `items.workflow` previously stored `"single-worker@v1"` with no provenance distinguishing it from an explicit `workflow="single-worker@v1"` document block. Adding `request_words.workflow_explicit` (`INTEGER NOT NULL DEFAULT 0`, mirroring `request_words.seat_explicit`) lets `selectWorkflowFromStored` automatically resolve un-pinned queued filed requests whose stored workflow defaulted to `single-worker@v1` onto the active charter default (`KindDefaultWorkflow` or `[workflows.default][seat]`, e.g. `work-then-judge@v1`) with `source = "default"`, while keeping explicit document-block opt-outs, split parts, repairs, comments, and in-progress runs pinned. Operators override or reset any open item's stored workflow with the existing `tillr item edit --workflow` command (single, repeatable `--item`, or `--batch`), which updates `request_words.workflow_explicit` and guards existing `ClearWorkflowSelection` so `in-progress` attempts keep their frozen `workflow_selections` row.

**Needs your ruling:** None. Standing owner rulings [`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1) (no `--workflow` flag on `tillr item request`), [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2), and [`OQ-RA2`](../reference/tillr-request-amendment.md#8-why-its-this-way) (audited in-place open-item editing via `tillr item edit`) plus [Operating Rulings](../reference/operating-rulings.md) [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents) settle the boundaries; designer decisions [`D-PMW1`](#D-PMW1)–[`D-PMW3`](#D-PMW3) remain open to owner overturn.

**Reads with:** [Item graphs](../reference/tillr-item-graphs.md) (workflow selection precedence, [`D-DWO1`](../reference/tillr-item-graphs.md#D-DWO1), and [`D-IG3`](../reference/tillr-item-graphs.md#why-its-this-way)), [Who chooses an item's seat](./tillr-plan-step-and-seat-selection.md) ([`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1), [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2)), and [Request amendment and in-place open-item editing](../reference/tillr-request-amendment.md) ([`OQ-RA2`](../reference/tillr-request-amendment.md#8-why-its-this-way) and `tillr item edit`).

---

## 1. Diagnosis on `6e0c0d43342d`

Verified directly in the tree on `6e0c0d43342d` (2026-12-17):

1. **Filed requests eagerly store filing-time defaults in `items.workflow` without provenance.**
   - `requestFace` in [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) has no `--workflow` flag (removed under [`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1) in `fdb11592`). It computes `filing.Workflow = requestWorkflowForSeat(config.WorkflowDefaults, filing.Seat)` and `normalizeRequest` in [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) fills empty `f.Workflow` from `RequestDefaultWorkflow[f.Seat]` or `SingleWorkerWorkflow` (`"single-worker@v1"`).
   - `insertRequest` passes that value in `itemPayload.Workflow`, writing `items.workflow = 'single-worker@v1'` for every request filed before a repository adopts `[workflows.default]` (for example [`.tillr.toml`](../../.tillr.toml) routing `build`, `docs`, `tricky`, `plan`, and `design` to `work-then-judge@v1` under `git-lean`).
   - By contrast, document-declared items in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) and [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) leave `items.workflow = ''` unless the author explicitly writes `workflow="<ref>"`.
2. **`selectWorkflowFromStored` treats every non-empty `items.workflow` as `source = "block"`.**
   - Commit `fe6ba812` added default-selection refresh in `selectWorkflowFromStored` and `recordWorkflowSelection` ([`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)) when a `workflow_selections` row already exists with `source` in `("default", "implicit")` and `row.State != StateInProgress`, while keeping explicit stored sources (`"override"`, `"block"`, `"request"`, `"item"`, `"manual"`) and `StateInProgress` items pinned (`TestSelectWorkflowRefreshesDefaultAndPreservesExplicit` in [`tools/tillr-drain/drain/workflow_defaults_test.go`](../../tools/tillr-drain/drain/workflow_defaults_test.go)).
   - For a queued, not-yet-started item (`stored.source == ""`), `selectWorkflowFromStored` executes `selected, source = row.Workflow, "block"` before checking `row.KindDefaultWorkflow` or `defaults[row.Seat]`. Consequently, a pre-migration filed request whose `items.workflow` defaulted to `"single-worker@v1"` never consults the active charter default and gets recorded as `source = "block"` on first claim.
   - Changing `items.workflow = "single-worker@v1"` globally to mean "default" would break explicit document-block opt-outs verified by `TestSeatWorkflowDefaults` (`single-worker@v1` -> `source = "block"` on non-request item `item-a`).
3. **Timeout fact check (`single-worker@v1.json`).**
   - Both [`config/tillr/workflows/single-worker@v1.json`](../../config/tillr/workflows/single-worker@v1.json) and [`config/tillr/charters/git-lean/workflows/single-worker@v1.json`](../../config/tillr/charters/git-lean/workflows/single-worker@v1.json) specify `"timeout_ms": 2700000` (2700 s / 45 min), matching `DefaultNodeTimeoutMS` in [`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go). The `900000` ms (900 s) constant in `types.go` is `DefaultClassifyTimeoutMS`; no workflow JSON timeout change is required.
4. **CLI override surface already exists, with two remaining gaps.**
   - `tillr item edit --workflow <ref>` (and `--workflow ""`, single item, repeatable `--item`, and `--batch`) already exists in `editFace` ([`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go)) and `EditItem` / `EditItemsBatch` / `editItemTx` ([`tools/tillr-item/item/edit.go`](../../tools/tillr-item/item/edit.go)).
   - Commit `0dd1123f` already added `ClearWorkflowSelection` ([`tools/tillr-item/item/workflow_selection.go`](../../tools/tillr-item/item/workflow_selection.go)), called from `editItemTx` when `after.Workflow != before.Workflow` and verified by `TestEditWorkflowReplacesStoredSelectionAtPlan` ([`tools/tillr-drain/drain/edit_workflow_reselect_test.go`](../../tools/tillr-drain/drain/edit_workflow_reselect_test.go)).
   - Two gaps remain:
     - `editItemTx` records no explicit-workflow provenance on `request_words`, so explicitly pinning an already-`single-worker@v1` filed request via `tillr item edit --workflow single-worker@v1` currently hits the no-op `editSnapshotsEqual(before, after)` return and cannot distinguish an explicit pin from a default-derived filing.
     - `editItemTx` invokes `ClearWorkflowSelection` for any open item (`isOpenState(d, state)`) without checking `state != "in-progress"`, which can drop `workflow_selections` underneath an active attempt contrary to [`D-IG3`](../reference/tillr-item-graphs.md#why-its-this-way).

---

## 2. Explicit workflow provenance on `request_words` (`D-PMW1`)

Mirror `request_words.seat_explicit` ([`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1)):

1. **Additive schema column ([`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go)).**
   - Register `store.RegisterColumn("request-words", "request_words", "workflow_explicit", "INTEGER NOT NULL DEFAULT 0")` beside `seat_explicit`.
   - Pre-migration `request_words` rows automatically read `workflow_explicit = 0` without a backfill script.
   - Update `ensureRequestWordsNonUnique` in [`tools/tillr-item/item/edit.go`](../../tools/tillr-item/item/edit.go) so the `request_words_migrated` DDL includes `workflow_explicit INTEGER NOT NULL DEFAULT 0` (matching the dynamic `tableColumns(r, "request_words")` copy).
2. **Filing behavior ([`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go), [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go)).**
   - Add `WorkflowExplicit bool` to `item.RequestFiling` (default `false`).
   - `requestFace` leaves `WorkflowExplicit: false` (since `tillr item request` has no `--workflow` flag) and keeps its filing-time `RequestWorkflowCheck` and JSON answer compatibility (`answer["workflow"] = f.Workflow`).
   - `insertRequest` writes `workflow_explicit` (`f.WorkflowExplicit`) in its `INSERT INTO request_words(...)` statement.
3. **Planner row projection ([`tools/tillr-drain/internal/planner/types.go`](../../tools/tillr-drain/internal/planner/types.go), [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)).**
   - Add `IsFiledRequest bool` and `WorkflowExplicit bool` to `ItemRow` (aliased as `itemRow` in [`tools/tillr-drain/drain/planner_bridge.go`](../../tools/tillr-drain/drain/planner_bridge.go)).
   - Populate both from `request_words` in `readItems` and `readItemsByIDs` (via `hydrateItemRows` and a helper mirroring `readRequestIDs` / `readRequestIDsForItems` in `plan.go`), probing `sqlite_master` for `request_words` and `pragma_table_info('request_words')` for `workflow_explicit` so unmigrated read-only store snapshots degrade cleanly to `WorkflowExplicit = false` (matching the existing `pragma_table_info('items')` probes such as `hasItemsColumn(r, "intake_source")` in [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go)).

---

## 3. Resolving default-derived filed requests in `selectWorkflowFromStored` (`D-PMW2`)

In [`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go), keep all existing short-circuits first:

1. `IsGeneratedRepair(row.ItemID)` -> `single-worker@v1` (`source = "repair"`).
2. `item.IsCommentItem(row.ItemID)` -> `single-worker@v1` (`source = "comment"`).
3. Existing `workflow_selections` row (`stored.source != ""`): preserve the existing `fe6ba812` behavior unchanged (`source` in `("default", "implicit")` refreshes when `row.State != StateInProgress`; explicit stored sources `"override"`, `"block"`, `"request"`, `"item"`, `"manual"` and `StateInProgress` items stay pinned, keeping every case of `TestSelectWorkflowRefreshesDefaultAndPreservesExplicit` intact).
4. `strings.HasPrefix(row.ItemID, "item-part-")` -> `single-worker@v1` (`source = "split-part"`).

For unstarted items with no `workflow_selections` row (`stored.source == ""`), define a pure helper:

- `isFiledRequestRow(row itemRow) bool`: true when `row.IsFiledRequest || row.IntakeSource == item.IntakeSourceRequest || strings.HasPrefix(row.ItemID, "item-request-")`.
- Compute `currentDefault := row.KindDefaultWorkflow`; if empty, `currentDefault = defaults[row.Seat]`.
- **Pre-migration default-derived `single-worker@v1` filed request:** when `isFiledRequestRow(row) && !row.WorkflowExplicit && row.Workflow == singleWorkerWorkflow`:
  - Treat `row.Workflow` as default-derived rather than `"block"`.
  - If `currentDefault != ""`, select `currentDefault` with `source = "default"` (loading via `loadSingleWorkerWorkflow` when `currentDefault == singleWorkerWorkflow`, else `loadDefaultWorkflow` followed by `applyWorkThenJudgeItemSeat`).
  - If `currentDefault == ""`, select `singleWorkerWorkflow` with `source = "implicit"` via `loadSingleWorkerWorkflow`.
- **Post-migration default-derived filed request:** when `isFiledRequestRow(row) && !row.WorkflowExplicit && currentDefault != "" && row.Workflow == currentDefault`:
  - Select `currentDefault` with `source = "default"` (not `"block"`), so a subsequent charter migration before the item starts also refreshes it automatically.
- **Explicit pins preserved:**
  - Any non-request item (`!isFiledRequestRow(row)`, such as document blocks or companion plan tasks with explicit `workflow="single-worker@v1"` in `TestSeatWorkflowDefaults`) continues to resolve `row.Workflow` as `source = "block"`.
  - Any filed request with `row.WorkflowExplicit == true` (for example pinned via `tillr item edit --workflow single-worker@v1`) continues to resolve `row.Workflow` as `source = "block"`.
  - Any filed request whose `row.Workflow` names a non-`single-worker@v1` workflow different from `currentDefault` (such as a direct Go caller specifying `scouted-design@v1` when no matching default is configured) continues to resolve `row.Workflow` as `source = "block"`.

---

## 4. CLI migration and override via `tillr item edit --workflow` (`D-PMW3`)

Do not introduce a separate workflow-migration subcommand; reuse `tillr item edit` ([`OQ-RA2`](../reference/tillr-request-amendment.md#8-why-its-this-way)), which already supports single-item, repeatable `--item`, and `--batch` JSON/JSONL edits with append-only `item_edit_history` audit records:

- **Pin or override a workflow:** `tillr item edit --store <db> --item <id> --by <actor> --workflow <ref>` (for example `work-then-judge@v1` or `single-worker@v1`).
- **Clear an explicit pin back to active charter defaults:** `tillr item edit --store <db> --item <id> --by <actor> --workflow ""`.

In `editItemTx` ([`tools/tillr-item/item/edit.go`](../../tools/tillr-item/item/edit.go)):

1. **Read and update `request_words.workflow_explicit`.**
   - When `hasRequestWords`, read the current `workflow_explicit` value (probing `pragma_table_info('request_words')` and defaulting to `0` if the column is absent on an unmigrated test store).
   - When `in.Workflow != nil`, compute `wantExplicit := 0`; if `after.Workflow != ""` then `wantExplicit = 1`.
   - Treat a change in `workflow_explicit` (`workflowExplicitChanged := hasRequestWords && in.Workflow != nil && wantExplicit != rwWorkflowExplicit`) as a real edit even when `before.Workflow == after.Workflow` (for example, explicitly pinning an already-`single-worker@v1` filed request via `--workflow single-worker@v1` transitions `workflow_explicit` from `0` to `1`), updating `request_words SET workflow_explicit = ? WHERE item_id = ?` and recording the edit in `item_edit_history` and the `item.edited` event.
2. **Guard existing `ClearWorkflowSelection` for `in-progress` items.**
   - When `in.Workflow != nil && (after.Workflow != before.Workflow || workflowExplicitChanged) && state != "in-progress"`, call existing `ClearWorkflowSelection(tx, itemID)` ([`tools/tillr-item/item/workflow_selection.go`](../../tools/tillr-item/item/workflow_selection.go)) in the same `store.Tx` so the next drain pass selects from the updated `items.workflow` and `workflow_explicit` (or active charter default when `after.Workflow == ""`).
   - When `state == "in-progress"`, skip `ClearWorkflowSelection` so an active attempt's frozen graph is never cleared underneath a running worker ([`D-IG3`](../reference/tillr-item-graphs.md#why-its-this-way)).

---

## 5. Invariants, pack mirror, and verification

- **One writer and transactionality:** `editItemTx` (`EditItem` / `EditItemsBatch`) updates `items`, `request_words`, `workflow_selections` (via `ClearWorkflowSelection` when `state != "in-progress"`), `item_edit_history`, and `events` atomically in one `store.Tx`. `selectWorkflowFromStored` remains pure with respect to SQLite. In `tillr-drain`, initial selection and default-refresh upserts to `workflow_selections` continue to go through `recordWorkflowSelection` ([`tools/tillr-drain/drain/workflow_defaults.go`](../../tools/tillr-drain/drain/workflow_defaults.go)), while accepted mid-attempt graph proposals continue to update `judge_graph` and `judge_attempt` through `settleProposal` ([`tools/tillr-drain/drain/graph_proposal.go`](../../tools/tillr-drain/drain/graph_proposal.go)).
- **Pack mirror parity:** Mirror any changed files under `tools/tillr-item/` and `tools/tillr-drain/` with `just pack-sync` so `pack-sync-test` stays green.
- **Required unit tests (same commit):**
  1. **Pre-migration queued filed request migrates to active charter default:** a queued `item-request-*` (`items.workflow = "single-worker@v1"`, `workflow_explicit = 0`, no `workflow_selections` row) resolves to the active charter default (`work-then-judge@v1`, `source = "default"`, with `work` stage seat matching `row.Seat`) after charter migration, both when `[workflows.default]` provides `work-then-judge@v1` and when `KindDefaultWorkflow` provides it.
  2. **Explicit pins remain pinned:**
     - a document-backed item (`!isFiledRequestRow`) with `items.workflow = "single-worker@v1"` still resolves to `single-worker@v1` with `source = "block"` (`TestSeatWorkflowDefaults` stays green);
     - a filed request explicitly pinned with `tillr item edit --workflow single-worker@v1` (`workflow_explicit = 1`) stays pinned to `single-worker@v1` with `source = "block"` even when `[workflows.default]` is `work-then-judge@v1`.
  3. **CLI migration/override via `tillr item edit --workflow`:**
     - editing a queued/reopened item with `--workflow work-then-judge@v1`, `--workflow single-worker@v1`, or `--workflow ""` updates `items.workflow`, sets `request_words.workflow_explicit` (`1` vs `0`), and clears any stale `workflow_selections` row when `state != "in-progress"` (`TestEditWorkflowReplacesStoredSelectionAtPlan` stays green);
     - editing an `in-progress` item leaves its `workflow_selections` row intact.
  4. **Existing regression guard:** `TestSelectWorkflowRefreshesDefaultAndPreservesExplicit` continues to pass without weakening any case.

---

## 6. Decision Ledger

All rows below are **designer's decisions** (from an operator request, 2026-12-17), not owner rulings. The owner may overturn any row.

| ID | Decision | Provenance | Basis |
| :--- | :--- | :--- | :--- |
| <a id="D-PMW1"></a>`D-PMW1` | **Record explicit workflow provenance on `request_words.workflow_explicit` (`INTEGER NOT NULL DEFAULT 0`), mirroring `request_words.seat_explicit` (including in `ensureRequestWordsNonUnique`).** All pre-migration and newly filed `tillr item request` rows default to `workflow_explicit = 0`; explicit workflow edits set `1` (non-empty ref) or `0` (empty reset). | Designer (from operator request), 2026-12-17 | Under [`OQ-PSS1`](./tillr-plan-step-and-seat-selection.md#OQ-PSS1), `tillr item request` has no `--workflow` flag, so `items.workflow` on filed requests was default-derived; an additive column separates default-derived filings from explicit operator overrides with zero backfill and full backward compatibility. |
| <a id="D-PMW2"></a>`D-PMW2` | **In `selectWorkflowFromStored`, resolve un-pinned queued filed requests (`!WorkflowExplicit`) whose `items.workflow` defaulted to `single-worker@v1` (or matches `currentDefault`) through active charter defaults (`KindDefaultWorkflow`, then `defaults[seat]`) with `source = "default"`, while keeping non-request `items.workflow`, explicit `WorkflowExplicit` pins, split parts, repairs, comments, explicit stored `workflow_selections`, and `in-progress` runs pinned.** | Designer (from operator request), 2026-12-17 | Fixes pre-migration queued requests staying stuck on legacy `single-worker@v1` after migrating to `git-lean` / `work-then-judge@v1` without breaking document-block `workflow="single-worker@v1"` opt-outs (`TestSeatWorkflowDefaults`) or `TestSelectWorkflowRefreshesDefaultAndPreservesExplicit`. |
| <a id="D-PMW3"></a>`D-PMW3` | **Use existing `tillr item edit --workflow <ref>` / `--workflow ""` (single, repeatable `--item`, and `--batch`) as the CLI workflow migration/override surface, updating `request_words.workflow_explicit` (including same-value explicit pin transitions) and guarding existing `ClearWorkflowSelection` in `editItemTx` so `in-progress` items keep their active `workflow_selections` row.** | Designer (from operator request), 2026-12-17 | Reuses the audited in-place editing surface established by [`OQ-RA2`](../reference/tillr-request-amendment.md#8-why-its-this-way) and the `ClearWorkflowSelection` path landed in `0dd1123f` instead of adding a duplicate CLI command, while preserving active `in-progress` graphs ([`D-IG3`](../reference/tillr-item-graphs.md#why-its-this-way)). |
