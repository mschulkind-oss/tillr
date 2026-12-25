---
title: "Tillr convergence: three structural causes, one target - implementation plan"
status: implemented
stage: BUILT
stage-since: 2026-12-25
updated: 2026-12-25
planning-actions: none
depends-on:
  - tillr-convergence.md
summary: "Companion implementation plan for docs/design/tillr-convergence.md. D-TC2's missing-block rule is settled as built triage and D-TC5's regeneration and single-home module list are built, so tc3 and tc4 are cancelled. D-TC3's cause statements and unrelated-failure stop are built; tc1 matched the README, two code comments and one table test to the six live post-run holds (commit 35947464), and tc5 graduated the design to BUILT after tc1 and tc2 landed."
---

# Tillr convergence: three structural causes, one target - implementation plan

**Design:** [`tillr-convergence.md`](./tillr-convergence.md)
**Tree surveyed at:** `3537bed9b836829a43a22f16795490721fc858ee` (2026-12-22); the `D-TC3` entries and Task tc1 at `758d172cbb7426028139a1c29181ce35f42c977b` (2026-12-25)

Companion build plan for [Tillr convergence: three structural causes, one target](./tillr-convergence.md). Every task boundary, item identifier, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a **designer decision (`[designer]`)**, never an owner ruling, and the owner may overturn any of them.

## Ground truth on the surveyed tree

1. **Already built in the repository:**
   - **`D-TC1` (outside-fence line-start item directives):** Built in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) (`TestSyncIgnoresInlineMentionsAndFencedDirectives`).
   - **`D-TC2` (document intake and definition updates):** Built in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) (`tillr-item sync` intake, idempotency, and `item.update` for changed blocks).
   - **`D-TC3` (hold classes, movers, and dispatch-time `drain.inputs`):** Hold classes and movers are defined in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go). The shape of the dispatch-time `drain.inputs` record is `RunInputs` in [`tools/tillr-drain/internal/runhistory/readmit.go`](../../tools/tillr-drain/internal/runhistory/readmit.go).
   - **`D-TC3` (the six live post-run holds):** `boundary-scope-escape`, `candidate-no-op`, `gate-failed`, `report-missing`, `run-unjudged`, and `run-link-missing`, defined in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go). Package `drain` re-exports `ReasonReportMissing` in [`docintake_bridge.go`](../../tools/tillr-drain/drain/docintake_bridge.go) and the other five in [`model_aliases.go`](../../tools/tillr-drain/drain/model_aliases.go). Commit `fd8462da` retired `conflict-exhausted` when landing conflicts began returning to the producer, and commit `176e3c18` added `report-missing`. `postRunHoldReasons` in [`tools/tillr-drain/readiness/holds.go`](../../tools/tillr-drain/readiness/holds.go) still recognizes `conflict-exhausted` as well as the six live reasons.
   - **`D-TC3` (cause statements):** Landed in `30a92e21`. [`tools/tillr-drain/internal/holdcause/holdcause.go`](../../tools/tillr-drain/internal/holdcause/holdcause.go) maps each live reason to its stage, normalizes the error, and records the `drain.hold-cause` event. `holdCause` in [`tools/tillr-drain/internal/planner/plan.go`](../../tools/tillr-drain/internal/planner/plan.go) builds the statement with the inputs recorded at dispatch. `tillr drain why` ([`tools/tillr-drain/drain/why.go`](../../tools/tillr-drain/drain/why.go)) and the waiting face ([`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go)) show it, or say that a hold has none.
   - **`D-TC3` (unrelated-failure stop):** Landed in `a679c4b3`. [`tools/tillr-drain/internal/unrelatedstop/unrelatedstop.go`](../../tools/tillr-drain/internal/unrelatedstop/unrelatedstop.go) finds the stop and files its one defect item (`TestUnrelatedFailureStopStopsDispatchFilesOneDefectAndResumes`, `TestUnrelatedFailureStopIgnoresOverlappingPaths`).
   - **`D-TC4` ("why is it not moving" read face):** Built in [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) and [`tools/tillr-view/why.go`](../../tools/tillr-view/why.go).
   - **[`OQ-TC1`](./tillr-convergence.md#OQ-TC1) and [`OQ-TC3`](./tillr-convergence.md#OQ-TC3):** `tillr-item seed` refusal is built in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go); [`OQ-TC3`](./tillr-convergence.md#OQ-TC3) (withdrawn per `D-JL10`) is settled in [`tools/tillr-drain/drain/readmit.go`](../../tools/tillr-drain/drain/readmit.go).
   - **`D-TC5` (pre-gate regeneration and one module home):** `StagePackMirror` in [`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go) regenerates the pack mirror between commit and gate. [`tools/tillr/modules/modules.json`](../../tools/tillr/modules/modules.json) is the single authoritative module manifest; `packsync.Modules`, `packdocs.MirroredModules`, `tillrdocs.Modules`, and [`tests/tillr_build_test.go`](../../tests/tillr_build_test.go) derive from it. Owner ruling [`OQ-SH2`](./tillr-selfhosted-build.md#OQ-SH2) / `D-SH6` in [`tillr-selfhosted-build.md`](./tillr-selfhosted-build.md) governs the separate full pack-mirror retirement in [`tillr-selfhosted-build-plan.md`](./tillr-selfhosted-build-plan.md) Task `s4`.

2. **Task dispositions:**
   - **`tc1` (`D-TC3`, Section 4 first unit):** The mechanism is built. The drift left by `fd8462da` and `176e3c18` (the drain README and comments naming the retired `land` stage, a comment counting seven holds, and a table test covering five) was corrected in commit `35947464`, which matches the six live holds.
   - **`tc2` (`D-TC3`, Section 4 second unit):** The mechanism is built, as listed above. This survey did not check each `tc2` criterion, so its task block stands unchanged.
   - **`tc3` (`D-TC5`, Section 3.4 module-list home):** Built on 2026-12-22 by the existing single module manifest. The task is retired via `Cancelled by ruling:` rather than dispatched as a no-op build; pack-mirror retirement stays in the self-hosted build plan.
   - **`tc4` (`D-TC2`, missing-block behavior):** Settled on 2026-12-22 as `unshared_open` plus `triage-no-block` on the design seat. Existing code and `TestDesignAnswerCannotDeleteOrRenameTheBlockedItem` already implement the ruling, so the task is retired via `Cancelled by ruling:` rather than dispatched as a no-op build.
   - **`tc5` (final graduation):** Done after `tc1` and `tc2` landed: the `D-TC3` completion record is updated and both documents carry `stage: BUILT`. [`OQ-TC2`](./tillr-convergence.md#OQ-TC2) is already superseded by `D-DSP9`; [`OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) is unrelated to the convergence design and does not block graduation.

## Standing rules for builders

- **Update the parent design with each settled or built task:** Companion plans are mutable implementation advice, not an audited blob-stamp chain. A task that changes behavior or settles a decision updates the parent design in the same change.
- **`tools/tillr-drain` `TestArchitecture`:** Any change under `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'` (no new domain `.go` file in `drain/`; new domain code goes in `tools/tillr-drain/internal/<pkg>/`; `*_bridge.go` and `*_aliases.go` wrappers stay at most 10 lines; `struct Loop` stays within its field and mutex ceilings).
- **Store event contract:** Any new store event kind must be registered in [`tools/tillr/eventcontract/contract.json`](../../tools/tillr/eventcontract/contract.json) and [`tools/tillr-drain/contract/names/event-kinds.txt`](../../tools/tillr-drain/contract/names/event-kinds.txt).
- **Format and pack sync:** When changing `tools/tillr*`, run `just format` (after `git add` for new files) and `just pack-sync` in the same commit to regenerate `yolo-packs/tillr/`.

## Tasks

### Task tc1: Record a cause statement with each post-run hold

The cause statement of [`tillr-convergence.md` Section 4](./tillr-convergence.md#record-a-cause-statement-with-each-post-run-hold) (`D-TC3`, [`Section 3.2`](./tillr-convergence.md#32-every-hold-names-a-mover-that-can-act)) is already built: commit `30a92e21` records it, and `tillr drain why` and `tools/tillr-view` show it. Do not build it again. This task matches the text and the table test to the six post-run holds the code has now.

Two later commits changed that set. `fd8462da` retired `conflict-exhausted` (stage `land`), and `176e3c18` added `report-missing` (stage `report`). The six live holds and their stages, from the `stages` map in [`tools/tillr-drain/internal/holdcause/holdcause.go`](../../tools/tillr-drain/internal/holdcause/holdcause.go), are:

| Hold reason | Stage |
| :--- | :--- |
| `boundary-scope-escape` | `fence` |
| `candidate-no-op` | `no-op` |
| `gate-failed` | `gate` |
| `report-missing` | `report` |
| `run-unjudged` | `run` |
| `run-link-missing` | `run-link` |

Three files need edits: [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md), the comments in `holdcause.go`, and [`tools/tillr-drain/drain/cause_statement_test.go`](../../tools/tillr-drain/drain/cause_statement_test.go). Then run `just format` and `just pack-sync`, and commit the regenerated mirror with them. Runtime behavior does not change, so the new test case is expected to pass when first written. Leave the `stages` map as it is, and keep `conflict-exhausted` in `postRunHoldReasons` in [`tools/tillr-drain/readiness/holds.go`](../../tools/tillr-drain/readiness/holds.go) so that a stored hold with that reason still shows its cause.

This narrowing is a designer's decision of 2026-12-25, which the owner may overturn. It answers the worker's report that the original criteria were already met. **Rejected:** restoring `conflict-exhausted` to match the old text, which would undo `fd8462da`; and cancelling the task, which would leave the README wrong.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run '^(TestCauseStatementOnEverySixPostRunHolds|TestCauseStatementNormalizesAcrossLanesAndTimes|TestWhyShowsTheCauseStatementOfARunLinkMissingHold|TestWhyRowSaysWhenAHoldHasNoCauseStatement|TestReportMissingHoldIsNamedWithRetryAndCause)$' && go -C tools/tillr-view test . -run '^TestWaitingShowsTheCauseStatementOrItsAbsence$' && go -C tools/tillr test ./packsync/...`
- **Criteria:**
  - **c1:** The section "A post-run hold records its cause" in [`tools/tillr-drain/README.md`](../../tools/tillr-drain/README.md) lists the six live holds and their stages exactly as in the table above. It does not list `conflict-exhausted` or `land` as live; it may name `conflict-exhausted` only as a retired reason that old store rows can carry.
  - **c2:** In `holdcause.go`, the comment on `Statement.Stage` lists only the stages `fence`, `no-op`, `gate`, `report`, `run` and `run-link`, and the comment on the `Stage` function says six post-run holds, not seven. The `stages` map and `postRunHoldReasons` are unchanged.
  - **c3:** `TestCauseStatementOnEverySixPostRunHolds` has a `ReasonReportMissing` case with stage `report`, so it checks the stage, the normalized error and the dispatch-time inputs of all six live holds.
  - **c4:** The commands in **Verify** pass, and running `just pack-sync` after the commit leaves the tree clean.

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

After `tc1` and `tc2` land, update the design's status and `D-TC3` Built cell to describe the implemented cause statements, unrelated-failure stop, and their read-face visibility, then stamp `stage: BUILT` (`status: implemented`) on [`tillr-convergence.md`](./tillr-convergence.md) and this plan. `D-TC2`, `D-TC5`, and [`OQ-TC2`](./tillr-convergence.md#OQ-TC2) already have completed Built cells. [`D-DSP9`](./tillr-seat-profiles.md#D-DSP9) superseded the original tracked-policy-model question, so [`OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) is not a convergence prerequisite; `config/tillr/backend-policy.json` intentionally remains an `"example": true` specimen with placeholder models.

- **After:** tc1, tc2
- **Seat:** docs
- **Waits on questions:** none
- **Verify:** `uvx vantage-check docs/design/tillr-convergence.md docs/design/tillr-convergence-plan.md && tools/gate/repo-gate documents && tools/gate/repo-gate design-citations`
- **Criteria:**
  - **c1:** [`docs/design/tillr-convergence.md`](./tillr-convergence.md)'s status and Decision Ledger record all settled decisions as built, with the completed `D-TC3` mechanisms and no stale question wait.
  - **c2:** [`docs/design/tillr-convergence.md`](./tillr-convergence.md) and [`docs/design/tillr-convergence-plan.md`](./tillr-convergence-plan.md) carry `stage: BUILT` (`status: implemented`) after `tc1` and `tc2` land.
  - **c3:** `uvx vantage-check`, `tools/gate/repo-gate documents`, and `tools/gate/repo-gate design-citations` pass with zero findings.
