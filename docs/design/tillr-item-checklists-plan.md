---
title: "An item names a tracked checklist, and each required step becomes a criterion at filing — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-19
planning-actions: none
depends-on:
  - tillr-item-checklists.md
summary: "Five-task implementation plan (ic1–ic5) for docs/design/tillr-item-checklists.md: ic1 (ba9b8cd4, tools/tillr-item loader, provenance table, 4+8+4 budget, numeric c<N> ordering, CLI/apply/show, and fail-closed amendment guard), ic2 (08eb9f5b, tools/gate/workflows.go checklist validation), and ic5 (3841c332, permanent Option A criterion-checklist lock wording and replace/move/keep tests in amendment.go/checklist_test.go per pruned OQ-IC1; cancelled as already built) are built on main; remaining tasks ic3 (tools/tillr-drain and tools/tillr-view natural c<N> ordering and end-to-end verify refusal test) and ic4 (worker OutsideWorkEntry checklists wiring) wait on zero open questions."
vantage:
  status-chip: true
---

# An item names a tracked checklist, and each required step becomes a criterion at filing — implementation plan

**Design:** [`tillr-item-checklists.md`](./tillr-item-checklists.md)
**Design stamped at:** `e4bd8f22e9a28d899d16919fd041e547deb098cd`
**Tree surveyed at:** `14f46532` (2026-12-19)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`ic1` through `ic5`), seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-IC1`](./tillr-item-checklists.md#D-IC1)–[`D-IC5`](./tillr-item-checklists.md#D-IC5) plus [`OQ-IC1`](./tillr-item-checklists.md#OQ-IC1) Option A, pruned under the open-question gate on 2026-12-02) translating [Section 6 of the parent design](./tillr-item-checklists.md#6-verification-named-tests-and-build-slices). Tasks `ic1` (`ba9b8cd4`), `ic2` (`08eb9f5b`), and `ic5` (`3841c332`, cancelled as already built) are built on `main`; remaining tasks `ic3` and `ic4` wait on zero open questions (`Waits on questions: none`).

Sequential `After:` edges (`ic1 -> ic2`, `ic1 -> ic3 -> ic4`, and `ic1 -> ic5`) keep each landing small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)) and avoid concurrent-lane collisions across `tools/tillr-item/`, `tools/gate/`, `tools/tillr-drain/`, `tools/tillr-view/`, and `tools/tillr-run/`.

## Shared repository and architecture constraints

Every task below modifies `tools/tillr*` or `tools/gate/` and must honor four repository invariants:

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `ic3` and `ic4` touch `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new non-test domain `.go` file directly in `tools/tillr-drain/drain/` (place any new drain domain code under `tools/tillr-drain/internal/<pkg>` with a `// tillr-arch:` header in `doc.go`), keep any `*_bridge.go` or `*_aliases.go` forwarding wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its standing field and mutex ceilings.
2. **Module boundary (`go-edges`).** [`tools/tillr-item/go.mod`](../../tools/tillr-item/go.mod) imports only `tools/tillr` and must never import `tools/tillr-drain`, `tools/tillr-run`, or `tools/tillr-view`. Checklist parsing, `item_checklist_criteria`, `CriterionOrderSQL` / `SortCriteria`, and `RecordAmendment` enforcement live in `tools/tillr-item/item`.
3. **Pack mirror, Go formatting, and `tillrdocs` (`just format` and `just pack-sync`).** Stage any newly created Go files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md` (`CheckNoFlagTable` in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)).
4. **Companion stamp stability.** Tasks `ic1` through `ic5` must **not** edit [`tillr-item-checklists.md`](./tillr-item-checklists.md), keeping `**Design stamped at:**` valid while sibling tasks sync.

## Tasks

### Task ic1: Add checklist loader, `item_checklist_criteria` DDL, bounded `4 + 8 + 4` criteria budget, numeric `c<N>` ordering, CLI/apply/show surfaces, and fail-closed amendment guard in `tools/tillr-item`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Creates:** `tools/tillr-item/item/checklist.go`, `tools/tillr-item/item/checklist_test.go`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test . ./item -run 'Checklist|Request|Show|Amend|Apply|Order' && go run -C tools/tillr ./cmd/tillr-docs-check && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** `tools/tillr-item/item/checklist.go` implements `Checklist`, `ChecklistStep`, `AppliedChecklist`, `ReadChecklists(root string, names []string)` (resolving strictly inside `<root>/config/tillr/checklists/<name>.json` with slug grammar `^[a-z][a-z0-9-]{0,62}$`, `filepath.EvalSymlinks` containment inside `root`, zero `$TILLR_INSTALL_ROOT` fallback, strict JSON decoding rejecting unknown/duplicate keys and trailing tokens, `"checklist" == <name>`, `"version" == 1`, optional single-line `"summary"`, `1..8` `"steps"` with single-line non-`{{` unique `"text"`, optional unique `"id"`, and `validateClaimClass` + `ownerCriterion` checks), returning `checklist-missing`, `checklist-name`, `checklist-invalid`, or `owner-criterion-untyped` rejections before any store connection opens ([Section 2](./tillr-item-checklists.md#2-file-location-naming-and-harness-independent-format), [Section 5.1](./tillr-item-checklists.md#51-pre-transaction-fail-closed-validation-d-ic4), [`D-IC1`](./tillr-item-checklists.md#D-IC1), [`D-IC4`](./tillr-item-checklists.md#D-IC4)).
  - **c2:** `tools/tillr-item/item/checklist.go` registers the additive `item_checklist_criteria` table via `store.RegisterDDL` and exports shared natural `c<N>` ordering helpers (`CriterionOrderSQL` and `SortCriteria`) used across [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go), [`tools/tillr-item/item/amendment.go`](../../tools/tillr-item/item/amendment.go), [`tools/tillr-item/item/withdraw.go`](../../tools/tillr-item/item/withdraw.go), and [`tools/tillr-item/item/sync_disabled.go`](../../tools/tillr-item/item/sync_disabled.go) ([Section 3.1](./tillr-item-checklists.md#31-copy-at-filing-with-stored-provenance-d-ic2), [Section 4.3](./tillr-item-checklists.md#43-natural-cn-ordering-across-item_criteria-readers), [`D-IC2`](./tillr-item-checklists.md#D-IC2), [`D-IC3`](./tillr-item-checklists.md#D-IC3)).
  - **c3:** [`tools/tillr-item/item/request.go`](../../tools/tillr-item/item/request.go) and [`tools/tillr-item/internal/cli/request.go`](../../tools/tillr-item/internal/cli/request.go) add `RequestFiling.Checklists` and repeatable `--checklist <name>` (deduplicated in first-seen order, read via `item.ReadChecklists` before `store.Open` / `WriteTx`), enforce `MaxRequestChecklistSteps = 8`, `MaxRequestFilerCriteria = 4`, and `MaxRequestCriteria = 16` (collapsing exact-duplicate texts with compatible `claim_class` and rejecting incomparable classes as `checklist-claim-conflict`), copy expanded steps into `item_criteria` and `item_checklist_criteria`, include `(checklist_name, checklist_sha256)` in `requestInputHash`, surface `Checklists` (`[]AppliedChecklist`, omitted when empty) in [`tools/tillr-item/item/show.go`](../../tools/tillr-item/item/show.go), and support `--root` + optional `"checklists"` on initial `item.record` creation in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go) and [`tools/tillr-item/item/apply.go`](../../tools/tillr-item/item/apply.go) ([Section 2.4](./tillr-item-checklists.md#24-how-filing-doors-name-checklists), [Section 3.1](./tillr-item-checklists.md#31-copy-at-filing-with-stored-provenance-d-ic2), [Section 4.2](./tillr-item-checklists.md#42-separate-bounded-budgets-4-fixed--8-checklist--4-filer--16)).
  - **c4:** [`tools/tillr-item/item/amendment.go`](../../tools/tillr-item/item/amendment.go) updates its criteria cap to `MaxRequestCriteria` (`16`) and defaults fail-closed by refusing non-`keep` actions on criteria present in `item_checklist_criteria` with `criterion-checklist` while [`OQ-IC1`](./tillr-item-checklists.md#OQ-IC1) is open ([Section 3.3](./tillr-item-checklists.md#33-interaction-with-request-amendment)).
  - **c5:** `TestRequestFaceChecklistShowsStepsAndRejectsMissingFile` in [`tools/tillr-item/request_test.go`](../../tools/tillr-item/request_test.go) and `TestChecklistValidationAndCriteriaBudget` in `tools/tillr-item/item/checklist_test.go` pass per [Section 6.1](./tillr-item-checklists.md#61-named-end-to-end-and-cli-tests-d-ic5) ([`D-IC5`](./tillr-item-checklists.md#D-IC5)); `just format`, `tillr-docs-check`, and `just pack-sync` pass.

### Task ic2: Validate committed `config/tillr/checklists/*.json` files in the `workflows` gate check

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ic1
- **Waits on questions:** none
- **Verify:** `go -C tools/gate test . -run 'Workflow|Checklist' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/gate/workflows.go`](../../tools/gate/workflows.go) (triggered by [`tools/gate/checks/workflows.json`](../../tools/gate/checks/workflows.json) on `config/tillr/`) validates every committed `config/tillr/checklists/*.json` file using the same checklist rules as `item.ReadChecklists` (valid slug filename, strict version-1 JSON, `"checklist"` matching filename stem, `1..8` valid steps, valid `claim_class`, no untyped owner criteria), succeeding cleanly when the `checklists` subdirectory under `config/tillr/` does not exist yet ([Section 2.2](./tillr-item-checklists.md#22-strict-json-schema), [`D-IC1`](./tillr-item-checklists.md#D-IC1)).
  - **c2:** Targeted unit tests in `tools/gate/` cover an absent `checklists` subdirectory under `config/tillr/`, a valid committed checklist file, and malformed / mismatched-name checklist files failing the check; `just format` and `just pack-sync` pass.

### Task ic3: Switch `tools/tillr-drain` and `tools/tillr-view` `item_criteria` readers to natural `c<N>` ordering and add the end-to-end `verify` refusal test

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ic1
- **Creates:** `tools/tillr-drain/drain/request_checklist_test.go`
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/runhistory ./internal/splitclosing ./internal/amendment ./internal/docintake ./ownercriteria -run 'Checklist|Order|Criteria|Judge|Readmit|Split' && go -C tools/tillr-view test . -run 'Serve|Status|Disabled|Criteria' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Non-test `item_criteria` readers across `tools/tillr-drain` ([`judge.go`](../../tools/tillr-drain/drain/judge.go), [`judge_landing.go`](../../tools/tillr-drain/drain/judge_landing.go), [`workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go), [`blocked.go`](../../tools/tillr-drain/drain/blocked.go), [`definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go), [`test_fix_hold.go`](../../tools/tillr-drain/drain/test_fix_hold.go), [`readmit.go`](../../tools/tillr-drain/internal/runhistory/readmit.go), [`split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go), [`settle.go`](../../tools/tillr-drain/internal/amendment/settle.go), [`start_version.go`](../../tools/tillr-drain/internal/docintake/start_version.go), [`icebox.go`](../../tools/tillr-drain/internal/docintake/icebox.go), [`criteria.go`](../../tools/tillr-drain/ownercriteria/criteria.go)) and `tools/tillr-view` ([`serveread.go`](../../tools/tillr-view/serveread.go), [`status_store.go`](../../tools/tillr-view/status_store.go), [`disabled_tests.go`](../../tools/tillr-view/disabled_tests.go), [`serve.go`](../../tools/tillr-view/serve.go)) order `c<N>` criteria numerically via `item.CriterionOrderSQL` / `item.SortCriteria` so `c10`–`c16` never sort before `c2` ([Section 4.3](./tillr-item-checklists.md#43-natural-cn-ordering-across-item_criteria-readers), [`D-IC3`](./tillr-item-checklists.md#D-IC3)).
  - **c2:** `TestRequestChecklistShowsThreeStepsAndVerifyRefusesUnmetStep` in `tools/tillr-drain/drain/request_checklist_test.go` passes per [Section 6.1](./tillr-item-checklists.md#61-named-end-to-end-and-cli-tests-d-ic5) ([`D-IC5`](./tillr-item-checklists.md#D-IC5)), verifying 3-step `item.Show` materialization (`c5`–`c7` + `checklists` provenance), `drain.refusal` with `verify-not-done` when `c7` is unmet without advancing `TrunkRef` or freezing `c7`, and clean landing once the resumed builder satisfies `c7`.
  - **c3:** `TestArchitecture` in `tools/tillr-drain`, targeted `tools/tillr-view` tests for `c1`..`c16` ordering, `just format`, and `just pack-sync` pass.

### Task ic4: Wire `checklists?: string[]` through worker `OutsideWorkEntry` and `tillr-drain` outside-work settlement

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ic3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item . -run 'OutsideWork|Followup|Checklist' && go -C tools/tillr-run test ./extract ./claude -run 'OutsideWork|Landing|Checklist' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/outsidework ./drain -run 'OutsideWork|Checklist' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/item/followups.go`](../../tools/tillr-item/item/followups.go), [`tools/tillr-run/extract/report.go`](../../tools/tillr-run/extract/report.go), [`tools/tillr-run/claude/landing.go`](../../tools/tillr-run/claude/landing.go), and [`tools/tillr-run/backends/pi/outside_work.ts`](../../tools/tillr-run/backends/pi/outside_work.ts) accept optional `checklists?: string[]` on `OutsideWorkEntry`, validating checklist slugs and loading/passing `Checklists` via `item.ReadChecklists` into `FileRequest` (and including normalized checklist names in `outsideWorkEntryHash`).
  - **c2:** On suspending ending tools (`land` and `no_change`), pre-park validation runs `item.ReadChecklists` against the repository root before writing `landing-offer.json` and returns a synchronous in-turn error (`checklist-missing` / `checklist-name` / `checklist-invalid`) without parking; on non-suspending footer runs settled by [`tools/tillr-drain/internal/outsidework/settle.go`](../../tools/tillr-drain/internal/outsidework/settle.go), `SettleContinue` and `SettleSurfaceBlock` validate checklists against `l.cfg.Root` before `WriteTx`, logging `item.outside-work-malformed` and skipping a malformed follow-up entry without failing the finished item's own candidate ([Section 2.1](./tillr-item-checklists.md#21-location-and-identifier-grammar), [Section 5.2](./tillr-item-checklists.md#52-behavior-when-a-worker-follow-up-names-a-missing-checklist), [`D-IC1`](./tillr-item-checklists.md#D-IC1), [`D-IC4`](./tillr-item-checklists.md#D-IC4)).
  - **c3:** Targeted tests across `tools/tillr-item`, `tools/tillr-run`, and `tools/tillr-drain` cover valid worker follow-up checklist expansion, synchronous pre-park refusal on missing checklist, and footer-run `item.outside-work-malformed` skip without charging the finished item; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task ic5: Settle `RecordAmendment` treatment of unjudged checklist-derived criteria per [`OQ-IC1`](./tillr-item-checklists.md#OQ-IC1)

Already built on `main` in `3841c332` (`tillr-item: lock checklist-derived criteria in RecordAmendment`, an ancestor of `14f46532`): `RecordAmendment` (with `readChecklistCriterionIDs`) in [`tools/tillr-item/item/amendment.go`](../../tools/tillr-item/item/amendment.go) permanently refuses non-`AmendActionKeep` actions on checklist-derived criteria with `criterion-checklist` and the message `"criterion %s comes from a tracked checklist and is locked like c1-c4 (keep only): waiving it requires editing the checklist on trunk or an owner release"`, and `TestChecklistValidationAndCriteriaBudget` in [`tools/tillr-item/item/checklist_test.go`](../../tools/tillr-item/item/checklist_test.go) verifies `replace` and `move` refusal with `criterion-checklist` and `keep` allowance (while allowing `replace` on a filer-derived criterion). Both `c1` and `c2` are already satisfied on `main`.

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** ic1
- **Cancelled by ruling:** `docs/design/tillr-item-checklists.md#D-IC2` — Already built in `3841c332` (designer's reconciliation of [`OQ-IC1`](./tillr-item-checklists.md#OQ-IC1) Option A and [`D-IC2`](./tillr-item-checklists.md#D-IC2), not an owner ruling; the owner may overturn it): `RecordAmendment` in [`tools/tillr-item/item/amendment.go`](../../tools/tillr-item/item/amendment.go) permanently locks checklist-derived criteria (`AmendActionKeep` only, `criterion-checklist` referencing `c1-c4` and `keep only`) and `TestChecklistValidationAndCriteriaBudget` in [`tools/tillr-item/item/checklist_test.go`](../../tools/tillr-item/item/checklist_test.go) verifies `replace` and `move` refusal and `keep` allowance on `main`.
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./item -run 'Amend|Checklist' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Cancelled (already built in `3841c332`): `RecordAmendment` in [`tools/tillr-item/item/amendment.go`](../../tools/tillr-item/item/amendment.go) permanently keeps the fail-closed `criterion-checklist` lock per [`OQ-IC1`](./tillr-item-checklists.md#OQ-IC1) Option A (designer's decision; owner may overturn), with the permanent `"locked like c1-c4 (keep only)"` rejection wording and updated comments in [`tools/tillr-item/item/amendment.go`](../../tools/tillr-item/item/amendment.go) and [`tools/tillr-item/item/checklist_test.go`](../../tools/tillr-item/item/checklist_test.go).
  - **c2:** Cancelled (already built in `3841c332`): `TestChecklistValidationAndCriteriaBudget` in [`tools/tillr-item/item/checklist_test.go`](../../tools/tillr-item/item/checklist_test.go) verifies `RecordAmendment` refuses `replace` and `move` on checklist-derived criteria with `criterion-checklist` and allows `keep`.
