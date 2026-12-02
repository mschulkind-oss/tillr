---
title: "The queue mirrors the roadmap's outstanding designs — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-02
planning-actions: none
depends-on:
  - tillr-queue-mirrors-designs.md
summary: "Six-task implementation plan (qm1–qm6) for the remaining work in tillr-queue-mirrors-designs.md surveyed at 4f50c4f5: pre-landing task path validation (D-QM24) in tillr-item (qm1) and tillr-drain (qm2), operational surface parity for icebox parked class, why ordering, sync companion-plan counts, and waiting quiet states (qm3), retiring the last live HTML item block with unfenced-comment gate refusal and packdocs cleanup (qm4), deleting tillr-item's HTML comment scanner and obsolete plumbing (qm5), and deleting drain/view retirement and residue plumbing plus graduating the design to BUILT (qm6)."
vantage:
  status-chip: true
---

# The queue mirrors the roadmap's outstanding designs — implementation plan

**Design:** [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md)
**Design stamped at:** `bbc75e1ca09247fd565c4efa0f66b2305877f81e`
**Tree surveyed at:** `4f50c4f5` (2026-12-02)

**Provenance (`[designer]`; the owner may overturn any choice below):** Every task cut (`qm1` through `qm6`), item identifier, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a designer's decision (`[designer]`, [`D-QM4`](./tillr-queue-mirrors-designs.md#decision-ledger)–[`D-QM24`](./tillr-queue-mirrors-designs.md#decision-ledger)) translating the remaining unbuilt slices of [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md). Every owner question in the parent design is settled (`D-QM1`–`D-QM3`, `D-QM23`, [`OQ-QM1`](./tillr-queue-mirrors-designs.md#OQ-QM1)–[`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3)), so all six tasks carry `Waits on questions: none` and are immediately dispatchable.

Sequential `After:` edges (`qm1 -> qm2 -> qm3 -> qm4 -> qm5 -> qm6`) keep commits small ([Landing Principle 15](./landing-principles.md#15-land-the-smallest-functional-change)), ensure Slice 5's HTML-comment removal lands after pre-landing path validation and surface parity, and avoid concurrent-lane collisions on `tools/tillr/buildstamp/support-revision` and `yolo-packs/tillr/`.

## Ground truth on `HEAD` (`4f50c4f5`)

Most of Slices 1 through 4 are already built on `HEAD`:

- **Slice 1 (`D-QM1`, `D-QM2`, `D-QM4`, `D-QM5`, `D-QM12`, `D-QM23`, [`OQ-QM2`](./tillr-queue-mirrors-designs.md#OQ-QM2), [`OQ-QM3`](./tillr-queue-mirrors-designs.md#OQ-QM3)):** Built (`f9f5129a`, `7aa1b377`) in [`tools/tillr/vantage/vantage.go`](../../tools/tillr/vantage/vantage.go), [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go), and [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go).
- **Slice 2 ([`OQ-QM1`](./tillr-queue-mirrors-designs.md#OQ-QM1), `D-QM10`, `D-QM11` piece parking, `D-QM16`–`D-QM19`):** Built (`c3aa9b2a`) in [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go), [`tools/tillr-item/item/companion_sync.go`](../../tools/tillr-item/item/companion_sync.go), and [`tools/tillr-item/item/question_waits.go`](../../tools/tillr-item/item/question_waits.go).
- **Slice 3 (`D-QM6`, `D-QM7` reopening):** Built in [`tools/tillr-item/item/sync_design.go`](../../tools/tillr-item/item/sync_design.go) and [`tools/tillr-item/item/state.go`](../../tools/tillr-item/item/state.go), reopening finished `item-design-*` rows with `MoveReceipt{By: "tillr-item/sync", reopenFinished: true}` and calling `WithdrawVerdicts`.
- **Core Slice 4 (`D-QM8`, `D-QM13`, `D-QM19` `BUILT` stamping, `D-QM20`):** Built in [`tools/tillr-drain/drain/plan.go`](../../tools/tillr-drain/drain/plan.go) (`decidedDesignState`, `ReasonWaitsOnPieces`), [`tools/tillr-drain/drain/node_brief.go`](../../tools/tillr-drain/drain/node_brief.go) (companion-plan `plan` run and completion-pass `BUILT` stamping), [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go) (`stampMirroredDesignBuiltOnNoChange`), [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) (`applyQuestionHolds`), [`tools/tillr-view/question_rollup.go`](../../tools/tillr-view/question_rollup.go), and [`tools/tillr-drain/internal/designsettle/check_plan.go`](../../tools/tillr-drain/internal/designsettle/check_plan.go) (`ValidateCompanionPlans` pre-gate structural check).

What remains unbuilt on `HEAD` is covered by `qm1` through `qm6`:

1. **Pre-landing task path validation (`D-QM24`):** `CheckCompanionPlan` in [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) validates `plan-has-question` and `plan-task-invalid` only; `plan-task-missing-path`, `--trunk <ref>`, `SyncNote.Path`, `BUILT`/`GRADUATED`/`SUPERSEDED` skip, and `landCandidate` live-trunk re-validation against `observeTrunk` are absent (`rg -n 'plan-task-missing-path' tools/` returns nothing).
2. **Operational surface parity (`D-QM11`, `D-QM14`):** `"icebox"` in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) still uses class `"needs you"` instead of `"parked"`; `SyncText` in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) omits companion-plan counts (`DECIDED` vs `SKETCH`) and mirrored roadmaps; and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) does not report `parked N` separately or the three quiet states.
3. **Slice 5 (`D-QM3`, `D-QM15`, `D-QM17` packdocs, `D-QM21`, `D-QM22`):** One live unfenced HTML item block remains in [`docs/design/tillr-autoqa.md`](./tillr-autoqa.md) (`item-design-autoqa-slices`, which only asks for the design to be cut into build items); [`tools/tillr-item/docshare/`](../../tools/tillr-item/docshare/), `parseItemBlocks`, `retire.go`, `owner_question.go`, `prose.go`, `prose_rewrite.go`, `design_without_item.go`, `reconcile.go`, `drain/retire.go`, `packdocs` directive neutralization, `item-declaration` in [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json), `roadmap_sections.go`'s `<!-- tillr:` allowance, and `stale_doc_blocks`/`unshared_open` residue plumbing remain in the tree.

## Shared repository constraints and traps

1. **`tillr-drain` architecture bounds (`TestArchitecture` in [`tools/tillr-drain/architecture_test.go`](../../tools/tillr-drain/architecture_test.go)).** Tasks `qm2`, `qm3`, `qm4`, `qm5`, and `qm6` touch `tools/tillr-drain` and must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`: add **no** new domain `.go` file directly in `tools/tillr-drain/drain/` (place new drain helpers in `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` / `*_aliases.go` wrappers in `drain/` to at most 10 lines, and keep `struct Loop` within its ceilings (`maxLoopFields = 159`, `maxLoopMutexes = 26`).
2. **Pack mirror, Go formatting, and `tillrdocs` (`just format` and `just pack-sync`).** Stage newly created files first, run `just format`, and run `just pack-sync` so `yolo-packs/tillr/files/local/share/tillr/` and `tools/tillr/buildstamp/support-revision` match `tools/` in the same commit. Never add a Markdown flag table or indented `--flag` option list to any `tools/*/README.md` (`CheckNoFlagTable` in [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go)).
3. **Neutral helpers currently hosted in `tools/tillr-item/docshare/`.** `docshare.Document`, `docshare.Fence`, `docshare.ReadTracked`, `docshare.TrackedPaths`, `docshare.IsCommentItem`, and `docshare.SubdirectoryError` are imported by [`tools/tillr-item/item/`](../../tools/tillr-item/item/), [`tools/tillr-drain/internal/docintake/`](../../tools/tillr-drain/internal/docintake/), and [`tools/tillr-view/`](../../tools/tillr-view/). Move those non-comment helpers before deleting `tools/tillr-item/docshare/` in `qm5`.
4. **`item-declaration` guard vs. removing [`tillr-autoqa.md`](./tillr-autoqa.md)'s block.** [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json)'s `item-declaration` rule refuses edits that remove unfenced HTML item blocks; `qm4` removes `item-design-autoqa-slices` from [`docs/design/tillr-autoqa.md`](./tillr-autoqa.md) in the same commit that replaces `item-declaration` with the one-way gate refusal of unfenced `<!-- tillr:` comments.
5. **`TestRealQuestionIndexReaderRefusesToRunUnderGoTest`.** New `tillr-item` or `tillr-drain` tests exercising sync or question index reads must pass an explicit `SyncInput.Index` (`vantage.ParseIndex`) or stub `QuestionsCmd` rather than invoking `uvx` under `go test`.
6. **Companion stamp stability.** Tasks `qm1` through `qm5` must **not** edit [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md); Task `qm6` graduates both [`tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md) and this plan to `stage: BUILT` (`status: implemented`), updates the Decision Ledger `Built` marks, and refreshes `**Design stamped at:**` in the same commit.

## Tasks

### Task qm1: Add `plan-task-missing-path` validation and `--trunk` to `CheckCompanionPlan`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./... -run 'CheckPlan|CompanionPlan|MissingPath' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) adds `Path string` (`json:"path,omitempty"`) to `SyncNote`, and [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) defines `ruleTaskMissingPath = "plan-task-missing-path"` and updates `CheckCompanionPlan` (plus an options variant supporting a trunk tree ref and optional candidate-added paths / finished-task skip list) to skip `SKETCH`, `DESIGN`, `BUILT`, `GRADUATED`, and `SUPERSEDED` plans while running `plan-task-missing-path` on every non-cancelled `### Task` of a `DECIDED` plan ([Section 7.4](./tillr-queue-mirrors-designs.md#74-pre-landing-task-path-validation-d-qm24), `D-QM24`).
  - **c2:** Path extraction and created-vs-existing classification in [`tools/tillr-item/item/companion_plan.go`](../../tools/tillr-item/item/companion_plan.go) collect repository-relative paths from `- **Creates:**`, `- **Paths:**`/`Writes`/`Scope`/`Allowed paths`, relative Markdown links, and whitespace-free inline code spans containing `/` (ignoring fenced code blocks, `- **Verify:**`, `- **Waits on questions:**`, `- **Cancelled by ruling:**`, URLs, globs/placeholders, `refs/...`, domain-prefixed module paths, and suffix-matched shorthands), exclude paths declared created by the task or any transitive `- **After:**` predecessor, and emit deduplicated `SyncNote` findings with `File`, `Heading`, `Line`, `ItemID`, `Path`, `Rule: "plan-task-missing-path"`, and `Message`.
  - **c3:** [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go) adds optional `--trunk <ref>` alongside `--check-plan <plan.md>` without opening `.tillr/state.db`, [`tools/tillr-item/check_plan_test.go`](../../tools/tillr-item/check_plan_test.go) and unit tests in `tools/tillr-item/item/` cover missing paths, `- **Creates:**` / `(new)` / creation-wording exclusions, transitive `After:` predecessor creations, cancelled tasks, `BUILT` skip, and `--trunk <ref>`, and `just format` + `just pack-sync` pass.

### Task qm2: Run companion-plan path validation before gate and in `landCandidate`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qm1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/designsettle ./drain -run 'CompanionPlan|ValidateCompanion|CheckPlan|MissingPath' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/internal/designsettle/check_plan.go`](../../tools/tillr-drain/internal/designsettle/check_plan.go) updates `ValidateCompanionPlans` (and adds a trunk-tip parameter for `landCandidate`) to validate candidates that create a `DECIDED` `*-plan.md`, promote a `*-plan.md` to `DECIDED`, or modify `## Tasks` on a `DECIDED` `*-plan.md` (skipping `**Design stamped at:**`-only refreshes and tasks already in a finished state in `.tillr/state.db`), overlaying paths added in `base_sha..head_sha` onto the trunk tip tree ([Section 7.4](./tillr-queue-mirrors-designs.md#74-pre-landing-task-path-validation-d-qm24), `D-QM24`).
  - **c2:** [`tools/tillr-drain/drain/designsettle_bridge.go`](../../tools/tillr-drain/drain/designsettle_bridge.go) and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) run companion-plan path validation both before the gate and inside `landCandidate` against `observeTrunk`'s live trunk tip, returning any `plan-task-missing-path` (or structural) findings uncounted via `RefusalFence` to the warm `plan` session without re-running the gate when paths remain valid.
  - **c3:** Tests in `tools/tillr-drain/internal/designsettle/` and `tools/tillr-drain/drain/` cover stale-path refusal before the gate, live-trunk deletion caught in `landCandidate` returning via `RefusalFence`, `**Design stamped at:**`-only refresh skip, and finished-task skip; `TestArchitecture`, `just format`, and `just pack-sync` pass.

### Task qm3: Align `icebox` parked class, `why` order, `sync` counts, and quiet states

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qm2
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./holdrules ./drain -run 'Icebox|Why|Waiting|HoldRule' && go -C tools/tillr-item test ./item -run 'SyncDesign|CompanionPlanSync|SyncText' && go -C tools/tillr-view test . -run 'Waiting|TestWaitingEveryDrainReasonHasARule' && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go) and [`tools/tillr-drain/contract/holds/hold-rules.json`](../../tools/tillr-drain/contract/holds/hold-rules.json) classify `"icebox"` as `"parked"` with mover `"owner; move ..."` (`D-QM11`), and [`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go) orders document holds (`icebox`, `question-open`/`questions-unknown`, `waits-on-pieces`) ahead of loop-wide holds (such as `trunk-broken`) for `item-design-*` items with `<who>; <act>` movers ([Section 6](./tillr-queue-mirrors-designs.md#6-the-icebox), [Section 9](./tillr-queue-mirrors-designs.md#9-what-the-owner-sees), `D-QM14`).
  - **c2:** [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) (`SyncReport` and `SyncText`) reports mirrored roadmaps read and companion-plan counts (`DECIDED` plans read vs `SKETCH` plans skipped) on every sync (`D-QM14`).
  - **c3:** [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) counts `parked` rows separately in the summary line (`parked N`, excluded from both `owner-waiting` and `drain`) and renders the three quiet states when no active or owner-waiting rows remain (`queue empty: ...`, `nothing draining, nothing needs you; ...`, and `queue state unknown: ...`); targeted tests, `TestArchitecture`, `TestWaitingEveryDrainReasonHasARule`, `just format`, and `just pack-sync` pass.

### Task qm4: Retire last HTML item block, gate unfenced comments, and update `packdocs`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qm3
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./packdocs ./tillrdocs && go -C tools/tillr-item test ./item -run 'DenyList' && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/boundary -run 'DenyList' && go -C tools/gate test . -run 'Roadmap' && go run -C tools/tillr ./cmd/tillr-docs-check && uvx vantage-check docs/design/tillr-autoqa.md docs/reference/tillr-queue-persistence.md docs/design/tillr-intake-paths.md && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`docs/design/tillr-autoqa.md`](./tillr-autoqa.md) removes the last live unfenced `<!-- tillr: item id="item-design-autoqa-slices" ... -->` block and its `- **c1:**`..`- **c4:**` checklist (replaced by its mirrored design item per [Section 8.1](./tillr-queue-mirrors-designs.md#81-fate-of-the-existing----tillr-item-----comments-in-docs), `D-QM21`), and [`docs/reference/tillr-queue-persistence.md`](../reference/tillr-queue-persistence.md) plus [`docs/design/tillr-intake-paths.md`](./tillr-intake-paths.md) are amended per [Section 12](./tillr-queue-mirrors-designs.md#12-what-this-supersedes-or-amends).
  - **c2:** [`config/tillr/deny-list.json`](../../config/tillr/deny-list.json), [`tools/tillr-item/item/deny_list.go`](../../tools/tillr-item/item/deny_list.go), and [`tools/tillr-drain/internal/boundary/deny_list.go`](../../tools/tillr-drain/internal/boundary/deny_list.go) retire `"content": "item-declaration"`, [`tools/gate/roadmap_sections.go`](../../tools/gate/roadmap_sections.go) removes the `<!-- tillr:.* -->` allowance, and [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go) (run by the live `tillr-docs` gate check) refuses any unfenced `<!-- tillr:` comment in tracked Markdown under `docs/` while allowing fenced specimens (`D-QM3`, `D-QM22`).
  - **c3:** [`tools/tillr/packdocs/packdocs.go`](../../tools/tillr/packdocs/packdocs.go) excludes `*-plan.md` files from external workspace snapshots (`D-QM17`) and deletes its `<!-- tillr: ... -->` directive-neutralizing shim (`D-QM22`), with updated tests in [`tools/tillr/packdocs/packdocs_test.go`](../../tools/tillr/packdocs/packdocs_test.go); `TestArchitecture`, `tillr-docs-check`, `vantage-check`, `just format`, and `just pack-sync` pass.

### Task qm5: Delete `tillr-item` HTML comment scanner, `docshare`, `retire`, `prose`, and `reconcile`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qm4
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-item test ./... && go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./internal/docintake && go -C tools/tillr-view test . -run 'Roadmap|Why|Rollup' && go run -C tools/tillr ./cmd/tillr-docs-check && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** Neutral document-reading, fence, and comment-ID helpers (`Document`, `Fence`, `ReadTracked`, `TrackedPaths`, `IsCommentItem`, `SubdirectoryError`) are moved out of [`tools/tillr-item/docshare/`](../../tools/tillr-item/docshare/) with callers in [`tools/tillr-item/item/`](../../tools/tillr-item/item/), [`tools/tillr-drain/internal/docintake/`](../../tools/tillr-drain/internal/docintake/), and [`tools/tillr-view/`](../../tools/tillr-view/) updated, and [`tools/tillr-item/docshare/`](../../tools/tillr-item/docshare/) is deleted (`D-QM22`).
  - **c2:** `parseItemBlocks` in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) and [`tools/tillr-item/item/retire.go`](../../tools/tillr-item/item/retire.go) (plus the `retire` CLI face in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go)), [`tools/tillr-item/item/owner_question.go`](../../tools/tillr-item/item/owner_question.go), [`tools/tillr-item/item/prose.go`](../../tools/tillr-item/item/prose.go), [`tools/tillr-item/item/prose_rewrite.go`](../../tools/tillr-item/item/prose_rewrite.go), [`tools/tillr-item/item/design_without_item.go`](../../tools/tillr-item/item/design_without_item.go), and [`tools/tillr-item/item/reconcile.go`](../../tools/tillr-item/item/reconcile.go) (plus `reconcile` CLI face) are deleted so `tillr item sync` reads only mirrored roadmaps and `DECIDED` companion plans (`D-QM3`, `D-QM15`, `D-QM22`).
  - **c3:** [`tools/tillr-item/README.md`](../../tools/tillr-item/README.md) reflects the removed subcommands and HTML-block machinery without any Markdown flag tables, and `go -C tools/tillr-item test ./...`, `TestArchitecture`, `tillr-docs-check`, `just format`, and `just pack-sync` pass.

### Task qm6: Delete drain/view comment-retirement and residue plumbing and graduate to `BUILT`

- **Seat:** build
- **Workflow:** planned-build@v1
- **After:** qm5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/docintake -run 'DesignAnswer|Blocked|Sync|Request|Idea' && go -C tools/tillr-view test . -run 'Status|Waiting|Triage' && go run -C tools/tillr ./cmd/tillr-docs-check && uvx vantage-check docs/design/tillr-queue-mirrors-designs.md docs/design/tillr-queue-mirrors-designs-plan.md && tools/gate/repo-gate pack-sync`
- **Criteria:**
  - **c1:** [`tools/tillr-drain/drain/retire.go`](../../tools/tillr-drain/drain/retire.go) and post-landing block-retirement calls/exemptions in [`tools/tillr-drain/drain/blocked.go`](../../tools/tillr-drain/drain/blocked.go) and [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) are deleted; [`tools/tillr-drain/drain/design_answer.go`](../../tools/tillr-drain/drain/design_answer.go) replaces `blockSection` comment-marker lookup with companion-plan `### Task <id>:` heading lookup; and `DefinitionBlockIDs` diff checks in [`tools/tillr-drain/internal/docintake/request.go`](../../tools/tillr-drain/internal/docintake/request.go) and [`tools/tillr-drain/internal/docintake/idea.go`](../../tools/tillr-drain/internal/docintake/idea.go) are removed (`D-QM22`).
  - **c2:** Obsolete `stale_doc_blocks` and `unshared_open` residue counters are removed from [`tools/tillr-item/item/sync_residue.go`](../../tools/tillr-item/item/sync_residue.go), [`tools/tillr-drain/drain/sync.go`](../../tools/tillr-drain/drain/sync.go), [`tools/tillr-view/status.go`](../../tools/tillr-view/status.go), [`tools/tillr-view/sync_residue.go`](../../tools/tillr-view/sync_residue.go), and [`tools/tillr-view/README.md`](../../tools/tillr-view/README.md) (`D-QM22`).
  - **c3:** [`docs/design/tillr-queue-mirrors-designs.md`](./tillr-queue-mirrors-designs.md) and [`docs/design/tillr-queue-mirrors-designs-plan.md`](./tillr-queue-mirrors-designs-plan.md) graduate to `stage: BUILT` (`status: implemented`) with updated Decision Ledger `Built` marks (`D-QM3`, [`OQ-QM1`](./tillr-queue-mirrors-designs.md#OQ-QM1), `D-QM6`–`D-QM8`, `D-QM10`–`D-QM22`, `D-QM24`), date, commit SHA, `MEASURED:`/`UNMEASURED:` note, and refreshed `**Design stamped at:**`; `TestArchitecture`, `tillr-docs-check`, `vantage-check`, `just format`, and `just pack-sync` pass.
