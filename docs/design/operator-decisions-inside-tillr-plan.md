---
title: "Operator decisions inside tillr — implementation plan"
status: accepted
stage: DECIDED
updated: 2026-12-01
planning-actions: none
depends-on:
  - operator-decisions-inside-tillr.md
summary: "Surveyed at commit b54074b7fd4e: Slice 9 (resolving proved trunk fixers) and the no_change close are already in the tree, Slice 7 of tillr-item-split.md is built so Slice 10 is unblocked, nine build tasks (s1, s2, s4, s5, s6, s7, s10, s11, s12) carry no open question waits, and four tasks (s3, s8, s13, s14) wait only on OQ-OD3, OQ-OD1, or OQ-OD2."
---

# Operator decisions inside tillr — implementation plan

**Design:** [`operator-decisions-inside-tillr.md`](./operator-decisions-inside-tillr.md)
**Design stamped at:** `7e48bb2f8ba72ba934d9749b6cff975142810c4b`
**Tree surveyed at:** `b54074b7fd4e` (2026-11-28)

The task cuts, internal package boundaries, and store/event details below are engineering choices made for [`operator-decisions-inside-tillr.md`](./operator-decisions-inside-tillr.md) (`D-OD1` to `D-OD12`, designer's decisions); the owner may overturn any of them, and open questions [`OQ-OD1`](./operator-decisions-inside-tillr.md#OQ-OD1), [`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2), and [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) remain open for the owner's ruling.

## Ground truth on HEAD

- **Already built — `no_change` investigation close (`D-OD2`, `D-OD6` / [`D-JL34`](./tillr-judge-and-lifecycle.md#421-an-investigation-that-finds-nothing-to-change-ends-inside-tillr-d-jl34)):** `settleSingleWorkerNoChange` in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go) and the `planned-build@v1` evaluator exit path in [`tools/tillr-drain/drain/workflow_exit_record.go`](../../tools/tillr-drain/drain/workflow_exit_record.go) verify a worker's `no_change` finding through read-only `verify`, store `finding` on the item, and close it with `closed_by` naming the judge run.
- **Already built — Slice 9 (resolving a trunk fixer when its named checks pass on the trunk):** `resolveProvedFixers` in [`tools/tillr-drain/drain/fixer_resolve.go`](../../tools/tillr-drain/drain/fixer_resolve.go), `ReadCheckProofs` in [`tools/tillr-drain/fixer/fixer_resolve.go`](../../tools/tillr-drain/fixer/fixer_resolve.go), and `resolveStaleFixer` in [`tools/tillr-drain/drain/fixer_rebase.go`](../../tools/tillr-drain/drain/fixer_rebase.go) move open `fixer-main-*` items to `resolved-elsewhere` (`By: "drain"`, `ResolvesVia: "commit:<sha>"`) and append `drain.fixer-proved` once a heavy proof or tip progress record passes every check the fixer names on a commit containing the red commit (measured on 2026-11-28 at `b54074b7fd4e`: `go -C tools/tillr-drain test ./drain -run '^TestAFixerNamingAKindAndItsLabelledCheckIsResolvedByTheLabelledPass$'` passes). No task is filed for Slice 9.
- **Prerequisite now built for Slice 10:** Slice 7 of [`tillr-item-split.md`](./tillr-item-split.md#75-when-the-parent-is-finished) landed in `a423ccb3` and `ec28eb17` ([`tools/tillr-drain/internal/splitclosing/split_closing.go`](../../tools/tillr-drain/internal/splitclosing/split_closing.go)), providing the read-only closing-check runner. Meanwhile `resolveDefinitionAlreadyFixed` in [`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go) currently moves an item directly to `resolved-elsewhere` on an unjudged worker `OBSTACLE: definition` claim naming an ancestor commit, which contradicts `D-OD6` ([Section 5.3](./operator-decisions-inside-tillr.md#53-an-item-whose-fix-already-landed)); Task `s10` routes both worker and conflict-answer claims through the read-only closing check instead.
- **Partial actor fields in `tillr-item` and `tillr-drain` (for Slice 1):** `tillr item state` records `lifecycle_by` (`--by`), `tillr item place` records `placed_by`, `tillr item request` records `request_words.filed_by` (`--filed-by`), and `tillr drain retry` records `requested_by`. However, `clearFaultFace` in [`tools/tillr-drain/main.go`](../../tools/tillr-drain/main.go) (`ClearItemFaultHold`) records no actor on `drain.item-fault-cleared`, `item.add` payloads outside `request_words` carry no filer, placements do not distinguish blocker-to-front moves from ordinary reordering, and no command or status view records or summarizes operator hand actions by the seven kinds of [Section 5](./operator-decisions-inside-tillr.md#5-the-seven-kinds) (`rg -n 'hand_action|hand-action' tools` returns nothing).
- **Workflow gap on `OBSTACLE: tooling` (for Slice 2):** `routeObstacle` in [`tools/tillr-drain/drain/obstacle_route.go`](../../tools/tillr-drain/drain/obstacle_route.go) calls `fileDefectItem` ([`tools/tillr-drain/drain/defect.go`](../../tools/tillr-drain/drain/defect.go)) only on the `single-worker@v1` path in [`tools/tillr-drain/drain/loop.go`](../../tools/tillr-drain/drain/loop.go). Workflow agent nodes (`planned-build@v1`, where filed requests run by default) settle `RESULT: blocked` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go) via `reportedBlock`, which on a filed request calls `recordObstacleHold` and sets `Mover = "operator"` in `NewHold` ([`tools/tillr-drain/obstacles/read.go`](../../tools/tillr-drain/obstacles/read.go); `rg -n 'routeObstacle' tools/tillr-drain/drain/workflow.go` returns nothing). In addition, `DefectItemID` keys only on `COMMAND` rather than `(PATHS, COMMAND)`, and `holdBehindDefect` writes `WaitingOn{Waiter: "item:" + defectID}` without a `blocked_by` edge in `item_edges`.

## Map and traps

- **Drain architecture ceiling (`TestArchitecture`):** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Never add a new domain `.go` file directly in `tools/tillr-drain/drain/` (place new logic under `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` files restricted to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and never raise a field or mutex ceiling on `struct Loop`.
- **Pack mirror and formatting:** Every task touching `tools/tillr*` or `config/tillr/*` must stage new files first, run `just format`, and run `just pack-sync` in the same commit so `yolo-packs/tillr/files/local/share/tillr/` stays identical.
- **No subprocess `uvx` under `go test`:** Any new `tillr-item` or `tillr-drain` test exercising sync or question state must inject a stub `QuestionsCmd` or `vantage.ParseIndex` rather than invoking real `uvx`.
- **Per-question hold mapping ([`OQ-OD1`](./operator-decisions-inside-tillr.md#OQ-OD1), [`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2), [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3)):**
  - Tasks `s1`, `s2`, `s4`, `s5`, `s6`, `s7`, `s10`, `s11`, and `s12` depend on none of the three open questions and can dispatch immediately.
  - Tasks `s3` and `s8` require knowing whether technical obstacle judgments on filed requests and unrecorded/returning fault diagnoses run on the `design` seat or on a new dedicated seat ([`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3)).
  - Task `s13` requires knowing whether a program repairs its own provably dead-holder stuck state on startup after filing the defect ([`OQ-OD1`](./operator-decisions-inside-tillr.md#OQ-OD1)).
  - Task `s14` requires knowing what tillr does when all four ready-work sources of [Section 5.7](./operator-decisions-inside-tillr.md#57-ready-work-filed-when-no-item-waited-for-a-lane) are empty ([`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2)).

## Tasks

### Task s1: Record actor and hand-action kind on operator actions

Close the three recording gaps of [Section 2](./operator-decisions-inside-tillr.md#2-the-day-measured) across `tools/tillr-item`, `tools/tillr-drain`, and `tools/tillr-view` so every close, finish, retry, placement, fault clearing, and filing records its actor and, when the actor is the operator, which of the seven hand-action kinds of [Section 5](./operator-decisions-inside-tillr.md#5-the-seven-kinds) it was, and show the current UTC day's operator hand actions by kind in queue status. Put new `tools/tillr-drain` logic in `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), format staged Go files with `just format`, and sync the pack mirror with `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-item test ./item -run 'HandAction|FiledBy|Place' && go -C tools/tillr-drain test ./drain ./faults -run 'ClearFault|HandAction' && go -C tools/tillr-view test . -run 'HandAction'`
- **Criteria:**
  - **c1:** `tillr-drain clear-fault` and `drain.item-fault-cleared` record `by` naming who cleared the fault, `item.add` records who filed the item across CLI requests, sync imports, and generated filings, and `tillr item place` / `item.update` placement events record why the placement was made (distinguishing blocker-to-front promotion from other order changes).
  - **c2:** Whenever close, finish-existing-landing, retry, placement, fault clearing, or ready-work filing is performed by `operator`, the recorded event carries its closed-set hand-action kind (`1` to `7` of Section 5), without removing or refusing any operator command.
  - **c3:** Queue status (`tillr-view` status output and `tillr-drain why` summary) displays the current UTC day's operator hand-action counts grouped by kind.

### Task s2: File deduplicated defect items for request and workflow tooling obstacles

Route `OBSTACLE: tooling` from workflow agent nodes (`planned-build@v1` in [`tools/tillr-drain/drain/workflow.go`](../../tools/tillr-drain/drain/workflow.go)) and filed requests through deduplicated defect filing instead of holding on `Mover = "operator"` in [`tools/tillr-drain/obstacles/read.go`](../../tools/tillr-drain/obstacles/read.go). Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./obstacles -run 'ToolingDefect|RequestTooling|WorkflowTooling'`
- **Criteria:**
  - **c1:** When a worker on a filed request or a workflow agent node (`planned-build@v1` or `single-worker@v1`) ends with a valid `OBSTACLE: tooling` (`COMMAND`, `EVIDENCE`, `PATHS`), the loop files one deduplicated `defect-*` item keyed by normalized `(PATHS, COMMAND)` rather than recording an `obstacle-tooling` hold with `mover: "operator"`.
  - **c2:** A second worker reporting the same `(PATHS, COMMAND)` defect attaches its item as a waiter to the existing unfinished `defect-*` item without filing a duplicate.
  - **c3:** Holding an item behind a filed `defect-*` item writes a `blocked_by` edge (`item_edges`) alongside acquittal, and landing or resolving the `defect-*` item releases every waiting item.

### Task s3: Route request definition and seat obstacles to the judgment seat

Send `OBSTACLE: definition` and `OBSTACLE: seat` (after exhausting same-seat backend escalation in `escalateSeat`) on filed requests — plus sound-tool `OBSTACLE: definition` findings from `defect-*` runs back onto their waiting items — to the judgment seat ruled in [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) rather than `Mover = "operator"`, supporting the four answer forms of [Section 5.1](./operator-decisions-inside-tillr.md#51-a-hold-answered-with-a-technical-decision) and quoting item-recorded answers in every later brief for that item. Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:**
  - [`docs/design/operator-decisions-inside-tillr.md#OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) — chooses whether technical judgments on filed requests run on the design seat (Option A) or a new dedicated seat (Option B)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./obstacles -run 'RequestDefinition|RequestSeat|ItemAnswerBrief|SoundToolAnswer'`
- **Criteria:**
  - **c1:** `OBSTACLE: definition` and post-escalation `OBSTACLE: seat` on a filed request dispatch the seat chosen in [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) (never setting `mover: "operator"`), staging the request's words, obstacle fields, run report and candidate if any, prior item answers, and reached design documents into its brief.
  - **c2:** That seat can finish with an answer recorded on the item in `.tillr/state.db` and quoted into every later run brief for that item (plus any gated `docs/` commit when the rule outlives the item), with a split statement handed to `FileSplit`, with a request rewrite handoff, or with an objection naming `owner` (`waiting_on: owner` with question and options).
  - **c3:** When a `defect-*` item's worker finds the tool sound and ends with `OBSTACLE: definition`, the judgment seat's answer is recorded onto every item that waited on that `defect-*` item and releases them with that answer in their next brief.

### Task s4: Promote blocking items to their waiters' earliest place and express standing

Compute each item's dispatch place in `tools/tillr-drain` as the earliest of its own queue place and the places of every unfinished item waiting on it transitively through `blocked_by` edges (and `item:<id>` defect/repair waits), inheriting `express` standing transitively without rewriting stored `rank` or `express` columns ([Section 5.6](./operator-decisions-inside-tillr.md#56-a-blocking-defect-moved-to-the-front)). Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'BlockerPromotion|InheritedExpress|WaitCycleOrder'`
- **Criteria:**
  - **c1:** An unheld item that blocks one or more unfinished items across one or more `blocked_by` edges (or `item:<id>` defect waits) is planned ahead of every item waiting on it, using the earliest dispatch position among itself and its transitive waiters while leaving stored `items.rank` unchanged.
  - **c2:** When any transitive waiter has `express = true`, the blocking item inherits `express` standing for lane selection and ordinary-agent capacity while that wait is active, reverting to its own stored `express` flag once its express waiters finish or release.
  - **c3:** Mutual `blocked_by` cycles terminate cleanly without infinite recursion and neither item in a cycle inherits an earlier place from the other; trunk-red and loop-stopping repairs retain top priority ahead of ordinary builds.

### Task s5: Declare each fault reason's clearing fact and show it on the item page

Extend fault-reason definitions in `tools/tillr-drain/holdrules` and `tools/tillr-drain/faults` so every item-fault reason declares its clearing-fact kind (`check-and-commit`, `item`, or `none` per [Section 5.4](./operator-decisions-inside-tillr.md#54-a-fault-cleared-and-an-item-whose-fault-returned)), enforce completeness in unit tests, and display each active fault's clearing fact on the item page in `tools/tillr-view` without auto-clearing any fault yet. Place any new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./holdrules ./faults && go -C tools/tillr-view test . -run 'FaultClearingFact'`
- **Criteria:**
  - **c1:** Every item-fault reason in `tools/tillr-drain/holdrules` declares a typed clearing-fact kind (`check-and-commit`, `item`, or `none`), and a test in `tools/tillr-drain/holdrules` fails if any fault reason omits or misstates its declaration.
  - **c2:** `drain.item-fault` payloads and `faults.Hold` carry the concrete clearing-fact target (check IDs and commit SHA for `check-and-commit`, item ID for `item`, or explicit `none`), while existing fault clearing behavior remains unchanged in this slice.
  - **c3:** The item page in `tools/tillr-view` renders the clearing fact (or states that no clearing fact is recorded and diagnosis is needed) beside each active item fault.

### Task s6: Clear item faults whose check-and-commit clearing fact passes

Have the drain automatically clear any active item fault whose declared clearing fact is `check-and-commit` once a recorded check proof passes the named check(s) at a commit containing the fault's commit ([Section 5.4](./operator-decisions-inside-tillr.md#54-a-fault-cleared-and-an-item-whose-fault-returned)). Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** s5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./faults -run 'FaultClearedByCheck'`
- **Criteria:**
  - **c1:** When `readCheckProofs` observes that every check named by an active `check-and-commit` item fault passed on a commit containing the fault's recorded commit after the fault was raised, the drain appends `drain.item-fault-cleared` (`by: "drain"`) recording the proving commit and check(s).
  - **c2:** A proof on a commit that does not contain the fault's commit, or a proof missing any of the named checks, leaves the fault active.

### Task s7: Clear item faults whose item clearing fact lands

Have the drain wire a `blocked_by` edge for any active item fault whose declared clearing fact names a defect/repair item and automatically clear that fault when the named item lands or resolves elsewhere ([Section 5.4](./operator-decisions-inside-tillr.md#54-a-fault-cleared-and-an-item-whose-fault-returned)). Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** s5
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./faults -run 'FaultClearedByItem'`
- **Criteria:**
  - **c1:** Raising or attaching an item fault with an `item` clearing fact records a `blocked_by` edge from the faulted item to the named blocker item.
  - **c2:** When the named blocker item reaches `landed` or `resolved-elsewhere`, the drain appends `drain.item-fault-cleared` (`by: "drain"`, naming the blocker item and resolution) so the faulted item resumes, whereas closing the blocker unbuilt leaves the fault held.

### Task s8: Diagnose unrecorded-cause and returning faults on the judgment seat

Send item faults with `clearing_fact = none` — and faults whose `(reason, detail)` recurs on the same item after a prior clearing fact held — to the judgment seat ruled in [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) with the full evidence packet of [Section 5.4](./operator-decisions-inside-tillr.md#54-a-fault-cleared-and-an-item-whose-fault-returned), and retire remaining `operator` movers from `tools/tillr-drain/holdrules` (`D-OD11`). Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** s3, s5, s7
- **Waits on questions:**
  - [`docs/design/operator-decisions-inside-tillr.md#OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) — chooses whether fault diagnosis runs on the design seat (Option A) or a new dedicated seat (Option B)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./holdrules -run 'FaultDiagnosis|ReturningFault|NoOperatorMover'`
- **Criteria:**
  - **c1:** An active item fault with `clearing_fact = none`, or an item fault whose `(reason, detail)` is recorded again on the same item after its prior clearing fact held, dispatches the judgment seat chosen in [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) with the fault's reason and detail, run log, earlier item faults (both occurrences and prior clearing fact on a return), and trunk commits since the run's base.
  - **c2:** The judgment seat's ending either files a deduplicated `defect-*` item and binds it as the fault's `item` clearing fact, applies one of the four item-cause answers of `s3`, or clears the fault (`by` naming the seat run and its reason) when the fault judged nothing so the step runs again.
  - **c3:** `tools/tillr-drain/holdrules/holdrules.go` holds zero rows whose mover names `operator`, enforced by a unit test in `tools/tillr-drain/holdrules`.

### Task s10: Gate already-on-trunk claims behind a read-only closing check

Replace unverified `resolved-elsewhere` resolution in `resolveDefinitionAlreadyFixed` ([`tools/tillr-drain/drain/definition_already_fixed.go`](../../tools/tillr-drain/drain/definition_already_fixed.go)) and handle conflict-answer claims that the trunk already satisfies an unsplit item by running a read-only `verify` closing check (`tools/tillr-drain/internal/splitclosing`) against the item's words, criteria, named ancestor commits, and trunk tip ([Section 5.3](./operator-decisions-inside-tillr.md#53-an-item-whose-fix-already-landed), `D-OD6`). Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/splitclosing -run 'AlreadyFixed|ClosingCheckUnsplit'`
- **Criteria:**
  - **c1:** When a worker or a conflict-answering seat states that the trunk already satisfies an unsplit item and names ancestor commit(s), the item is never moved directly to `resolved-elsewhere` on that claim alone; instead the drain dispatches a read-only `verify` closing check given the item's words, criteria, named commits, and trunk tip.
  - **c2:** When the read-only closing check passes every criterion, the item moves to `resolved-elsewhere` (`By` naming the verifier run and `ResolvesVia` recording the satisfying commit(s)) and releases any items waiting on it.
  - **c3:** When the read-only closing check finds unmet criteria, the item stays `in-queue` without closing and carries the unmet-criteria findings into its next worker brief.

### Task s11: Route drain and keeper invariant findings between defect items and operator alerts

Initial detection and unconditional defect filing are already in `tools/tillr-drain/internal/invariants/` and `tools/tillr-drain/keep/closedstore.go`. Complete Slice 11 per the 2026-12-01 amendment to `D-OD8` ([Section 5.5](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand)): wait one full pass before acting on loop-cleared transient findings, file deduplicated `defect-*` items only for persistent tillr-code defects (`run-not-live`, `idle-lane`, `closed-store`) when the operated repository holds tillr's source (`tools/tillr/go.mod` declaring `module github.com/mschulkind-oss/tillr`), and emit deduplicated `drain.invariant-alert` / `drain.invariant-alert-cleared` events plus a shipped `tillr-watch` rule (`tools/tillr-watch/rules/drain-invariant-alert.toml`) carrying the concrete remedy command (with no `defect-*` item and no `blocked_by` edges) for host/Git/store/external-tool states (`worktree-missing`, `lock-dead-holder`, `blocked-cycle`), `closed-store` restart notice, and all findings in consumer repositories, without repairing the observed state. Follow `TestArchitecture` rules (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/invariants ./keep -run 'InvariantDefect|InvariantAlert|ClosedStoreLoop' && go -C tools/tillr-watch test ./... -run 'InvariantAlert|Rules'`
- **Criteria:**
  - **c1:** Loop-cleared transient violations (`lock-dead-holder` with `"initializing"` and no live holder, unlocked `worktree-missing` under a collected lane, and startup `run-not-live` before the pass reaper runs) neither file a `defect-*` item nor emit `drain.invariant-alert` on first sight, acting only if the same `(kind, subject)` persists across a full pass.
  - **c2:** Persistent `worktree-missing`, `lock-dead-holder`, and `blocked-cycle` violations in any repository — and all six invariant kinds in a consumer repository lacking `tools/tillr/go.mod` declaring `module github.com/mschulkind-oss/tillr` — emit deduplicated `drain.invariant-alert` (and `drain.invariant-alert-cleared` once gone) carrying the kind's remedy command from [Section 5.5](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand), file zero `defect-*` items, and write zero `blocked_by` edges; a shipped `tools/tillr-watch/rules/drain-invariant-alert.toml` rule surfaces the alert and remedy command without mutating state (`D-TW2`).
  - **c3:** In a tillr-source repository, persistent `run-not-live` and `idle-lane` violations file one deduplicated `defect-*` item wiring `Violation.Stalled` via `blocked_by`, and `closed-store` both emits the `drain.invariant-alert` restart notice and files one deduplicated `defect-*` item with no `blocked_by` waiters.

### Task s12: Alert in tillr-watch on operator hand actions for landed slices

Add a notification-only `tillr-watch` rule under `tools/tillr-watch/rules/` that alerts when an operator takes a hand action (`by == "operator"`) of a kind whose taker slice has landed ([Section 4](./operator-decisions-inside-tillr.md#4-the-rules) rule `T6`, [Section 8](./operator-decisions-inside-tillr.md#8-failure-and-edge-cases), [Section 12](./operator-decisions-inside-tillr.md#12-the-build-in-slices-that-each-land-alone) Slice 12). Run `just format` and `just pack-sync` so the pack mirror carries the rule and tests.

- **Seat:** `build`
- **After:** s1
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-watch test ./... -run 'OperatorHandAction|Rules'`
- **Criteria:**
  - **c1:** A tracked rule in `tools/tillr-watch/rules/` fires an alert naming the actor, item, and hand-action kind whenever an event from `s1` records an operator hand action of a kind marked landed in the rule's filter, while ignoring non-operator actions (`drain`, `tillr-item/sync`, judge runs, or `owner`-quoted closes).
  - **c2:** The rule performs notification only and mutates no store state, item state, or fault (`D-TW2`), covered by unit tests in `tools/tillr-watch`.

### Task s13: Repair drain-owned dead-holder stuck states at startup

If the owner selects Option A on [`OQ-OD1`](./operator-decisions-inside-tillr.md#OQ-OD1) (reconciled or cancelled via `- **Cancelled by ruling:**` if Option B is chosen), repair provably dead-holder stuck states owned by the drain at startup while leaving registrations owned by another tool as operator alerts under `D-OD8` ([Section 5.5](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand), [Section 12](./operator-decisions-inside-tillr.md#12-the-build-in-slices-that-each-land-alone) Slice 13). Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** s11
- **Waits on questions:**
  - [`docs/design/operator-decisions-inside-tillr.md#OQ-OD1`](./operator-decisions-inside-tillr.md#OQ-OD1) — chooses whether a tillr program repairs its own provably dead-holder stuck state at startup after recording it (Option A) or stops and raises an alarm without repairing it (Option B)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./keep -run 'StartupStuckStateRepair'`
- **Criteria:**
  - **c1:** When the drain starts and finds a stuck state it owns whose lock or registration holder is provably dead (such as a missing proof or lane worktree still locked in Git's registration by a dead PID), it records the finding per `s11` (`D-OD8`), repairs the dead registration/lock, records an event describing what it found and repaired, and continues running.
  - **c2:** Stuck states with a live holder, ambiguous ownership, or registrations created by another tool are never removed automatically and remain operator alerts under `D-OD8`.

### Task s14: Report or fill an empty queue when no ordered work remains

Implement the empty-queue behavior ruled in [`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2) when all four ready-work sources of [Section 5.7](./operator-decisions-inside-tillr.md#57-ready-work-filed-when-no-item-waited-for-a-lane) are empty. Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:**
  - [`docs/design/operator-decisions-inside-tillr.md#OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2) — chooses whether an empty drain idles naming the rulings it waits on (Option A), dispatches the design seat on the next roadmap entry (Option B), or takes from an owner-kept filler list (Option C)
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'NoOrderedWork' && go -C tools/tillr-view test . -run 'NoOrderedWork'`
- **Criteria:**
  - **c1:** When every lane is idle and no ready work remains across mirrored designs, filed defects, split parts, or queued requests, the drain and `tillr-view` carry out the option ruled in [`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2) (under Option A, idling with zero runs spent and reporting `"no ordered work: N entries wait on your rulings"` with links to the open questions; reconciled if Option B or C is ruled).
