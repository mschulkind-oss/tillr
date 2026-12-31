# hold_lifecycle

Hold and retry clearing lifecycle across retries, plan, pass, and why in
tillr-drain. Governs which fault holds an operator retry or regate may
clear, when a retry supersedes a transient fault or a retained candidate
hold, when a dispatch transaction clears a superseded fault, when a fault
is admitted to an investigation item and that investigation settles, when
a refused retry is withdrawn, and how why explains the resulting hold or
retry state.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> unheld
    note right of transient_fault_held
        held
    end note
    note right of candidate_fault_held
        held
    end note
    note right of triage_fault_held
        held
    end note
    note right of stale_base_fault_held
        held
    end note
    note right of non_retryable_fault_held
        held
    end note
    unheld --> transient_fault_held: raise_fault [IsTransientFaultReason] (automatic)
    unheld --> candidate_fault_held: raise_fault [IsCandidateFaultReason] (automatic)
    unheld --> triage_fault_held: raise_fault [IsTriageFaultReason] (automatic)
    unheld --> stale_base_fault_held: raise_fault [IsStaleBaseFaultReason] (automatic)
    unheld --> non_retryable_fault_held: raise_fault on_error exec_setup_refused (automatic)
    unheld --> non_retryable_fault_held: raise_fault on_error preserve_failed (automatic)
    unheld --> non_retryable_fault_held: raise_fault on_error decision_collision (automatic)
    unheld --> non_retryable_fault_held: raise_fault on_error host_boundary_violation (automatic)
    unheld --> non_retryable_fault_held: raise_fault [IsNonRetryableFaultReason] (automatic)
    unheld --> stale_base_restage: settle_stale_base [CanRestageStaleBase] (automatic)
    unheld --> stale_base_fault_held: settle_stale_base [MustHoldStaleBase] (automatic)
    triage_fault_held --> investigating: admit_investigation [InvestigationCommitted] / admission: committed (automatic)
    triage_fault_held --> triage_fault_held: admit_investigation [InvestigationNotCommitted] / AdmissionFailures < 2 / admission: failed (automatic)
    triage_fault_held --> admission_exhausted: exhausted (AdmissionFailures >= 2)
    stale_base_fault_held --> investigating: admit_investigation [InvestigationCommitted] / admission: committed (automatic)
    stale_base_fault_held --> stale_base_fault_held: admit_investigation [InvestigationNotCommitted] / AdmissionFailures < 2 / admission: failed (automatic)
    stale_base_fault_held --> admission_exhausted: exhausted (AdmissionFailures >= 2)
    non_retryable_fault_held --> investigating: admit_investigation [InvestigationCommitted] / admission: committed (automatic)
    non_retryable_fault_held --> non_retryable_fault_held: admit_investigation [InvestigationNotCommitted] / AdmissionFailures < 2 / admission: failed (automatic)
    non_retryable_fault_held --> admission_exhausted: exhausted (AdmissionFailures >= 2)
    transient_fault_held --> investigating: admit_investigation [InvestigationCommitted] / admission: committed (automatic)
    transient_fault_held --> transient_fault_held: admit_investigation [InvestigationNotCommitted] / AdmissionFailures < 2 / admission: failed (automatic)
    transient_fault_held --> admission_exhausted: exhausted (AdmissionFailures >= 2)
    candidate_fault_held --> investigating: admit_investigation [InvestigationCommitted] / admission: committed (automatic)
    candidate_fault_held --> candidate_fault_held: admit_investigation [InvestigationNotCommitted] / AdmissionFailures < 2 / admission: failed (automatic)
    candidate_fault_held --> admission_exhausted: exhausted (AdmissionFailures >= 2)
    investigating --> cleared: settle_investigation (automatic)
    retry_refused --> unheld: withdraw_refused_retry / witness: refused_retry_withdrawn (automatic)
    unheld --> retry_authorized: authorize_retry [CanAuthorizeUnheldRetry] (manual)
    transient_fault_held --> retry_authorized: authorize_retry [TransientFaultMatchesRetryRun] (manual)
    triage_fault_held --> retry_authorized: authorize_retry [TriageFaultClearableByRetry] (manual)
    stale_base_fault_held --> retry_authorized: authorize_retry [StaleBaseFaultClearableByRetry] (manual)
    candidate_fault_held --> candidate_fault_held: authorize_retry [CandidateFaultAllowsRetryRecord] / witness: retry_authorized_for_candidate_supersession (manual)
    investigating --> retry_authorized: authorize_retry [TransientFaultMatchesRetryRun] (manual)
    investigating --> retry_authorized: authorize_retry [TriageFaultClearableByRetry] (manual)
    investigating --> retry_authorized: authorize_retry [StaleBaseFaultClearableByRetry] (manual)
    investigating --> investigating: authorize_retry [CandidateFaultAllowsRetryRecord] / witness: retry_authorized_for_candidate_supersession (manual)
    retry_refused --> retry_authorized: authorize_retry [ReplacementAckMatchesOutcome] (manual)
    unheld --> cleared: authorize_regate [CanRegateUnheldCandidate] (manual)
    triage_fault_held --> cleared: authorize_regate [IsVerifyTriageFault] (manual)
    investigating --> cleared: authorize_regate [IsVerifyTriageFault] (manual)
    transient_fault_held --> retry_authorized: evaluate_plan [PlanRetrySupersedesTransientFault] (automatic)
    transient_fault_held --> transient_fault_held: evaluate_plan [PlanFaultHoldActive] / witness: hold_evaluated (observation)
    candidate_fault_held --> retry_authorized: evaluate_plan [PlanRetrySupersedesCandidate] (automatic)
    candidate_fault_held --> candidate_fault_held: evaluate_plan [PlanFaultHoldActive] / witness: hold_evaluated (observation)
    triage_fault_held --> triage_fault_held: evaluate_plan [PlanFaultHoldActive] / witness: hold_evaluated (observation)
    stale_base_fault_held --> stale_base_fault_held: evaluate_plan [PlanFaultHoldActive] / witness: hold_evaluated (observation)
    non_retryable_fault_held --> non_retryable_fault_held: evaluate_plan [PlanFaultHoldActive] / witness: hold_evaluated (observation)
    unheld --> retry_refused: evaluate_plan [PlanRetryRefused] (observation)
    retry_refused --> retry_refused: evaluate_plan [PlanRetryRefused] / witness: retry_refusal_retained (observation)
    retry_authorized --> retry_authorized: evaluate_plan [PlanRetryAuthorized] / witness: retry_ready_in_plan (observation)
    transient_fault_held --> cleared: dispatch_retry [DispatchRetrySupersedesTransientFault] (automatic)
    retry_authorized --> cleared: dispatch_retry [DispatchRetryUnheld] (automatic)
    transient_fault_held --> cleared: clear_fault [CanClearFaultDirectly] (manual)
    candidate_fault_held --> cleared: clear_fault [CanClearFaultDirectly] (manual)
    triage_fault_held --> cleared: clear_fault [CanClearFaultDirectly] (manual)
    stale_base_fault_held --> cleared: clear_fault [CanClearFaultDirectly] (manual)
    non_retryable_fault_held --> cleared: clear_fault [CanClearFaultDirectly] (manual)
    investigating --> cleared: clear_fault [CanClearFaultDirectly] (manual)
    unheld --> unheld: explain_status / witness: read_only_why_projection (observation)
    transient_fault_held --> transient_fault_held: explain_status / witness: read_only_why_projection (observation)
    candidate_fault_held --> candidate_fault_held: explain_status / witness: read_only_why_projection (observation)
    triage_fault_held --> triage_fault_held: explain_status / witness: read_only_why_projection (observation)
    stale_base_fault_held --> stale_base_fault_held: explain_status / witness: read_only_why_projection (observation)
    non_retryable_fault_held --> non_retryable_fault_held: explain_status / witness: read_only_why_projection (observation)
    retry_authorized --> retry_authorized: explain_status / witness: read_only_why_projection (observation)
    retry_refused --> retry_refused: explain_status / witness: read_only_why_projection (observation)
    stale_base_fault_held --> retry_authorized: restage_held_stale_base [HeldStaleBaseRestageProven] (automatic)
    investigating --> cleared: settle_typed_recovery [ExactRecoveryProved] (automatic)
    investigating --> recovery_exhausted: settle_typed_recovery [ExactRecoveryUnproved] (automatic)
    stale_base_restage --> [*]
    cleared --> [*]
    admission_exhausted --> [*]
    recovery_exhausted --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `unheld` | initial, role=idle | — | — | Item has no active fault hold in item_faults. |
| `transient_fault_held` | role=fault, held | — | — | Item has an active transient retry fault hold (resume-failed, settle-failed, or infrastructure-repeat) that an active, unrefused retry for the same run supersedes. |
| `candidate_fault_held` | role=fault, held | — | — | Item has an active candidate-level fault hold (gate-stalled, gate-harness-error, installed-gate-fault, candidate-record-mismatch, land-harness-error, or land-record-missing) that a retry supersedes by replacing the candidate rather than clearing the fault alone. |
| `triage_fault_held` | role=fault, held | — | — | The drain admits the triage or stage fault to an investigation unless an eligible retry or regate clears it first. |
| `stale_base_fault_held` | role=fault, held | — | — | Preserved stale-base work that the drain cannot safely restage goes to a mechanic investigation. |
| `stale_base_restage` | terminal | — | — | A clean or safely advanced stale base is restaged without an item fault. |
| `non_retryable_fault_held` | role=fault, held | — | — | The drain admits faults that retry and regate cannot clear, such as exec-setup-refused, preserve-failed, decision-collision, or host-boundary-violation. |
| `investigating` | role=operational | — | — | Item has an active fault held by an open investigation item that names it as the clearing fact. The fault leaves this state when that investigation settles, or sooner by an operator or whale action. |
| `retry_authorized` | normal | — | — | Item has an active, unrefused operator retry authorization ready to plan or dispatch. |
| `retry_refused` | role=fault | — | — | Derived from an active retry authorization whose acknowledgment does not match the run outcome (retry-judged or retry-unjudged); not an item-fault record. |
| `cleared` | terminal | — | — | Fault hold or retry cycle has been cleared by dispatch, regate, or explicit fault clearing; no outgoing transitions are permitted. |
| `admission_exhausted` | terminal | — | — | Investigation admission exhausted; the item stays held and the durable alert names the failed episode. |
| `recovery_exhausted` | terminal | — | — | The recovery budget was consumed without the exact check or environment proof; the item stays open. |

## Actors

| Actor | Trigger |
| :--- | :--- |
| `drain` | automatic |
| `operator` | manual |
| `view` | observation |

## Error Classes

| Error | Retry policy | Escalate | Code | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `exec_setup_refused` | non_retryable | `non_retryable_fault_held` | — | — |
| `preserve_failed` | non_retryable | `non_retryable_fault_held` | — | — |
| `decision_collision` | non_retryable | `non_retryable_fault_held` | — | — |
| `host_boundary_violation` | non_retryable | `non_retryable_fault_held` | — | — |

## Transitions

### fault_classification

Classifies an item fault reason into its lifecycle hold state when raised.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `unheld` | `raise_fault(ItemID, FaultReason, FaultRunID)` | `IsTransientFaultReason` | — | — | `transient_fault_held` | `drain`, automatic | `ClassifyFaultState in tools/tillr-drain/internal/holdlifecycle/classify.go` |
| `unheld` | `raise_fault(ItemID, FaultReason, FaultRunID)` | `IsCandidateFaultReason` | — | — | `candidate_fault_held` | `drain`, automatic | `ClassifyFaultState in tools/tillr-drain/internal/holdlifecycle/classify.go` |
| `unheld` | `raise_fault(ItemID, FaultReason, FaultRunID)` | `IsTriageFaultReason` | — | — | `triage_fault_held` | `drain`, automatic | `ClassifyFaultState in tools/tillr-drain/internal/holdlifecycle/classify.go` |
| `unheld` | `raise_fault(ItemID, FaultReason, FaultRunID)` | `IsStaleBaseFaultReason` | — | — | `stale_base_fault_held` | `drain`, automatic | `ClassifyFaultState in tools/tillr-drain/internal/holdlifecycle/classify.go` |
| `unheld` | `raise_fault(ItemID, FaultReason, FaultRunID)` on_error `exec_setup_refused` | — | — | — | `non_retryable_fault_held` | `drain`, automatic | `ClassifyFaultState in tools/tillr-drain/internal/holdlifecycle/classify.go` |
| `unheld` | `raise_fault(ItemID, FaultReason, FaultRunID)` on_error `preserve_failed` | — | — | — | `non_retryable_fault_held` | `drain`, automatic | `ClassifyFaultState in tools/tillr-drain/internal/holdlifecycle/classify.go` |
| `unheld` | `raise_fault(ItemID, FaultReason, FaultRunID)` on_error `decision_collision` | — | — | — | `non_retryable_fault_held` | `drain`, automatic | `ClassifyFaultState in tools/tillr-drain/internal/holdlifecycle/classify.go` |
| `unheld` | `raise_fault(ItemID, FaultReason, FaultRunID)` on_error `host_boundary_violation` | — | — | — | `non_retryable_fault_held` | `drain`, automatic | `ClassifyFaultState in tools/tillr-drain/internal/holdlifecycle/classify.go` |
| `unheld` | `raise_fault(ItemID, FaultReason, FaultRunID)` | `IsNonRetryableFaultReason` | — | — | `non_retryable_fault_held` | `drain`, automatic | `ClassifyFaultState in tools/tillr-drain/internal/holdlifecycle/classify.go` |

### stale_base_settlement

Clean or safely advanced stale bases restage without a fault. Preserved
dirty, in-progress, or unlanded work enters one explicit stale-base hold.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `unheld` | `settle_stale_base(ItemID, RunID, LaneClean, RestageAdvanced, WorkPreserved, RestartSafe)` | `CanRestageStaleBase` | — | `RestageStaleBase` -> `{Restage, Hold}` | `stale_base_restage` | `drain`, automatic | `settleRebasedBaseReceipt in tools/tillr-drain/drain/trunk_repair.go` |
| `unheld` | `settle_stale_base(ItemID, RunID, LaneClean, RestageAdvanced, WorkPreserved, RestartSafe)` | `MustHoldStaleBase` | — | `HoldStaleBase` -> `{Restage, Hold}` | `stale_base_fault_held` | `drain`, automatic | `holdStaleItemBase in tools/tillr-drain/drain/trunk_repair.go` |

### fault_admission

Admits an active fault to its investigation item in the transaction that
writes the fault. A committed admission moves the fault to investigating;
a failed admission leaves the fault where it is, and the next pass retries
it. A failed admission never counts as progress.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `triage_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationCommitted` | — | — | `investigating` | `drain`, automatic, admission `committed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |
| `triage_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationNotCommitted` | `AdmissionFailures < 2` (escalate -> `admission_exhausted`) | — | `triage_fault_held` | `drain`, automatic, admission `failed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |
| `stale_base_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationCommitted` | — | — | `investigating` | `drain`, automatic, admission `committed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |
| `stale_base_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationNotCommitted` | `AdmissionFailures < 2` (escalate -> `admission_exhausted`) | — | `stale_base_fault_held` | `drain`, automatic, admission `failed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |
| `non_retryable_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationCommitted` | — | — | `investigating` | `drain`, automatic, admission `committed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |
| `non_retryable_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationNotCommitted` | `AdmissionFailures < 2` (escalate -> `admission_exhausted`) | — | `non_retryable_fault_held` | `drain`, automatic, admission `failed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |
| `transient_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationCommitted` | — | — | `investigating` | `drain`, automatic, admission `committed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |
| `transient_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationNotCommitted` | `AdmissionFailures < 2` (escalate -> `admission_exhausted`) | — | `transient_fault_held` | `drain`, automatic, admission `failed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |
| `candidate_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationCommitted` | — | — | `investigating` | `drain`, automatic, admission `committed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |
| `candidate_fault_held` | `admit_investigation(ItemID, FaultReason, Committed, AdmissionFailures)` | `InvestigationNotCommitted` | `AdmissionFailures < 2` (escalate -> `admission_exhausted`) | — | `candidate_fault_held` | `drain`, automatic, admission `failed` | `admitItemFaultTx in tools/tillr-drain/drain/item_fault.go` |

### investigation_settlement

An admitted fault leaves investigating when its investigation item reaches
a finished state. The sweep releases the fault and its blocked_by edge.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `investigating` | `settle_investigation(ItemID, FaultReason, InvestigationID, Resolution)` | — | — | `ReleaseInvestigatedFault` -> `{Cleared}` | `cleared` | `drain`, automatic | `Sweep in tools/tillr-drain/internal/itemfaultclear/itemfaultclear.go` |

### refused_retry_withdrawal

Withdraws one refused retry authorization so the planner ignores it. The
drain never supplies the missing acknowledgment, and a replaced
authorization is left alone.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `retry_refused` | `withdraw_refused_retry(ItemID, RetryID, Refusal)` | — | `refused_retry_withdrawn` | `WithdrawRefusedRetryRecord` -> `{Withdrawn}` | `unheld` | `drain`, automatic | `withdrawRefusedRetries in tools/tillr-drain/drain/retries.go` |

### operator_retry_and_regate

Operator retry and regate authorizations clear eligible holds atomically
and refuse ineligible holds before recording an authorization. An operator
or whale may act on an investigating fault before its investigation settles.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `unheld` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `CanAuthorizeUnheldRetry` | — | — | `retry_authorized` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `transient_fault_held` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `TransientFaultMatchesRetryRun` | — | `ClearFaultForRetry` -> `{ClearFault, ReleaseLane, SupersedesCandidate}` | `retry_authorized` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `triage_fault_held` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `TriageFaultClearableByRetry` | — | `ClearTriageFaultForRetry` -> `{ClearFault, ReleaseLane, SupersedesCandidate}` | `retry_authorized` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `stale_base_fault_held` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `StaleBaseFaultClearableByRetry` | — | `ClearFaultForRetry` -> `{ClearFault, ReleaseLane, SupersedesCandidate}` | `retry_authorized` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `candidate_fault_held` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `CandidateFaultAllowsRetryRecord` | `retry_authorized_for_candidate_supersession` | — | `candidate_fault_held` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `investigating` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `TransientFaultMatchesRetryRun` | — | `ClearFaultForRetry` -> `{ClearFault, ReleaseLane, SupersedesCandidate}` | `retry_authorized` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `investigating` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `TriageFaultClearableByRetry` | — | `ClearTriageFaultForRetry` -> `{ClearFault, ReleaseLane, SupersedesCandidate}` | `retry_authorized` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `investigating` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `StaleBaseFaultClearableByRetry` | — | `ClearFaultForRetry` -> `{ClearFault, ReleaseLane, SupersedesCandidate}` | `retry_authorized` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `investigating` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `CandidateFaultAllowsRetryRecord` | `retry_authorized_for_candidate_supersession` | — | `investigating` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `retry_refused` | `authorize_retry(ItemID, RunID, FaultReason, FaultRunID, HasRunRow, RunReleased, Acknowledge)` | `ReplacementAckMatchesOutcome` | — | `ReplaceRetryAck` -> `{ClearFault, ReleaseLane, SupersedesCandidate}` | `retry_authorized` | `operator`, manual | `AuthorizeRetry in tools/tillr-drain/drain/retries.go` |
| `unheld` | `authorize_regate(ItemID, RunID, FaultReason)` | `CanRegateUnheldCandidate` | — | `RecordRegate` -> `{ClearFault}` | `cleared` | `operator`, manual | `AuthorizeRegate in tools/tillr-drain/drain/retries.go` |
| `triage_fault_held` | `authorize_regate(ItemID, RunID, FaultReason)` | `IsVerifyTriageFault` | — | `ClearVerifyTriageForRegate` -> `{ClearFault}` | `cleared` | `operator`, manual | `AuthorizeRegate in tools/tillr-drain/drain/retries.go` |
| `investigating` | `authorize_regate(ItemID, RunID, FaultReason)` | `IsVerifyTriageFault` | — | `ClearVerifyTriageForRegate` -> `{ClearFault}` | `cleared` | `operator`, manual | `AuthorizeRegate in tools/tillr-drain/drain/retries.go` |

### planner_hold_and_retry_evaluation

Pure planner evaluation of fault holds, transient retry supersession,
candidate supersession, and retry acknowledgment refusals. Self-loops
re-evaluate a hold without changing it, so they are observations.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `transient_fault_held` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanRetrySupersedesTransientFault` | — | `SupersedeTransientFaultInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `retry_authorized` | `drain`, automatic | `(*planner).planItems in tools/tillr-drain/drain/plan.go` |
| `transient_fault_held` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanFaultHoldActive` | `hold_evaluated` | `HoldOnFaultInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `transient_fault_held` | `drain`, observation | `(*planner).planItems in tools/tillr-drain/drain/plan.go` |
| `candidate_fault_held` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanRetrySupersedesCandidate` | — | `SupersedeCandidateInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `retry_authorized` | `drain`, automatic | `(*planner).planItems in tools/tillr-drain/drain/plan.go` |
| `candidate_fault_held` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanFaultHoldActive` | `hold_evaluated` | `HoldOnFaultInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `candidate_fault_held` | `drain`, observation | `(*planner).planItems in tools/tillr-drain/drain/plan.go` |
| `triage_fault_held` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanFaultHoldActive` | `hold_evaluated` | `HoldOnFaultInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `triage_fault_held` | `drain`, observation | `(*planner).planItems in tools/tillr-drain/drain/plan.go` |
| `stale_base_fault_held` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanFaultHoldActive` | `hold_evaluated` | `HoldOnFaultInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `stale_base_fault_held` | `drain`, observation | `(*planner).planItems in tools/tillr-drain/drain/plan.go` |
| `non_retryable_fault_held` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanFaultHoldActive` | `hold_evaluated` | `HoldOnFaultInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `non_retryable_fault_held` | `drain`, observation | `(*planner).planItems in tools/tillr-drain/drain/plan.go` |
| `unheld` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanRetryRefused` | — | `HoldRefusedRetryInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `retry_refused` | `view`, observation | `(*planner).planItems in tools/tillr-drain/internal/planner/plan.go` |
| `retry_refused` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanRetryRefused` | `retry_refusal_retained` | `HoldRefusedRetryInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `retry_refused` | `drain`, observation | `(*planner).planItems in tools/tillr-drain/internal/planner/plan.go` |
| `retry_authorized` | `evaluate_plan(ItemID, Finished, FaultReason, FaultRunID, HoldEnabled, HasRetry, RetryID, SupersedesRunID, RetryRefusal, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `PlanRetryAuthorized` | `retry_ready_in_plan` | `AllowRetryInPlan` -> `{FaultHeld, FaultSuperseded, WorkSuperseded, CandidateSupersededByRetry, Action, Reason}` | `retry_authorized` | `drain`, observation | `(*planner).planItems in tools/tillr-drain/drain/plan.go` |

### dispatch_and_clear

Dispatch transaction clearing of superseded transient faults and explicit
fault clearing transitions to the terminal cleared state.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `transient_fault_held` | `dispatch_retry(ItemID, Action, RetryID, SupersedesRunID, FaultReason, FaultRunID, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `DispatchRetrySupersedesTransientFault` | — | `ClearTransientFaultOnDispatch` -> `{ClearFault, SupersedeWork}` | `cleared` | `drain`, automatic | `(*Loop).applyPlanRecorded in tools/tillr-drain/drain/pass.go` |
| `retry_authorized` | `dispatch_retry(ItemID, Action, RetryID, SupersedesRunID, FaultReason, FaultRunID, HasWork, WorkDone, WorkHasCandidate, WorkBoundaryFailed, WorkRunID)` | `DispatchRetryUnheld` | — | `ProceedWithRetryDispatch` -> `{ClearFault, SupersedeWork}` | `cleared` | `drain`, automatic | `(*Loop).applyPlanRecorded in tools/tillr-drain/drain/pass.go` |
| `transient_fault_held` | `clear_fault(ItemID, FaultReason, By)` | `CanClearFaultDirectly` | — | `ClearActiveFault` -> `{Cleared}` | `cleared` | `operator`, manual | `ClearItemFaultHoldBy in tools/tillr-drain/drain/item_fault.go` |
| `candidate_fault_held` | `clear_fault(ItemID, FaultReason, By)` | `CanClearFaultDirectly` | — | `ClearActiveFault` -> `{Cleared}` | `cleared` | `operator`, manual | `ClearItemFaultHoldBy in tools/tillr-drain/drain/item_fault.go` |
| `triage_fault_held` | `clear_fault(ItemID, FaultReason, By)` | `CanClearFaultDirectly` | — | `ClearActiveFault` -> `{Cleared}` | `cleared` | `operator`, manual | `ClearItemFaultHoldBy in tools/tillr-drain/drain/item_fault.go` |
| `stale_base_fault_held` | `clear_fault(ItemID, FaultReason, By)` | `CanClearFaultDirectly` | — | `ClearActiveFault` -> `{Cleared}` | `cleared` | `operator`, manual | `ClearItemFaultHoldBy in tools/tillr-drain/drain/item_fault.go` |
| `non_retryable_fault_held` | `clear_fault(ItemID, FaultReason, By)` | `CanClearFaultDirectly` | — | `ClearActiveFault` -> `{Cleared}` | `cleared` | `operator`, manual | `ClearItemFaultHoldBy in tools/tillr-drain/drain/item_fault.go` |
| `investigating` | `clear_fault(ItemID, FaultReason, By)` | `CanClearFaultDirectly` | — | `ClearActiveFault` -> `{Cleared}` | `cleared` | `operator`, manual | `ClearItemFaultHoldBy in tools/tillr-drain/drain/item_fault.go` |

### why_explanation

Read-only explanation projection of hold and retry status in tillr drain why.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `unheld` | `explain_status(ItemID, Action, Reason, RetryID, SupersedesRunID, LaneID, HasWork, WorkDone, WorkHasCandidate, WorkRunID, RetryLaneWait, FaultReason, FaultDetail)` | — | `read_only_why_projection` | `ExplainHoldOrRetry` -> `{Why, TableReason, Mover, WaitingOnRunID}` | `unheld` | `view`, observation | `why in tools/tillr-drain/drain/why.go` |
| `transient_fault_held` | `explain_status(ItemID, Action, Reason, RetryID, SupersedesRunID, LaneID, HasWork, WorkDone, WorkHasCandidate, WorkRunID, RetryLaneWait, FaultReason, FaultDetail)` | — | `read_only_why_projection` | `ExplainHoldOrRetry` -> `{Why, TableReason, Mover, WaitingOnRunID}` | `transient_fault_held` | `view`, observation | `why in tools/tillr-drain/drain/why.go` |
| `candidate_fault_held` | `explain_status(ItemID, Action, Reason, RetryID, SupersedesRunID, LaneID, HasWork, WorkDone, WorkHasCandidate, WorkRunID, RetryLaneWait, FaultReason, FaultDetail)` | — | `read_only_why_projection` | `ExplainHoldOrRetry` -> `{Why, TableReason, Mover, WaitingOnRunID}` | `candidate_fault_held` | `view`, observation | `why in tools/tillr-drain/drain/why.go` |
| `triage_fault_held` | `explain_status(ItemID, Action, Reason, RetryID, SupersedesRunID, LaneID, HasWork, WorkDone, WorkHasCandidate, WorkRunID, RetryLaneWait, FaultReason, FaultDetail)` | — | `read_only_why_projection` | `ExplainHoldOrRetry` -> `{Why, TableReason, Mover, WaitingOnRunID}` | `triage_fault_held` | `view`, observation | `why in tools/tillr-drain/drain/why.go` |
| `stale_base_fault_held` | `explain_status(ItemID, Action, Reason, RetryID, SupersedesRunID, LaneID, HasWork, WorkDone, WorkHasCandidate, WorkRunID, RetryLaneWait, FaultReason, FaultDetail)` | — | `read_only_why_projection` | `ExplainHoldOrRetry` -> `{Why, TableReason, Mover, WaitingOnRunID}` | `stale_base_fault_held` | `view`, observation | `why in tools/tillr-drain/drain/why.go` |
| `non_retryable_fault_held` | `explain_status(ItemID, Action, Reason, RetryID, SupersedesRunID, LaneID, HasWork, WorkDone, WorkHasCandidate, WorkRunID, RetryLaneWait, FaultReason, FaultDetail)` | — | `read_only_why_projection` | `ExplainHoldOrRetry` -> `{Why, TableReason, Mover, WaitingOnRunID}` | `non_retryable_fault_held` | `view`, observation | `why in tools/tillr-drain/drain/why.go` |
| `retry_authorized` | `explain_status(ItemID, Action, Reason, RetryID, SupersedesRunID, LaneID, HasWork, WorkDone, WorkHasCandidate, WorkRunID, RetryLaneWait, FaultReason, FaultDetail)` | — | `read_only_why_projection` | `ExplainHoldOrRetry` -> `{Why, TableReason, Mover, WaitingOnRunID}` | `retry_authorized` | `view`, observation | `why in tools/tillr-drain/drain/why.go` |
| `retry_refused` | `explain_status(ItemID, Action, Reason, RetryID, SupersedesRunID, LaneID, HasWork, WorkDone, WorkHasCandidate, WorkRunID, RetryLaneWait, FaultReason, FaultDetail)` | — | `read_only_why_projection` | `ExplainHoldOrRetry` -> `{Why, TableReason, Mover, WaitingOnRunID}` | `retry_refused` | `view`, observation | `why in tools/tillr-drain/drain/why.go` |

### held_stale_base_restage

Restages a stale base that is already held (operating ruling 3.11, D-OD22).
The lane is clean and its unlanded work is saved, so the restage clears the
stale-base hold and authorizes one retry. A lane that is not proved clean
keeps its hold.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `stale_base_fault_held` | `restage_held_stale_base(ItemID, RunID, LaneClean, WorkPreserved)` | `HeldStaleBaseRestageProven` | — | `RestageHeldStaleBase` -> `{Restage}` | `retry_authorized` | `drain`, automatic | `RestageLane in tools/tillr-drain/drain/recovery.go` |

### exact_recovery_settlement

A landed child or a different passing check is not the required proof.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `investigating` | `settle_typed_recovery(Outcome)` | `ExactRecoveryProved` | — | `AcceptExactRecoveryProof` -> `{Proved}` | `cleared` | `drain`, automatic | `consumeRecoveryEpisode in tools/tillr-drain/drain/recovery_episode.go` |
| `investigating` | `settle_typed_recovery(Outcome)` | `ExactRecoveryUnproved` | — | — | `recovery_exhausted` | `drain`, automatic | `consumeRecoveryEpisode in tools/tillr-drain/drain/recovery_episode.go` |
