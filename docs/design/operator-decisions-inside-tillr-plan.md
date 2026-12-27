---
title: "Operator decisions inside tillr - implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-27
planning-actions: none
depends-on:
  - operator-decisions-inside-tillr.md
summary: "Completion audit at 3537bed9: all original operator-decisions slices and the later D-OD14/D-OD15 extensions are represented on trunk. Later owner rulings retire direct operator/owner holds, so the original all-no-fact-to-design route is implemented through executable drain, repair-item, designer, outside-condition, and whale handlers."
---

# Operator decisions inside tillr - implementation plan

**Design:** [`operator-decisions-inside-tillr.md`](./operator-decisions-inside-tillr.md)
**Design stamped at:** completion reconciliation on 2026-12-22
**Tree surveyed at:** `bfd78005b12e4915321a012b5041b47ba2263b4e` (2026-12-23)

The task cuts, internal package boundaries, and store/event details below are engineering choices made for [`operator-decisions-inside-tillr.md`](./operator-decisions-inside-tillr.md) (`D-OD1` to `D-OD25`, designer's decisions; `D-OD8` amended 2026-12-01, `D-OD13` added 2026-11-30, `D-OD14` added 2026-12-20 from operator requests and reconciled 2026-12-22 with `5408ffad`, `D-OD15` added 2026-12-22 from an operator request, `D-OD16`, `D-OD17`, `D-OD18`, and `D-OD19` added 2026-12-23 from operator requests, `D-OD20`, `D-OD21`, and `D-OD22` added 2026-12-24 from operator requests (`D-OD21` amended 2026-12-25 and 2026-12-27), `D-OD23` added 2026-12-25 and `D-OD24` and `D-OD25` added 2026-12-26 from operator requests, with `D-OD14`, `D-OD15`, and `D-OD21` points 1–4 built by filed requests and `D-OD16`, `D-OD17`, `D-OD18`, `D-OD19`, `D-OD20`, `D-OD21` point 5, `D-OD22`, `D-OD23`, `D-OD24`, and `D-OD25` tracked by separate filed requests rather than tasks here); the owner may overturn any of them, and open questions [`OQ-OD1`](./operator-decisions-inside-tillr.md#OQ-OD1), [`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2), and [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) were ruled by the owner on 2026-12-02 (Option A), as recorded in the owning design's Decision Ledger.

## Completion ground truth on HEAD

- **All thirteen slices are delivered.** Recording and watch slices (`788d16ac`, `f2020033`), deduplicated tooling repair (`c45a66e1`, narrowed by `4b8e467e`), filed-request design routing (including tested `seat` routing in `3ec96100`), blocker promotion (`e3b6bede`), declared/automatic fault clears (`865d3034`, `6ea24f55`, `5be4244a`), executable no-fact handlers (`c9a7d811`), proved-fixer and already-on-trunk closing checks (`resolveProvedFixers`, `6e9a67fd`), invariant detection and D-OD8 routing (`1681b6f6`, `be519c6c`), startup dead-lock repair, and empty-queue reporting (`d11a9cb7`) are present at the audited tree.
- **`D-OD13` protocol is built and its direct owner hold is retired.** `OBSTACLE: access` still requires `MISSING` and `EVIDENCE`, and invalid in-repository claims return to the worker, but [Operating rulings §3.6](../reference/operating-rulings.md#36-conflict-and-obstacle-routing-without-owner-holds) supersedes `waiting_on: owner`: external state uses drain/outside-condition/whale handling and genuine policy questions use `OQ-*` plus `question-open`.
- **`D-OD14`, `D-OD15`, and `D-OD21` (points 1–4) are built as bounded recovery follow-ups.** `releaseMissingWorktreePreserveFaults`, stale-`item_base_sha` settlement recovery, and `releaseRecoveredInfrastructureRepeatFaults` (`7cfb2b38`, with [statemap-liveness §8.6](./statemap-liveness.md#86-admitting-an-investigation) admission integration in `5ba0d912`) mark bounded clears, preserve live work, and leave returning faults on executable handlers. `D-OD16` (transaction-entry `SQLITE_BUSY` recovery), `D-OD18` (`access` holds for denied paths and missing lane tools), `D-OD19` (receipt settlement for an `item_base_sha` on trunk history), `D-OD20` (releasing inactive failed-preservation examination claims while retaining unbounded lane leases), `D-OD21` point 5 (recognizing Pi's `Provider stream timed out` / `streamIdleTimeoutMs` wording in `statedending.IsProviderTimeoutError`), `D-OD22` (the `restage-lane` command for a held lane with an off-trunk `item_base_sha`, partly built), `D-OD25` (checking a faulted command's launch before its retry), and `D-OD24` (replaying a lane past a landed duplicate with earlier-node commits kept, and stale-base recovery text that depends on whether the item base is on trunk) remain separately filed extensions; `D-OD17`'s current routed form is the superseding [pre-dispatch already-resolved design](./pre-dispatch-already-resolved-check.md). None reopens the original plan.
- **A registration that startup repair leaves alone is not always an alert.** Only what `checkWorktrees` reports is routed, and it skips every path outside the drain's own directories. Where Task s13 says a state remains an operator alert, read that within the limits listed in [Section 5.5](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand).
- **The companion plan is historical, not a queue source for remaining work.** The task sections below document the landing contract and are retained only until design graduation removes the plan.

## Map and traps

- **Drain architecture ceiling (`TestArchitecture`):** Every task touching `tools/tillr-drain` must pass `go -C tools/tillr-drain test . -run '^TestArchitecture$'`. Never add a new domain `.go` file directly in `tools/tillr-drain/drain/` (place new logic under `tools/tillr-drain/internal/<pkg>`), keep `*_bridge.go` and `*_aliases.go` files restricted to type aliases, re-exports, and forwarding wrappers of at most 10 lines, and never raise a field or mutex ceiling on `struct Loop`.
- **Pack mirror and formatting:** Every task touching `tools/tillr*` or `config/tillr/*` must stage new files first, run `just format`, and run `just pack-sync` in the same commit so `yolo-packs/tillr/files/local/share/tillr/` stays identical.
- **No subprocess `uvx` under `go test`:** Any new `tillr-item` or `tillr-drain` test exercising sync or question state must inject a stub `QuestionsCmd` or `vantage.ParseIndex` rather than invoking real `uvx`.
- **Settled owner rulings ([`OQ-OD1`](./operator-decisions-inside-tillr.md#OQ-OD1), [`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2), [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3)), all three ruled by the owner on 2026-12-02 (Option A); no task waits on an open question:**
  - `s1`, `s2`, `s4`, `s5`, `s6`, `s7`, `s9`, `s10`, `s11`, `s11b`, and `s12` are built.
  - `s3` implements [OQ-OD3](./operator-decisions-inside-tillr.md#OQ-OD3) for request definition/seat decisions; `s8` is represented by executable design, repair-item, drain, and whale fault handlers rather than one universal design bounce.
  - `s13` implements [OQ-OD1](./operator-decisions-inside-tillr.md#OQ-OD1) for provably dead drain-owned registrations; `s14` implements [OQ-OD2](./operator-decisions-inside-tillr.md#OQ-OD2) idle/report behavior.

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

Send `OBSTACLE: definition` and `OBSTACLE: seat` (after exhausting same-seat backend escalation in `escalateSeat`) on filed requests - plus sound-tool `OBSTACLE: definition` findings from `defect-*` runs back onto their waiting items - to the existing `design` seat (Option A of [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3), ruled 2026-12-02) rather than `Mover = "operator"`, supporting the four answer forms of [Section 5.1](./operator-decisions-inside-tillr.md#51-a-hold-answered-with-a-technical-decision) and quoting item-recorded answers in every later brief for that item. Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./obstacles -run 'RequestDefinition|RequestSeat|ItemAnswerBrief|SoundToolAnswer'`
- **Criteria:**
  - **c1:** `OBSTACLE: definition` and post-escalation `OBSTACLE: seat` on a filed request dispatch the `design` seat per Option A of [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) (never setting `mover: "operator"`), staging the request's words, obstacle fields, run report and candidate if any, prior item answers, and reached design documents into its brief.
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

Send item faults with `clearing_fact = none` - and faults whose `(reason, detail)` recurs on the same item after a prior clearing fact held - to the existing `design` seat (Option A of [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3), ruled 2026-12-02) with the full evidence packet of [Section 5.4](./operator-decisions-inside-tillr.md#54-a-fault-cleared-and-an-item-whose-fault-returned), and retire remaining `operator` movers from `tools/tillr-drain/holdrules` (`D-OD11`). Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** s3, s5, s7
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./holdrules -run 'FaultDiagnosis|ReturningFault|NoOperatorMover'`
- **Criteria:**
  - **c1:** An active item fault with `clearing_fact = none`, or an item fault whose `(reason, detail)` is recorded again on the same item after its prior clearing fact held, dispatches the `design` seat per Option A of [`OQ-OD3`](./operator-decisions-inside-tillr.md#OQ-OD3) with the fault's reason and detail, run log, earlier item faults (both occurrences and prior clearing fact on a return), and trunk commits since the run's base.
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

**Already built; no code change remains.** `1681b6f6` landed detection and defect filing, and `be519c6c` landed the routing described here, which is the same work as [Task s11b](#task-s11b-route-invariant-findings-between-defect-items-and-operator-alerts-d-od8-amendment). The routing is `Tracker`, `Route`, and `SyncAlerts` in `tools/tillr-drain/internal/invariants/alert.go`, called from `checkInvariants` in `tools/tillr-drain/drain/defect.go` and from `ClosedStoreWatch` in `tools/tillr-drain/keep/closedstore.go`. A worker given this task runs the verification command and checks the criteria against the tree. If they hold, it makes no commit: it ends with `no_change` where its run offers that ending, and otherwise with `OBSTACLE: definition` whose evidence says the criteria are already met on trunk and names `be519c6c`, so that a read-only closing check decides ([Section 5.3](./operator-decisions-inside-tillr.md#53-an-item-whose-fix-already-landed)). If a criterion does not hold, it fixes only that gap.

Startup repair is separate work ([Task s13](#task-s13-repair-drain-owned-dead-holder-stuck-states-at-startup)). In a tillr-source repository it files a `defect-*` item for each dead lock it clears, as [`OQ-OD1`](./operator-decisions-inside-tillr.md#OQ-OD1) requires. That filing does not pass through `Route`, so it does not breach the zero-defect rule of criterion `c2`, which covers the findings `Route` receives.

The landed contract, from the 2026-12-01 amendment to `D-OD8` ([Section 5.5](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand)): wait one full pass before acting on loop-cleared transient findings, file deduplicated `defect-*` items only for persistent tillr-code defects (`run-not-live`, `idle-lane`, `closed-store`) when the operated repository holds tillr's source (`tools/tillr/go.mod` declaring `module github.com/mschulkind-oss/tillr`), and emit deduplicated `drain.invariant-alert` / `drain.invariant-alert-cleared` events plus a shipped `tillr-watch` rule (`tools/tillr-watch/rules/drain-invariant-alert.toml`) carrying the concrete remedy command (with no `defect-*` item and no `blocked_by` edges) for host/Git/store/external-tool states (`worktree-missing`, `lock-dead-holder`, `blocked-cycle`), `closed-store` restart notice, and all findings in consumer repositories, without repairing the observed state. Follow `TestArchitecture` rules (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/invariants ./keep -run 'InvariantDefect|InvariantAlert|ClosedStoreLoop' && go -C tools/tillr-watch test ./... -run 'InvariantAlert|Rules'`
- **Criteria:**
  - **c1:** Loop-cleared transient violations (`lock-dead-holder` with `"initializing"` and no live holder, unlocked `worktree-missing` under a collected lane, and startup `run-not-live` before the pass reaper runs) neither file a `defect-*` item nor emit `drain.invariant-alert` on first sight, acting only if the same `(kind, subject)` persists across a full pass.
  - **c2:** Persistent `worktree-missing`, `lock-dead-holder`, and `blocked-cycle` violations in any repository - and all six invariant kinds in a consumer repository lacking `tools/tillr/go.mod` declaring `module github.com/mschulkind-oss/tillr` - emit deduplicated `drain.invariant-alert` (and `drain.invariant-alert-cleared` once gone) carrying the kind's remedy command from [Section 5.5](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand), file zero `defect-*` items, and write zero `blocked_by` edges; a shipped `tools/tillr-watch/rules/drain-invariant-alert.toml` rule surfaces the alert and remedy command without mutating state (`D-TW2`).
  - **c3:** In a tillr-source repository, persistent `run-not-live` and `idle-lane` violations file one deduplicated `defect-*` item wiring `Violation.Stalled` via `blocked_by`, and `closed-store` both emits the `drain.invariant-alert` restart notice and files one deduplicated `defect-*` item with no `blocked_by` waiters.

### Task s11b: Route invariant findings between defect items and operator alerts (D-OD8 amendment)

Rework task after landed `s11` (`1681b6f6`) implementing the 2026-12-01 `D-OD8` amendment ([Section 5.5](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand)): wait one full pass before acting on loop-cleared transient findings, file deduplicated `defect-*` items only for persistent tillr-code defects (`run-not-live`, `idle-lane`, `closed-store`) when the operated repository holds tillr's source (`tools/tillr/go.mod` declaring `module github.com/mschulkind-oss/tillr`), and emit deduplicated `drain.invariant-alert` / `drain.invariant-alert-cleared` events plus a shipped `tillr-watch` rule (`tools/tillr-watch/rules/drain-invariant-alert.toml`) carrying the concrete remedy command (with no `defect-*` item and no `blocked_by` edges) for host/Git/store/external-tool states (`worktree-missing`, `lock-dead-holder`, `blocked-cycle`), `closed-store` restart notice, and all findings in consumer repositories, without repairing the observed state. Register `drain.invariant-alert` and `drain.invariant-alert-cleared` in `tools/tillr/eventcontract/contract.json` if event contract tests require it. Follow `TestArchitecture` rules (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), stage new files, and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** s11
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./internal/invariants ./keep -run 'InvariantDefect|InvariantAlert|ClosedStoreLoop' && go -C tools/tillr-watch test ./... -run 'InvariantAlert|Rules'`
- **Criteria:**
  - **c1:** Loop-cleared transient violations (`lock-dead-holder` with `"initializing"` and no live holder, unlocked `worktree-missing` under a collected lane, and startup `run-not-live` before the pass reaper runs) neither file a `defect-*` item nor emit `drain.invariant-alert` on first sight, acting only if the same `(kind, subject)` persists across a full pass.
  - **c2:** Persistent `worktree-missing`, `lock-dead-holder`, and `blocked-cycle` violations in any repository - and all six invariant kinds in a consumer repository lacking `tools/tillr/go.mod` declaring `module github.com/mschulkind-oss/tillr` - emit deduplicated `drain.invariant-alert` (and `drain.invariant-alert-cleared` once gone) carrying the kind's remedy command from [Section 5.5](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand), file zero `defect-*` items, and write zero `blocked_by` edges; a shipped `tools/tillr-watch/rules/drain-invariant-alert.toml` rule surfaces the alert and remedy command without mutating state (`D-TW2`).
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

Per Option A of [`OQ-OD1`](./operator-decisions-inside-tillr.md#OQ-OD1) (ruled 2026-12-02), repair provably dead-holder stuck states owned by the drain at startup after recording the finding and filing the defect task, while leaving registrations owned by another tool as operator alerts under `D-OD8` ([Section 5.5](./operator-decisions-inside-tillr.md#55-a-stuck-state-cleared-by-hand), [Section 12](./operator-decisions-inside-tillr.md#12-the-build-in-slices-that-each-land-alone) Slice 13). Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** s11b
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain ./keep -run 'StartupStuckStateRepair'`
- **Criteria:**
  - **c1:** When the drain starts and finds a stuck state it owns whose lock or registration holder is provably dead (such as a missing proof or lane worktree still locked in Git's registration by a dead PID), it records the finding per `s11` (`D-OD8`), repairs the dead registration/lock, records an event describing what it found and repaired, and continues running.
  - **c2:** Stuck states with a live holder, ambiguous ownership, or registrations created by another tool are never removed automatically and remain operator alerts under `D-OD8`.

### Task s14: Report or fill an empty queue when no ordered work remains

Implement Option A of [`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2) (ruled 2026-12-02): stay idle and report what rulings the drain is waiting on when all four ready-work sources of [Section 5.7](./operator-decisions-inside-tillr.md#57-ready-work-filed-when-no-item-waited-for-a-lane) are empty. Place new `tools/tillr-drain` code under `tools/tillr-drain/internal/` (no new domain `.go` file in `drain/`, `*_bridge.go` and `*_aliases.go` wrappers at most 10 lines, `struct Loop` within its field and mutex ceilings), and run `just format` and `just pack-sync`.

- **Seat:** `build`
- **After:** none
- **Waits on questions:** none
- **Verify:** `go -C tools/tillr-drain test . -run '^TestArchitecture$' && go -C tools/tillr-drain test ./drain -run 'NoOrderedWork' && go -C tools/tillr-view test . -run 'NoOrderedWork'`
- **Criteria:**
  - **c1:** When every lane is idle and no ready work remains across mirrored designs, filed defects, split parts, or queued requests, the drain and `tillr-view` carry out Option A of [`OQ-OD2`](./operator-decisions-inside-tillr.md#OQ-OD2): idling with zero runs spent and reporting `"no ordered work: N entries wait on your rulings"` with links to the open questions.
