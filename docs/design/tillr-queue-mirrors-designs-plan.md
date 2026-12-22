---
title: "The queue mirrors the roadmap's outstanding designs - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - tillr-queue-mirrors-designs.md
summary: "Six-task implementation plan for the remaining Slice 5 cutover and the completed work it rests on: cancel the superseded path-rule tasks, record the landed operational parity, retire the final live declaration and its one-way guard, delete item- and drain-side comment machinery without leaving a broken dependency between commits, then remove residue plumbing and graduate the design."
vantage:
  status-chip: true
---

# The queue mirrors the roadmap's outstanding designs - implementation plan

**Design:** [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md)
**Design stamped at:** `5e23a4b0a0cdccecfe02c81b5b28e41c3fb32c34`
**Tree surveyed at:** `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every remaining task cut, local identifier, seat, dependency edge, verification command, and acceptance criterion below is a designer's decision translating the remaining Slice 5 work in [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md). Every owner question in the parent design is settled, so no active task waits on a question.

The `After:` chain preserves the cutover's safety order: the last live declaration is removed in the same candidate that installs the durable refusal, item-side scanning and every drain caller of its retirement API are deleted together, and only then can residue and view plumbing be removed and the design graduated. Work under `tools/tillr*` includes its `yolo-packs/tillr/` mirror and runs `just format` and `just pack-sync` in the landing commit.

## Ground truth on `HEAD`

Slices 1 through 4 are built. Their implementation is visible in `tools/tillr-item/item/sync_design.go`, `companion_plan.go`, `companion_sync.go`, and the corresponding drain and view surfaces. The earlier plan tasks resolve as follows:

- `qm1` and `qm2` originally added the `plan-task-missing-path` rule and drain-side path validation. Their commits (`2fd67b4e`, `e9604b8e`) landed, but `488114e7` removed the brittle path-rule machinery. [`D-QM24`](./tillr-queue-mirrors-designs.md#decision-ledger) now defines the surviving structural/current-tree companion-plan validation. These two historical tasks are cancelled rather than re-filed on a cold store.
- `qm3` landed as `3bce1f67`: `icebox` has the `parked` hold class, `why` puts design holds first, sync reports mirrored roadmaps and companion-plan counts, and waiting renders parked and quiet states.
- Slice 5 remains unbuilt. [`docs/design/tillr-autoqa.md`](./tillr-autoqa.md) still carries the final live item declaration. `tools/tillr-item` still scans item comments through `docshare` and `parseItemBlocks`; `tools/tillr-drain` still performs post-landing retirement; `tools/tillr-view` still reports comment residue; `packdocs` still neutralizes directives; and the deny-list still protects `item-declaration`.
- [`OQ-PR9`](../tillr/decision-provenance-review.md#OQ-PR9) is settled to Icebox-only parking, but `parkedSections` and legacy intake helpers still include `Exploration`. That drift belongs to the same cutover.

The remaining tasks are sequential because removing the scanner before its last input and one-way refusal are in place would lose live work, and drain/view residue deletion depends on the item-side reader being gone.

## Shared repository constraints and traps

1. Work under `tools/tillr*` runs `just format` and `just pack-sync` in the same commit. Stage newly created files before formatting.
2. Do not edit or remove an item directive before the same candidate enforces the replacement one-way rule. The current `item-declaration` deny-list entry deliberately blocks that edit until `qm4` replaces it.
3. `tools/tillr-item/docshare` currently also hosts neutral Markdown readers. Move only those neutral readers before deleting the package; keep no comment-scanning API behind a renamed package.
4. Do not delete `RetireItemBlock` in an item-side commit while any drain package still calls it. The task that removes the API must also remove all production callers and compile `tools/tillr-drain/drain`.
5. Do not add a new top-level domain file in `tools/tillr-drain/drain/`: pass `TestArchitecture` and place neutral helpers in an internal package or an existing bridge alias.
6. `tillr item sync` remains a store-only reconciliation. It never edits Markdown; the build tasks delete legacy store import machinery rather than replacing it with another Markdown scanner.
7. Tasks use targeted verification. Leave package-wide and landing gate regressions to the landing gate.
8. Tasks `qm1` through `qm5` must not edit [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md); `qm6` graduates both documents and refreshes this plan's design blob stamp after the design edit.

## Tasks

### Task qm1: Add and exercise the original companion-plan path rule

The original implementation task is retained only as history for the already-landed wave.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Cancelled by ruling:** `tillr-queue-mirrors-designs.md#D-QM24` - the brittle `plan-task-missing-path` rule was removed in `488114e7`; the surviving structural/current-tree validator is built.
- **Criteria:**
  - **c1:** No new piece is filed for this historical task; `D-QM24` records the current validation contract.

### Task qm2: Exercise the original drain-side path validation

The original drain integration accompanied the removed path rule and is not current work.

- **After:** qm1
- **Seat:** build
- **Waits on questions:** none
- **Cancelled by ruling:** `tillr-queue-mirrors-designs.md#D-QM24` - candidate/head validation remains only for the surviving companion-plan structural checks.
- **Criteria:**
  - **c1:** No new piece is filed for this historical task; `ValidateCompanionPlans` continues to validate the current rule set.

### Task qm3: Align parked holds and operational reporting

The operational parity work landed in `3bce1f67` and remains in the plan as completed evidence.

- **After:** qm2
- **Seat:** build
- **Waits on questions:** none
- **Cancelled by ruling:** `tillr-queue-mirrors-designs.md#D-QM14` - completed by `3bce1f67` on trunk; the criteria are evidence for the remaining Slice 5 tasks, not work to dispatch again.
- **Criteria:**
  - **c1:** `icebox` is a `parked` hold; document holds precede loop-wide holds in `why`.
  - **c2:** Sync reports mirrored roadmaps and companion-plan `DECIDED`/`SKETCH` counts, and waiting renders parked and quiet states.

### Task qm4: Finish Icebox-only parking and retire the last live item declaration

Replace the legacy protected declaration with the durable one-way rule and align the remaining Icebox switch with the settled owner ruling.

- **After:** qm3
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'Sync|Parking|DenyList' && go -C tools/tillr-drain test ./internal/boundary -run 'DenyList' && go -C tools/gate test . -run 'Roadmap|Comment' && go run -C tools/tillr ./cmd/tillr-docs-check && uvx vantage-check docs/design/tillr-autoqa.md docs/reference/tillr-queue-persistence.md docs/design/tillr-intake-paths.md && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`docs/design/tillr-autoqa.md`](./tillr-autoqa.md) removes the sole live unfenced item declaration and its criterion block; its mirrored design item is the replacement. [`docs/reference/tillr-queue-persistence.md`](../reference/tillr-queue-persistence.md) and [`docs/design/tillr-intake-paths.md`](./tillr-intake-paths.md) describe companion plans and `tillr item request`, not live document declarations.
  - **c2:** The `item-declaration` content entry is removed from [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json) and its request/boundary validators, while `tillr-docs` refuses newly added or retained unfenced `<!-- tillr:` comments under `docs/` and permits fenced specimens. [`tools/gate/roadmap_sections.go`](../../tools/gate/roadmap_sections.go) no longer exempts `<!-- tillr:` lines.
  - **c3:** [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) and the drain's roadmap parking parser recognize only Icebox-starting headings as parked, with tests proving an `Exploration` heading is on the active spine. [`D-QM2`](./tillr-queue-mirrors-designs.md#decision-ledger), [`D-QM11`](./tillr-queue-mirrors-designs.md#decision-ledger), and the settled [`OQ-PR9`](../tillr/decision-provenance-review.md#OQ-PR9) agree.
  - **c4:** `just format` and `just pack-sync` pass; all changed `tools/tillr*` files have matching pack copies.

### Task qm5: Delete item-side HTML comment machinery and every drain caller

Remove the legacy declaration reader only after `qm4` has migrated its last live input and installed the refusal rule. This task owns both the item API deletion and the drain call removal so it cannot land an uncompilable intermediate commit.

- **After:** qm4
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item ./intakemeta ./internal/cli -run 'Sync|Body|Companion|Retire|Reconcile|OwnerQuestion|Prose|DenyList' && go -C tools/tillr-drain build ./drain && go -C tools/tillr-drain test ./internal/docintake ./internal/boundary -run 'Request|Idea|DenyList|Roadmap' && go -C tools/tillr test ./packdocs -run 'Pack|Directive|Declared|Snapshot|Rewrite' && go -C tools/tillr-view test . -run 'Roadmap|Why|Rollup' && go run -C tools/tillr ./cmd/tillr-docs-check && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Neutral document/fence/path helpers still needed by sync, doc intake, or view move out of [`tools/tillr-item/docshare/`](../../tools/tillr-item/docshare/); every caller is updated. The package is then deleted, including its scanner-specific `Start`, `AttributePattern`, `Declared`, and `Sharing` machinery.
  - **c2:** `parseItemBlocks`, [`RetireItemBlock`](../../tools/tillr-item/item/retire.go), the `reconcile` CLI face and its item files, `owner_question.go`, `prose.go`, `prose_rewrite.go`, and `design_without_item.go` are deleted. `tillr item sync` reads configured roadmaps plus `DECIDED` companion plans only; its public README describes that remaining intake.
  - **c3:** In the same candidate, [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go) no longer calls `RetireItemBlock` or creates document-retirement maintenance, and the `RetireItemBlock`-based exemption in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) is removed. Every production caller of the deleted API is gone before `go -C tools/tillr-drain build ./drain` compiles the affected package.
  - **c4:** [`tools/tillr/packdocs/packdocs.go`](../../tools/tillr/packdocs/packdocs.go) stops neutralizing `<!-- tillr:` directives, excludes `*-plan.md` from delivered snapshots, and updates its tests and delivered-copy banner.
  - **c5:** Targeted item, intake, view, packdocs, and docs checks pass; `just format` and `just pack-sync` pass with `go -C tools/tillr-drain build ./drain` proving that no caller outlives the removed API.

### Task qm6: Delete drain/view retirement residue and graduate the design

Remove the consumers left behind by the item-side deletion, then record the fully verified terminal state in both documents.

- **After:** qm5
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/desk ./internal/docintake -run 'DesignAnswer|Blocked|Sync|Request|Idea' && go -C tools/tillr-view test . -run 'Status|Waiting|Triage|Residue' && go run -C tools/tillr ./cmd/tillr-docs-check && uvx vantage-check docs/design/tillr-queue-mirrors-designs.md docs/design/tillr-queue-mirrors-designs-plan.md && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Remaining post-landing retirement events, recovery fields, and exemptions are deleted from the drain. Design/task answers resolve companion-plan `### Task <id>:` headings instead of an HTML block marker. Request and idea definition checks no longer diff declaration block IDs.
  - **c2:** Obsolete `stale_doc_blocks` and `unshared_open` schema, sync, export, status, README, and view counter plumbing is removed or migrated to the surviving skipped-roadmap visibility introduced by `D-QM15`.
  - **c3:** A repository search scoped to tracked `docs/`, `tools/`, `config/tillr/`, and `yolo-packs/` finds no live parser, import path, deny rule, retirement commit, or residue counter for `<!-- tillr: item` declarations; fenced documentation examples are the only allowed occurrences.
  - **c4:** [`docs/design/tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md) and this plan move to `status: implemented`, `stage: BUILT`, with the `updated` date, completion evidence, Decision Ledger `Built` marks, `MEASURED:`/`UNMEASURED:` note, and a refreshed `**Design stamped at:**` carrying the Git blob SHA of the design after its graduation edit. The final task's verification commands pass along with `just format` and `just pack-sync`.
