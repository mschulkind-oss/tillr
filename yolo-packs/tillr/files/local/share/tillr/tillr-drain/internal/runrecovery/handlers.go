package runrecovery

import (
	"context"
	"errors"
	"strings"
)

const (
	actionHold             = "hold"
	actionRetry            = "retry"
	actionFresh            = "fresh"
	reasonRunLinkMissing   = "run-link-missing"
	reasonRunUnjudged      = "run-unjudged"
	reasonRepeatingCall    = "repeating-call"
	verdictRecoverEvidence = "recover_evidence"
	reasonEvidenceMissing  = "evidence-missing"
	reasonEvidenceDefect   = "evidence-defect"
)

// DefaultHandlers implements the pure guards and effects declared by
// run-recovery.sm. Durable facts remain in the caller; these methods only
// choose and render the call-local disposition.
type DefaultHandlers struct{}

var _ Handlers = DefaultHandlers{}

func (DefaultHandlers) BreakerIsTripped(_ context.Context, in EvaluateBreakerInput) (bool, error) {
	return in.BreakerTripped && in.BreakerReason != "", nil
}

func (DefaultHandlers) BreakerIsClear(_ context.Context, in EvaluateBreakerInput) (bool, error) {
	return !in.BreakerTripped, nil
}

func (DefaultHandlers) RunLinkIsMissing(_ context.Context, in EvaluateRunInput) (bool, error) {
	observations := 0
	for _, present := range []bool{in.MissingRun, in.MissingFinish, in.NoOutcome} {
		if present {
			observations++
		}
	}
	return observations == 1 && !in.Unjudged && !in.Interrupted && in.Detail != "", nil
}

func (DefaultHandlers) RunRequiresUnjudgedAcknowledgement(_ context.Context, in EvaluateRunInput) (bool, error) {
	return !in.MissingRun && !in.MissingFinish && !in.NoOutcome && in.Unjudged && !in.Interrupted, nil
}

func (DefaultHandlers) InterruptedRunCanRecover(_ context.Context, in EvaluateRunInput) (bool, error) {
	return !in.MissingRun && !in.MissingFinish && !in.NoOutcome && in.Unjudged && in.Interrupted, nil
}

func (DefaultHandlers) RecordedFreshAttempt(_ context.Context, in EvaluateRepeatingInput) (bool, error) {
	return in.RecordedRoute == actionFresh, nil
}

func (DefaultHandlers) RecordedRepeatingHold(_ context.Context, in EvaluateRepeatingInput) (bool, error) {
	return in.RecordedRoute == actionHold, nil
}

func (DefaultHandlers) MayStartFreshAttempt(_ context.Context, in SettleRepeatingInput) (bool, error) {
	return in.RepeatingCallCount >= 0 && !in.Recovered && !in.Ended && in.Backend != "", nil
}

func (DefaultHandlers) RepeatingCallMustHold(_ context.Context, in SettleRepeatingInput) (bool, error) {
	return in.RepeatingCallCount >= 0 && (in.Recovered || in.Ended) && in.Backend != "", nil
}

func (DefaultHandlers) HoldBreaker(_ context.Context, in EvaluateBreakerInput) (EvaluateBreakerOutput, error) {
	return EvaluateBreakerOutput{Action: actionHold, Reason: in.BreakerReason}, nil
}

func (DefaultHandlers) ClearBreaker(_ context.Context, _ EvaluateBreakerInput) (EvaluateBreakerOutput, error) {
	return EvaluateBreakerOutput{Action: actionRetry}, nil
}

func (DefaultHandlers) HoldMissingRun(_ context.Context, in EvaluateRunInput) (EvaluateRunOutput, error) {
	return EvaluateRunOutput{Action: actionHold, Reason: in.Detail}, nil
}

func (DefaultHandlers) HoldUnjudgedRun(_ context.Context, _ EvaluateRunInput) (EvaluateRunOutput, error) {
	return EvaluateRunOutput{Action: actionHold, Reason: reasonRunUnjudged}, nil
}

func (DefaultHandlers) RecoverInterruptedRun(_ context.Context, _ EvaluateRunInput) (EvaluateRunOutput, error) {
	return EvaluateRunOutput{Action: actionRetry, Reason: reasonRunUnjudged}, nil
}

func (DefaultHandlers) ContinueFreshAttempt(_ context.Context, _ EvaluateRepeatingInput) (EvaluateRepeatingOutput, error) {
	return EvaluateRepeatingOutput{Action: actionFresh}, nil
}

func (DefaultHandlers) HoldRecordedRepeatingCall(_ context.Context, _ EvaluateRepeatingInput) (EvaluateRepeatingOutput, error) {
	return EvaluateRepeatingOutput{Action: actionHold, Reason: reasonRepeatingCall}, nil
}

func (DefaultHandlers) StartFreshAttempt(_ context.Context, in SettleRepeatingInput) (SettleRepeatingOutput, error) {
	return SettleRepeatingOutput{Action: actionFresh, Route: actionFresh, NextBackend: in.Backend}, nil
}

func (DefaultHandlers) HoldExhaustedRepeatingCall(_ context.Context, _ SettleRepeatingInput) (SettleRepeatingOutput, error) {
	return holdRepeatingOutput(), nil
}

func (DefaultHandlers) HoldRepeatingCall(_ context.Context, _ SettleRepeatingInput) (SettleRepeatingOutput, error) {
	return holdRepeatingOutput(), nil
}

func (DefaultHandlers) ClearHeldRecovery(_ context.Context, _ RecoverInput) (RecoverOutput, error) {
	return RecoverOutput{Action: actionRetry}, nil
}

func holdRepeatingOutput() SettleRepeatingOutput {
	return SettleRepeatingOutput{
		Action: actionHold,
		Reason: reasonRepeatingCall,
		Route:  actionHold,
	}
}

func (DefaultHandlers) MechanicIsAvailable(_ context.Context, in TriageBreakerInput) (bool, error) {
	return in.MechanicAvailable && in.CompletedTriages >= 0, nil
}

func (DefaultHandlers) MechanicIsUnavailable(_ context.Context, in TriageBreakerInput) (bool, error) {
	return !in.MechanicAvailable, nil
}

func (DefaultHandlers) MechanicRearmIsDenied(_ context.Context, in TriageBreakerInput) (bool, error) {
	return in.RearmDenied, nil
}

func (DefaultHandlers) DispatchMechanic(_ context.Context, _ TriageBreakerInput) (TriageBreakerOutput, error) {
	return TriageBreakerOutput{Action: string(StateMechanicTriaging)}, nil
}

func (DefaultHandlers) EscalateBreaker(_ context.Context, _ TriageBreakerInput) (TriageBreakerOutput, error) {
	return TriageBreakerOutput{Action: string(StateEscalateWhale)}, nil
}

func (DefaultHandlers) MechanicClosesObsolete(_ context.Context, in SettleMechanicInput) (bool, error) {
	return in.Verdict == string(StateCloseObsolete), nil
}

func (DefaultHandlers) MechanicRetriesWithBrief(_ context.Context, in SettleMechanicInput) (bool, error) {
	return in.Verdict == string(StateRetryWithBrief), nil
}

func (DefaultHandlers) MechanicAmendsOrSplits(_ context.Context, in SettleMechanicInput) (bool, error) {
	return in.Verdict == string(StateAmendOrSplit) && in.MayAmend, nil
}

func (DefaultHandlers) MechanicFilesDefect(_ context.Context, in SettleMechanicInput) (bool, error) {
	return in.Verdict == string(StateFileDefectAndWait) && in.FileTillrBug, nil
}

func (DefaultHandlers) MechanicRecoversEvidence(_ context.Context, in SettleMechanicInput) (bool, error) {
	return in.Verdict == verdictRecoverEvidence && in.EvidenceConfirmedMissing, nil
}

func (h DefaultHandlers) MechanicNeedsWhale(ctx context.Context, in SettleMechanicInput) (bool, error) {
	closeItem, _ := h.MechanicClosesObsolete(ctx, in)
	retry, _ := h.MechanicRetriesWithBrief(ctx, in)
	amend, _ := h.MechanicAmendsOrSplits(ctx, in)
	file, _ := h.MechanicFilesDefect(ctx, in)
	evidence, _ := h.MechanicRecoversEvidence(ctx, in)
	return !closeItem && !retry && !amend && !file && !evidence, nil
}

// EvidenceNowPresent: the re-run produced the verdict or artifact, so the item continues
// through its ordinary settlement.
func (DefaultHandlers) EvidenceNowPresent(_ context.Context, in SettleEvidenceInput) (bool, error) {
	return !in.EvidenceMissing, nil
}

// EvidenceRerunPending: the evidence is still missing and the step has not been re-run yet.
func (DefaultHandlers) EvidenceRerunPending(_ context.Context, in SettleEvidenceInput) (bool, error) {
	return in.EvidenceMissing && in.RerunCount == 0, nil
}

// evidenceDefectAllowed is the defect rule: a typed tooling refusal, or a reproduced infrastructure
// fault with no cause inside the item that is either already on an open defect or seen on at
// least two items. A fault seen on one item alone files nothing.
func evidenceDefectAllowed(in SettleEvidenceInput) bool {
	if in.TypedRefusal {
		return true
	}
	return in.ReproducedInfra && !in.ItemLocalCause && (in.OpenDefect || in.SignatureItems >= 2)
}

// EvidenceDefectEligible: the evidence is still missing after its one re-run and the defect rule holds.
func (DefaultHandlers) EvidenceDefectEligible(_ context.Context, in SettleEvidenceInput) (bool, error) {
	return in.EvidenceMissing && in.RerunCount >= 1 && evidenceDefectAllowed(in), nil
}

// EvidenceNeedsWhale: the evidence is still missing after its re-run and the defect rule does not hold.
func (DefaultHandlers) EvidenceNeedsWhale(_ context.Context, in SettleEvidenceInput) (bool, error) {
	return in.EvidenceMissing && in.RerunCount >= 1 && !evidenceDefectAllowed(in), nil
}

func (DefaultHandlers) CloseObsolete(_ context.Context, _ SettleMechanicInput) (SettleMechanicOutput, error) {
	return SettleMechanicOutput{Action: string(StateCloseObsolete)}, nil
}

func (DefaultHandlers) RetryWithBrief(_ context.Context, _ SettleMechanicInput) (SettleMechanicOutput, error) {
	return SettleMechanicOutput{Action: string(StateRetryWithBrief)}, nil
}

func (DefaultHandlers) AmendOrSplit(_ context.Context, _ SettleMechanicInput) (SettleMechanicOutput, error) {
	return SettleMechanicOutput{Action: string(StateAmendOrSplit)}, nil
}

func (DefaultHandlers) FileDefectAndWait(_ context.Context, _ SettleMechanicInput) (SettleMechanicOutput, error) {
	return SettleMechanicOutput{Action: string(StateFileDefectAndWait), Reason: "retry-circuit-breaker"}, nil
}

func (DefaultHandlers) RerunEvidenceStep(_ context.Context, _ SettleMechanicInput) (SettleMechanicOutput, error) {
	return SettleMechanicOutput{Action: string(StateEvidenceRerunning)}, nil
}

func (DefaultHandlers) ResumeOrdinarySettlement(_ context.Context, _ SettleEvidenceInput) (SettleEvidenceOutput, error) {
	return SettleEvidenceOutput{Action: actionRetry, Reason: reasonEvidenceMissing}, nil
}

func (DefaultHandlers) DispatchEvidenceRerun(_ context.Context, _ SettleEvidenceInput) (SettleEvidenceOutput, error) {
	return SettleEvidenceOutput{Action: string(StateEvidenceRerunning), Reason: reasonEvidenceMissing}, nil
}

func (DefaultHandlers) EscalateEvidence(_ context.Context, _ SettleEvidenceInput) (SettleEvidenceOutput, error) {
	return SettleEvidenceOutput{Action: string(StateEscalateWhale), Reason: reasonEvidenceMissing}, nil
}

func (DefaultHandlers) FileEvidenceDefect(_ context.Context, _ SettleEvidenceInput) (SettleEvidenceOutput, error) {
	return SettleEvidenceOutput{Action: string(StateFileDefectAndWait), Reason: reasonEvidenceDefect}, nil
}

func (DefaultHandlers) EscalateMechanic(_ context.Context, _ SettleMechanicInput) (SettleMechanicOutput, error) {
	return SettleMechanicOutput{Action: string(StateEscalateWhale)}, nil
}

// InvestigationFault maps planner hold reasons to their run-recovery states.
func InvestigationFault(reason string) State {
	name, _, _ := strings.Cut(reason, ":")
	switch name {
	case reasonRunLinkMissing:
		return StateRunLinkMissingHeld
	case reasonRunUnjudged:
		return StateRunUnjudgedHeld
	case reasonRepeatingCall:
		return StateRepeatingCallHeld
	case "retry-circuit-breaker":
		return StateEscalateWhale
	default:
		return ""
	}
}

func (DefaultHandlers) InvestigationCommitted(_ context.Context, in AdmitInvestigationInput) (bool, error) {
	return in.Committed, nil
}

func (DefaultHandlers) InvestigationNotCommitted(_ context.Context, in AdmitInvestigationInput) (bool, error) {
	return !in.Committed, nil
}

func (DefaultHandlers) SelfHealCommitted(_ context.Context, in SelfHealInput) (bool, error) {
	return in.Committed, nil
}

func (DefaultHandlers) GrantFreshAttempt(context.Context, SettleInvestigationInput) (SettleInvestigationOutput, error) {
	return SettleInvestigationOutput{}, errors.New("settle investigation requires a durable fresh-attempt grant")
}
