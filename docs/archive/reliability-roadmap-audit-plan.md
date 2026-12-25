---
title: "Reliability roadmap repair order: implementation plan"
status: deprecated
stage: SUPERSEDED
planning-actions: none
depends-on:
  - reliability-roadmap-audit.md
tags: [tillr, reliability, testing]
---

# Reliability roadmap repair order: implementation plan

This is a historical record. The [active recovery plan](../tasks/recovery-plan.md) tracks remaining work.

**Design:** [Reliability campaign: roadmap repair order](./reliability-roadmap-audit.md).
**Written against:** `58651e7b9f17fe92f41b36d2d17249e4bbd78770`, 2026-12-24.

Precedence: the design wins on behavior, the tree wins on fact, and this plan is advice.

## What this plan owns

The [campaign plan](./reliability-campaign-plan.md) already runs the cases, so no task here
repeats that work:

| Cases | Campaign task that challenges them |
| --- | --- |
| R1 to R5 | [rp1](./reliability-campaign-plan.md#task-rp1-verify-the-five-critical-consumer-reports) |
| R6 to R10 | [rp2](./reliability-campaign-plan.md#task-rp2-challenge-cross-cutting-p0-restart-risks) |
| H1 to H8 and external charters | [rp3](./reliability-campaign-plan.md#task-rp3-complete-p1-recovery-evidence-and-visibility-cases) |
| N1 | [rp4](./reliability-campaign-plan.md#task-rp4-complete-diagnostics-n1-and-boundary-controls) |

This plan owns what the design asks for and no campaign task names a home for: one row per
distinct trigger, with its evidence and disposition. That table is the **trigger ledger**, a
term coined here, at `docs/reference/reliability-trigger-ledger.md` (new). It also repairs two
existing P0 regressions that fail for reasons unrelated to the product behavior they guard.

## Evidence at the written-against commit

Many P0 triggers gained a regression after the design was written on 2026-12-15. The tests
below were run on 2026-12-24 from the module named, with `GOMAXPROCS=2`, `GOFLAGS=-p=1` and
`go test <package> -count=1 -v -run '^(<names>)$'`. A pass covers only what that test asserts.
It does not settle the whole case.

| Case | Test and package | Result | Known limit |
| --- | --- | --- | --- |
| R1 | `TestWorkflowEvaluatorMissingProducerSessionIDHoldsWithoutCrashLoop`, `tillr-drain/drain` | Pass | Missing file only; says nothing about who deleted it. |
| R1 | `TestRunRetainsReusedProducerSessionUntilConsumersSettle`, `tillr-drain/internal/dirgc` | **Fail** in a lane, pass with `TILLR_SCRATCH_DIR` unset | See task `gc-session-fixture`. |
| R2 | `TestUnreadReaderAnswerIsConsumedAutomatically`, `TestFiledRequestDefinitionObstacleMalformedAmendmentRefusedToDesign`, `tillr-drain/drain` | Pass | The second covers a filed request, not a document-declared item. |
| R2 | `TestUnreadReaderHoldYieldsToARaisedDesignConflictOnly`, `tillr-drain/drain` | **Fail** in subtest `whale` | See task `whale-hold-regression`. |
| R3 | `TestPostGateReviewQuotaRefusalIsBackendWindow`, `TestPostGateReviewQuotaCandidatePreservationAndResume`, `tillr-drain/drain` | Pass | Unreadable output without quota evidence needs its own row. |
| R4 | `TestALandExitAfterMatchingFinalReceiptClosesWithoutRelanding`, `TestAHeldLandHarnessErrorWithFinalReceiptReconcilesToLanded`, `tillr-drain/drain` | Pass | Later promotion and a newer trunk tip need their own rows. |
| R5 | `TestDeadWorkerLeaseReconciledBeforeProjectionAndControls`, `TestReassignedHeldCandidateReleasesItsSecondLane`, `tillr-drain/drain` | Pass | The shared warm slot and quarantine-clearing triggers need their own rows. |
| R6 | `TestPendingDecisionDispatchScopeContinuationAndInFlight`, `TestApplyPlanRecordedRefusesDispatchScopeNarrowedAfterPlanning`, `tillr-drain/drain`; `TestPlanDispatchScopeTransitiveClosureAndSplits`, `tillr-drain/internal/planner` | Pass | The mid-run token ceiling is separate from retry counts. |
| R7 | `TestChecksScopeHonorsCustomGoAffectedReads`, `TestChecksScopeCustomGoAffectedMixedLayout`, `tillr-gate` | Pass | Selection only; not proof identity across a changed base. |
| R8 | `TestParallelWritersClaimPinAndJoin`, `tillr-drain/drain` | Pass | Pins and joins directly. It does not call `settleParallelWriters`, so it says nothing about settlement order. |
| R9 | `TestOrphanedConflictCheckRepeatHoldsOnceAndRetryClearsIt`, `tillr-drain/drain`; `TestPlannerCircuitBreakerHaltsPingPongAndNonConvergingAttempts`, `tillr-drain/internal/planner` | Pass | The design states that a predicate test alone cannot prove termination. |
| R10 | `TestSweepLaneScratchCanceledLoopIsNotReportedAsFailure`, `TestWaitForTriggerAutoStartsRelayWhenAbsent`, `tillr-drain/drain` | Pass | Neither delays relay startup across reconnects or measures process pressure. |

The parallel settlement repair for R8 belongs to
[task pws1](../design/parallel-writer-settlement-ordering-plan.md#task-pws1-fix-parallel-writer-group-settlement-ownership-pin-before-passed-ordering-and-fail-loudly-join-pin-resolution).
Link to it from the ledger; do not build it here.

## Two gaps in the source documents

- **R2 names no source for its malformed amendment.** The design now reads "the malformed
  amendment from" followed by empty code marks. `git show b91b516e` shows the original text:
  `TILLR-22-conflict-answer-malformed-amendment-deadlock`. Use that identity in the ledger row.
- **H9 is in the roadmap but not in the design.** The
  [Wave 2 index](../roadmap.md#wave-2-consumer-reliability--bug-index) gives case `H9` to the
  row on generated defect dedupe and whole-suite-blocked defects. The design stops at H8, and
  no campaign task covers H9. Carry it in the ledger as P1 and unresolved, with that roadmap
  row as its source. Do not fold it into H7.

## Traps

- **Lane workers have `TILLR_SCRATCH_DIR` set.** `settings.EffectiveLoopDir` then returns a
  scratch path instead of `<root>/.tillr/loop`. The `tillr-drain/drain` tests clear the
  variable, but `internal/dirgc` does not. Record whether it was set for every ledger run.
- **A zero-match `-run` exits 0.** Keep `-v` and count the `--- PASS` lines.
- **Never run a whole module suite.** The lane shim refuses it. Name each test.
- **The mirror moves with the module.** After a change under `tools/tillr-drain`, run
  `just pack-sync tillr-drain` and commit the copy under `yolo-packs/tillr/` too.

**Stop and report** if a named test is gone, a red test does not fail as described, or a fix
needs a file outside the task's fence.

## Tasks

### Task gc-session-fixture: Isolate the collector tests from the lane scratch directory

The R1 retention test writes its run directories under `<root>/.tillr/loop`. Commit `638cf75d`
made `dirgc.Run` find that directory through `drainmodel.LoopDir`, which honors
`TILLR_SCRATCH_DIR`. In a lane the collector therefore looks elsewhere, prunes nothing, and
the test stops at "expected unrelated terminal run-done-1 to be pruned". Its earlier retention
assertions also pass without the collector having looked at the fixture.

Red command, from `tools/tillr-drain`:

```sh
TILLR_SCRATCH_DIR="$(mktemp -d)" go test ./internal/dirgc -count=1 -v \
  -run '^TestRunRetainsReusedProducerSessionUntilConsumersSettle$'
```

Clear the variable with `t.Setenv("TILLR_SCRATCH_DIR", "")` in `initTestRepo` in
`internal/dirgc/gc_test.go`, as `internal/worktreebudget/budget_test.go` does. That helper
serves the package's other fixtures, and no test in the package calls `t.Parallel`, which
`t.Setenv` forbids. Fence: `gc_test.go` and its mirror. Do not change `gc.go`; following the
configured scratch directory is intended.
Commit: `test(drain): isolate collector fixtures from lane scratch`.

- **After:** none
- **Seat:** `build`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `TestRunRetainsReusedProducerSessionUntilConsumersSettle` passes both with
    `TILLR_SCRATCH_DIR` set to an empty temporary directory and with it unset, with none of its
    retention or pruning assertions removed or weakened.
  - **c2:** `TestRunUsesExplicitTier2LoopDir` still passes, `gc.go` is unchanged, and
    `go run -C tools/tillr ./cmd/pack-sync-check` passes.

### Task whale-hold-regression: Update the whale conflict control to the current hold

Subtest `whale` of `TestUnreadReaderHoldYieldsToARaisedDesignConflictOnly` expects
`unreadAnswerHold` to return `node-answer-unread: scout2`. Commit `72c11216` deliberately made
that function yield to a whale or owner conflict, so the planner's own reason is shown. It did
not update this test. A temporary log line on 2026-12-24 showed the item is still held:
action `hold`, reason `conflict-whale`, seat `whale`. The genuine hold is not bypassed.

Rewrite the assertion to the current behavior. Do not revert `72c11216`. Red command, from
`tools/tillr-drain`:

```sh
go test ./drain -count=1 -v -run '^TestUnreadReaderHoldYieldsToARaisedDesignConflictOnly$'
```

Fence: `drain/design_answer_test.go` and its mirror. Correct the comment above the test if it
still describes the old reason. Stop and report if the whale decision is anything but a hold.
Commit: `test(drain): expect the whale conflict hold over an unread answer`.

- **After:** none
- **Seat:** `build`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** The `whale` subtest requires an empty `unreadAnswerHold` and a planner decision with
    action `hold`, reason `conflict-whale` and seat `whale`; the `design seat` and `owner`
    subtests keep their current assertions, and all three pass.
  - **c2:** With the `conflictRaisedForDesign` check temporarily disabled, the `design seat`
    subtest fails; the check is restored before commit, no production file changes, and
    `go run -C tools/tillr ./cmd/pack-sync-check` passes.

### Task p0-trigger-ledger: Record one row for every P0 trigger

Create `docs/reference/reliability-trigger-ledger.md`. Split R1 to R10, and the R5 paragraph
below the second table, into triggers that can fail independently. Give each a readable row
name under its case. Start from the evidence table above and rerun the named tests at the
task's own revision. Search for other tests by behavior, then read each one before citing it.

This task records evidence. It repairs nothing and writes no new test. A trigger without a
test is `unresolved` and goes to rp1 or rp2. If either has already recorded a result, link to
it instead of repeating the run.

Columns: trigger, owning layer, setup and ordered actions, expected effect, observed effect,
negative control, permanent regression, revision and date, disposition. The dispositions are
`repaired and verified`, `excluded in scope` and `unresolved`. Use one table per case and keep
long setups in prose beneath it. Follow the
[document evidence rules](../reference/document-evidence-rules.md).
Commit: `docs(reliability): record P0 trigger evidence`.

- **After:** gc-session-fixture, whale-hold-regression
- **Seat:** `verify`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every trigger and control stated for R1 to R10 in the design appears as its own row or
    is named in one, and the ledger states its row count per case separately from the 18
    historical incidents and 20 priority reports.
  - **c2:** Each cited test was run by name at the recorded revision, with its command, result,
    date and `TILLR_SCRATCH_DIR` state; skips, zero-match runs and timeouts are not passes.
  - **c3:** A row is `repaired and verified` only when its test asserts the state transition and a
    distinguishing control; every other row is `unresolved` and names the missing observation
    and the campaign task that owns it.
  - **c4:** Triggers share evidence only where trigger, state transition and result agree, and the
    row says so.

### Task p0-dispositions: Settle every P0 row for the restart review

Fold the rp1 and rp2 results into the ledger. The C2 restart review needs a disposition for
every P0 trigger, so this task turns the open rows into a definite blocker list. It neither
authorizes a restart nor repairs a defect.
Commit: `docs(reliability): settle P0 trigger dispositions`.

- **After:** p0-trigger-ledger, item-tasks-reliability-campaign-rp1, item-tasks-reliability-campaign-rp2
- **Seat:** `verify`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every P0 row is `repaired and verified` with its red-before-repair regression, `excluded
    in scope` with a control that fails when the safeguard is broken, or listed as a C2 restart
    blocker with its next action and owner.
  - **c2:** A passing case never settles an unanswered trigger in the same row group, and the
    malformed amendment in R2 has its own disposition.
  - **c3:** The ledger's blocker list is linked from the C2 section of
    `docs/archive/reliability-campaign.md`, whose blocked status this task does not change.

### Task p1-p2-dispositions: Record residual P1 and P2 risks

Extend the ledger with H1 to H9, the external-charter cases and N1. Each semicolon in the H
rows separates checks that can fail independently. Use the rp3 and rp4 results, and carry H9
from the roadmap as described above.
Commit: `docs(reliability): record residual P1 and P2 risks`.

- **After:** p0-dispositions, item-tasks-reliability-campaign-rp3, item-tasks-reliability-campaign-rp4
- **Seat:** `verify`
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Every independent H1 to H8, external-charter and N1 check has a row with evidence and a
    disposition, and shipped repairs are recorded as regression checks, not new repairs.
  - **c2:** Each unresolved row names its owning layer, impact, safe next action and recovery path.
  - **c3:** H9 has a P1 row sourced to its roadmap entry, and any row showing work loss,
    unauthorized execution, false success, a crash loop, unbounded spend or no safe next action
    is promoted to P0 and added to the C2 blocker list.

## Don't

- Don't add new regressions in the ledger tasks. rp1 to rp4 own them, and two writers would
  produce competing tests for one trigger.
- Don't turn feature requests, capacity tuning or policy choices into rows. The design's scope
  check excludes them.
- Don't hold a reproduced P0 repair for the ledger. The design ships critical fixes as they are
  ready.
