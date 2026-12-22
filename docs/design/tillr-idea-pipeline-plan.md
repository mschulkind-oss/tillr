---
title: "The Idea Pipeline: From Owner Sentence to Landed Commit - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-03
planning-actions: none
depends-on:
  - tillr-idea-pipeline.md
summary: "Two-task implementation plan (ip1–ip2) for tillr-idea-pipeline.md, both unblocked after the 2026-12-02 owner decisions: finish the blocked_by/derived_from store invariant and retire the overturned after edge (ip1), then add lineage wire fields, LineageTree, DependencyGraph styling, status --tree, and graduate the design (ip2)."
vantage:
  status-chip: true
---

# The Idea Pipeline: From Owner Sentence to Landed Commit - implementation plan

**Design:** [`tillr-idea-pipeline.md`](./tillr-idea-pipeline.md)
**Design stamped at:** `47222e3d8fcf6d5902709194b86cd25cbd02aa93`

**Provenance:** Both open questions blocking [Section 8 of the parent design](./tillr-idea-pipeline.md#8-remaining-work) are settled: [`OQ-IP5`](./tillr-idea-pipeline.md#OQ-IP5) was ruled by the owner on 2026-12-02 (overturning [`D-IP7`](./tillr-idea-pipeline.md#D-IP7)) and implemented in [`tools/tillr-item/item/lifecycle.go`](../../tools/tillr-item/item/lifecycle.go) (`refuseOpenDependents`), and [`OQ-RL1`](./tillr-repository-landing-steps-and-item-kinds.md#OQ-RL1) in [`tillr-repository-landing-steps-and-item-kinds.md`](./tillr-repository-landing-steps-and-item-kinds.md) was ruled Option E on 2026-12-02. On current `HEAD`, `items.kind` (`SchemaVersion = 9`) is already present in [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go), [`tools/tillr-item/item/idea.go`](../../tools/tillr-item/item/idea.go) stamps `kind = "idea"` on saved ideas, and [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) reads `it.Kind` from the store.

Both tasks (`ip1` and `ip2`) declare `Waits on questions: none` and run sequentially (`ip1 -> ip2`). The store task finishes the partly landed `derived_from` work and removes the overturned finish-only `after` edge before the observatory and CLI tree surfaces build on the two-kind model.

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
- **Verify:** `go -C tools/tillr-item test ./item -run 'Edge|DerivedFrom|Sync|Place|Migration|Lifecycle' && go -C tools/tillr-store test . -run 'Migration|Edge' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'Plan|Why|Blocker|Edge' && go -C tools/tillr-view test . -run 'Serve|Waiting|DependencyGraph' && go -C tools/tillr test ./store -run 'Migrate|Edge' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) completes the `EdgeKindDerivedFrom = "derived_from"` migration beside `EdgeKindBlockedBy`, permits `blocked_by` and `derived_from` to the same target, and installs `idx_item_derived_parent ON item_edges(item_id) WHERE kind = 'derived_from'`; duplicate lineage parents and lineage cycles are refused with an error naming both items.
  - **c2:** [`tools/tillr-item/item/place.go`](../../tools/tillr-item/item/place.go) and the `tillr-item sync` import path retain the first-import behavior for a `from` target that exists, preserve an existing parent on later sync, and emit nothing for an absent target.
  - **c3:** Every scheduling-dependency reader across [`tools/tillr-item/`](../../tools/tillr-item/), [`tools/tillr-store/`](../../tools/tillr-store/), [`tools/tillr-drain/`](../../tools/tillr-drain/) (preserving `TestArchitecture`), [`tools/tillr-view/`](../../tools/tillr-view/), and [`tools/tillr/`](../../tools/tillr/) selects `blocked_by` only and never treats `derived_from` as a prerequisite. New `after` edges are refused; a migration archives every legacy `after` row in an event and deletes the row, retaining evidence without creating a prerequisite.
  - **c4:** [`tools/tillr-view/testdata/serve-fixture.sql`](../../tools/tillr-view/testdata/serve-fixture.sql) and [`tools/tillr-item/testdata/legacy-autoqa.sql`](../../tools/tillr-item/testdata/legacy-autoqa.sql) exercise the two-kind schema, and migration tests prove pre-change stores retain every prerequisite and lineage edge. `just format` and `just pack-sync` pass.

### Task ip2: Add lineage wire fields, `LineageTree`, `DependencyGraph` styling, `tillr view status --tree`, and graduate design

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ip1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'Show|Derived' && go -C tools/tillr-view test ./... -run 'Snapshot|Item|Tree|Status|DependencyGraph' && npm --prefix tools/tillr-view/web test && uvx vantage-check docs/design/tillr-idea-pipeline.md docs/design/tillr-idea-pipeline-plan.md && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go) (`/api/v1/snapshot` and `/api/v1/items/{id}`) and [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) (`tillr item show`) expose `kind`, `derived_from` (`string | null`), `derived_children` (`string[]`), `resolves_via` (`string[]`), and `question_summary` (`{open, epistemic_state} | null`), returning `epistemic_state: "unreadable"` (never `0 questions`) when `design_doc` is missing or unreadable.
  - **c2:** [`tools/tillr-view/web/src/components/ItemRunPages.tsx`](../../tools/tillr-view/web/src/components/ItemRunPages.tsx) renders `LineageTree` when `derived_from` or `derived_children` is non-empty (hiding empty tree chrome for standalone items), walking up to the root and drawing descendants with connector guides, `kind` chip, three-way state (color, word, glyph), `rank`, held question and Vantage link on held `design` nodes, leaf completion counter, and visible finished ancestors, plus explicit `unknown parent: <id>` (`absent` badge) for missing parents and `deriving items (run live)` for live splits (`working` with `derived_children: []`).
  - **c3:** [`tools/tillr-view/web/src/components/DependencyGraph.tsx`](../../tools/tillr-view/web/src/components/DependencyGraph.tsx) draws `derived_from` in a distinct visual style from `blocked_by` with a legend naming both kinds, and [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go) implements `tillr view status --tree` with counts matching `/api/v1/snapshot`.
  - **c4:** Go and web tests cover the wire fields, unknown-parent root, hidden empty tree, live split, two edge styles, and `--tree` counts; `just format` + `just pack-sync` pass; and [`tillr-idea-pipeline.md`](./tillr-idea-pipeline.md) (updating [Section 5](./tillr-idea-pipeline.md#5-what-is-built-and-what-is-not)) plus this plan graduate to `stage: BUILT` (`status: implemented`) with refreshed `**Design stamped at:**`.
