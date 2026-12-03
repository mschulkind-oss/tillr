---
title: "The Idea Pipeline: From Owner Sentence to Landed Commit — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-03
planning-actions: none
depends-on:
  - tillr-idea-pipeline.md
summary: "Two-task implementation plan (ip1–ip2) for tillr-idea-pipeline.md, both unblocked (Waits on questions: none) after OQ-IP5 (2026-12-02, overturning D-IP7) and OQ-RL1 (Option E, 2026-12-02) were settled and items.kind (SchemaVersion = 8) plus OQ-IP5 close/dependency rules landed: typed derived_from lineage edge and sync/reader filtering (ip1), and lineage wire fields, LineageTree, DependencyGraph styling, status --tree, and design graduation (ip2)."
vantage:
  status-chip: true
---

# The Idea Pipeline: From Owner Sentence to Landed Commit — implementation plan

**Design:** [`tillr-idea-pipeline.md`](./tillr-idea-pipeline.md)
**Design stamped at:** `47222e3d8fcf6d5902709194b86cd25cbd02aa93`

**Provenance:** Both open questions blocking [Section 8 of the parent design](./tillr-idea-pipeline.md#8-remaining-work) are settled: [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) was ruled by the owner on 2026-12-02 (overturning [`D-IP7`](./tillr-idea-pipeline.md#D-IP7)) and implemented in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go) (`refuseOpenDependents`), and [`OQ-RL1`](./tillr-repository-landing-steps-and-item-kinds.md#OQ-RL1) in [`tillr-repository-landing-steps-and-item-kinds.md`](./tillr-repository-landing-steps-and-item-kinds.md) was ruled Option E on 2026-12-02. On current `HEAD`, `items.kind` (`SchemaVersion = 8`) is already present in [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go), [`tools/tillr-item/item/idea.go`](../../tools/tillr-item/item/idea.go) stamps `kind = "idea"` on saved ideas, and [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) reads `it.Kind` from the store.

Both tasks (`ip1` and `ip2`) declare `Waits on questions: none` and run sequentially (`ip1 -> ip2`) so the `derived_from` schema migration, sync writer, and scheduling-reader filters land before the observatory and CLI tree surfaces build on them.

## Shared repository and architecture constraints

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Task `ip1` touches `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add no new domain `.go` file directly in `tools/tillr-drain/drain/` and add no fields or mutexes to `struct Loop`.
2. **Pack mirror, Go formatting, and `tillrdocs` (`just format` and `just pack-sync`).** Stage any newly created files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` matches `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md` (`CheckNoFlagTable` in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)).
3. **Companion stamp stability.** Task `ip1` must **not** edit [`tillr-idea-pipeline.md`](./tillr-idea-pipeline.md), keeping `**Design stamped at:**` valid while `ip2` waits; Task `ip2` graduates both [`tillr-idea-pipeline.md`](./tillr-idea-pipeline.md) (updating [Section 5](./tillr-idea-pipeline.md#5-what-is-built-and-what-is-not)) and this plan to `stage: BUILT` (`status: implemented`) and refreshes `**Design stamped at:**` in the same commit.

## Tasks

### Task ip1: Add typed `derived_from` lineage edges to `item_edges`, sync, and scheduling readers

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'Edge|DerivedFrom|Sync|Place|Migration|Lifecycle' && go -C tools/tillr-store test ./... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Plan|Why|Blocker|Edge' && go -C tools/tillr-view test ./... -run 'Serve|Waiting|DependencyGraph' && go -C tools/tillr test ./store -run 'Migrate|Edge' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) defines `EdgeKindDerivedFrom = "derived_from"` on `item_edges` alongside `EdgeKindBlockedBy`, migrates `item_edges` so an item can hold both a `blocked_by` edge and a `derived_from` edge to the same or different targets without primary-key collision, and adds the partial unique index `idx_item_derived_parent ON item_edges(item_id) WHERE kind = 'derived_from'`; adding a second `derived_from` edge or any `derived_from` cycle is refused with an error naming both items.
  - **c2:** [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go) and the `tillr-item sync` import path write `derived_from` once on first import from a block's `from` attribute when the named target exists in the store; subsequent syncs never rewrite an existing `derived_from` edge, and a `from` naming an absent item writes nothing and emits no finding.
  - **c3:** Every scheduling-dependency reader across [`tools/tillr-item/`](../../tools/tillr-item/), [`tools/tillr-store/`](../../tools/tillr-store/), [`tools/tillr-drain/`](../../tools/tillr-drain/) (preserving `TestArchitecture`), [`tools/tillr-view/`](../../tools/tillr-view/), and [`tools/tillr/`](../../tools/tillr/) filters out `derived_from` so scheduling, waiting projections, and `refuseOpenDependents` in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go) never gate on `derived_from`.
  - **c4:** [`tools/tillr-view/testdata/serve-fixture.sql`](../../tools/tillr-view/testdata/serve-fixture.sql) and [`tools/tillr-item/testdata/legacy-autoqa.sql`](../../tools/tillr-item/testdata/legacy-autoqa.sql) are updated for the `item_edges` schema, migration and dependency-preservation tests verify pre-change fixture stores keep every dependency intact, and `just format` + `just pack-sync` pass.

### Task ip2: Add lineage wire fields, `LineageTree`, `DependencyGraph` styling, `tillr view status --tree`, and graduate design

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ip1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'Show|Derived' && go -C tools/tillr-view test ./... -run 'Snapshot|Item|Tree|Status|DependencyGraph' && npm --prefix tools/tillr-view/web test && uvx vantage-check docs/design/tillr-idea-pipeline.md docs/design/tillr-idea-pipeline-plan.md && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) (`/api/v1/snapshot` and `/api/v1/items/{id}`) and [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) (`tillr item show`) expose `kind`, `derived_from` (`string | null`), `derived_children` (`string[]`), `resolves_via` (`string[]`), and `question_summary` (`{open, epistemic_state} | null`), returning `epistemic_state: "unreadable"` (never `0 questions`) when `design_doc` is missing or unreadable.
  - **c2:** [`tools/tillr-view/web/src/components/ItemRunPages.tsx`](../../tools/tillr-view/web/src/components/ItemRunPages.tsx) renders `LineageTree` when `derived_from` or `derived_children` is non-empty (hiding empty tree chrome for standalone items), walking up to the root and drawing descendants with connector guides, `kind` chip, three-way state (color, word, glyph), `rank`, held question and Vantage link on held `design` nodes, leaf completion counter, and visible finished ancestors, plus explicit `unknown parent: <id>` (`absent` badge) for missing parents and `deriving items (run live)` for live splits (`working` with `derived_children: []`).
  - **c3:** [`tools/tillr-view/web/src/components/DependencyGraph.tsx`](../../tools/tillr-view/web/src/components/DependencyGraph.tsx) draws `derived_from` edges in a distinct visual style from scheduling edges with a legend naming each edge kind, and [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go) implements `tillr view status --tree` with counts matching `/api/v1/snapshot`.
  - **c4:** Go and web tests cover the wire fields, unknown-parent root, hidden empty tree, live split, two edge styles, and `--tree` counts; `just format` + `just pack-sync` pass; and [`tillr-idea-pipeline.md`](./tillr-idea-pipeline.md) (updating [Section 5](./tillr-idea-pipeline.md#5-what-is-built-and-what-is-not)) plus this plan graduate to `stage: BUILT` (`status: implemented`) with refreshed `**Design stamped at:**`.
