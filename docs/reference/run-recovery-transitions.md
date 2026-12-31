# run_recovery

Derives one ended run's recovery disposition from durable planner and
repeating-call facts. The router owns hold and fresh-attempt selection;
runs, retries, breaker arithmetic, and the decision envelope remain the
authoritative facts. Provider timeouts and quota refusals route to backend
availability outside the item retry budget.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> run_ended
    state "escalate_whale (human_wait: owner=whale)" as escalate_whale
    note right of escalate_whale
        held
    end note
    state "run_link_missing_held (human_wait: owner=drain)" as run_link_missing_held
    note right of run_link_missing_held
        held
    end note
    state "run_unjudged_held (human_wait: owner=whale)" as run_unjudged_held
    note right of run_unjudged_held
        held
    end note
    state "repeating_call_held (human_wait: owner=drain)" as repeating_call_held
    note right of repeating_call_held
        held
    end note
    run_ended --> retry_breaker_held: evaluate_breaker [BreakerIsTripped] (automatic)
    run_ended --> generation_cleared: evaluate_breaker [BreakerIsClear] (automatic)
    run_ended --> run_link_missing_held: evaluate_run [RunLinkIsMissing] (automatic)
    run_ended --> run_unjudged_held: evaluate_run [RunRequiresUnjudgedAcknowledgement] (automatic)
    run_ended --> generation_cleared: evaluate_run [InterruptedRunCanRecover] (automatic)
    run_ended --> fresh_attempt: evaluate_repeating [RecordedFreshAttempt] (automatic)
    run_ended --> repeating_call_held: evaluate_repeating [RecordedRepeatingHold] (automatic)
    run_ended --> fresh_attempt: settle_repeating [MayStartFreshAttempt] / RepeatingCallCount < 1 (automatic)
    run_ended --> repeating_call_held: exhausted (RepeatingCallCount >= 1) / escalate_effect HoldExhaustedRepeatingCall
    run_ended --> repeating_call_held: settle_repeating [RepeatingCallMustHold] (automatic)
    retry_breaker_held --> escalate_whale: triage_breaker [MechanicRearmIsDenied] (automatic)
    retry_breaker_held --> mechanic_triaging: triage_breaker [MechanicIsAvailable] / CompletedTriages < 1 (automatic)
    retry_breaker_held --> escalate_whale: exhausted (CompletedTriages >= 1) / escalate_effect EscalateBreaker
    retry_breaker_held --> escalate_whale: triage_breaker [MechanicIsUnavailable] (automatic)
    mechanic_triaging --> close_obsolete: settle_mechanic [MechanicClosesObsolete] (automatic)
    mechanic_triaging --> retry_with_brief: settle_mechanic [MechanicRetriesWithBrief] (automatic)
    mechanic_triaging --> amend_or_split: settle_mechanic [MechanicAmendsOrSplits] (automatic)
    mechanic_triaging --> file_defect_and_wait: settle_mechanic [MechanicFilesDefect] (automatic)
    mechanic_triaging --> evidence_rerunning: settle_mechanic [MechanicRecoversEvidence] (automatic)
    mechanic_triaging --> escalate_whale: settle_mechanic [MechanicNeedsWhale] (automatic)
    evidence_rerunning --> generation_cleared: settle_evidence [EvidenceNowPresent] (automatic)
    evidence_rerunning --> evidence_rerunning: settle_evidence [EvidenceRerunPending] / RerunCount < 1 (automatic)
    evidence_rerunning --> escalate_whale: exhausted (RerunCount >= 1) / escalate_effect EscalateEvidence
    evidence_rerunning --> file_defect_and_wait: settle_evidence [EvidenceDefectEligible] (automatic)
    evidence_rerunning --> escalate_whale: settle_evidence [EvidenceNeedsWhale] (automatic)
    escalate_whale --> generation_cleared: recover (manual)
    run_link_missing_held --> generation_cleared: recover (manual)
    run_unjudged_held --> generation_cleared: recover (manual)
    repeating_call_held --> generation_cleared: recover (manual)
    investigating --> generation_cleared: recover (manual)
    escalate_whale --> breaker_repair_awaiting: admit_breaker_repair (automatic)
    escalate_whale --> breaker_retry_exhausted: refuse_breaker_retry (automatic)
    breaker_repair_awaiting --> breaker_retry_exhausted: settle_breaker_repair (automatic)
    breaker_repair_awaiting --> generation_cleared: recover (manual)
    run_link_missing_held --> investigating: admit_investigation [InvestigationCommitted] / admission: committed (automatic)
    run_link_missing_held --> run_link_missing_held: admit_investigation [InvestigationNotCommitted] / AdmissionFailures < 2 / admission: failed (automatic)
    run_link_missing_held --> admission_exhausted: exhausted (AdmissionFailures >= 2)
    run_unjudged_held --> investigating: admit_investigation [InvestigationCommitted] / admission: committed (automatic)
    run_unjudged_held --> run_unjudged_held: admit_investigation [InvestigationNotCommitted] / AdmissionFailures < 2 / admission: failed (automatic)
    run_unjudged_held --> admission_exhausted: exhausted (AdmissionFailures >= 2)
    repeating_call_held --> investigating: admit_investigation [InvestigationCommitted] / admission: committed (automatic)
    repeating_call_held --> repeating_call_held: admit_investigation [InvestigationNotCommitted] / AdmissionFailures < 2 / admission: failed (automatic)
    repeating_call_held --> admission_exhausted: exhausted (AdmissionFailures >= 2)
    investigating --> generation_cleared: settle_investigation (automatic)
    run_link_missing_held --> generation_cleared: self_heal [SelfHealCommitted] (automatic)
    run_unjudged_held --> generation_cleared: self_heal [SelfHealCommitted] (automatic)
    close_obsolete --> [*]
    retry_with_brief --> [*]
    amend_or_split --> [*]
    file_defect_and_wait --> [*]
    breaker_retry_exhausted --> [*]
    fresh_attempt --> [*]
    generation_cleared --> [*]
    admission_exhausted --> [*]
```

## States

| State | Role | Owner | Timeout / Escalate | Rationale |
| :--- | :--- | :--- | :--- | :--- |
| `run_ended` | initial | — | — | One call-local evaluation of an ended run or repeating-call settlement. |
| `retry_breaker_held` | normal | — | — | The attempt breaker has stopped ordinary dispatch. |
| `mechanic_triaging` | normal | — | — | A single read-only mechanic run diagnoses the tripped breaker. |
| `evidence_rerunning` | normal | — | — | The drain re-runs the step whose verdict or declared artifact is missing, once, on the same candidate. |
| `close_obsolete` | terminal | — | — | Close on evidence of a commit already on trunk. |
| `retry_with_brief` | terminal | — | — | Authorize one fresh attempt with the mechanic's findings. |
| `amend_or_split` | terminal | — | — | Hand off to the design seat to amend or split the item. |
| `file_defect_and_wait` | terminal | — | — | File or join a defect and wait for its resolution. |
| `escalate_whale` | human_wait, role=fault, held | whale | — | The whale can intervene using the mechanic diagnosis when available. |
| `run_link_missing_held` | human_wait, role=fault, held | drain | — | The run link is missing, unfinished, or lacks a terminal outcome. |
| `run_unjudged_held` | human_wait, role=fault, held | whale | — | A non-interrupted ended run requires acknowledgement before retry. |
| `repeating_call_held` | human_wait, role=fault, held | drain | — | The model exhausted the one fresh-session recovery attempt or already recovered in-session. |
| `investigating` | role=operational | — | — | The admitted investigation owns the fault hold until it settles. |
| `breaker_repair_awaiting` | role=operational | — | — | The attached repair can run, but the parent still lacks retry authorization. |
| `breaker_retry_exhausted` | terminal | — | — | End automatic recovery with a mechanic alert; the durable item fault stays held and no new generation is granted. |
| `fresh_attempt` | terminal | — | — | A fresh session may start outside this router call. |
| `generation_cleared` | terminal | — | — | Normal planning or an explicit recovery may resume outside this router call. |
| `admission_exhausted` | terminal | — | — | Investigation admission exhausted; the item stays held and the durable alert names the failed episode. |

## Actors

| Actor | Trigger |
| :--- | :--- |
| `drain` | automatic |
| `operator` | manual |

## Transitions

### planner_disposition

Selects the four planner hold sinks and their terminal recovery handoffs.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `run_ended` | `evaluate_breaker(BreakerTripped, BreakerReason)` | `BreakerIsTripped` | — | `HoldBreaker` -> `{Action, Reason}` | `retry_breaker_held` | `drain`, automatic | — |
| `run_ended` | `evaluate_breaker(BreakerTripped, BreakerReason)` | `BreakerIsClear` | — | `ClearBreaker` -> `{Action, Reason}` | `generation_cleared` | `drain`, automatic | — |
| `run_ended` | `evaluate_run(MissingRun, MissingFinish, NoOutcome, Unjudged, Interrupted, Detail)` | `RunLinkIsMissing` | — | `HoldMissingRun` -> `{Action, Reason}` | `run_link_missing_held` | `drain`, automatic | — |
| `run_ended` | `evaluate_run(MissingRun, MissingFinish, NoOutcome, Unjudged, Interrupted, Detail)` | `RunRequiresUnjudgedAcknowledgement` | — | `HoldUnjudgedRun` -> `{Action, Reason}` | `run_unjudged_held` | `drain`, automatic | — |
| `run_ended` | `evaluate_run(MissingRun, MissingFinish, NoOutcome, Unjudged, Interrupted, Detail)` | `InterruptedRunCanRecover` | — | `RecoverInterruptedRun` -> `{Action, Reason}` | `generation_cleared` | `drain`, automatic | — |
| `run_ended` | `evaluate_repeating(RecordedRoute)` | `RecordedFreshAttempt` | — | `ContinueFreshAttempt` -> `{Action, Reason}` | `fresh_attempt` | `drain`, automatic | — |
| `run_ended` | `evaluate_repeating(RecordedRoute)` | `RecordedRepeatingHold` | — | `HoldRecordedRepeatingCall` -> `{Action, Reason}` | `repeating_call_held` | `drain`, automatic | — |
| `run_ended` | `settle_repeating(RepeatingCallCount, Recovered, Ended, Backend)` | `MayStartFreshAttempt` | `RepeatingCallCount < 1` (escalate -> `repeating_call_held`) escalate_effect `HoldExhaustedRepeatingCall` | `StartFreshAttempt` -> `{Action, Reason, Route, NextBackend}` | `fresh_attempt` | `drain`, automatic | — |
| `run_ended` | `settle_repeating(RepeatingCallCount, Recovered, Ended, Backend)` | `RepeatingCallMustHold` | — | `HoldRepeatingCall` -> `{Action, Reason, Route, NextBackend}` | `repeating_call_held` | `drain`, automatic | — |

### breaker_triage

Spend one automatic diagnosis per item on a valid verdict, re-arm the mechanic only after an infra-invalid ending when its environment changes, and require a whale otherwise (D-MC12).

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `retry_breaker_held` | `triage_breaker(CompletedTriages, MechanicAvailable, RearmDenied)` | `MechanicRearmIsDenied` | — | `EscalateBreaker` -> `{Action}` | `escalate_whale` | `drain`, automatic | — |
| `retry_breaker_held` | `triage_breaker(CompletedTriages, MechanicAvailable, RearmDenied)` | `MechanicIsAvailable` | `CompletedTriages < 1` (escalate -> `escalate_whale`) escalate_effect `EscalateBreaker` | `DispatchMechanic` -> `{Action}` | `mechanic_triaging` | `drain`, automatic | — |
| `retry_breaker_held` | `triage_breaker(CompletedTriages, MechanicAvailable, RearmDenied)` | `MechanicIsUnavailable` | — | `EscalateBreaker` -> `{Action}` | `escalate_whale` | `drain`, automatic | — |
| `mechanic_triaging` | `settle_mechanic(Verdict, MayAmend, FileTillrBug, EvidenceConfirmedMissing)` | `MechanicClosesObsolete` | — | `CloseObsolete` -> `{Action, Reason}` | `close_obsolete` | `drain`, automatic | — |
| `mechanic_triaging` | `settle_mechanic(Verdict, MayAmend, FileTillrBug, EvidenceConfirmedMissing)` | `MechanicRetriesWithBrief` | — | `RetryWithBrief` -> `{Action, Reason}` | `retry_with_brief` | `drain`, automatic | — |
| `mechanic_triaging` | `settle_mechanic(Verdict, MayAmend, FileTillrBug, EvidenceConfirmedMissing)` | `MechanicAmendsOrSplits` | — | `AmendOrSplit` -> `{Action, Reason}` | `amend_or_split` | `drain`, automatic | — |
| `mechanic_triaging` | `settle_mechanic(Verdict, MayAmend, FileTillrBug, EvidenceConfirmedMissing)` | `MechanicFilesDefect` | — | `FileDefectAndWait` -> `{Action, Reason}` | `file_defect_and_wait` | `drain`, automatic | — |
| `mechanic_triaging` | `settle_mechanic(Verdict, MayAmend, FileTillrBug, EvidenceConfirmedMissing)` | `MechanicRecoversEvidence` | — | `RerunEvidenceStep` -> `{Action, Reason}` | `evidence_rerunning` | `drain`, automatic | — |
| `mechanic_triaging` | `settle_mechanic(Verdict, MayAmend, FileTillrBug, EvidenceConfirmedMissing)` | `MechanicNeedsWhale` | — | `EscalateMechanic` -> `{Action, Reason}` | `escalate_whale` | `drain`, automatic | — |

### evidence_recovery

A missing verdict or declared artifact gets one re-run of its step before any defect is filed. A defect is filed or joined only under the defect rule; otherwise the item goes to the whale.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `evidence_rerunning` | `settle_evidence(EvidenceMissing, RerunCount, TypedRefusal, ReproducedInfra, ItemLocalCause, SignatureItems, OpenDefect)` | `EvidenceNowPresent` | — | `ResumeOrdinarySettlement` -> `{Action, Reason}` | `generation_cleared` | `drain`, automatic | — |
| `evidence_rerunning` | `settle_evidence(EvidenceMissing, RerunCount, TypedRefusal, ReproducedInfra, ItemLocalCause, SignatureItems, OpenDefect)` | `EvidenceRerunPending` | `RerunCount < 1` (escalate -> `escalate_whale`) escalate_effect `EscalateEvidence` | `DispatchEvidenceRerun` -> `{Action, Reason}` | `evidence_rerunning` | `drain`, automatic | — |
| `evidence_rerunning` | `settle_evidence(EvidenceMissing, RerunCount, TypedRefusal, ReproducedInfra, ItemLocalCause, SignatureItems, OpenDefect)` | `EvidenceDefectEligible` | — | `FileEvidenceDefect` -> `{Action, Reason}` | `file_defect_and_wait` | `drain`, automatic | — |
| `evidence_rerunning` | `settle_evidence(EvidenceMissing, RerunCount, TypedRefusal, ReproducedInfra, ItemLocalCause, SignatureItems, OpenDefect)` | `EvidenceNeedsWhale` | — | `EscalateEvidence` -> `{Action, Reason}` | `escalate_whale` | `drain`, automatic | — |

### held_recovery

Every held state has an explicit release to a new generation.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `escalate_whale` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator`, manual | — |
| `run_link_missing_held` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator`, manual | — |
| `run_unjudged_held` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator`, manual | — |
| `repeating_call_held` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator`, manual | — |
| `investigating` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator`, manual | — |

### investigation_recovery

Admit link, unjudged and repeating-call faults to recovery. A breaker instead records an authorization refusal and may monitor an already attached diagnosed repair.

| From State | Trigger / Input | Guard | Progress Witness | Output / Side-Effect | Next State | Next Actor | Code Anchor |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `escalate_whale` | `admit_breaker_repair` | — | — | — | `breaker_repair_awaiting` | `drain`, automatic | — |
| `escalate_whale` | `refuse_breaker_retry` | — | — | — | `breaker_retry_exhausted` | `drain`, automatic | — |
| `breaker_repair_awaiting` | `settle_breaker_repair` | — | — | — | `breaker_retry_exhausted` | `drain`, automatic | — |
| `breaker_repair_awaiting` | `recover(ItemID)` | — | — | `ClearHeldRecovery` -> `{Action, Reason}` | `generation_cleared` | `operator`, manual | — |
| `run_link_missing_held` | `admit_investigation(Committed, AdmissionFailures)` | `InvestigationCommitted` | — | — | `investigating` | `drain`, automatic, admission `committed` | — |
| `run_link_missing_held` | `admit_investigation(Committed, AdmissionFailures)` | `InvestigationNotCommitted` | `AdmissionFailures < 2` (escalate -> `admission_exhausted`) | — | `run_link_missing_held` | `drain`, automatic, admission `failed` | — |
| `run_unjudged_held` | `admit_investigation(Committed, AdmissionFailures)` | `InvestigationCommitted` | — | — | `investigating` | `drain`, automatic, admission `committed` | — |
| `run_unjudged_held` | `admit_investigation(Committed, AdmissionFailures)` | `InvestigationNotCommitted` | `AdmissionFailures < 2` (escalate -> `admission_exhausted`) | — | `run_unjudged_held` | `drain`, automatic, admission `failed` | — |
| `repeating_call_held` | `admit_investigation(Committed, AdmissionFailures)` | `InvestigationCommitted` | — | — | `investigating` | `drain`, automatic, admission `committed` | — |
| `repeating_call_held` | `admit_investigation(Committed, AdmissionFailures)` | `InvestigationNotCommitted` | `AdmissionFailures < 2` (escalate -> `admission_exhausted`) | — | `repeating_call_held` | `drain`, automatic, admission `failed` | — |
| `investigating` | `settle_investigation(ItemID, RunID, InvestigationID)` | — | — | `GrantFreshAttempt` | `generation_cleared` | `drain`, automatic | — |
| `run_link_missing_held` | `self_heal(Committed)` | `SelfHealCommitted` | — | — | `generation_cleared` | `drain`, automatic | — |
| `run_unjudged_held` | `self_heal(Committed)` | `SelfHealCommitted` | — | — | `generation_cleared` | `drain`, automatic | — |
