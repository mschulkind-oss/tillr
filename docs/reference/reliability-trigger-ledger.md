---
title: "Reliability trigger ledger: P0 evidence"
---

# Reliability trigger ledger: P0 evidence

This ledger keeps independent restart risks open when a neighboring regression passes.
It implements [task p0-trigger-ledger](../archive/reliability-roadmap-audit-plan.md#task-p0-trigger-ledger-record-one-row-for-every-p0-trigger)
against the [P0 design](../archive/reliability-roadmap-audit.md#p0-five-critical-consumer-reports),
including [R6 to R10 and the additional R5 ownership paragraph](../archive/reliability-roadmap-audit.md#p0-risks-outside-the-critical-rows).
It records evidence only: no product repair, new regression, exclusion decision or restart authorization.

## Inventory and disposition rules

There are **111 P0 trigger/control rows**: R1: 5, R2: 9, R3: 6, R4: 12, R5: 25, R6: 17, R7: 14, R8: 7, R9: 11, R10: 5.
Of these, **32 are repaired and verified** for the narrow transition stated, and **79 are unresolved**. None is excluded in scope.
These counts are separate from the campaign's **18 historical incidents** and
**20 priority reports**; a trigger/control row is not an additional incident or report.

Each table has the nine required columns. A control may be a named variant within a row;
it does not silently settle a different trigger. Evidence IDs identify executed functions,
not a pass for their whole case. When rows cite one multi-phase regression, they use only
the phase/variant whose trigger, transition and result are described in that row. They are
separate observations within one fixture, not deduplicated reports with different triggers.
Partial evidence is explicitly marked and never inherits a verified disposition.

`repaired and verified` here requires assertions for the stated transition and a distinguishing
control in the executed test. It does not claim that this audit repaired code or established a
red-before-repair history. Restart-level dispositions, including red-before-repair evidence
and exclusion controls, remain with
[p0-dispositions](../archive/reliability-roadmap-audit-plan.md#task-p0-dispositions-settle-every-p0-row-for-the-restart-review).
Every unresolved row names the missing observation and its owner:
[rp1](../archive/reliability-campaign-plan.md#task-rp1-verify-the-five-critical-consumer-reports)
for R1 to R5, or
[rp2](../archive/reliability-campaign-plan.md#task-rp2-challenge-cross-cutting-p0-restart-risks)
for R6 to R10. These rows remain open for the C2 review; this document does not change C2 status.

The malformed-amendment identity is `TILLR-22-conflict-answer-malformed-amendment-deadlock`,
as restored by the [plan's source-gap note](../archive/reliability-roadmap-audit-plan.md#two-gaps-in-the-source-documents).
The roadmap's **H9** (generated defect dedupe and whole-suite-blocked defects) remains **P1,
unresolved**, sourced to the [Wave 2 index](../roadmap.md#wave-2-consumer-reliability--bug-index).
It is not H7 and is not counted as P0 here; its detailed row belongs to
[p1-p2-dispositions](../archive/reliability-roadmap-audit-plan.md#task-p1-p2-dispositions-record-residual-p1-and-p2-risks).
Parallel-reader controls belong to H3, not the R8 writer rows.

The design's B5/B6 controls (both orders of competing operations and varied inputs/schedules)
remain required at campaign level. A row verified for a stated fixture transition does not
claim arbitrary schedule coverage: rp1 owns the remaining R1 to R5 schedules, and rp2 owns
R6 to R10. Ordered restart, interference and reverse-order gaps are explicit below. Real
disposable Git/SQLite/files were used by the named fixtures; an injected error is identified
as such and does not establish real lock-contention behavior.

## Revision, environment and commands

**V1** means revision `e15e224783cd2a8fb019325dc23dc726f976c833`, run date
**2026-12-25 (UTC date)**. All rows use V1; rows without a run record an inventory at V1,
not an execution result. `git merge-base --is-ancestor` confirmed that this revision is in HEAD.
Only the ledger changed after the runs.

Every command used `GOMAXPROCS=2`, `GOFLAGS=-p=1`, `-count=1`, `-v` and an anchored
explicit test-name expression. The invoking lane had `TILLR_SCRATCH_DIR` **set to its lane
scratch directory** on every run. `TMPDIR` also pointed there for temporary fixtures.
The drain package's `TestMain` strips ambient `TILLR_*` variables (see
[`ambientWorkerEnv`](../../tools/tillr-drain/drain/testmain_env_test.go)); the collector fixture's
[`initTestRepo`](../../tools/tillr-drain/internal/dirgc/gc_test.go) explicitly sets
`TILLR_SCRATCH_DIR=""`. Planner and gate runs inherited the set variable; no extra clearing
was requested by these commands. These environment distinctions are part of each result.
No lane directory path or ephemeral output is cited as durable evidence.

To reproduce, run the following from the repository root with `TILLR_SCRATCH_DIR` set
to the current lane's scratch directory. All package commands below were executed once;
the first returned 1 and the other four returned 0.

### Run C1

```sh
(cd tools/tillr-drain && GOMAXPROCS=2 GOFLAGS=-p=1 TMPDIR="$TILLR_SCRATCH_DIR" \
  go test ./drain -count=1 -v \
  -run '^(TestWorkflowEvaluatorMissingProducerSessionIDHoldsWithoutCrashLoop|TestUnreadReaderAnswerIsConsumedAutomatically|TestFiledRequestDefinitionObstacleMalformedAmendmentRefusedToDesign|TestUnreadReaderHoldYieldsToARaisedDesignConflictOnly|TestPostGateReviewQuotaRefusalIsBackendWindow|TestPostGateReviewQuotaCandidatePreservationAndResume|TestALandExitAfterMatchingFinalReceiptClosesWithoutRelanding|TestAHeldLandHarnessErrorWithFinalReceiptReconcilesToLanded|TestDeadWorkerLeaseReconciledBeforeProjectionAndControls|TestReassignedHeldCandidateReleasesItsSecondLane|TestPendingDecisionDispatchScopeContinuationAndInFlight|TestApplyPlanRecordedRefusesDispatchScopeNarrowedAfterPlanning|TestParallelWritersClaimPinAndJoin|TestOrphanedConflictCheckRepeatHoldsOnceAndRetryClearsIt|TestSweepLaneScratchCanceledLoopIsNotReportedAsFailure|TestWaitForTriggerAutoStartsRelayWhenAbsent)$')
```

Matched 16 top-level tests: 15 passed, 1 failed. No skips, zero-match results or timeouts counted as passes.

### Run C2

```sh
(cd tools/tillr-drain && GOMAXPROCS=2 GOFLAGS=-p=1 TMPDIR="$TILLR_SCRATCH_DIR" \
  go test ./internal/dirgc -count=1 -v \
  -run '^(TestRunRetainsReusedProducerSessionUntilConsumersSettle)$')
```

Matched 1 top-level tests: 1 passed. No skips, zero-match results or timeouts counted as passes.

### Run C3

```sh
(cd tools/tillr-drain && GOMAXPROCS=2 GOFLAGS=-p=1 TMPDIR="$TILLR_SCRATCH_DIR" \
  go test ./internal/planner -count=1 -v \
  -run '^(TestPlanDispatchScopeTransitiveClosureAndSplits|TestPlannerCircuitBreakerHaltsPingPongAndNonConvergingAttempts)$')
```

Matched 2 top-level tests: 2 passed. No skips, zero-match results or timeouts counted as passes.

### Run C4

```sh
(cd tools/tillr-gate && GOMAXPROCS=2 GOFLAGS=-p=1 TMPDIR="$TILLR_SCRATCH_DIR" \
  go test . -count=1 -v \
  -run '^(TestChecksScopeHonorsCustomGoAffectedReads|TestChecksScopeCustomGoAffectedMixedLayout)$')
```

Matched 2 top-level tests: 2 passed. No skips, zero-match results or timeouts counted as passes.

### Run C5

```sh
(cd tools/tillr-drain && GOMAXPROCS=2 GOFLAGS=-p=1 TMPDIR="$TILLR_SCRATCH_DIR" \
  go test ./drain -count=1 -v \
  -run '^(TestPostLandingSyncDoesNotClobberDesignToPlanPromotion|TestConflictCheckReadPathsUseCandidateForkPoint|TestTrunkProofDisableCommitDoesNotCascade)$')
```

Matched 3 top-level tests: 3 passed. No skips, zero-match results or timeouts counted as passes.

Run C1 failed before relay startup in E21: `build tillr: chdir ../../tillr-cli: no such file or directory`.
The other 15 named tests in that invocation passed. This fixture failure remains unresolved;
the remaining named commands ran without repairing or rerunning it. No claim about relay
startup behavior follows from the failed fixture build.
Across C1 to C5, **24 named tests matched, 23 passed and 1 failed**.

Before rerunning, this audit searched for existing case results with:

```sh
rg -n 'rp1|rp2|R[1-9][ .·:-]|R10[ .·:-]' \
  docs/reference/reliability* docs/archive/reliability-campaign* \
  docs/archive/reliability-roadmap-audit*
```

Within that document scope, the matches were design/plan requirements and the plan's older
run table; they did not provide an rp1/rp2 result for these triggers. This is not a claim about
untracked stores or other documents. No store exploration was used.

Tests were located first by the plan's exact function names, then by behavior with `rg` over
`tools/tillr-drain/drain/*test.go` and `tools/tillr-gate/*test.go` for receipt, quota, warm,
quarantine, promotion, no-change, token, scope, proof, relay, conflict, parallel and lease terms.
Every function cited below was read, including its assertions, before assigning a disposition.
Search hits alone are not coverage; unexecuted candidate tests are not cited as proof.

## Permanent regression catalog

Each entry carries V1's date/environment and its command result through C1 to C5 above.
A passing regression may still leave its ledger row unresolved when an assertion or control
is missing. E21 has no observed product transition.

| Evidence | Permanent regression and source | Command | Result at V1 |
| --- | --- | --- | --- |
| E01 | `TestWorkflowEvaluatorMissingProducerSessionIDHoldsWithoutCrashLoop` in [tools/tillr-drain/drain/workflow_evaluator_test.go](../../tools/tillr-drain/drain/workflow_evaluator_test.go) | C1 | Passed |
| E02 | `TestRunRetainsReusedProducerSessionUntilConsumersSettle` in [tools/tillr-drain/internal/dirgc/gc_test.go](../../tools/tillr-drain/internal/dirgc/gc_test.go) | C2 | Passed |
| E03 | `TestFiledRequestDefinitionObstacleMalformedAmendmentRefusedToDesign` in [tools/tillr-drain/drain/blocked_answer_test.go](../../tools/tillr-drain/drain/blocked_answer_test.go) | C1 | Passed |
| E04 | `TestUnreadReaderAnswerIsConsumedAutomatically` in [tools/tillr-drain/drain/footer_test.go](../../tools/tillr-drain/drain/footer_test.go) | C1 | Passed |
| E05 | `TestUnreadReaderHoldYieldsToARaisedDesignConflictOnly` in [tools/tillr-drain/drain/design_answer_test.go](../../tools/tillr-drain/drain/design_answer_test.go) | C1 | Passed |
| E06 | `TestPostGateReviewQuotaRefusalIsBackendWindow` in [tools/tillr-drain/drain/post_gate_review_routing_test.go](../../tools/tillr-drain/drain/post_gate_review_routing_test.go) | C1 | Passed |
| E07 | `TestPostGateReviewQuotaCandidatePreservationAndResume` in [tools/tillr-drain/drain/post_gate_review_routing_test.go](../../tools/tillr-drain/drain/post_gate_review_routing_test.go) | C1 | Passed |
| E08 | `TestALandExitAfterMatchingFinalReceiptClosesWithoutRelanding` in [tools/tillr-drain/drain/land_exit_receipt_test.go](../../tools/tillr-drain/drain/land_exit_receipt_test.go) | C1 | Passed |
| E09 | `TestAHeldLandHarnessErrorWithFinalReceiptReconcilesToLanded` in [tools/tillr-drain/drain/land_harness_receipt_reconcile_test.go](../../tools/tillr-drain/drain/land_harness_receipt_reconcile_test.go) | C1 | Passed |
| E10 | `TestDeadWorkerLeaseReconciledBeforeProjectionAndControls` in [tools/tillr-drain/drain/dead_worker_lease_r5_test.go](../../tools/tillr-drain/drain/dead_worker_lease_r5_test.go) | C1 | Passed |
| E11 | `TestReassignedHeldCandidateReleasesItsSecondLane` in [tools/tillr-drain/drain/held_lane_reassigned_test.go](../../tools/tillr-drain/drain/held_lane_reassigned_test.go) | C1 | Passed |
| E12 | `TestPendingDecisionDispatchScopeContinuationAndInFlight` in [tools/tillr-drain/drain/dispatch_scope_gate_test.go](../../tools/tillr-drain/drain/dispatch_scope_gate_test.go) | C1 | Passed |
| E13 | `TestApplyPlanRecordedRefusesDispatchScopeNarrowedAfterPlanning` in [tools/tillr-drain/drain/gathered_test.go](../../tools/tillr-drain/drain/gathered_test.go) | C1 | Passed |
| E14 | `TestPlanDispatchScopeTransitiveClosureAndSplits` in [tools/tillr-drain/internal/planner/dispatch_scope_test.go](../../tools/tillr-drain/internal/planner/dispatch_scope_test.go) | C3 | Passed |
| E15 | `TestChecksScopeHonorsCustomGoAffectedReads` in [tools/tillr-gate/checkscope_test.go](../../tools/tillr-gate/checkscope_test.go) | C4 | Passed |
| E16 | `TestChecksScopeCustomGoAffectedMixedLayout` in [tools/tillr-gate/checkscope_test.go](../../tools/tillr-gate/checkscope_test.go) | C4 | Passed |
| E17 | `TestParallelWritersClaimPinAndJoin` in [tools/tillr-drain/drain/parallel_writers_test.go](../../tools/tillr-drain/drain/parallel_writers_test.go) | C1 | Passed |
| E18 | `TestOrphanedConflictCheckRepeatHoldsOnceAndRetryClearsIt` in [tools/tillr-drain/drain/conflict_check_orphan_test.go](../../tools/tillr-drain/drain/conflict_check_orphan_test.go) | C1 | Passed |
| E19 | `TestPlannerCircuitBreakerHaltsPingPongAndNonConvergingAttempts` in [tools/tillr-drain/internal/planner/circuit_breaker_test.go](../../tools/tillr-drain/internal/planner/circuit_breaker_test.go) | C3 | Passed |
| E20 | `TestSweepLaneScratchCanceledLoopIsNotReportedAsFailure` in [tools/tillr-drain/drain/lane_scratch_sweep_test.go](../../tools/tillr-drain/drain/lane_scratch_sweep_test.go) | C1 | Passed |
| E21 | `TestWaitForTriggerAutoStartsRelayWhenAbsent` in [tools/tillr-drain/drain/trigger_notify_test.go](../../tools/tillr-drain/drain/trigger_notify_test.go) | C1 | Failed before setup |
| E22 | `TestPostLandingSyncDoesNotClobberDesignToPlanPromotion` in [tools/tillr-drain/drain/sync_post_landing_race_test.go](../../tools/tillr-drain/drain/sync_post_landing_race_test.go) | C5 | Passed |
| E23 | `TestConflictCheckReadPathsUseCandidateForkPoint` in [tools/tillr-drain/drain/conflict_answer_settle_test.go](../../tools/tillr-drain/drain/conflict_answer_settle_test.go) | C5 | Passed |
| E24 | `TestTrunkProofDisableCommitDoesNotCascade` in [tools/tillr-drain/drain/heavy_disable_test.go](../../tools/tillr-drain/drain/heavy_disable_test.go) | C5 | Passed |

## R1: Producer session retention and evaluation

**5 rows.** E02 is one three-phase collection fixture: active consumer, terminal item with an unsettled reader, then last reader settled. Its unrelated old directory is a positive pruning control; R1.04 does not establish who deleted the file.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R1.01 · Live reused producer survives collection | Core B2 / collector | Seed attempt-2 reuse of an old producer with NULL runs.item_id; collect while consumer is active. | Keep producer directory and session-id. | E02 passed: producer and file remain; unrelated expired run is removed. | Unrelated terminal run must be pruned in the same sweep. | E02 | V1 | repaired and verified |
| R1.02 · Unsettled read-only consumer retains producer | Core B2 / collector | After the live-consumer sweep, mark item landed; add unsettled read_only_runs; collect again. | Keep producer until last consumer settles. | E02 passed: producer directory remains. | Set settled=1 and collect: producer is then pruned. | E02 | V1 | repaired and verified |
| R1.03 · Last consumer settles and cleanup resumes | Core B2 / collector | Set last read-only consumer settled; collect expired producer. | Remove producer only after all consumers settle. | E02 passed: producer is removed. | Earlier active and unsettled phases retain it. | E02 | V1 | repaired and verified |
| R1.04 · Missing producer session before evaluation | Core B2 / evaluator | Complete two producers; confirm evaluator is next; remove first session-id; run three passes. | No crash loop or unrelated launch; record fault and free examination lane. | E01 passed: no pass errors or extra runs; candidate-record-incomplete; lane idle. | Before removal evaluator dispatch is eligible, rather than held from the start. | E01 | V1 | repaired and verified |
| R1.05 · Normal reuse reaches evaluation | Core B2 / evaluator | Reuse producer with session-id intact; evaluate; then settle and collect. | Evaluator consumes the retained input successfully. | E02 seeds reuse links; E01 stops before successful evaluation. Neither asserts this complete reuse sequence. | Compare missing-file hold in R1.04. | E01, E02 (partial only). | V1 | unresolved; rp1: Observe actual evaluator consumption after collection; do not infer collector deletion from R1.04. |

## R2: Unread answers, conflict authority and malformed amendments

**9 rows.** E05 compares design, owner and whale authority in one fixture; the owner assertion is weaker than an actual hold assertion. The filed amendment and historical document-declared trigger do not share a disposition.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R2.01 · Raised design conflict overrides unread hold | Core B1 / planner | Seed legacy unread reader; raise conflict waiting on design; plan. | Clear unreadAnswerHold and dispatch design. | E05 design-seat subtest passed: empty unread hold; design dispatch. | Whale variant holds for conflict-whale rather than dispatching design. | E05 | V1 | repaired and verified |
| R2.02 · Automatic retry consumes valid answer once | Core B1 / planner | Seed valid unread reader; plan next eligible pass; repeat planning. | Consume once and retry at build with all four read answers reused. | E04 passed: one consumption event, scout2 passed, retry attempt 2 at node 4, four reused nodes; planning starts no builders. Repeated-pass exactly-once control is not asserted. | Repeat pass must not add consumption events or start work. | E04 (partial). | V1 | unresolved; rp1: Repeat eligible passes and establish exactly-once consumption. |
| R2.03 · Blocked conflict-design automatic dispatch | Core B1 / planner | Block item with raised conflict-design and unread answer; allow next automatic pass. | Dispatch authorized design correction without wedging. | E05 covers the legacy reader planner fixture, not a separately asserted blocked-item lifecycle. | A genuine owner hold stays held. | E05 (partial). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R2.04 · Blocked conflict-design explicit retry | Core B1 / retry | Block item with raised conflict-design; issue the accepted retry; plan again. | Accepted retry moves only authorized work. | Not exercised in this audit. | Reject a retry that would bypass a genuine owner hold. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R2.05 · Genuine owner hold | Core B1 / planner | Raise owner conflict on unread-reader fixture; plan or retry. | Remain held for the owner; never launch work. | E05 owner subtest only rejects a node-answer-unread reason; it does not require hold action or prove retry refusal. | Design conflict may dispatch; whale conflict retains its own reason. | E05 (partial). | V1 | unresolved; rp1: Assert actual owner hold and that automatic dispatch/retry cannot bypass it. |
| R2.06 · Genuine whale hold | Core B1 / planner | Raise whale conflict on unread-reader fixture; plan. | Yield unreadAnswerHold to actual whale hold. | E05 whale subtest passed: unread hold empty; action hold, reason conflict-whale, seat whale. | Design-seat variant dispatches; whale does not. | E05 | V1 | repaired and verified |
| R2.07 · Valid answer survives restart | Core B1 / persistence | Record valid unread answer; restart before consumption; plan repeatedly. | Consume once on next eligible pass with original identity. | Not exercised in this audit. | No-restart valid answer; stale/invalid input must not count as consumed. | E04 (no restart in test). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R2.08 · Filed malformed amendment has accepted correction | Core B1 / amendment | File request; worker raises definition obstacle; design supplies a quote absent from saved words; next design turn supplies valid amendment. | Refuse malformed amendment; redispatch design with accepted correction; then land once. | E03 passed: four dispatches, one gate, one landing; refusal names next design pass and says retry is not accepted while waiting. | Malformed quote cannot finish; valid replacement amendment permits the worker to finish. | E03 | V1 | repaired and verified |
| R2.09 · Document-declared malformed amendment | Core B1 / amendment | Replay TILLR-22-conflict-answer-malformed-amendment-deadlock on a document-declared item; submit bad then valid amendment. | Name and accept correction without deadlock. | E03 covers a filed request, not this source/identity. | Compare filed request R2.08; reject malformed input. | E03 (different trigger, not shared proof). | V1 | unresolved; rp1: Replay the named historical amendment and document-declared path; keep this separate from R2.08. |

## R3: Post-gate review quota

**6 rows.** E06 scripts adapter report evidence rather than making live Claude/Opus calls. E07 exercises backend eligibility and candidate retention, not a full resumed review or alarm delivery.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R3.01 · Five-hour review quota | Adapter / Core B1,B3 | After candidate preparation, inject 5-hour rejected Claude-build report into post-gate review. | Preserve candidate; hold backend; release reader capacity without charging retry. | E06 5-hour passed: clean candidate, backend hold, no verdict routes/retry/unreadable events, extraRuns empty. | Compare malformed output with no quota evidence; that distinguishing control is not asserted here. | E06 (partial). | V1 | unresolved; rp1: Assert the no-quota malformed-response control separately; retain observed quota behavior without approving this trigger. |
| R3.02 · Seven-day review quota | Adapter / Core B1,B3 | After candidate preparation, inject 7-day rejected Claude-build report into post-gate review. | Preserve candidate; hold backend; release reader capacity without charging retry. | E06 7-day passed: clean candidate, backend hold, no verdict routes/retry/unreadable events, extraRuns empty. | Compare malformed output with no quota evidence; that distinguishing control is not asserted here. | E06 (partial). | V1 | unresolved; rp1: Assert the no-quota malformed-response control separately; retain observed quota behavior without approving this trigger. |
| R3.03 · Review-seat alarm | Core B3 / watch | Cause review-seat quota after gate; project and deliver alarm. | Alarm identifies the review seat and eligible recovery. | E06/E07 assert backend/candidate behavior, not alarm delivery. | Worker-seat quota must not be mislabeled review quota. | E06, E07 (partial). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R3.04 · Backend reopens or fails over | Core B1 / review admission | Refuse two candidates; seed later mutable backend window; materialize reader records; compare closed, reopened and alternate-backend policy. | Both candidates wait only while their review backend is closed; quota does not charge failed attempts. | E07 passed: both held while closed, neither held after reopen/failover; circuit breakers untripped with zero failed attempts. | Closed versus reopened/failover on the same candidates. | E07 | V1 | repaired and verified |
| R3.05 · Eligible review actually resumes | Core B1 / runner | After preserved quota hold expires or backend changes, execute review and settle candidate. | Resume eligible work without worker retry or duplicate spend. | E07 tests admission predicates, not execution of resumed review. | Closed backend must not launch. | E07 (partial). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R3.06 · Unreadable response without quota evidence | Adapter / Core B3 | Return malformed verdict after gate with no quota report. | Refuse unreadable verdict; never classify as quota or approval. | Not exercised in this audit. | Valid approval advances; quota evidence holds without retry charge. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |

## R4: Busy-store recovery after publication

**12 rows.** E08 injects a busy error after seeding each receipt variant, rather than contending a real SQLite writer. Its one-pass Land count does not establish accounting or repeated restart safety. E09 seeds an existing held delivery and reconciles once.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R4.01 · Busy after matching final receipt | Git landing / Core B3 | Land once; persist matching final landed receipt; return exit-4 external error or untyped SQLITE_BUSY. | Close item once with no land-harness-error. | E08 matching-final variants passed: landed=1, one Land call, no item fault. | Early, wrong-head/base, non-landed or absent proof cannot close. | E08 | V1 | repaired and verified |
| R4.02 · Intermediate early receipt | Git landing / Core B3 | Return busy/exit 4 with early landing instead of matching final proof. | Do not close item; retain land-harness-error. | E08 corresponding subtest passed: not landed, landed count zero, fault retained, one Land call. | Matching final landed receipt closes in same matrix. | E08 | V1 | repaired and verified |
| R4.03 · Intermediate non-landed answer | Git landing / Core B3 | Return busy/exit 4 with final squash-conflict instead of matching final proof. | Do not close item; retain land-harness-error. | E08 corresponding subtest passed: not landed, landed count zero, fault retained, one Land call. | Matching final landed receipt closes in same matrix. | E08 | V1 | repaired and verified |
| R4.04 · Wrong candidate head | Git landing / Core B3 | Return busy/exit 4 with different head instead of matching final proof. | Do not close item; retain land-harness-error. | E08 corresponding subtest passed: not landed, landed count zero, fault retained, one Land call. | Matching final landed receipt closes in same matrix. | E08 | V1 | repaired and verified |
| R4.05 · Wrong candidate base | Git landing / Core B3 | Return busy/exit 4 with different base instead of matching final proof. | Do not close item; retain land-harness-error. | E08 corresponding subtest passed: not landed, landed count zero, fault retained, one Land call. | Matching final landed receipt closes in same matrix. | E08 | V1 | repaired and verified |
| R4.06 · Empty publication tip | Git landing / Core B3 | Return busy/exit 4 with empty trunk_after instead of matching final proof. | Do not close item; retain land-harness-error. | E08 corresponding subtest passed: not landed, landed count zero, fault retained, one Land call. | Matching final landed receipt closes in same matrix. | E08 | V1 | repaired and verified |
| R4.07 · Busy before receipt / no receipt | Git landing / Core B3 | Return busy/exit 4 with no receipt instead of matching final proof. | Do not close item; retain land-harness-error. | E08 corresponding subtest passed: not landed, landed count zero, fault retained, one Land call. | Matching final landed receipt closes in same matrix. | E08 | V1 | repaired and verified |
| R4.08 · Held receipt reconciliation across restart | Core B3 / reconciliation | Seed final landing receipt and land-harness-error; restart then reconcile repeatedly. | Clear hold and close once without relanding. | E09 passed for one reconcile: item landed, hold cleared. No restart, repeat, or no-receipt control is asserted there. | Unmatched/no final receipt stays held. | E09 (partial). | V1 | unresolved; rp1: Exercise restart and repeated reconcile with unmatched-proof control. |
| R4.09 · Later promotion survives busy receipt recovery | Core B1 / Git landing | Publish design; promote item to plan; receive busy answer; recover. | Preserve in-queue plan promotion instead of closing newer work. | E08 design variant closes a design item; it does not race later promotion. E22 covers a different post-land sync trigger. | An unpromoted matching final delivery closes. | E08, E22 (not interchangeable). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R4.10 · Newer trunk survives receipt recovery | Git landing / reconciliation | Publish candidate; advance trunk again; reconcile older matching final receipt. | Retain newer trunk; do not reland old candidate. | Not exercised in this audit. | Matching current receipt and wrong candidate receipt. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R4.11 · No duplicate publication or spend on repeated recovery | Core B3 / accounting | Lose lander answer after final receipt; restart and repeat recovery. | One publication, one spend charge, no recurring harness fault. | E08 counts one Land call in a single pass; no repeated restart/spend accounting. | Absent proof must not report success. | E08, E09 (partial). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R4.12 · Actual SQLite contention at publication boundaries | Git landing / Core B3 | Hold a real SQLite writer lock; publish/record receipt on each side of the failure boundary; restart recovery. | Only matching durable final proof closes once without duplicate publication or spend. | E08 injects an error and seeds receipts; E09 seeds a held delivery. Neither forces a real SQLite writer collision. | Pre-receipt contention must not report landed; post-receipt recovery preserves publication. | E08, E09 (partial). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |

## R5: Lease ownership, warm slots and recovery

**25 rows.** E10 uses a real current PID/start identity and a mismatching recorded start; its blocked-item path explicitly plans item-b. A planned peer dispatch is not evidence that a real peer worker ran. The warm-slot paragraph is inventoried separately from dead-worker ownership.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R5.01 · Ended worker with unexpired lease | Core B1,B2 / ownership | Seed interrupted ended worker with future lease; reap before partition reconciliation; plan. | Release proven dead lease with no partition/global fault; ready work is eligible. | E10 ended-run subtest passed: lane free, no faults, a ready item dispatch planned. | Live matching holder is retained; real collision halts. | E10 | V1 | repaired and verified |
| R5.02 · Dead identity on blocked item | Core B1,B2 / ownership | Seed blocked item and live PID with impossible recorded start; reap then reconcile/project/plan. | No invalid tuple; held item stays held and ready peer progresses. | E10 dead-PID subtest passed: lane released, held/ready partitions correct, item-b dispatch planned. | Matching PID/start is not reaped. | E10 | V1 | repaired and verified |
| R5.03 · Live matching holder protected | Core B2 / ownership | Seed blocked item, current PID/start and future lease; reap. | Do not evict matching live worker. | E10 live-holder subtest passed: no reap; same lane holder. | Mismatched process start is reclaimed. | E10 | V1 | repaired and verified |
| R5.04 · Reused PID is not same owner | Core B2 / ownership | Seed current PID with old recorded process start; reap then reconcile. | Release stale ownership without faults. | E10 reused-PID subtest passed: lane free and no partition faults. | Matching current process start remains leased. | E10 | V1 | repaired and verified |
| R5.05 · Real cross-item collision | Core B1 / partition | Seed two live matching runs from distinct items on one lane; reap then reconcile. | Retain live work and globally halt admission. | E10 collision subtest passed: no reap; cross-item collision fault; item-c blocked. | Dead ownership does not globally halt. | E10 | V1 | repaired and verified |
| R5.06 · Reassigned lane releases second checkout safely | Core B2 / held candidate | Hold candidate; sibling claims old lane; retry candidate on lane-2; hold again. | Reset/release only second lane; preserve candidate pin and old lane owner. | E11 passed: lane-2 resets to trunk, pin retained, one second-lane release receipt. Old sibling survival is not asserted by this test. | Old lane sibling remains unchanged. | E11 (partial). | V1 | unresolved; rp1: Assert old lane holder and checkout survive second-lane release. |
| R5.07 · Restart before state projection | Core B1 / startup | Restart with each dead/live/reused/reassigned lease fixture before projection. | Reconcile before exposing partition without spurious invalid tuple. | E10 calls reaper then reconciliation directly; no restarted loop startup sequence. | Live and uncertain holders remain protected. | E10 (partial). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.08 · Two live paths share a warm slot | Core B2 / warm slot | Keep two live paths targeting the same warm slot; interleave staging. | No double use or destructive eviction. | Not exercised in this audit. | Distinct slots proceed independently. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.09 · Premature warm eviction | Core B2 / collector | Request warm reuse while prior path is still a legitimate member. | Retain prior live inputs until ownership settles. | Not exercised in this audit. | Genuinely idle slot may be reclaimed. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.10 · Preserved changes survive reuse | Core B2 / recovery | Preserve pending changes; stage another path against warm slot; recover original. | Restore original changes without loss. | E11 verifies a candidate pin, not preservation/restoration of arbitrary changes. | Clean idle checkout may be reset. | E11 (partial). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.11 · Wrong-process cleanup | Core B2 / processes | Reuse a PID for a different live process; attempt slot cleanup. | Do not signal or delete the wrong process work. | E10 covers lease identity/reaping only, not process signaling and cleanup. | Proven ended matching worker can be cleaned. | E10 (partial). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.12 · History rewrite recovery | Core B2 / Git recovery | Rewrite history under a warm preserved lane; retry recovery. | Recover authorized work or preserve it with safe next action. | Not exercised in this audit. | Unchanged valid base recovers normally. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.13 · Dirty warm checkout | Core B1,B2 / ownership | Dirty checkout competes for same warm slot. | Preserve dirty files and hold unsafe reset. | Not exercised in this audit. | Clean idle checkout may be reset. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.14 · Pinned warm checkout | Core B1,B2 / ownership | Pinned candidate competes for same warm slot. | Keep pin and retained evidence. | Not exercised in this audit. | Unpinned genuinely idle checkout may be collected. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.15 · Active warm checkout | Core B1,B2 / ownership | Active worker competes for same warm slot. | Do not evict active work. | Not exercised in this audit. | Proven idle member may be collected. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.16 · Read-only warm consumer | Core B1,B2 / ownership | Read-only live consumer shares warm slot. | Retain inputs until consumer settles. | Not exercised in this audit. | Settled read-only consumer releases retention. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.17 · Genuinely idle warm slot | Core B1,B2 / ownership | Settle all legitimate members; request reuse. | Reclaim slot and let eligible peer proceed. | Not exercised in this audit. | Dirty/pinned/active/read-only live members block unsafe reclaim. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.18 · Authorized split descendant | Core B1,B2 / ownership | Keep live authorized split descendant during closure. | Do not reclaim its ownership or suppress legitimate progress. | Not exercised in this audit. | Unrelated blocked attempt is not authorized by split lineage. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.19 · Blocked unrelated split attempt | Core B1,B2 / ownership | Present unrelated blocked attempt during split closure. | Do not launch or use descendant ownership as authorization. | Not exercised in this audit. | Actual authorized live descendant remains protected. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.20 · Authorized post-gate descendant | Core B1,B2 / ownership | Keep live authorized descendant during post-gate review. | Preserve legitimate review ownership and progress. | Not exercised in this audit. | Unrelated blocked attempt cannot borrow that authority. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.21 · Blocked unrelated post-gate attempt | Core B1,B2 / ownership | Present unrelated blocked attempt during post-gate review. | No unauthorized execution or premature cleanup. | Not exercised in this audit. | Authorized live descendant proceeds. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.22 · Missing aggregate process | Core B1,B2 / ownership | Remove aggregate process while a legitimate member remains live. | Do not infer slot is free from aggregate absence. | Not exercised in this audit. | All members genuinely ended permits reclamation. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.23 · Misleading name suffix | Core B1,B2 / ownership | Use a name suffix that resembles ended work on a live lease. | Do not infer lease freedom from spelling. | Not exercised in this audit. | Identity and member settlement establish genuine freedom. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.24 · Quarantine clears after last member | Core B1,B2 / ownership | Settle legitimate members one at a time, finally the last. | Keep quarantine before last settlement; clear afterward. | Not exercised in this audit. | Unsettled legitimate member keeps quarantine. | None run for this trigger. | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |
| R5.25 · Uncertain worker identity stays protected | Core B2 / ownership | Make process identity or member liveness unavailable while lease may still be live; request cleanup. | Preserve uncertain work and expose a safe next action. | E10 compares known matching and mismatching identities, not unavailable identity evidence. | Proven dead identity can be reclaimed; current matching identity remains protected. | E10 (partial). | V1 | unresolved; rp1: Observe the stated effect and control through this sequence. |

## R6: Intake scope, capacity and token ceilings

**17 rows.** E12/E14 are admission/planner observations; verified rows stop at those decisions and do not claim actual launch/spend bounds across restart. Those remain separate rows.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R6.01 · Pause unlaunched evaluator | Core B1 / scope | Narrow intake to request; inspect unlaunched sync-design evaluator. | Hold intake-source-paused before dispatch. | E12 passed: unlaunched evaluator held; explicit unpause admits continuation. | In-flight build remains run-live. | E12 | V1 | repaired and verified |
| R6.02 · Pause next workflow node then unpause | Core B1 / scope | Under request-only scope, inspect ready sync-design continuation; explicitly unpause item. | Hold before unpause; dispatch workflow-next-node afterward. | E12 passed: hold then dispatch on same fixture. | Global scope remains narrow; running node is not parked. | E12 | V1 | repaired and verified |
| R6.03 · In-flight work is not killed | Core B1 / scope | Narrow intake while non-evaluator node is running. | Retain live run rather than parking or killing. | E12 passed: ReasonRunLive. | Unlaunched evaluator and ready next node are held. | E12 | V1 | repaired and verified |
| R6.04 · Scope narrows after planning | Core B1 / admission | Plan target dispatch; narrow allowed intake; apply recorded plan. | Decline stale dispatch before launch. | E13 passed: false/no work result; dispatch-declined names intake-source-paused. | Target was dispatchable before narrowing. | E13 | V1 | repaired and verified |
| R6.05 · Transitive prerequisite admission | Core B1 / planner | Request depends on sync-plan which depends on sync-design; narrow intake. | Admit authorized prerequisite, retain dependency ordering. | E14 passed: design prerequisite dispatches, upstream items wait for dependency, unrelated design stays paused. | Unrelated sync-design is intake-source-paused. | E14 | V1 | repaired and verified |
| R6.06 · Split descendant admission | Core B1 / planner | Compare split child under admitted request with child under paused plan parent. | Only authorized child dispatches. | E14 passed: admitted child dispatches; paused child held by intake source. | Paused-parent child stays paused. | E14 | V1 | repaired and verified |
| R6.07 · Followup descendant admission | Core B1 / planner | Compare followup from admitted request and paused design parent. | Only authorized followup dispatches. | E14 passed: admitted followup dispatches; unrelated followup held. | Paused-parent followup stays paused. | E14 | V1 | repaired and verified |
| R6.08 · Narrow intake persists across restart | Core B1 / scope and budget | Narrow intake; restart; attempt excluded and admitted work. | Persist scope; no excluded launch or spend. | Not exercised in this audit. | Admitted peer can launch. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R6.09 · Same-run backend move | Core B1 / scope and budget | Narrow intake; move backend within same run; attempt next launch. | No scope bypass or excluded spend. | Not exercised in this audit. | Authorized backend move remains usable. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R6.10 · Conflict dispatch under narrowed intake | Core B1 / scope and budget | Raise conflict on excluded item under narrow scope. | No excluded conflict launch or spend. | Not exercised in this audit. | Authorized conflict descendant may proceed. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R6.11 · Heavy repair under narrowed intake | Core B1 / scope and budget | Offer heavy repair with and without authorized repair identity. | Admit only permitted repairs; account spend. | Not exercised in this audit. | Unrelated heavy work stays excluded. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R6.12 · Alert request under narrowed intake | Core B1 / scope and budget | Offer alert request; unpause one alert explicitly. | Only authorized alert launches. | Not exercised in this audit. | Other alert remains excluded. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R6.13 · Blocked attempts consume capacity correctly | Core B1 / scope and budget | Mix blocked and runnable attempts under narrow intake. | Blocked attempt cannot cause excess launch/spend. | Not exercised in this audit. | Admitted peer still progresses. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R6.14 · Ordinary running limit | Core B1 / scope and budget | Fill ordinary limit with actual workers; offer another. | No ordinary launch above limit. | Not exercised in this audit. | One completion admits one peer. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R6.15 · Express running limit | Core B1 / scope and budget | Fill express limit separately from ordinary; offer peers. | Respect express and ordinary accounting. | Not exercised in this audit. | Available authorized capacity remains usable. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R6.16 · Original run resumes after unpause | Core B1 / scope and budget | Pause original run across restart; explicitly unpause; execute. | Resume correct run without excluded spend or duplicate attempt. | Not exercised in this audit. | Before unpause no launch. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R6.17 · Mid-run token ceiling | Core B1 / scope and budget | Keep one run live while accumulating tokens beyond ceiling. | Enforce token ceiling independently of retry count. | Not exercised in this audit. | Low-token same retry count remains eligible. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |

## R7: Actual check selection and proof identity

**14 rows.** E15 checks the command marker, exit code and verdict, not a success log string. E16 checks the marker and returned check. Neither binds a second Go test or a cached proof to a changed base/tree.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R7.01 · Custom selector executes actual failing check | Git B3 / gate selection | Change declared Go input; custom command touches marker then exits 1; vary go-affected ID, renamed ID and scope flag. | Run actual command; return failing check and verdict. | E15 passed: scoped, renamed and unscoped probes require marker, exit 1 and failed verdict. | README-only change skips without marker. | E15 | V1 | repaired and verified |
| R7.02 · Custom selector in mixed module layout | Git B3 / gate selection | Create tillr and consumer modules; change consumer Go/config; custom go-affected reads services/api; vary malformed tillr edges. | Run declared consumer command, not unrelated built-in selector. | E16 passed: marker exists and one passing custom check for all three variants. | Command mentions built-in name and shell $0=go-affected; neither may change command identity. | E16 | V1 | repaired and verified |
| R7.03 · Unrelated read skip retained | Git B3 / gate selection | Change README outside custom reads; run scoped check. | Skip unrelated check without executing command. | E15 unread probe passed: no marker, explicit skipped reason, overall pass. | Declared Go-input change executes failing command. | E15 | V1 | repaired and verified |
| R7.04 · Failing second named test | Git B3 / proof identity | Plant failing second test beside passing first; select relevant checks. | Run actual failing test, not only a green neighbor. | Not exercised in this audit. | Keep named-test isolation and unrelated skips. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.05 · Built-in versus custom selector | Git B3 / proof identity | Run built-in selector and custom command on equivalent changed inputs. | Each executes its intended real test/check. | Not exercised in this audit. | Custom marker/failure cannot substitute for built-in second-test proof. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.06 · Whole-module quarantine | Git B3 / proof identity | Quarantine one named test; execute remaining module checks. | Do not suppress whole module or unrelated red test. | Not exercised in this audit. | Named quarantined test alone may be skipped. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.07 · Partial triage | Git B3 / proof identity | Return partial failure/triage data with second real failure. | Preserve actual failure and incomplete evidence. | Not exercised in this audit. | Complete triage does not invent failures. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.08 · Legacy markers | Git B3 / proof identity | Supply legacy success marker without actual matching check. | Never approve from marker alone. | Not exercised in this audit. | Real matching check can pass. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.09 · Stale declarations | Git B3 / proof identity | Change check declaration after cached result. | Run current declaration rather than inherit stale green. | Not exercised in this audit. | Unchanged declaration may use matching proof. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.10 · Changed base | Git B3 / proof identity | Advance base while retaining earlier verdict. | Require proof bound to current base/tree. | Not exercised in this audit. | Matching unchanged base/tree remains valid. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.11 · Missing checkout | Git B3 / proof identity | Remove required checkout before proof. | Refuse unavailable proof rather than approve. | Not exercised in this audit. | Valid checkout executes actual check. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.12 · Changed cache inputs | Git B3 / proof identity | Change declared dependency/cache input. | Invalidate unrelated cached verdict. | Not exercised in this audit. | Unchanged full input identity may reuse evidence. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.13 · Changed tree | Git B3 / proof identity | Modify tree after passing verdict. | Changed tree cannot inherit unrelated approval. | Not exercised in this audit. | Same bound tree can retain verdict. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R7.14 · Named-test isolation | Git B3 / proof identity | Select one named test from module with other tests. | Execute only intended named scope without whole-suite escape. | Not exercised in this audit. | Planted relevant failing second test remains observable when required. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |

## R8: Parallel writers and post-design advancement

**7 rows.** Settlement repair belongs to [pws1](../design/parallel-writer-settlement-ordering-plan.md#task-pws1-fix-parallel-writer-group-settlement-ownership-pin-before-passed-ordering-and-fail-loudly-join-pin-resolution); this audit changes no writer code. E17 pins both writers explicitly before joining, verifies both files and a retained pin, then deletes node checkouts. It does not establish settlement ordering.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R8.01 · Writers finish in declared order | Git / Core B1,B3 / writer settlement | Complete writer p1 then p2 through settleParallelWriters. | Pin before passed; no early release, partial join or duplicate advancement. | E17 passed for direct pin/join only; it never calls settleParallelWriters or removes a sibling ref. | Reverse completion order. | E17 (partial). | V1 | unresolved; rp2: Observe this fault/order through settlement; repair home is pws1, verification owner rp2. |
| R8.02 · Writers finish in reverse order | Git / Core B1,B3 / writer settlement | Complete writer p2 then p1 through settleParallelWriters. | Same complete join and retained evidence. | E17 passed for direct pin/join only; it never calls settleParallelWriters or removes a sibling ref. | Declared completion order. | E17 (partial). | V1 | unresolved; rp2: Observe this fault/order through settlement; repair home is pws1, verification owner rp2. |
| R8.03 · Interrupt before primary pin | Git / Core B1,B3 / writer settlement | Stop between primary completion and pin; restart. | No success/release before primary evidence retained. | E17 passed for direct pin/join only; it never calls settleParallelWriters or removes a sibling ref. | Fully pinned group may advance once. | E17 (partial). | V1 | unresolved; rp2: Observe this fault/order through settlement; repair home is pws1, verification owner rp2. |
| R8.04 · Interrupt before sibling pin | Git / Core B1,B3 / writer settlement | Stop between sibling completion and pin; restart. | No success/release before sibling evidence retained. | E17 passed for direct pin/join only; it never calls settleParallelWriters or removes a sibling ref. | Fully pinned group may advance once. | E17 (partial). | V1 | unresolved; rp2: Observe this fault/order through settlement; repair home is pws1, verification owner rp2. |
| R8.05 · Missing sibling ref at join | Git / Core B1,B3 / writer settlement | Remove one sibling pin before runJoinStage. | Fail loudly; never join partial inputs or report success. | E17 passed for direct pin/join only; it never calls settleParallelWriters or removes a sibling ref. | All sibling pins retained joins both changes. | E17 (partial). | V1 | unresolved; rp2: Observe this fault/order through settlement; repair home is pws1, verification owner rp2. |
| R8.06 · Post-land sync races promotion | Core B1 / document sync | Publish mirrored design; refreshDocuments promotes it before completeItem; finish post-land sync. | Keep in-queue at seat=plan and dispatch plan next. | E22 passed for refresh-before-completion: in-queue/plan before and after sync; next node plan. Opposite schedule is not challenged. | Compare sync-before-completion with completion-before-sync. | E22 (partial). | V1 | unresolved; rp2: Run opposite sync/promotion schedule and distinguishing control. |
| R8.07 · Principle-Zero no-change advances to build | Core B1 / workflow | Finish Principle-Zero design item with no-change.json. | Advance to seat=build rather than close or return to design. | Not exercised in this audit. | Ordinary no-change completion does not imply this transition. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |

## R9: Retry termination and checker identity

**11 rows.** E18 exercises repeated restart recovery and an actual accepted retry authorization for one orphan identity. E19 plans from preseeded histories; a predicate/planner pass alone does not prove general termination. E23 validates candidate read paths at a fork point, not the checker process checkout.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R9.01 · Repeated orphan restart stops and accepts authorized retry | Core B1 / reconciliation | Recover one orphaned conflict checker; lose recovered candidate; restart again; repeat reconcile/plan; authorize design retry. | Second loss holds once, no event growth; identify accepted retry and correct run. | E18 passed: first dispatch, second settle-failed hold with retry command/current run, repeated restart has no event growth, authorized retry raises conflict. | First loss may recover; second loss holds; explicit retry changes authorization. | E18 | V1 | repaired and verified |
| R9.02 · Unread serial review | Core B1 / retry and checker | Leave serial review answer unread; repeat passes/restarts. | Consume or hold with bounded unchanged attempts and named next actor. | Not exercised in this audit. | Valid changed answer allows progress. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R9.03 · Malformed answer retry | Core B1 / retry and checker | Repeat malformed answer across attempts. | Bound unchanged retries; correction has usable next actor. | E03 completes one filed malformed-amendment correction, not repeated retry termination. | Valid corrected answer progresses. | E03 (different trigger, not shared proof). | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R9.04 · Unchanged build/design cycles | Core B1 / retry and checker | Repeat actual build/design review cycles without progress. | Stop unchanged cycles with authorized next actor. | E19 passed for preseeded design/review ping-pong and non-converging plan histories; no executed cycles or changed-prerequisite control. | One changed prerequisite permits real progress. | E19 (partial). | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R9.05 · Stale checker tree | Core B1 / retry and checker | Stage plan-task-invalid conflict-answer@v1 candidate; keep ref current but move checker checkout tree; run actual checker. | Check staged candidate in actual checkout, not stale ref. | E23 checks read-path validation at candidate fork point, not actual checker checkout/ref identity. | Correct current checkout may approve. | E23 (partial). | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R9.06 · Checker diff direction | Core B1 / retry and checker | Compare staged candidate and actual checker checkout; validate changed paths in correct direction. | Read candidate delta, not unrelated trunk delta. | E23 passed: accepts candidate-only read_paths and rejects omitted candidate file; does not execute checker/diff command or prove termination. | Missing candidate path must refuse; unrelated trunk file is not required. | E23 (partial). | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R9.07 · Post-gate objection repeats | Core B1 / retry and checker | Repeat post-gate objection without changed evidence. | Bound retries with authorized actor; no false approval. | Not exercised in this audit. | Changed finding/prerequisite can progress. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R9.08 · Exact repeated evidence | Core B1 / retry and checker | Repeat identical evidence through actual attempts. | Bound unchanged work rather than repeatedly spend. | E18 bounds exact orphan identity only; E19 seeds histories. No general evidence replay. | New prerequisite may permit a fresh attempt. | E18, E19 (partial). | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R9.09 · Reworded repeated evidence | Core B1 / retry and checker | Rephrase same evidence without changing prerequisite; repeat attempts. | Recognize unchanged underlying cause and terminate/hold. | Not exercised in this audit. | A genuinely different prerequisite must not be mistaken for repetition. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R9.10 · Changed prerequisite preserves progress | Core B1 / retry and checker | After unchanged-attempt hold, change one prerequisite and execute next eligible step. | Allow authorized progress and name next actor without resetting unrelated safeguards. | E18 changes retry authorization only; E19 does not vary a prerequisite. | Unchanged prerequisite remains bounded. | E18, E19 (partial). | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R9.11 · Stale checker ref independently of checkout | Core B1 / checker | Keep checker checkout current but point conflict-answer@v1 plan-task-invalid check at a stale ref. | Check actual staged candidate rather than old ref; bound repeated attempts. | E23 validates candidate read_paths, not actual checker ref selection or retry termination. | Current bound ref can progress; changing only ref must expose stale-proof refusal. | E23 (partial). | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |

## R10: Relay, sweep and heavy-proof resource bounds

**5 rows.** E21 failed before relay setup. E24 counts proof calls and commits; those are distinct from actual process counts and pressure. E20 cancellation does not establish a later successful launch.

| Trigger | Owning layer | Setup and ordered actions | Expected effect | Observed effect | Negative control | Permanent regression | Revision and date | Disposition |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| R10.01 · Relay delay across reconnects | Core B2 / notification | Delay relay startup; force reconnects; count actual child processes and pressure. | Bound launches; eventually exit/hold; later eligible launch succeeds. | E21 failed before relay setup: build tillr: chdir ../../tillr-cli: no such file or directory. No relay behavior was observed. | Immediate startup and clean reconnect must still wake. | E21 (failed fixture build). | V1 | unresolved; rp2: Repair test fixture outside this task, then measure delayed startup/reconnect launches, pressure and recovery. |
| R10.02 · Cancel scratch sweep | Core B2 / collection | Seed expired scratch; cancel context before sweep; call sweepLaneScratchFor. | Preserve files and avoid false sweep-failure alarm; exit safely. | E20 passed: no sweep failed report and scratch remains. No uncanceled comparison or later launch/process observation. | Uncanceled sweep removes eligible scratch; later launch succeeds. | E20 (partial). | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R10.03 · Red trunk advances during heavy proof | Git B3 / proof scheduler | Start heavy proof on red trunk; advance trunk while proof runs. | Bound proof launches; no self-triggering chain; exit or explicit hold and later success. | Not exercised in this audit. | Stable trunk and genuine new change retain correct proof behavior. | None run for this trigger. | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
| R10.04 · Quarantine commit fed back into proof | Git B3 / proof selection | Prove landed change, create quarantine commit; schedule follow-up and directly request another disable; then land manual disabled-tests edit without trailer. | Do not recursively prove/quarantine own quarantine commit; genuine manual edit remains provable. | E24 passed: no extra judge call/fixer/tip advancement on quarantine; direct cascade refused; manual edit triggers proof and becomes green. | Manual edit without quarantine trailer launches proof and updates green. | E24 | V1 | repaired and verified |
| R10.05 · Actual process and pressure bounds | Core B2 / processes | Measure live process counts and resource pressure across relay/proof fault schedules. | Actual launches bounded; no resource runaway. | E20/E24 inspect scratch/report or judge-call counts; neither measures actual process pressure. | Successful later eligible launch after exit or explicit hold. | E20, E24 (partial). | V1 | unresolved; rp2: Observe the stated effect and control through this sequence. |
