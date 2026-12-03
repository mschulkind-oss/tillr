---
title: "Tillr convergence: three structural causes, one target — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-03
planning-actions: none
depends-on:
  - tillr-convergence.md
summary: "Companion implementation plan for docs/design/tillr-convergence.md. Covers remaining work across five tasks: tc1 (post-run hold cause statements) and tc2 (two-unrelated-items dispatch stop) for D-TC3; tc3 (single-home module list consolidation) for D-TC5; tc4 (removed-block retirement vs. UnsharedOpenIDs triage) for D-TC2; and tc5 (removing tracked policy model ids under OQ-TC2 and graduating to stage: BUILT)."
vantage:
  status-chip: true
---

# Tillr convergence: three structural causes, one target — implementation plan

**Design:** [`tillr-convergence.md`](./tillr-convergence.md)
**Design stamped at:** `18c7fac53833857bd05d3abd1546b882fc0dc05f`
**Tree surveyed at:** `05286fd81cb5` (2026-12-03)

Companion build plan for [Tillr convergence: three structural causes, one target](./tillr-convergence.md). Every task boundary, item identifier, seat, dependency edge, verification command, and acceptance criterion in this companion plan is a **designer decision (`[designer]`)**, never an owner ruling, and the owner may overturn any of them.

## Ground truth on `HEAD` (`05286fd81cb5`)

1. **Already built in the repository:**
   - **`D-TC1` (outside-fence line-start item directives):** Built in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) (`TestSyncIgnoresInlineMentionsAndFencedDirectives`).
   - **`D-TC2` (document intake and definition updates):** Built in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) (`tillr-item sync` intake, idempotency, and `item.update` for changed blocks).
   - **`D-TC3` (hold classes, movers, and dispatch-time `drain.inputs`):** The six post-run hold reasons (`boundary-scope-escape`, `candidate-no-op`, `conflict-exhausted`, `gate-failed`, `run-unjudged`, `run-link-missing`, formerly in `tools/tillr-drain/drain/schema.go`) now live in [`tools/tillr-drain/internal/drainmodel/constants.go`](../../tools/tillr-drain/internal/drainmodel/constants.go) and are aliased in [`tools/tillr-drain/drain/model_aliases.go`](../../tools/tillr-drain/drain/model_aliases.go). Hold classes and movers are defined in [`tools/tillr-drain/holdrules/holdrules.go`](../../tools/tillr-drain/holdrules/holdrules.go), [`tools/tillr-drain/internal/docintake/definition.go`](../../tools/tillr-drain/internal/docintake/definition.go), and [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go). Dispatch-time `RunInputs` (`drain.inputs`) are recorded in [`tools/tillr-drain/internal/runhistory/readmit.go`](../../tools/tillr-drain/internal/runhistory/readmit.go).
   - **`D-TC4` ("why is it not moving" read face):** Built in [`tools/tillr-view/waiting.go`](../../tools/tillr-view/waiting.go) and [`tools/tillr-view/why.go`](../../tools/tillr-view/why.go).
   - **[`OQ-TC1`](./tillr-convergence.md#OQ-TC1) and [`OQ-TC3`](./tillr-convergence.md#OQ-TC3):** `tillr-item seed` refusal is built in [`tools/tillr-item/main.go`](../../tools/tillr-item/main.go); [`OQ-TC3`](./tillr-convergence.md#OQ-TC3) (withdrawn per `D-JL10`) is settled in [`tools/tillr-drain/drain/readmit.go`](../../tools/tillr-drain/drain/readmit.go).
   - **`D-TC5` (pre-gate pack-mirror regeneration):** `StagePackMirror` in [`tools/tillr-drain/internal/boundary/pack_mirror.go`](../../tools/tillr-drain/internal/boundary/pack_mirror.go) regenerates the pack mirror between commit and gate. Owner ruling [`OQ-SH2`](./tillr-selfhosted-build.md#OQ-SH2) / `D-SH6` in [`tillr-selfhosted-build.md`](./tillr-selfhosted-build.md) routes full pack-mirror retirement to [`tillr-selfhosted-build-plan.md`](./tillr-selfhosted-build-plan.md) Task `s4`.

2. **Remaining work:**
   - **`tc1` (`D-TC3`, Section 4 first unit):** Record a cause statement (stage, normalized error, dispatch-time `RunInputs`) on all six post-run holds and surface it in `tillr drain why` and `tools/tillr-view`.
   - **`tc2` (`D-TC3`, Section 4 second unit):** Stop dispatch when one stage and normalized error hold two items with disjoint allowed paths, file one defect item via `fileDefectItem`, surface the stop line in status/`why`/`waiting`, and resume when the defect lands.
   - **`tc3` (`D-TC5`, Section 3.4 module-list home):** Consolidate the tillr module list into one authoritative home across [`tools/tillr/packsync/packsync.go`](../../tools/tillr/packsync/packsync.go) (`Modules`), [`tools/tillr/packdocs/packdocs.go`](../../tools/tillr/packdocs/packdocs.go) (`MirroredModules`), [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go) (`Modules`), and [`tests/tillr_build_test.go`](../../tests/tillr_build_test.go) (`buildModules`).
   - **`tc4` (`D-TC2`, removed-block retirement):** Waiting on the design decision owed in [`tillr-convergence.md#decision-ledger`](./tillr-convergence.md#decision-ledger) to settle whether a removed block retires its open item in `tillr-item sync` or routes it to `triageDecision` via `UnsharedOpenIDs`.
   - **`tc5` ([`OQ-TC2`](./tillr-convergence.md#OQ-TC2) and graduation to `stage: BUILT`):** Waiting on [`tillr-planning-node-model-tiering.md#OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) (since [`OQ-PT8`](./tillr-planning-node-model-tiering.md#OQ-PT8) is now closed by [`OQ-PSS2`](./tillr-plan-step-and-seat-selection.md#OQ-PSS2)) and harness profiles answering for the design seat before moving model ids out of tracked `config/tillr/backend-policy*.json` files, updating the Decision Ledger `Built` cells, and graduating both documents to `stage: BUILT`.

## Standing rules for builders

- **Keep [`tillr-convergence.md`](./tillr-convergence.md) untouched in `tc1`–`tc3`:** Do not edit the parent design until `tc4` (if settling `D-TC2`) or `tc5` graduation so `**Design stamped at:**` stays valid.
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

Implement the unbuilt module-list rule of [`tillr-convergence.md` Section 3.4](./tillr-convergence.md#34-a-derived-copy-is-produced-by-the-pipeline) (`D-TC5`): read or share the tillr module list from one authoritative home across [`tools/tillr/packsync/packsync.go`](../../tools/tillr/packsync/packsync.go) (`Modules`), [`tools/tillr/packdocs/packdocs.go`](../../tools/tillr/packdocs/packdocs.go) (`MirroredModules`), [`tools/tillr/tillrdocs/tillrdocs.go`](../../tools/tillr/tillrdocs/tillrdocs.go) (`Modules`), and [`tests/tillr_build_test.go`](../../tests/tillr_build_test.go) (`buildModules`). Assert module structure rather than hardcoded module counts, and run `just format` and `just pack-sync`.

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr test ./packsync/... ./packdocs/... ./tillrdocs/...`
- **Criteria:**
  - **c1:** `packsync`, `packdocs`, `tillrdocs`, and `tests/tillr_build_test.go` read or derive the tillr module list from one authoritative home rather than maintaining duplicate hardcoded lists.
  - **c2:** Tests assert structural properties of the module list rather than hardcoded counts; `tools/tillr` tests pass and `pack-sync` is clean.

### Task tc4: Implement the settled removed-block retirement rule

Once the design decision owed in [`tillr-convergence.md#decision-ledger`](./tillr-convergence.md#decision-ledger) (`D-TC2`) settles whether a removed document block retires its open item in `tillr-item sync` or routes it to `triageDecision` via `UnsharedOpenIDs`, implement the settled rule in [`tools/tillr-item/item/sync.go`](../../tools/tillr-item/item/sync.go) (retiring open items without live leases and reporting live-leased items untouched, or aligning [`Section 3.1`](./tillr-convergence.md#31-the-queue-is-read-from-documents-and-from-nothing-else) with `UnsharedOpenIDs` triage). Add targeted `tools/tillr-item` tests and run `just format` and `just pack-sync` if `tools/tillr*` changed.

- **After:** none
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-convergence.md#decision-ledger`](./tillr-convergence.md#decision-ledger) ("Which of the two rules stands is a design decision this document owes, so no item is filed for it") — decides whether a removed document block retires its open item in `tillr-item sync` or routes it to `triageDecision` via `UnsharedOpenIDs`
- **Verify:** `go -C tools/tillr-item test ./item -run 'TestSync'`
- **Criteria:**
  - **c1:** Removed-block behavior in `tillr-item sync` and [`tillr-convergence.md` Section 3.1](./tillr-convergence.md#31-the-queue-is-read-from-documents-and-from-nothing-else) match the settled `D-TC2` ruling, with live-leased items never modified if retirement applies.
  - **c2:** Targeted `tools/tillr-item` sync tests pass and `pack-sync` is clean if `tools/tillr*` changed.

### Task tc5: Remove tracked policy model ids and graduate tillr-convergence to BUILT

Once harness profiles can answer for the design seat and [`tillr-planning-node-model-tiering.md#OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) settles, move model ids out of tracked `config/tillr/backend-policy*.json` files per [`OQ-TC2`](./tillr-convergence.md#OQ-TC2) (or record any owner overturn), update [`tillr-convergence.md`](./tillr-convergence.md)'s Decision Ledger `Built` cells (`D-TC2`, `D-TC3`, `D-TC5`, [`OQ-TC2`](./tillr-convergence.md#OQ-TC2)), and stamp `stage: BUILT` (`status: implemented`) on both [`tillr-convergence.md`](./tillr-convergence.md) and [`tillr-convergence-plan.md`](./tillr-convergence-plan.md).

- **After:** tc1, tc2, tc3, tc4
- **Seat:** build
- **Waits on questions:**
  - [`docs/design/tillr-planning-node-model-tiering.md#OQ-PT7`](./tillr-planning-node-model-tiering.md#OQ-PT7) — tracks the remaining open planning-tiering question named by [`OQ-TC2`](./tillr-convergence.md#OQ-TC2) before removing model ids from tracked policy files and graduating [`tillr-convergence.md`](./tillr-convergence.md)
- **Verify:** `uvx vantage-check docs/design/tillr-convergence.md docs/design/tillr-convergence-plan.md && tools/gate/repo-gate documents && tools/gate/repo-gate design-citations`
- **Criteria:**
  - **c1:** Tracked `config/tillr/backend-policy*.json` files name seats and harnesses without model ids (or record the owner's overturn of [`OQ-TC2`](./tillr-convergence.md#OQ-TC2)).
  - **c2:** [`docs/design/tillr-convergence.md`](./tillr-convergence.md) and [`docs/design/tillr-convergence-plan.md`](./tillr-convergence-plan.md) record completed Decision Ledger `Built` cells (`D-TC2`, `D-TC3`, `D-TC5`, [`OQ-TC2`](./tillr-convergence.md#OQ-TC2)) and carry `stage: BUILT` (`status: implemented`).
  - **c3:** `uvx vantage-check`, `tools/gate/repo-gate documents`, and `tools/gate/repo-gate design-citations` pass with zero findings.
