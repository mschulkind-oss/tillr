---
title: "Work reaches tillr through several doors, and every door ends in the same shape - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - tillr-intake-paths.md
summary: "Five-task implementation plan (in1–in5) for docs/design/tillr-intake-paths.md: Tasks in1 (364f5ad2, extended with alert-triage in e6086e3a and retired from active dispatch under D-IN7), in2 (23e4a8c5), and in5 (894789dd) are built on HEAD; Tasks in3 (replace surviving id-prefix door checks) and in4 (retire the missing-block triage route and update the saved-idea turn's finishing rule) remain unbuilt and wait on zero open questions."
vantage:
  status-chip: true
---

# Work reaches tillr through several doors, and every door ends in the same shape - implementation plan

**Design:** [`tillr-intake-paths.md`](./tillr-intake-paths.md)
**Design stamped at:** `8db2cbf5cd79800f47dd12fe6b230b6bb30cbb02`

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`in1` through `in5`), cancellation reconciliation, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-IN1`](./tillr-intake-paths.md#D-IN1)–[`D-IN7`](./tillr-intake-paths.md#D-IN7), plus [`OQ-IN1`](./tillr-intake-paths.md#OQ-IN1) settled as Option A under the open-question gate) translating [Section 6 of the parent design](./tillr-intake-paths.md#6-how-this-lands). Tasks `in1` (`364f5ad2`, extended with `alert-triage` in `e6086e3a` and retired from active dispatch via `Cancelled by ruling` under [`D-IN7`](./tillr-intake-paths.md#D-IN7)), `in2` (`23e4a8c5`), and `in5` (`894789dd`) are built on `HEAD`. Under [per-step question holds](../reference/tillr-per-step-question-holds.md), the remaining tasks (`in3` and `in4`) wait on zero open questions (`Waits on questions: none`) and are dispatchable per their `After:` edges.

Sequential `After:` edges (`in1 -> in2 -> in3 -> in4`, plus `in1 -> in5`) keep commits small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and avoid concurrent-lane collisions across `tools/tillr-item/`, `tools/tillr-drain/`, `tools/tillr-view/`, and `tools/tillr/definition/`.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `in1`, `in3`, and `in4` touch `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new domain `.go` file directly in `tools/tillr-drain/drain/` (place any new drain helper package under `tools/tillr-drain/internal/<pkg>` with a `// tillr-arch:` header in `doc.go`), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings.
2. **Pack mirror, Go formatting, and `tillrdocs` (`just format` and `just pack-sync`).** Stage any newly created Go files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md` (`CheckNoFlagTable` in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)).
3. **Question-index isolation in Go tests.** `vantage.RunIndexCommand` refuses default `uvx` invocations under `go test`. Tests in `tillr-item` or `tillr-drain` exercising sync or planner paths must pass an explicit `vantage.VantageIndex` or stubbed `QuestionsCmd`.
4. **Companion stamp stability.** Tasks `in1` through `in5` must **not** edit [`tillr-intake-paths.md`](./tillr-intake-paths.md), keeping `**Design stamped at:**` valid while sibling tasks sync.

## Tasks

### Task in1: Add `items.intake_source`, enforce immutability and CLI `apply` restriction, stamp every creation site, and add the backfill rule

Already implemented and verified on trunk (landed in `364f5ad2`, `feat(tillr-item): add items.intake_source, immutability, door stamping, and backfill`; refactored in `23e4a8c5` to extract the shared resolver into `tools/tillr-item/intakemeta`; extended in `e6086e3a` to add `alert-triage` as the eleventh closed-set `intake_source` value and stamp alert-triage filings). Retired from active dispatch via designer reconciliation in response to `conflict-run-item-tillr-intake-paths-in1-a1-n1` so no no-op or regressive build is dispatched.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Cancelled by ruling:** `docs/design/tillr-intake-paths.md#D-IN7` — designer's reconciliation on 2026-12-22 (not an owner ruling; the owner may overturn it): all four criteria (`c1`–`c4`) already landed on trunk in `364f5ad2` (with `intakemeta` extraction in `23e4a8c5` and the eleventh `alert-triage` source added in `e6086e3a`), leaving no remaining repository diff for this task.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item . -run 'IntakeSource|Apply|Sync|Idea|Request|Comment|DocTriage|Split' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/docintake ./internal/triage -run 'Defect|Split|IntakeSource|Apply' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Satisfied on trunk (`364f5ad2`, extended in `e6086e3a`): [`tools/tillr-item/schema/schema.go`](../../tools/tillr-item/schema/schema.go) (imported by [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go)) registers `items.intake_source` (`TEXT NOT NULL DEFAULT ''`) in `ItemDDL` and via `store.RegisterColumn`, and [`tools/tillr-item/item/schema.go`](../../tools/tillr-item/item/schema.go) (`IntakeSources`, `ValidIntakeSource`) and [`tools/tillr-item/intakemeta/intakemeta.go`](../../tools/tillr-item/intakemeta/intakemeta.go) (`Sources`, `Valid`) define the closed eleven-value set (`sync-design`, `sync-plan`, `sync-block`, `idea`, `comment`, `request`, `doc-triage`, `split`, `generated`, `apply`, `alert-triage`) from [`D-IN2`](./tillr-intake-paths.md#4-one-field-records-the-door) (`alert-triage` was added in `e6086e3a`).
  - **c2:** Satisfied on trunk (`364f5ad2`): `ApplyWithReceipt` (wrapped by `Apply` and `ApplyFiledWithSource`) in [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go) writes `intake_source` once at row creation, refuses any later write naming a different value for an existing item as `intake-source-immutable` while leaving the stored value unchanged when an update omits it, and the CLI `apply` handler in [`tools/tillr-item/internal/cli/cli.go`](../../tools/tillr-item/internal/cli/cli.go) (invoked by [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go)) passes `MoveReceipt` with `IntakeSource: item.IntakeSourceApply` and `ReserveApplyIntakeSource: true` so created rows write `apply` and non-`apply` claims are refused as `intake-source-reserved` (while allowing `restatesStoredIntakeSource` on existing-item round trips).
  - **c3:** Satisfied on trunk (`364f5ad2`, refactored in `23e4a8c5`, extended in `e6086e3a`): every in-process item creation site across `tools/tillr-item` (`sync_design.go`, `companion_sync.go`, `sync.go`, `idea.go`, `comments.go`, `request.go`, `doc_triage.go`, `split.go`) and `tools/tillr-drain` (`defect.go`, `trunk.go`, `gate_recovery.go`, `comments.go`, `remote_sync_filing.go`, `alert_triage.go`, `item_fault.go`, and internal filing helpers) stamps its door's `intake_source` in the creation transaction, and the single deterministic backfill function `ResolveWithDeclared` / `Resolve` in [`tools/tillr-item/intakemeta/intakemeta.go`](../../tools/tillr-item/intakemeta/intakemeta.go) (wrapped by `ResolveIntakeSourceWithDeclared` / `ResolveIntakeSource` in [`tools/tillr-item/item/intake_source.go`](../../tools/tillr-item/item/intake_source.go)) returns stored non-empty values unchanged and resolves empty legacy rows in the exact ten-branch first-match order of [Section 4](./tillr-intake-paths.md#4-one-field-records-the-door) (`comment` -> `idea` -> `split` -> `request` -> `doc-triage` -> `sync-design` -> `generated` -> `sync-plan` -> `sync-block` -> `apply`).
  - **c4:** Satisfied on trunk (`364f5ad2`, extended in `e6086e3a`): targeted unit tests cover the closed set, creation stamping across doors, `intake-source-immutable`, `intake-source-reserved`, and every branch of the backfill precedence (including `split` before `request`) in [`tools/tillr-item/item/intake_source_test.go`](../../tools/tillr-item/item/intake_source_test.go) (`TestIntakeSourceSchemaClosedSet`, `TestIntakeSourceApplyImmutability`, `TestIntakeSourceCreationStampingAcrossDoors`, `TestIntakeSourceBackfillPrecedence`), [`tools/tillr-item/intake_source_cli_test.go`](../../tools/tillr-item/intake_source_cli_test.go) (`TestApplyFaceIntakeSourceReserved`), and [`tools/tillr-drain/drain/intake_source_test.go`](../../tools/tillr-drain/drain/intake_source_test.go) (`TestDrainCreationStampsIntakeSourceGenerated`, `TestDrainCreationStampsIntakeSourceAlertTriage`), with pack mirrors synced under `yolo-packs/tillr/files/local/share/tillr/`.

### Task in2: Surface `intake_source` in `tillr item show` and the Observatory item page

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** in1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item . -run 'Show|IntakeSource' && go -C tools/tillr-view test . -run 'Item|IntakeSource|Show' && npm --prefix tools/tillr-view/web test -- --run && npm --prefix tools/tillr-view/web run typecheck && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tillr item show` ([`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go) and [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go)) includes `intake_source` (using the single backfill rule for legacy empty rows) in its structured record and human-readable output, naming the door in words ([Section 4](./tillr-intake-paths.md#4-one-field-records-the-door)).
  - **c2:** The Observatory item API ([`tools/tillr-view/serve.go`](../../tools/tillr-view/serve.go), [`tools/tillr-view/serveread.go`](../../tools/tillr-view/serveread.go), [`tools/tillr-view/payloads.go`](../../tools/tillr-view/payloads.go)) exposes `intake_source` on item responses, and [`tools/tillr-view/web/src/components/ItemRunPages.tsx`](../../tools/tillr-view/web/src/components/ItemRunPages.tsx) / [`tools/tillr-view/web/src/models/types.ts`](../../tools/tillr-view/web/src/models/types.ts) render the door in words on the Item page.
  - **c3:** Go tests in `tools/tillr-item` and `tools/tillr-view` and Vitest tests in `tools/tillr-view/web/` verify `intake_source` output for both stamped and backfilled rows; `just format` and `just pack-sync` pass.

### Task in3: Replace surviving id-prefix and side-table door checks with `intake_source`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** in2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item ./rollup -run 'Sync|Rollup|Comment|Design|IntakeSource' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/docintake ./internal/triage -run 'Design|Comment|Generated|Defect|Why|Plan|Stage|Retire' && go -C tools/tillr-view test . -run 'QuestionRollup|Status|Waiting|Comment' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Non-test Go readers across `tools/tillr`, `tools/tillr-item`, `tools/tillr-drain`, `tools/tillr-view`, and `tools/tillr-watch` that determine an item's door via `IsCommentItem`, `IsGeneratedItem`, `IsDisabledRepairID`, or `strings.HasPrefix(..., "item-design-")` / `isDesignItemID` read `intake_source` (via the single backfill fallback when empty) instead of inspecting item ID prefixes ([Section 4](./tillr-intake-paths.md#4-one-field-records-the-door), `D-IN2`).
  - **c2:** The id-pattern helpers remain only inside the single backfill function (and any id-generation/construction sites that mint new ids), with no regression in mirrored-design, comment-item, generated-repair, or rollup behavior.
  - **c3:** Targeted tests across `tools/tillr-item`, `tools/tillr-drain`, and `tools/tillr-view` verify door dispatch and rollup behavior driven by `intake_source`; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task in4: Retire the missing-block triage route and replace the saved-idea turn's item-comment finishing rule

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** in3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item . -run 'Idea|Sync|Prose|DocTriage' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/docintake ./holdrules -run 'Triage|Idea|DocumentPrerequisite|Definition|Prose|Rewrite' && go -C tools/tillr-view test . -run 'TestWaitingEveryDrainReasonHasARule|Waiting' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Delete the missing-block triage route (`triageDecision` in [`tools/tillr-drain/drain/document_prerequisite.go`](../../tools/tillr-drain/drain/document_prerequisite.go), `ValidateTriage` in [`tools/tillr-drain/internal/docintake/document_prerequisite.go`](../../tools/tillr-drain/internal/docintake/document_prerequisite.go), and the `triage-no-block` hold reason), the `awaits-rewrite` and `prose-criteria-count` holds, the `[prose] rewrite` setting, the five route-exemption checks, and the `unshared_open` count they feed (`D-IN4`). Items previously held on `triage-no-block` dispatch from their stored record on the seat and criteria the record names.
  - **c2:** Narrow the `design-document` prerequisite in [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go) so it gates only `ReasonDesignDocMissing` (an item that names a design document requires that document to exist), keeping `design-document` in `tools/tillr/definition/landing.json` (retired in `65e0e34e`) with that single meaning.
  - **c3:** Update `Idea` in [`tools/tillr-item/item/idea.go`](../../tools/tillr-item/item/idea.go) and `ValidateIdea` in [`tools/tillr-drain/internal/docintake/idea.go`](../../tools/tillr-drain/internal/docintake/idea.go) (`D-IN5`) so a saved idea's turn keeps the verbatim words-file criterion and finishes when its candidate shows at least one of three outcomes: a newly routed design document on a mirrored roadmap; a scratch request statement whose bounded requests the loop validates and files atomically in one transaction (refusing the candidate and filing none if any request fails validation, with deterministic duplicate ids on retry); or a stated nothing-to-queue reason in the run report. Record produced lineage in the store rather than a `from=` comment attribute, and refuse a candidate showing none of the three back to the same turn.
  - **c4:** Targeted tests cover `design-document` narrowing, immediate dispatch of formerly `triage-no-block` items, all three saved-idea finishing outcomes plus invalid-request rollback and empty-outcome refusal; `TestArchitecture`, `TestWaitingEveryDrainReasonHasARule`, `just format`, and `just pack-sync` pass.

### Task in5: Add charter `intake_sources` allowlist and exclude bare `apply` in `landing.json`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** in1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./definition ./watch -run 'IntakeSources|Definition|Charter|Lint' && go -C tools/tillr-item test ./item . -run 'IntakeSource|Apply' && go run -C tools/tillr ./cmd/tillr-docs-check && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Implements Option A of [`OQ-IN1`](./tillr-intake-paths.md#OQ-IN1) (pruned under the open-question gate as a designer's decision; owner may overturn). [`tools/tillr/definition/definition.go`](../../tools/tillr/definition/definition.go) adds an optional `intake_sources` list validated against the closed eleven-value set of [Section 4](./tillr-intake-paths.md#4-one-field-records-the-door) (originally ten values in `894789dd`, extended with `alert-triage` in `e6086e3a`); a charter omitting `intake_sources` accepts all values (`D-IN3`).
  - **c2:** `tillr-item` refuses creating a new item whose `intake_source` is absent from the active charter's `intake_sources` list as `intake-source-not-allowed`, naming the commands the charter accepts, while leaving already-stored rows untouched.
  - **c3:** `tools/tillr/definition/landing.json` (retired in `65e0e34e`) sets `intake_sources` to every value except `apply`, [`tools/tillr/definition/README.md`](../../tools/tillr/definition/README.md) documents `intake_sources` without a flag table, and targeted tests in `tools/tillr/definition` and `tools/tillr-item` cover both an omitted list and an allowlist rejecting bare `apply`; `just format` and `just pack-sync` pass.
