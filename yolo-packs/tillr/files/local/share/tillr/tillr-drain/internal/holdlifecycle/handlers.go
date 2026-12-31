package holdlifecycle

import (
	"context"
	"fmt"
)

// DefaultHandlers implements Handlers with pure, stateless guard and effect
// evaluation matching hold-lifecycle.sm.
type DefaultHandlers struct{}

var _ Handlers = DefaultHandlers{}

func (DefaultHandlers) IsTransientFaultReason(_ context.Context, in RaiseFaultInput) (bool, error) {
	return IsTransientRetryFault(in.FaultReason), nil
}

func (DefaultHandlers) IsCandidateFaultReason(_ context.Context, in RaiseFaultInput) (bool, error) {
	return IsCandidateFault(in.FaultReason), nil
}

func (DefaultHandlers) IsTriageFaultReason(_ context.Context, in RaiseFaultInput) (bool, error) {
	return IsTriageFault(in.FaultReason), nil
}

func (DefaultHandlers) IsStaleBaseFaultReason(_ context.Context, in RaiseFaultInput) (bool, error) {
	return IsStaleBaseFault(in.FaultReason), nil
}

func (DefaultHandlers) IsNonRetryableFaultReason(_ context.Context, in RaiseFaultInput) (bool, error) {
	return in.FaultReason != "" &&
		!IsTransientRetryFault(in.FaultReason) &&
		!IsCandidateFault(in.FaultReason) &&
		!IsTriageFault(in.FaultReason) &&
		!IsStaleBaseFault(in.FaultReason), nil
}

func (DefaultHandlers) CanRestageStaleBase(_ context.Context, in SettleStaleBaseInput) (bool, error) {
	return in.ItemID != "" && in.RunID != "" &&
		!in.WorkPreserved && in.RestartSafe, nil
}

func (DefaultHandlers) MustHoldStaleBase(_ context.Context, in SettleStaleBaseInput) (bool, error) {
	return in.ItemID != "" && in.RunID != "" &&
		!in.LaneClean && !in.RestageAdvanced &&
		!in.RestartSafe, nil
}

func (DefaultHandlers) RestageStaleBase(_ context.Context, _ SettleStaleBaseInput) (SettleStaleBaseOutput, error) {
	return SettleStaleBaseOutput{Restage: true}, nil
}

// HeldStaleBaseRestageProven is the guard of restaging a stale base that is already held (operating
// ruling 3.11): the lane must be clean and its unlanded work must be saved in the run snapshot.
func (DefaultHandlers) HeldStaleBaseRestageProven(_ context.Context, in RestageHeldStaleBaseInput) (bool, error) {
	return in.LaneClean && in.WorkPreserved, nil
}

// RestageHeldStaleBase is the effect of restaging a held stale base: the hold clears for one retry.
func (DefaultHandlers) RestageHeldStaleBase(_ context.Context, _ RestageHeldStaleBaseInput) (RestageHeldStaleBaseOutput, error) {
	return RestageHeldStaleBaseOutput{Restage: true}, nil
}

func (DefaultHandlers) HoldStaleBase(_ context.Context, _ SettleStaleBaseInput) (SettleStaleBaseOutput, error) {
	return SettleStaleBaseOutput{Hold: true}, nil
}

func (DefaultHandlers) CanAuthorizeUnheldRetry(_ context.Context, in AuthorizeRetryInput) (bool, error) {
	return in.FaultReason == "" && in.HasRunRow, nil
}

func (DefaultHandlers) TransientFaultMatchesRetryRun(_ context.Context, in AuthorizeRetryInput) (bool, error) {
	return IsTransientRetryFault(in.FaultReason) && (in.FaultRunID == "" || in.FaultRunID == in.RunID), nil
}

func (DefaultHandlers) TriageFaultClearableByRetry(_ context.Context, in AuthorizeRetryInput) (bool, error) {
	switch in.FaultReason {
	case ReasonVerifyTriage:
		return in.FaultRunID == in.RunID, nil
	case ReasonAdapterRefused:
		return in.HasRunRow, nil
	case ReasonStageFailed:
		return in.HasRunRow || (in.FaultRunID == in.RunID && in.Acknowledge == ""), nil
	case ReasonRunReleaseFailed:
		return in.RunReleased && (in.HasRunRow || in.FaultRunID == in.RunID), nil
	default:
		return false, nil
	}
}

func (DefaultHandlers) StaleBaseFaultClearableByRetry(_ context.Context, in AuthorizeRetryInput) (bool, error) {
	return IsStaleBaseFault(in.FaultReason) && in.HasRunRow, nil
}

func (DefaultHandlers) CandidateFaultAllowsRetryRecord(_ context.Context, in AuthorizeRetryInput) (bool, error) {
	return IsCandidateFault(in.FaultReason) && in.HasRunRow, nil
}

func (DefaultHandlers) ReplacementAckMatchesOutcome(_ context.Context, in AuthorizeRetryInput) (bool, error) {
	return in.Acknowledge != "", nil
}

func (DefaultHandlers) ClearFaultForRetry(_ context.Context, _ AuthorizeRetryInput) (AuthorizeRetryOutput, error) {
	return AuthorizeRetryOutput{ClearFault: true}, nil
}

func (DefaultHandlers) ClearTriageFaultForRetry(_ context.Context, in AuthorizeRetryInput) (AuthorizeRetryOutput, error) {
	return AuthorizeRetryOutput{
		ClearFault:  true,
		ReleaseLane: in.FaultReason == ReasonRunReleaseFailed,
	}, nil
}

func (DefaultHandlers) ReplaceRetryAck(_ context.Context, _ AuthorizeRetryInput) (AuthorizeRetryOutput, error) {
	return AuthorizeRetryOutput{}, nil
}

func (DefaultHandlers) CanRegateUnheldCandidate(_ context.Context, in AuthorizeRegateInput) (bool, error) {
	return in.FaultReason == "", nil
}

func (DefaultHandlers) IsVerifyTriageFault(_ context.Context, in AuthorizeRegateInput) (bool, error) {
	return in.FaultReason == ReasonVerifyTriage, nil
}

func (DefaultHandlers) RecordRegate(_ context.Context, _ AuthorizeRegateInput) (AuthorizeRegateOutput, error) {
	return AuthorizeRegateOutput{ClearFault: false}, nil
}

func (DefaultHandlers) ClearVerifyTriageForRegate(_ context.Context, _ AuthorizeRegateInput) (AuthorizeRegateOutput, error) {
	return AuthorizeRegateOutput{ClearFault: true}, nil
}

func (DefaultHandlers) PlanRetrySupersedesTransientFault(_ context.Context, in EvaluatePlanInput) (bool, error) {
	return !in.Finished &&
		IsTransientRetryFault(in.FaultReason) &&
		in.HasRetry &&
		in.RetryRefusal == "" &&
		(in.FaultRunID == "" || in.FaultRunID == in.SupersedesRunID), nil
}

func (DefaultHandlers) PlanRetrySupersedesCandidate(_ context.Context, in EvaluatePlanInput) (bool, error) {
	return !in.Finished &&
		IsCandidateFault(in.FaultReason) &&
		in.HasRetry &&
		in.RetryRefusal == "" &&
		in.HasWork &&
		!in.WorkDone &&
		in.WorkHasCandidate &&
		!in.WorkBoundaryFailed &&
		in.WorkRunID == in.SupersedesRunID, nil
}

func (DefaultHandlers) PlanFaultHoldActive(_ context.Context, in EvaluatePlanInput) (bool, error) {
	return !in.Finished && in.HoldEnabled, nil
}

func (DefaultHandlers) PlanRetryRefused(_ context.Context, in EvaluatePlanInput) (bool, error) {
	return in.HasRetry && in.RetryRefusal != "", nil
}

func (DefaultHandlers) PlanRetryAuthorized(_ context.Context, in EvaluatePlanInput) (bool, error) {
	return in.HasRetry && in.RetryRefusal == "", nil
}

func (DefaultHandlers) SupersedeTransientFaultInPlan(_ context.Context, in EvaluatePlanInput) (EvaluatePlanOutput, error) {
	workSuperseded := in.HasWork &&
		!in.WorkDone &&
		!in.WorkHasCandidate &&
		!in.WorkBoundaryFailed &&
		in.WorkRunID != "" &&
		in.WorkRunID == in.SupersedesRunID
	return EvaluatePlanOutput{
		FaultHeld:       false,
		FaultSuperseded: true,
		WorkSuperseded:  workSuperseded,
	}, nil
}

func (DefaultHandlers) SupersedeCandidateInPlan(_ context.Context, _ EvaluatePlanInput) (EvaluatePlanOutput, error) {
	return EvaluatePlanOutput{
		CandidateSupersededByRetry: true,
		Action:                     ActionHold,
		Reason:                     ReasonRetry,
	}, nil
}

func (DefaultHandlers) HoldOnFaultInPlan(_ context.Context, in EvaluatePlanInput) (EvaluatePlanOutput, error) {
	return EvaluatePlanOutput{
		FaultHeld: true,
		Action:    ActionHold,
		Reason:    in.FaultReason,
	}, nil
}

func (DefaultHandlers) HoldRefusedRetryInPlan(_ context.Context, in EvaluatePlanInput) (EvaluatePlanOutput, error) {
	return EvaluatePlanOutput{
		Action: ActionHold,
		Reason: in.RetryRefusal,
	}, nil
}

func (DefaultHandlers) AllowRetryInPlan(_ context.Context, _ EvaluatePlanInput) (EvaluatePlanOutput, error) {
	return EvaluatePlanOutput{
		Action: ActionRetry,
	}, nil
}

func (DefaultHandlers) DispatchRetrySupersedesTransientFault(_ context.Context, in DispatchRetryInput) (bool, error) {
	return in.Action == ActionRetry &&
		in.SupersedesRunID != "" &&
		IsTransientRetryFault(in.FaultReason) &&
		(in.FaultRunID == "" || in.FaultRunID == in.SupersedesRunID), nil
}

func (DefaultHandlers) DispatchRetryUnheld(_ context.Context, in DispatchRetryInput) (bool, error) {
	return in.Action == ActionRetry && in.FaultReason == "", nil
}

func (DefaultHandlers) ClearTransientFaultOnDispatch(_ context.Context, in DispatchRetryInput) (DispatchRetryOutput, error) {
	supersedeWork := in.HasWork &&
		!in.WorkDone &&
		!in.WorkHasCandidate &&
		!in.WorkBoundaryFailed &&
		in.WorkRunID != "" &&
		in.WorkRunID == in.SupersedesRunID
	return DispatchRetryOutput{
		ClearFault:    true,
		SupersedeWork: supersedeWork,
	}, nil
}

func (DefaultHandlers) ProceedWithRetryDispatch(_ context.Context, _ DispatchRetryInput) (DispatchRetryOutput, error) {
	return DispatchRetryOutput{}, nil
}

func (DefaultHandlers) CanClearFaultDirectly(_ context.Context, in ClearFaultInput) (bool, error) {
	return in.FaultReason != ReasonVerifyTriage, nil
}

func (DefaultHandlers) ClearActiveFault(_ context.Context, _ ClearFaultInput) (ClearFaultOutput, error) {
	return ClearFaultOutput{Cleared: true}, nil
}

// InvestigationCommitted holds when the admission transaction wrote the fault, its
// investigation, the hold, and the blocked_by edge together (design section 8.6).
func (DefaultHandlers) InvestigationCommitted(_ context.Context, in AdmitInvestigationInput) (bool, error) {
	return in.Committed, nil
}

// InvestigationNotCommitted holds when the admission transaction rolled back. The fault
// stays where it is, unlinked, and the next pass retries the admission.
func (DefaultHandlers) InvestigationNotCommitted(_ context.Context, in AdmitInvestigationInput) (bool, error) {
	return !in.Committed, nil
}

// ReleaseInvestigatedFault releases an admitted fault once its investigation item settled.
func (DefaultHandlers) ReleaseInvestigatedFault(_ context.Context, _ SettleInvestigationInput) (SettleInvestigationOutput, error) {
	return SettleInvestigationOutput{Cleared: true}, nil
}

// WithdrawRefusedRetryRecord reports that the withdrawal of one refused retry was written.
func (DefaultHandlers) WithdrawRefusedRetryRecord(_ context.Context, _ WithdrawRefusedRetryInput) (WithdrawRefusedRetryOutput, error) {
	return WithdrawRefusedRetryOutput{Withdrawn: true}, nil
}

func (DefaultHandlers) ExplainHoldOrRetry(_ context.Context, in ExplainStatusInput) (ExplainStatusOutput, error) {
	switch {
	case in.Action == ActionRetry && in.RetryID != "" &&
		(!in.HasWork || in.WorkDone || (!in.WorkHasCandidate && in.WorkRunID != "" && in.WorkRunID == in.SupersedesRunID)):
		why := fmt.Sprintf("operator retry planned for %s (lane is free)", in.LaneID)
		return ExplainStatusOutput{
			Why:         why,
			TableReason: why,
			Mover:       "dispatch the authorized retry on " + in.LaneID,
		}, nil
	case in.Reason == ReasonAgentLimit && in.RetryLaneWait:
		why := "operator retry waiting for running-agent limit"
		return ExplainStatusOutput{
			Why:         why,
			TableReason: why,
		}, nil
	case (in.Reason == ReasonBackendCapped || in.Reason == ReasonSeatCapped || in.Reason == ReasonWorkCapped) && in.RetryLaneWait:
		why := "operator retry waiting for a concurrency cap (" + in.Reason + ")"
		return ExplainStatusOutput{
			Why:         why,
			TableReason: why,
		}, nil
	case in.Reason == ReasonNoLane && in.RetryLaneWait:
		why := "operator retry waiting for a lane"
		return ExplainStatusOutput{
			Why:         why,
			TableReason: why,
		}, nil
	case (in.Reason == ReasonRetryJudged || in.Reason == ReasonRetryUnjudged) && in.SupersedesRunID != "":
		return ExplainStatusOutput{
			WaitingOnRunID: in.SupersedesRunID,
		}, nil
	default:
		return ExplainStatusOutput{}, nil
	}
}

func (DefaultHandlers) ExactRecoveryProved(_ context.Context, in SettleTypedRecoveryInput) (bool, error) {
	return in.Outcome == "command-preflight-passed" || in.Outcome == "offered-check-passed", nil
}

func (h DefaultHandlers) ExactRecoveryUnproved(ctx context.Context, in SettleTypedRecoveryInput) (bool, error) {
	proved, err := h.ExactRecoveryProved(ctx, in)
	return !proved && in.Outcome != "", err
}

func (DefaultHandlers) AcceptExactRecoveryProof(_ context.Context, _ SettleTypedRecoveryInput) (SettleTypedRecoveryOutput, error) {
	return SettleTypedRecoveryOutput{Proved: true}, nil
}
