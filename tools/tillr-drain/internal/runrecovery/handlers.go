package runrecovery

import (
	"context"
)

const (
	actionHold           = "hold"
	actionRetry          = "retry"
	actionFresh          = "fresh"
	reasonRunLinkMissing = "run-link-missing"
	reasonRunUnjudged    = "run-unjudged"
	reasonRepeatingCall  = "repeating-call"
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

func (h DefaultHandlers) MechanicNeedsWhale(ctx context.Context, in SettleMechanicInput) (bool, error) {
	closeItem, _ := h.MechanicClosesObsolete(ctx, in)
	retry, _ := h.MechanicRetriesWithBrief(ctx, in)
	amend, _ := h.MechanicAmendsOrSplits(ctx, in)
	file, _ := h.MechanicFilesDefect(ctx, in)
	return !closeItem && !retry && !amend && !file, nil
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
	return SettleMechanicOutput{Action: string(StateFileDefectAndWait)}, nil
}

func (DefaultHandlers) EscalateMechanic(_ context.Context, _ SettleMechanicInput) (SettleMechanicOutput, error) {
	return SettleMechanicOutput{Action: string(StateEscalateWhale)}, nil
}
