---
title: "Tillr convergence: three structural causes, one target - implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-22
planning-actions: none
depends-on:
  - tillr-convergence.md
summary: "Companion implementation plan for docs/design/tillr-convergence.md. D-TC2's missing-block rule is settled as built triage and D-TC5's regeneration and single-home module list are built, so tc3 and tc4 are cancelled; tc1 and tc2 remain for D-TC3, and tc5 graduates the design after those tasks land."
vantage:
  status-chip: true
---

# Tillr convergence: three structural causes, one target - implementation plan

**Design:** [`tillr-convergence.md`](./tillr-convergence.md)
**Tree surveyed at:** `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22)

Companion build plan for [Tillr convergence: three structural causes, one target](./tillr-convergence.md). Every task boundary, item identifier, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a **designer decision (`[designer]`)**, never an owner ruling, and the owner may overturn any of them.

## Ground truth on `HEAD` (`3537bed9b836829a43a22f16795490721fc858ee`)

1. **Already built in the repository:**
   - **`D-TC1` (outside-fence line-start item directives):** Built in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) (`TestSyncIgnoresInlineMentionsAndFencedDirectives`).
   - **`D-TC2` (document intake and definition updates):** Built in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) (`tillr-item sync` intake, idempotency, and `item.update` for changed blocks).
   - **`D-TC3` (hold classes, movers, and dispatch-time `drain.inputs`):** The six post-run hold reasons (`boundary-scope-escape`, `candidate-no-op`, `conflict-exhausted`, `gate-failed`, `run-unjudged`, `run-link-missing`, formerly in `tools/tillr-drain/drain/schema.go`) now live in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) and are aliased in [`tools/tillr-drain/drain/model_aliases.go`](../../tools/tillr-drain/drain/model_aliases.go). Hold classes and movers are defined in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go). Dispatch-time `RunInputs` (`drain.inputs`) are recorded in [`tools/tillr-drain/internal/runhistory/readmit.go`](../../tools/tillr-drain/internal/runhistory/readmit.go).
   - **`D-TC4` ("why is it not moving" read face):** Built in [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) and [`tools/tillr-view/why.go`](../../tools/tillr-view/why.go).
   - **[`OQ-TC1`](./tillr-convergence.md#OQ-TC1) and [`OQ-TC3`](./tillr-convergence.md#OQ-TC3):** `tillr-item seed` refusal is built in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go); [`OQ-TC3`](./tillr-convergence.md#OQ-TC3) (withdrawn per `D-JL10`) is settled in [`tools/tillr-drain/drain/readmit.go`](../../tools/tillr-drain/drain/readmit.go).
   - **`D-TC5` (pre-gate regeneration and one module home):** `StagePackMirror` in [`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go) regenerates the pack mirror between commit and gate. [`tools/tillr/modules/modules.json`](../../tools/tillr/modules/modules.json) is the single authoritative module manifest; `packsync.Modules`, `packdocs.MirroredModules`, `tillrdocs.Modules`, and [`tests/tillr_build_test.go`](../../tests/tillr_build_test.go) derive from it. Owner ruling [`OQ-SH2`](./tillr-selfhosted-build.md#OQ-SH2) / `D-SH6` in [`tillr-selfhosted-build.md`](./tillr-selfhosted-build.md) governs the separate full pack-mirror retirement in [`tillr-selfhosted-build-plan.md`](./tillr-selfhosted-build-plan.md) Task `s4`.

2. **Remaining work:**
   - **`tc1` (`D-TC3`, Section 4 first unit):** Record a cause statement (stage, normalized error, dispatch-time `RunInputs`) on all six post-run holds and surface it in `tillr drain why` and `tools/tillr-view`.
   - **`tc2` (`D-TC3`, Section 4 second unit):** Stop dispatch when one stage and normalized error hold two items with disjoint allowed paths, file one defect item via `fileDefectItem`, surface the stop line in status/`why`/`waiting`, and resume when the defect lands.
   - **`tc3` (`D-TC5`, Section 3.4 module-list home):** Built on 2026-12-22 by the existing single module manifest. The task is retired via `Cancelled by ruling:` rather than dispatched as a no-op build; pack-mirror retirement stays in the self-hosted build plan.
   - **`tc4` (`D-TC2`, missing-block behavior):** Settled on 2026-12-22 as `unshared_open` plus `triage-no-block` on the design seat. Existing code and `TestDesignAnswerCannotDeleteOrRenameTheBlockedItem` already implement the ruling, so the task is retired via `Cancelled by ruling:` rather than dispatched as a no-op build.
   - **`tc5` (final graduation):** After `tc1` and `tc2` land, update the `D-TC3` completion record and graduate both documents to `stage: BUILT`. [`OQ-TC2`](./tillr-convergence.md#OQ-TC2) is already superseded by `D-DSP9`; [`OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) is unrelated to the convergence design and does not block graduation.

## Standing rules for builders

- **Update the parent design with each settled or built task:** Companion plans are mutable implementation advice, not an audited blob-stamp chain. A task that changes behavior or settles a decision updates the parent design in the same change.
- **`tools/tillr-drain` `TestArchitecture`:** Any change under `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` (no new domain `.go` file in `drain/`; new domain code goes in `tools/tillr-drain/internal/<pkg>/`; `*_bridge.go` and `*_aliases.go` wrappers stay at most 10 lines; `struct Loop` stays within its field and mutex ceilings).
- **Store event contract:** Any new store event kind must be registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) and [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt).
- **Format and pack sync:** When changing `tools/tillr*`, run `just format` (after `git add` for new files) and `just pack-sync` in the same commit to regenerate `yolo-packs/tillr/`.

## Tasks

### Task tc1: Record a cause statement with each post-run hold

Implement the first unit of [`tillr-convergence.md` Section 4](./tillr-convergence.md#record-a-cause-statement-with-each-post-run-hold) (`D-TC3`, [`Section 3.2`](./tillr-convergence.md#32-every-hold-names-a-mover-that-can-act)). Record a cause statement (the stage that failed, a normalized error stripped of run id, lane path, worktree path, timestamp, and temporary directory, and the dispatch-time `RunInputs` recorded in `drain.inputs` by [`tools/tillr-drain/internal/runhistory/readmit.go`](../../tools/tillr-drain/internal/runhistory/readmit.go)) on all six post-run holds defined in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) (`boundary-scope-escape`, `candidate-no-op`, `conflict-exhausted`, `gate-failed`, `run-unjudged`, `run-link-missing`). Display the stage and normalized error on held rows in `tillr drain why` ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)) and `tools/tillr-view` ([`waiting.go`](../../tools/tillr-view/waiting.go) and [`why.go`](../../tools/tillr-view/why.go)), explicitly showing when a hold was recorded without a cause statement. Document the cause statement's fields in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md). Keep `tools/tillr-drain` compliant with `TestArchitecture`, register any new event kind in `eventcontract` and `event-kinds.txt`, and run `just format` and `just pack-sync`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'TestCauseStatement|TestWhy' && go -C tools/tillr-view test . -run 'TestWaiting|TestWhy' && go -C tools/tillr test ./eventcontract/... ./packsync/...`
- **Criteria:**
  - **c1:** Each of the six post-run holds (`boundary-scope-escape`, `candidate-no-op`, `conflict-exhausted`, `gate-failed`, `run-unjudged`, `run-link-missing`) records a cause statement naming the stage, the normalized error, and the dispatch-time `RunInputs` from `drain.inputs` (never re-read at hold time).
  - **c2:** Normalized errors strip run ids, lane paths, worktree paths, timestamps, and temporary directories so two runs failing the same check with the same message in different lanes and at different times produce identical normalized errors.
  - **c3:** `tillr drain why` and `tools/tillr-view` (`waiting` and `why`) show the stage and normalized error on held rows, and explicitly show when a hold has no cause statement.
  - **c4:** [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) documents the cause statement's fields; targeted drain, view, and `tillr` tests (including `TestArchitecture`) pass, and `pack-sync` is clean.

### Task tc2: Stop dispatch when one failure holds two unrelated items

Implement the second unit of [`tillr-convergence.md` Section 4](./tillr-convergence.md#stop-dispatch-when-one-failure-holds-two-unrelated-items) (`D-TC3`, [`Section 3.2`](./tillr-convergence.md#32-every-hold-names-a-mover-that-can-act), [`Section 3.3`](./tillr-convergence.md#33-every-decision-is-shown-where-the-owner-looks)). When two post-run holds carry the same stage and normalized error and their items' allowed paths share no path, stop dispatching new runs (allowing in-flight runs to finish) and file exactly one defect item via `fileDefectItem` ([`tools/tillr-drain/drain/defect.go`](../../tools/tillr-drain/drain/defect.go), `DefectItemPrefix`, `ReasonToolingDefect`) naming the stage, normalized error, and both held items (a third item held by the same failure files nothing new). Two items with overlapping allowed paths held by the same failure are held individually and dispatch continues. Register the new stop reason in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go), [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), and [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), and surface the one-line stopped status (reason and releasing defect item) in loop status, `tillr drain why`, and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) in the same commit. Resume dispatch automatically on the next pass after the defect item lands, while keeping `RepeatedRefusalThreshold` ([`tools/tillr-drain/internal/runhistory/refusal.go`](../../tools/tillr-drain/internal/runhistory/refusal.go) / [`tools/tillr-drain/drain/refusal.go`](../../tools/tillr-drain/drain/refusal.go)) as a non-holding report. Keep `TestArchitecture` green and run `just format` and `just pack-sync`.

- **After:** tc1
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./holdrules/... && go -C tools/tillr-drain test ./drain -run 'TestUnrelatedFailureStop|TestRepeatedRefusal' && go -C tools/tillr-view test . -run 'TestWaiting'`
- **Criteria:**
  - **c1:** Two post-run holds sharing stage and normalized error across items with disjoint allowed paths stop new dispatch (in-flight runs finish) and file one defect item naming the stage, normalized error, and both items; a third item files nothing new, and overlapping allowed paths continue dispatching.
  - **c2:** The new stop reason is registered in `drainmodel`, `docintake`, and `holdrules`, and loop status, `tillr drain why`, and `tools/tillr-view/waiting.go` show in one line that dispatch is stopped, why, and which defect item releases it.
  - **c3:** Landing the defect item resumes dispatch on the next pass, `RepeatedRefusalThreshold` remains a non-holding report, `TestArchitecture` and targeted tests pass, and `pack-sync` is clean.

### Task tc3: Consolidate the tillr module list into one home

[`D-TC5`](./tillr-convergence.md#D-TC5) is already built in the surveyed tree. [`tools/tillr/modules/modules.json`](../../tools/tillr/modules/modules.json) is the authoritative manifest: `tools/tillr/packsync`, `tools/tillr/packdocs`, `tools/tillr/tillrdocs`, and `tests/tillr_build_test.go` derive their module views from it, and the test asserts structure rather than a fixed module count. `StagePackMirror` separately enforces pre-gate regeneration while the committed mirror remains. Full pack-mirror retirement is not this task or a `D-TC5` prerequisite; [`OQ-SH2`](./tillr-selfhosted-build.md#OQ-SH2) routes that independent delivery work to Task `s4` in the self-hosted build plan.

- **After:** none
- **Seat:** design
- **Waits on questions:** none
- **Cancelled by ruling:** `docs/design/tillr-convergence.md#D-TC5` - designer's reconciliation on 2026-12-22 (the owner may overturn it): the current tree already meets both criteria independently of mirror retirement, leaving no repository build delta for this task.
- **Verify:** `go -C tools/tillr test -timeout 60s ./modules -run '^TestManifestStructureAndRepoConsistency$' && go test -timeout 60s -count=1 tests/tillr_build_test.go -run '^TestLoadBuildModules$'`
- **Criteria:**
  - **c1:** `packsync`, `packdocs`, `tillrdocs`, and `tests/tillr_build_test.go` read or derive the tillr module list from the one authoritative manifest rather than maintaining duplicate hardcoded lists.
  - **c2:** Tests assert structural properties rather than hardcoded counts, and the targeted module-reader and build-manifest tests pass.

### Task tc4: Reconcile the missing-block rule with D-TC2

The parent design now settles `D-TC2`: an open comment-backed item whose block disappears is `unshared_open` and routes to the design seat as `triage-no-block`. It is never closed by sync. The explicit `RetireItemBlock` path remains responsible for removing a completed item's declaration from the candidate before landing. `UnsharedOpenIDsForItems`, `DocumentPrerequisites`, and `triageDecision` already implement the settled rule, and `TestDesignAnswerCannotDeleteOrRenameTheBlockedItem` already proves deletion and rename return to design.

- **After:** none
- **Seat:** design
- **Waits on questions:** none
- **Cancelled by ruling:** `docs/design/tillr-convergence.md#D-TC2` - designer's reconciliation on 2026-12-22 (the owner may overturn it): the current tree already satisfies both criteria, leaving no repository build delta for this task.
- **Verify:** `go -C tools/tillr-drain test ./drain -run '^TestDesignAnswerCannotDeleteOrRenameTheBlockedItem$'`
- **Criteria:**
  - **c1:** Missing-block behavior in sync and planning matches the settled `D-TC2` triage ruling in [`tillr-convergence.md` Section 3.1](./tillr-convergence.md#31-the-queue-is-read-from-documents-and-from-nothing-else); sync never closes an open item from block absence.
  - **c2:** The targeted drain regression test passes and proves a deleted or renamed declaration returns to the design seat.

### Task tc5: Graduate tillr-convergence to BUILT

After the two remaining `D-TC3` units land, update the design's status and `D-TC3` Built cell to describe the implemented cause statements, unrelated-failure stop, and their read-face visibility, then stamp `stage: BUILT` (`status: implemented`) on [`tillr-convergence.md`](./tillr-convergence.md) and this plan. `D-TC2`, `D-TC5`, and [`OQ-TC2`](./tillr-convergence.md#OQ-TC2) already have completed Built cells. [`D-DSP9`](./tillr-seat-profiles.md#D-DSP9) superseded the original tracked-policy-model question, so [`OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) is not a convergence prerequisite; `config/tillr/backend-policy.json` intentionally remains an `"example": true` specimen with placeholder models.

- **After:** tc1, tc2
- **Seat:** docs
- **Waits on questions:** none
- **Verify:** `uvx vantage-check docs/design/tillr-convergence.md docs/design/tillr-convergence-plan.md && tools/gate/repo-gate documents && tools/gate/repo-gate design-citations`
- **Criteria:**
  - **c1:** [`docs/design/tillr-convergence.md`](./tillr-convergence.md)'s status and Decision Ledger record all settled decisions as built, with the completed `D-TC3` mechanisms and no stale question wait.
  - **c2:** [`docs/design/tillr-convergence.md`](./tillr-convergence.md) and [`docs/design/tillr-convergence-plan.md`](./tillr-convergence-plan.md) carry `stage: BUILT` (`status: implemented`) after `tc1` and `tc2` land.
  - **c3:** `uvx vantage-check`, `tools/gate/repo-gate documents`, and `tools/gate/repo-gate design-citations` pass with zero findings.
