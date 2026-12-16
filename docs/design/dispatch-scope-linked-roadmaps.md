---
title: "Traverse linked child roadmaps in dispatch-scope --roadmap focus"
status: accepted
stage: DECIDED
stage-since: 2026-12-16
updated: 2026-12-16
tags:
  - tillr
  - drain
  - item
  - sync
  - roadmap
  - dispatch-scope
  - design
summary: "Projects directed parent-to-child roadmap Markdown links during tillr-item sync into a roadmap_links SQLite table so planner.Plan, HeldByDispatchScope, and dispatch-scope --status compute transitive cycle-safe child-roadmap focus from the store without reparsing Markdown or spawning subprocesses on each tick."
depends-on:
  - drain-quota-burn-and-scope-controls.md
  - ../reference/tillr-queue-persistence.md
  - ../reference/operating-rulings.md
vantage:
  status-chip: true
---

# Traverse linked child roadmaps in dispatch-scope --roadmap focus

**Status:** 2026-12-16. Decided; nothing specified here is built yet (verified at `95f4102bb80a`, building on `33dcaeb9`). [`D-DLR1`](#D-DLR1) through [`D-DLR4`](#D-DLR4) in the [Decision Ledger](#5-decision-ledger) are the designer's engineering decisions (answering `conflict-run-item-request-df202abd5d-a1-n1` on filed request `item-request-df202abd5d`, follow-up to TILLR-182), not owner rulings; the owner may overturn any entry.

> **In short.** During `tillr-item sync`, tillr projects active Markdown links between synced roadmaps into a new SQLite sync-observation table (a table rebuilt from tracked Markdown rather than storing operator-mutated item state) named `roadmap_links(parent_roadmap, child_roadmap)`. `planner.Plan`, `HeldByDispatchScope`, and `tillr-drain dispatch-scope --status` read `roadmap_links` from `*store.Reader` and compute the cycle-safe transitive closure (every roadmap reachable by following one or more directed links from a focused root) starting from `dispatch_roadmap_focus`.

**Why it matters.** Commit `33dcaeb9` added `tillr-drain dispatch-scope --roadmap <path>`, storing operator focus roots in `dispatch_roadmap_focus` and matching exact `items.roadmap_file` paths in `dispatchRoadmapSet` ([`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go)). In a multi-roadmap workspace configured via `[sync] roadmaps` in [`.tillr.toml`](../../.tillr.toml), a parent program roadmap often links in Markdown via relative paths to child roadmaps it depends on. Today, items synced from those child roadmaps carry the child roadmap's path in `items.roadmap_file` and stay held under `intake-source-paused: <source>` unless the operator repeats `--roadmap` for every child.

**The shape.** Three small changes follow the existing sync-to-store projection boundary:

1. **Sync projection (`tools/tillr-item/`):** Add `roadmap_links(parent_roadmap, child_roadmap)` to `ItemDDL` in [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), project active roadmap-to-roadmap links during `Sync`, expose a backward-compatible reader (`ReadRoadmapLinks`), and include the table in store `Export` and `Import`.
2. **Store-only planner closure (`tools/tillr-drain/internal/planner/`):** Replace exact-set lookup in `planWithDetailsWith` and `HeldByDispatchScope` with a cycle-safe breadth-first search (visiting each roadmap at most once) over `roadmap_links` read from `*store.Reader`.
3. **Operator visibility and mirror (`tools/tillr-drain/`):** Keep `dispatch_roadmap_focus` root-only, report reached child roadmaps in `dispatch-scope` output (`linked_roadmaps` in JSON when non-empty), update [Filtering dispatch by intake source](../../tools/tillr-drain/README.md#filtering-dispatch-by-intake-source-dispatch-scope), and sync the pack mirror (the mirrored module copies under `yolo-packs/tillr/files/local/share/tillr/` maintained by `just pack-sync`).

**Cost.** One additive two-column SQLite table in `ItemDDL` with a schema-catalog (`sqlite_master`) read fallback for legacy stores, zero subprocesses or filesystem reads in `planner.Plan`, zero signature changes to `HeldByDispatchScope`, and zero changes to `items.roadmap_file` ownership.

**Start at [Section 2](#2-store-projection-of-roadmap_links-d-dlr1-d-dlr2)** for the schema, sync replacement semantics, and link-filtering rules, then read [Section 3](#3-planner-transitive-closure-and-operator-surfaces-d-dlr3-d-dlr4) for the planner and CLI contract.

**Needs your ruling:** None. Standing architecture ([Queue persistence](../reference/tillr-queue-persistence.md#what-lives-in-git-vs-the-store), `planner.Plan` purity, and [Operating Rulings Section 1.7](../reference/operating-rulings.md#17-interrupt-driven-dispatch-scope), [Section 2.2](../reference/operating-rulings.md#22-keep-tillr-core-language-agnostic-and-markup-light), [Section 2.2a](../reference/operating-rulings.md#22a-open-question-gate-for-design-documents), and [Section 2.5](../reference/operating-rulings.md#25-roadmap-governed-priority-roadmaps-optional)) settles the projection boundary. Designer decisions [`D-DLR1`](#D-DLR1) through [`D-DLR4`](#D-DLR4) remain open to owner review and overturn.

**Reads with:** [Queue persistence](../reference/tillr-queue-persistence.md#what-lives-in-git-vs-the-store) (tracked Markdown sync projection into `.tillr/state.db`), [Drain quota-burn and scope controls](./drain-quota-burn-and-scope-controls.md#3-control-1-one-scope-gate-and-separate-system-filings) (Control 1: one scope gate across every dispatch path), and [Filtering dispatch by intake source](../../tools/tillr-drain/README.md#filtering-dispatch-by-intake-source-dispatch-scope) (`dispatch-scope` CLI surface).

---

## 1. Diagnosis and rejected alternatives

Verified at `95f4102bb80a` on 2026-12-16:

1. **Exact-match roadmap focus in the planner.** In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go), `planWithDetailsWith` and `HeldByDispatchScope` read `dispatch_roadmap_focus` via `runtimeconfig.ReadDispatchRoadmapFocusFromReader` ([`tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go`](../../tools/tillr-drain/internal/runtimeconfig/runtimeconfig.go)) and pass `dispatchRoadmapSet(dispatchRoadmaps)` to `computeDispatchScopeAdmitted`. `dispatchRoadmapSet` indexes only the literal paths in `dispatchRoadmaps`.
2. **Each child roadmap owns its own `items.roadmap_file`.** In [`tools/tillr-item/item/sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go) (`planRoadmapRanks`) and [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) (`collectRoutedDesigns`), links whose target satisfies `isRoadmap(target) || isRoadmap(target, in.Roadmaps)` are skipped for item and design ownership. Child-roadmap items therefore retain the child's path in `items.roadmap_file`.
3. **Store-only planner boundary.** `planner.Plan` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) is a pure function of store rows, the tick, and the questions source, with no filesystem reads or subprocesses. [Queue persistence](../reference/tillr-queue-persistence.md#what-lives-in-git-vs-the-store) places tracked Markdown parsing in `tillr item sync`, which projects sync observations (`item_sync_residue`, `design_without_item`) into `.tillr/state.db` at loop startup, on `refs/heads/main` advance, and on demand. Moreover, `HeldByDispatchScope(r *store.Reader, itemID string)` accepts only `*store.Reader` and `itemID`, so it has neither a repository `root` nor a `QuestionSource`.
4. **No link table exists today.** Running `rg 'roadmap_links' tools/tillr-item/schema/schema.go` at `95f4102bb80a` on 2026-12-16 returns no matches. Meanwhile, `vantage.VantageQuestions` in [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go) invokes Vantage (the external Markdown indexer) for design-document presence and open questions (`DocumentQuestions`), whereas `tillr-item` already parses roadmap links directly in Go (`roadmapSections`, `linkWithTitle`, `isReferenceLinkTitle`, `roadmapLink`).

### Rejected alternatives

- **Shell out to `uvx vantage-check` from `planner.Plan`:** Rejected because it adds a subprocess to a pure store-read path, fails when Vantage is unavailable, and disagrees with `tillr-item`'s own roadmap parser.
- **Read roadmap Markdown files from disk inside `planner`:** Rejected because it duplicates `tillr-item`'s fence, section, and link parsing inside `tillr-drain`, breaks `HeldByDispatchScope`'s store-only signature, and reads uncommitted working-tree files rather than synced trunk state.
- **Expand links eagerly inside `dispatchScopeFace` and store children in `dispatch_roadmap_focus`:** Rejected because it freezes stale link lists at CLI invocation time, drifts silently when parent roadmaps change on `main`, and erases the distinction between operator-chosen roots and linked children.
- **Overwrite child items' `items.roadmap_file` with the parent roadmap path during sync:** Rejected because focusing a child roadmap directly would stop working, and a child shared by two parents has no single parent.

---

## 2. Store projection of `roadmap_links` (`D-DLR1`, `D-DLR2`)

### 2.1 Schema and store export (`D-DLR1`)

Add `roadmap_links` to the SQLite table definitions (`ItemDDL`) in [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) beside `design_without_item` and `document_dependencies`:

```sql
CREATE TABLE IF NOT EXISTS roadmap_links (
  parent_roadmap TEXT NOT NULL,
  child_roadmap  TEXT NOT NULL,
  PRIMARY KEY (parent_roadmap, child_roadmap)
);
```

- **Normalized paths:** Both `parent_roadmap` and `child_roadmap` hold clean forward-slash repository-relative paths normalized identically to `items.roadmap_file`.
- **Snapshot parity:** Include `roadmap_links` in `QueueExportPayload`, `Export`, and `Import` (`restoreSecondaryTables`) in [`tools/tillr-item/item/export.go`](../../tools/tillr-item/item/export.go), beside `design_without_item` and `document_dependencies`. `Export` guards the query with `tableExists(r, "roadmap_links")` from [`tools/tillr-item/item/amendment.go`](../../tools/tillr-item/item/amendment.go) so older stores without the table export cleanly, and reads rows ordered by `parent_roadmap ASC, child_roadmap ASC`. `Import` inserts rows with `ON CONFLICT(parent_roadmap, child_roadmap) DO NOTHING`.
- **Backward-compatible reader:** Expose `ReadRoadmapLinks(r *store.Reader) (map[string][]string, error)` in `tools/tillr-item/item/`, returning each `parent_roadmap` mapped to a sorted slice of `child_roadmap` paths. Guard the query with `tableExists(r, "roadmap_links")` (the same legacy-store compatibility pattern as `hasItemsColumn` in [`tools/tillr-drain/internal/planner/hooks.go`](../../tools/tillr-drain/internal/planner/hooks.go)). Return an empty map and `nil` error when `r == nil` or the table does not exist so older and minimal test stores degrade safely to exact-match focus.

### 2.2 Link extraction and section filtering (`D-DLR2`)

Add a pure extraction helper (such as `extractRoadmapLinks(in SyncInput) []RoadmapLink`) in [`tools/tillr-item/item/sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go) (or a sibling file in `tools/tillr-item/item/`) and project its output inside `Sync` in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) within the same write transaction:

1. **Build the known synced roadmap set (`knownRoadmaps`):**
   - When `len(in.Roadmaps) > 0` (configured or scoped roadmap sync, see [Queue persistence: Scoped roadmaps](../reference/tillr-queue-persistence.md#scoped-roadmaps-import-filter-and-skipped-block-report-d-qp13)): normalize every path in `in.Roadmaps` as a clean forward-slash path. This supports configured roadmaps outside `docs/` and filenames not literally named `roadmap.md`, matching `ReadRoadmapDocuments` in [`tools/tillr-item/item/sync_scope.go`](../../tools/tillr-item/item/sync_scope.go).
   - When `!in.Partial && len(in.Roadmaps) == 0` (unscoped whole sync): include every `doc.Path` in `in.Documents` satisfying `isRoadmap(doc.Path)`.
   - When `in.Partial && len(in.Roadmaps) == 0` (partial sync without configured roadmaps): leave `roadmap_links` untouched, matching how `Sync` treats partial syncs without selected roadmaps.
2. **Walk each known roadmap document:**
   - For each `doc` in `in.Documents` present in `knownRoadmaps`, walk prose with `roadmapSections(doc, func(_ int, text string, inParked, inExcluded bool) { ... })` from [`tools/tillr-item/item/sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go).
   - `roadmapSections` skips fenced code blocks. Skip lines where `inParked` is true (`Icebox`, `Exploration`) or `inExcluded` is true (`What this page does not cover`, `What this file does not cover`, `Reference`) so parked or excluded mentions never pull another roadmap into active dispatch focus.
   - Match Markdown links with `linkWithTitle.FindAllStringSubmatch(text, -1)` (from [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go)) and skip matches where `isReferenceLinkTitle(m)` (from [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go)) is true (explicit `"reference"` link title).
   - Strip any optional `?query` suffix from `m[1]` before passing it to `roadmapLink(doc.Path, rawTarget)` (from [`tools/tillr-item/item/sync_roadmap.go`](../../tools/tillr-item/item/sync_roadmap.go)), which rejects URL schemes containing `:`, `#`-only anchors, and leading `/`, strips `#fragment`, and resolves relative to `path.Dir(doc.Path)`.
   - Ignore any resolved target that is empty, `"."`, `".."`, starts with `"../"` (escaping repository root), equals `doc.Path` (self-link), or is not in `knownRoadmaps` (missing files, external URLs, design docs, and non-roadmap files).
3. **Replace rows in one transaction:**
   - When `len(in.Roadmaps) > 0` or `!in.Partial`, run `DELETE FROM roadmap_links` followed by sorted, deduplicated `INSERT INTO roadmap_links (parent_roadmap, child_roadmap) VALUES (?, ?)` inside `Sync`'s SQLite write transaction. Deleting a link from a parent roadmap or removing a roadmap from `[sync] roadmaps` immediately clears stale rows on the next sync.
4. **Preserve item ownership:**
   - `planRoadmapRanks` and `collectRoutedDesigns` keep skipping roadmap-to-roadmap links when assigning item blocks, design docs, and companion plans. Each item keeps its direct governing roadmap in `items.roadmap_file`, so focusing a child roadmap directly admits only that child and its own descendants, never its parent.

---

## 3. Planner transitive closure and operator surfaces (`D-DLR3`, `D-DLR4`)

### 3.1 Cycle-safe transitive closure in `planner` (`D-DLR3`)

In [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go):

1. **Shared closure helper:** Export `ExpandDispatchRoadmapSet(roots []string, links map[string][]string) map[string]bool` (and keep or delegate from `dispatchRoadmapSet`):
   - Return `nil` when `len(roots) == 0`, preserving exact existing behavior when no roadmap focus is active.
   - Seed `visited := make(map[string]bool, len(roots))` and a first-in, first-out worklist queue with each non-empty path in `roots`.
   - Perform breadth-first search: while the queue is non-empty, pop `cur` from the front, and for each `child` in `links[cur]`, if `child != ""` and `!visited[child]`, set `visited[child] = true` and append `child` to the queue.
   - Return `visited`. Each roadmap is visited at most once, so execution terminates in time linear in the number of roadmaps and links even with arbitrary cycles.
2. **One read path for `Plan` and `HeldByDispatchScope`:**
   - In `planWithDetailsWith`, when `len(dispatchRoadmaps) > 0`, call `item.ReadRoadmapLinks(r)` inside the same read transaction that reads `dispatchRoadmaps`, and pass `ExpandDispatchRoadmapSet(dispatchRoadmaps, roadmapLinks)` to `computeDispatchScopeAdmitted`.
   - In `HeldByDispatchScope(r *store.Reader, itemID string)`, when `len(dispatchRoadmaps) > 0`, call `item.ReadRoadmapLinks(r)` and pass `ExpandDispatchRoadmapSet(dispatchRoadmaps, roadmapLinks)` to `computeDispatchScopeAdmitted`.
   - Wrap any unexpected SQL read error with `storelog.ReadFailure(err)`, matching `ReadDispatchRoadmapFocusFromReader`.
3. **Unchanged admission and hold semantics:**
   - `computeDispatchScopeAdmitted` seeds every open item whose `it.RoadmapFile` belongs to the expanded `roadmapSet`, then runs its existing fixed-point expansion (repeating until no further items are added) over `item_edges` (`blocked_by`, `after`), `item_splits`, and `item_followups`.
   - Items from unlinked roadmaps remain outside `roadmapSet` (`otherRoadmap == true`) and stay paused under `intake-source-paused: <source>` unless pulled in by item-level dependency or descendant closure or manually unpaused via `--unpause`.
   - Alert triage in [`tools/tillr-drain/drain/alert_triage.go`](../../tools/tillr-drain/drain/alert_triage.go) (`dispatchAlertTriage` and `dispatchOutsideWorkTriage`) passes `dispatchRoadmaps` only to `runtimeconfig.EffectiveDispatchIntakeSources`; no change is needed there.

### 3.2 `dispatch-scope --status`, README, and pack mirror (`D-DLR4`)

1. **Keep `dispatch_roadmap_focus` root-only:** `runtimeconfig.DispatchRoadmapFocus` continues storing only the operator-supplied `--roadmap` paths normalized by `normalizeRoadmapPath`. `tillr-item sync` never mutates `drain_runtime_config`.
2. **Surface linked children in [`tools/tillr-drain/dispatch_scope_face.go`](../../tools/tillr-drain/dispatch_scope_face.go):**
   - Add `LinkedRoadmaps []string` (`json:"linked_roadmaps,omitempty"`) to `dispatchScopeOutput`.
   - When `len(roadmaps) > 0` and the store file exists, open the store read-only (`store.OpenRead`), call `item.ReadRoadmapLinks`, expand via `planner.ExpandDispatchRoadmapSet`, and populate `out.LinkedRoadmaps` with all reached paths not already in `roadmaps` in sorted order (empty and omitted in JSON when none).
   - Keep the existing `dispatch-scope: roadmap focus: <roots> (other roadmaps paused)` output line unchanged. When `len(out.LinkedRoadmaps) > 0`, print an additional line `dispatch-scope: linked child roadmaps: <comma-separated list>` so `--status` and `--roadmap <parent>` immediately show the effective transitive scope.
3. **Documentation and pack mirror:**
   - Update the `--roadmap <path>` bullet in [Filtering dispatch by intake source](../../tools/tillr-drain/README.md#filtering-dispatch-by-intake-source-dispatch-scope) to explain transitive inclusion of synced Markdown-linked child roadmaps, safe ignoring of missing, external, and non-roadmap links, cycle safety, and continued pausing of unlinked roadmaps.
   - Mirror all modified `tools/tillr-item/` and `tools/tillr-drain/` files into `yolo-packs/tillr/files/local/share/tillr/` via `just pack-sync`, because [`tools/tillr/modules/modules.json`](../../tools/tillr/modules/modules.json) marks both modules `"mirrored": true`.

---

## 4. State ownership, failure modes, and verification

- **Single writer:** `tillr-item sync` (`Sync`) is the sole writer of `roadmap_links` inside its SQLite write transaction, serialized by `tillr-drain`'s store write turn during loop sync. `planner.Plan`, `HeldByDispatchScope`, and `dispatchScopeFace` are read-only consumers.
- **Degenerate inputs and fail-safe bounds:**
  - *Parent-child cycle (`A -> B -> A`), longer cycle (`A -> B -> C -> A`), or self-link (`A -> A`):* `Sync` drops self-links; `ExpandDispatchRoadmapSet` checks `visited` before enqueuing and terminates cleanly without error.
  - *Multi-hop chain (`A -> B -> C`):* focusing `A` admits `A`, `B`, and `C`; focusing `B` admits `B` and `C` (not `A`); focusing `C` admits only `C`.
  - *Missing file, external URL (`https://...`), fragment-only link (`#section`), non-roadmap document, or path escaping repository root (`../../../../outside.md`):* silently ignored during `Sync`; never breaks sync or planning.
  - *Links inside fenced code blocks, parked sections (`Icebox`, `Exploration`), excluded sections (`What this page does not cover`, `What this file does not cover`, `Reference`), or carrying link title `"reference"`:* ignored during `Sync`.
  - *Legacy store lacking `roadmap_links`:* `ReadRoadmapLinks` sees the table absent in SQLite's schema catalog (`sqlite_master`) and returns an empty map with `nil` error; exact-match focus keeps working.
  - *Focused roadmap with zero linked children:* `ExpandDispatchRoadmapSet` keeps the focused root in `visited` and `LinkedRoadmaps` stays empty.
- **Forbidden behaviors:**
  - Never shell out to `uvx vantage-check` or read roadmap Markdown files from disk inside `planner.Plan` or `HeldByDispatchScope`.
  - Never overwrite `items.roadmap_file` on a child roadmap's items with a parent roadmap's path.
  - Never write expanded child roadmaps into `dispatch_roadmap_focus` in `drain_runtime_config`.
- **Required build verification:**
  - *Sync tests (`tools/tillr-item/item/`):* relative parent-to-child links (including cross-directory relative paths and `#fragment` suffixes), multi-hop chains, parent-child cycles and self-links, ignored missing/external/non-roadmap/escaping/fenced/parked/excluded/reference-titled links, stale-edge deletion on resync, and `Export`/`Import` round-trip of `roadmap_links`.
  - *Planner tests ([`tools/tillr-drain/internal/planner/dispatch_scope_test.go`](../../tools/tillr-drain/internal/planner/dispatch_scope_test.go)):* `Plan` and `HeldByDispatchScope` admitting parent, direct child, and transitive grandchild items (with their `blocked_by`, `after`, split, and followup closure), holding unlinked roadmaps under `intake-source-paused: <source>`, terminating cleanly on parent-child cycles, and degrading cleanly on a store without `roadmap_links`.
  - *CLI and mirror tests ([`tools/tillr-drain/dispatch_scope_test.go`](../../tools/tillr-drain/dispatch_scope_test.go)):* `dispatch-scope --roadmap <parent>` and `--status` (text and `--json`) reporting `roadmaps` and `linked_roadmaps`, plus `just pack-sync-test` passing after mirroring.

---

## 5. Decision Ledger

All entries below are **designer's decisions** (synthesized from filed request `item-request-df202abd5d` and standing repository architecture on 2026-12-16), not owner rulings. The owner may overturn any entry.

| ID | Decision | Provenance | Basis and rejected alternatives |
| :--- | :--- | :--- | :--- |
| <a id="D-DLR1"></a>`D-DLR1` | **Persist directed roadmap-to-roadmap links in SQLite table `roadmap_links(parent_roadmap, child_roadmap)` projected in one transaction by `tillr-item sync`, round-tripped by `Export`/`Import`, and guarded by `tableExists` on read.** | Designer (answering `conflict-run-item-request-df202abd5d-a1-n1` on filed request `item-request-df202abd5d`), 2026-12-16 | Preserves [Queue persistence](../reference/tillr-queue-persistence.md#what-lives-in-git-vs-the-store)'s sync-projection boundary, keeps `planner.Plan` pure, and keeps `HeldByDispatchScope`'s store-only signature. Rejected shelling out to `uvx vantage-check` and reading Markdown from disk inside `planner`. |
| <a id="D-DLR2"></a>`D-DLR2` | **Extract `roadmap_links` using `tillr-item`'s existing `roadmapSections`, `linkWithTitle`, `isReferenceLinkTitle`, and `roadmapLink` helpers, accepting only targets in `knownRoadmaps` and skipping fenced, parked, excluded, `"reference"`-titled, self, external, missing, escaping, and non-roadmap links.** Keep each item's `items.roadmap_file` set to its direct governing roadmap. | Designer (from filed request `item-request-df202abd5d`), 2026-12-16 | Reuses the single roadmap Markdown parser enforced by `planRoadmapRanks` and `collectRoutedDesigns`, handles cross-directory configured roadmaps, and keeps `--roadmap <child>` directional. Rejected overwriting child items' `items.roadmap_file` with the parent path. |
| <a id="D-DLR3"></a>`D-DLR3` | **Expand `dispatch_roadmap_focus` via cycle-safe breadth-first search (`ExpandDispatchRoadmapSet`) over `roadmap_links` in both `planWithDetailsWith` and `HeldByDispatchScope`, leaving `computeDispatchScopeAdmitted`'s item-level closure and `intake-source-paused` holds unchanged.** | Designer (from filed request `item-request-df202abd5d`), 2026-12-16 | Keeps `Plan` and `HeldByDispatchScope` aligned, handles cycles safely in linear time, and satisfies [Drain quota-burn and scope controls](./drain-quota-burn-and-scope-controls.md#3-control-1-one-scope-gate-and-separate-system-filings). Rejected separate expansion logic per caller. |
| <a id="D-DLR4"></a>`D-DLR4` | **Keep `dispatch_roadmap_focus` root-only in `drain_runtime_config`, expose reached children in `dispatch-scope` output (`linked_roadmaps` in JSON and an extra status line when non-empty), update [Filtering dispatch by intake source](../../tools/tillr-drain/README.md#filtering-dispatch-by-intake-source-dispatch-scope), and mirror `tools/tillr-item` and `tools/tillr-drain` per [`tools/tillr/modules/modules.json`](../../tools/tillr/modules/modules.json).** | Designer (from filed request `item-request-df202abd5d`), 2026-12-16 | Prevents stale expanded focus lists when roadmap links change on `main` and shows operators the effective scope. Rejected eagerly persisting expanded children into `dispatch_roadmap_focus`. |
