package candland

import "context"

// DefaultHandlers implements Handlers with pure, stateless guard and effect
// evaluation matching candidate-landing.sm.
type DefaultHandlers struct{}

var _ Handlers = DefaultHandlers{}

func (DefaultHandlers) IsEarlyCutOrDesignStage(_ context.Context, in RoutePostGateInput) (bool, error) {
	return in.LandingKind == "early" || in.IsDesignItem, nil
}

func (DefaultHandlers) IsFinalMergeStage(_ context.Context, in RoutePostGateInput) (bool, error) {
	return in.LandingKind != "early" && !in.IsDesignItem, nil
}

func (DefaultHandlers) SelectEarlyCutStage(_ context.Context, _ RoutePostGateInput) (RoutePostGateOutput, error) {
	return RoutePostGateOutput{Stage: "early_cut"}, nil
}

func (DefaultHandlers) SelectFinalMergeStage(_ context.Context, _ RoutePostGateInput) (RoutePostGateOutput, error) {
	return RoutePostGateOutput{Stage: "final_merge"}, nil
}

func (DefaultHandlers) IsEarlyCandidate(_ context.Context, in GateRefusedInput) (bool, error) {
	return in.LandingKind == "early", nil
}

func (DefaultHandlers) IsFinalCandidate(_ context.Context, in GateRefusedInput) (bool, error) {
	return in.LandingKind != "early", nil
}

func (DefaultHandlers) RouteEarlyGateRefusal(_ context.Context, _ GateRefusedInput) (GateRefusedOutput, error) {
	return GateRefusedOutput{HandleEarlyCutGateRefusal: true}, nil
}

func (DefaultHandlers) RouteFinalGateRefusal(_ context.Context, _ GateRefusedInput) (GateRefusedOutput, error) {
	return GateRefusedOutput{HandleEarlyCutGateRefusal: false}, nil
}

func isEarlyCutConflict(in ResolveLandOutcomeInput) bool {
	return in.LandResult == "squash-conflict" && in.LandingKind == "early" && in.HasBlockConflict && in.HasRequest
}

func isHeldLandingRefusal(in ResolveLandOutcomeInput) bool {
	return in.LandResult == "refused" && (in.LandReason == "trunk-rewritten" || in.LandReason == "trunk-worktree-uncommitted")
}

func isAlreadyOnTrunk(in ResolveLandOutcomeInput) bool {
	return in.LandResult == "refused" && in.LandReason == "already-on-trunk"
}

func (DefaultHandlers) IsEarlyCutConflict(_ context.Context, in ResolveLandOutcomeInput) (bool, error) {
	return isEarlyCutConflict(in), nil
}

func (DefaultHandlers) IsFinalSquashConflict(_ context.Context, in ResolveLandOutcomeInput) (bool, error) {
	return in.LandResult == "squash-conflict" && !isEarlyCutConflict(in), nil
}

func (DefaultHandlers) IsLandHeld(_ context.Context, in ResolveLandOutcomeInput) (bool, error) {
	return isHeldLandingRefusal(in), nil
}

func (DefaultHandlers) IsLandAlreadyOnTrunk(_ context.Context, in ResolveLandOutcomeInput) (bool, error) {
	return isAlreadyOnTrunk(in), nil
}

func (DefaultHandlers) IsEarlyCutLanded(_ context.Context, in ResolveLandOutcomeInput) (bool, error) {
	return in.LandResult == "landed" && in.LandingKind == "early", nil
}

func (DefaultHandlers) IsFinalCandidateLanded(_ context.Context, in ResolveLandOutcomeInput) (bool, error) {
	return in.LandResult == "landed" && in.LandingKind != "early", nil
}

func (DefaultHandlers) IsLandRefused(_ context.Context, in ResolveLandOutcomeInput) (bool, error) {
	return in.LandResult != "landed" && in.LandResult != "squash-conflict" && !isHeldLandingRefusal(in) && !isAlreadyOnTrunk(in), nil
}

func (DefaultHandlers) RouteEarlyCutConflict(_ context.Context, _ ResolveLandOutcomeInput) (ResolveLandOutcomeOutput, error) {
	return ResolveLandOutcomeOutput{Action: "early_cut_conflict", CleanupEarlyCut: true}, nil
}

func (DefaultHandlers) RouteFinalConflictFix(_ context.Context, _ ResolveLandOutcomeInput) (ResolveLandOutcomeOutput, error) {
	return ResolveLandOutcomeOutput{Action: "conflict_fix"}, nil
}

func (DefaultHandlers) HoldLandingRefusal(_ context.Context, _ ResolveLandOutcomeInput) (ResolveLandOutcomeOutput, error) {
	return ResolveLandOutcomeOutput{Action: "hold"}, nil
}

func (DefaultHandlers) SettleAlreadyOnTrunk(_ context.Context, _ ResolveLandOutcomeInput) (ResolveLandOutcomeOutput, error) {
	return ResolveLandOutcomeOutput{Action: "already_on_trunk"}, nil
}

func (DefaultHandlers) CompleteEarlyCutOutcome(_ context.Context, in ResolveLandOutcomeInput) (ResolveLandOutcomeOutput, error) {
	return ResolveLandOutcomeOutput{
		Action:          "complete_early",
		AnswerBlock:     in.HasBlockConflict && (in.QuestionRef != "" || in.ConflictStatus != "answered"),
		CleanupEarlyCut: true,
		MarkItemLanded:  false,
	}, nil
}

func (DefaultHandlers) CompleteFinalOutcome(_ context.Context, in ResolveLandOutcomeInput) (ResolveLandOutcomeOutput, error) {
	return ResolveLandOutcomeOutput{
		Action:         "complete_final",
		AnswerBlock:    in.HasBlockConflict,
		RecordJudge:    !in.HasBlockConflict && in.HasJudge,
		MarkItemLanded: !in.HasBlockConflict && !in.HasJudge,
	}, nil
}

func (DefaultHandlers) RefuseLanding(_ context.Context, _ ResolveLandOutcomeInput) (ResolveLandOutcomeOutput, error) {
	return ResolveLandOutcomeOutput{Action: "refuse"}, nil
}

func (DefaultHandlers) IsEarlyLandedCompletion(_ context.Context, in CompleteLandedCandidateInput) (bool, error) {
	return in.LandingKind == "early", nil
}

func (DefaultHandlers) IsFinalLandedCompletion(_ context.Context, in CompleteLandedCandidateInput) (bool, error) {
	return in.LandingKind != "early", nil
}

func (DefaultHandlers) CompleteEarlyCutLanding(_ context.Context, in CompleteLandedCandidateInput) (CompleteLandedCandidateOutput, error) {
	return CompleteLandedCandidateOutput{
		EarlyCut:       true,
		AnswerBlock:    in.HasBlockConflict && (in.QuestionRef != "" || in.ConflictStatus != "answered"),
		MarkItemLanded: false,
	}, nil
}

func (DefaultHandlers) CompleteFinalLanding(_ context.Context, in CompleteLandedCandidateInput) (CompleteLandedCandidateOutput, error) {
	return CompleteLandedCandidateOutput{
		EarlyCut:       false,
		AnswerBlock:    in.HasBlockConflict,
		RecordJudge:    !in.HasBlockConflict && in.HasJudge,
		MarkItemLanded: !in.HasBlockConflict && !in.HasJudge,
	}, nil
}

func (DefaultHandlers) ConflictRequeued(_ context.Context, in SettleConflictPendingInput) (bool, error) {
	return in.Requeued, nil
}

func (DefaultHandlers) ConflictEscalatedToHold(_ context.Context, in SettleConflictPendingInput) (bool, error) {
	return !in.Requeued, nil
}

func (DefaultHandlers) EscalateConflictHold(_ context.Context, _ SettleConflictPendingInput) (SettleConflictPendingOutput, error) {
	return SettleConflictPendingOutput{Escalated: true}, nil
}

func (DefaultHandlers) SplitHasDefectivePartsAndCanStart(_ context.Context, in AdvanceSplitParentInput) (bool, error) {
	return in.HasDefectiveParts && in.CanStart && in.HasDesignSeat, nil
}

func (DefaultHandlers) SplitReadyForClosingCheck(_ context.Context, in AdvanceSplitParentInput) (bool, error) {
	return !in.HasDefectiveParts && in.AllPartsLanded && !in.HasFinding && in.CanStart && in.HasReviewSeat, nil
}

func (DefaultHandlers) SplitWaitingOnPartsOrCapacity(_ context.Context, in AdvanceSplitParentInput) (bool, error) {
	defective := in.HasDefectiveParts && in.CanStart && in.HasDesignSeat
	check := !in.HasDefectiveParts && in.AllPartsLanded && !in.HasFinding && in.CanStart && in.HasReviewSeat
	return !defective && !check, nil
}

func (DefaultHandlers) SplitReadyForClosingExtend(_ context.Context, in AdvanceSplitParentInput) (bool, error) {
	return !in.HasDefectiveParts && in.CanStart && in.HasDesignSeat, nil
}

func (DefaultHandlers) SplitExtendWaitingCapacity(_ context.Context, in AdvanceSplitParentInput) (bool, error) {
	return !(in.CanStart && in.HasDesignSeat), nil
}

func (DefaultHandlers) StartSplitDefectiveExtend(_ context.Context, _ AdvanceSplitParentInput) (AdvanceSplitParentOutput, error) {
	return AdvanceSplitParentOutput{Action: "start_defective_extend"}, nil
}

func (DefaultHandlers) StartSplitClosingCheck(_ context.Context, _ AdvanceSplitParentInput) (AdvanceSplitParentOutput, error) {
	return AdvanceSplitParentOutput{Action: "start_check"}, nil
}

func (DefaultHandlers) StartSplitClosingExtend(_ context.Context, _ AdvanceSplitParentInput) (AdvanceSplitParentOutput, error) {
	return AdvanceSplitParentOutput{Action: "start_extend"}, nil
}

func (DefaultHandlers) DeferSplitAdvance(_ context.Context, _ AdvanceSplitParentInput) (AdvanceSplitParentOutput, error) {
	return AdvanceSplitParentOutput{Action: "wait"}, nil
}

func (DefaultHandlers) SplitCheckStillRunning(_ context.Context, in SettleSplitCheckInput) (bool, error) {
	return in.RunRunning, nil
}

func (DefaultHandlers) SplitCheckNoTerminalRecord(_ context.Context, in SettleSplitCheckInput) (bool, error) {
	return !in.RunRunning && in.NoTerminalRecord, nil
}

func (DefaultHandlers) SplitCheckRunOrVerdictFailed(_ context.Context, in SettleSplitCheckInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && (in.RunFailed || in.MissingOutput || in.InvalidVerdict), nil
}

func (DefaultHandlers) SplitCheckPassed(_ context.Context, in SettleSplitCheckInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.InvalidVerdict && in.Outcome == "pass", nil
}

func (DefaultHandlers) SplitCheckNotDone(_ context.Context, in SettleSplitCheckInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.InvalidVerdict && in.Outcome == "not-done", nil
}

func (DefaultHandlers) SplitCheckDefective(_ context.Context, in SettleSplitCheckInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.InvalidVerdict && in.Outcome == "defective", nil
}

func (DefaultHandlers) SplitCheckBlocked(_ context.Context, in SettleSplitCheckInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.InvalidVerdict && in.Outcome == "blocked", nil
}

func (DefaultHandlers) SplitCheckUnexpectedOutcome(_ context.Context, in SettleSplitCheckInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.InvalidVerdict &&
		in.Outcome != "pass" && in.Outcome != "not-done" && in.Outcome != "defective" && in.Outcome != "blocked", nil
}

func (DefaultHandlers) KeepSplitCheckRunning(_ context.Context, _ SettleSplitCheckInput) (SettleSplitCheckOutput, error) {
	return SettleSplitCheckOutput{Action: "running"}, nil
}

func (DefaultHandlers) HoldSplitCheckLoopRetry(_ context.Context, _ SettleSplitCheckInput) (SettleSplitCheckOutput, error) {
	return SettleSplitCheckOutput{Action: "hold", HeldMover: "loop"}, nil
}

func (DefaultHandlers) HoldSplitCheckOperator(_ context.Context, _ SettleSplitCheckInput) (SettleSplitCheckOutput, error) {
	return SettleSplitCheckOutput{Action: "hold", HeldMover: "operator"}, nil
}

func (DefaultHandlers) CompleteSplitParentLanded(_ context.Context, _ SettleSplitCheckInput) (SettleSplitCheckOutput, error) {
	return SettleSplitCheckOutput{Action: "landed"}, nil
}

func (DefaultHandlers) RecordSplitClosingFinding(_ context.Context, _ SettleSplitCheckInput) (SettleSplitCheckOutput, error) {
	return SettleSplitCheckOutput{Action: "finding"}, nil
}

func (DefaultHandlers) HoldSplitCheckOwner(_ context.Context, _ SettleSplitCheckInput) (SettleSplitCheckOutput, error) {
	return SettleSplitCheckOutput{Action: "hold", HeldMover: "owner"}, nil
}

func (DefaultHandlers) HoldSplitCheckBlocked(_ context.Context, _ SettleSplitCheckInput) (SettleSplitCheckOutput, error) {
	return SettleSplitCheckOutput{Action: "hold", HeldMover: "operator"}, nil
}

func (DefaultHandlers) SplitExtendStillRunning(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return in.RunRunning, nil
}

func (DefaultHandlers) SplitExtendNoTerminalRecord(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return !in.RunRunning && in.NoTerminalRecord, nil
}

func (DefaultHandlers) SplitExtendRunFailed(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && (in.RunFailed || in.MissingOutput), nil
}

func (DefaultHandlers) SplitExtendRepeatRefusal(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && (in.InvalidExtension || in.OwnerDecision) && in.RepeatSameRefusal, nil
}

func (DefaultHandlers) SplitExtendFirstRefusal(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && (in.InvalidExtension || in.OwnerDecision) && !in.RepeatSameRefusal, nil
}

func (DefaultHandlers) SplitExtendApplied(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.InvalidExtension && !in.OwnerDecision, nil
}

func (DefaultHandlers) SplitDefectiveOwnerDecision(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.InvalidExtension && in.OwnerDecision, nil
}

func (DefaultHandlers) SplitDefectiveRepeatRefusal(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.OwnerDecision && (in.InvalidExtension || in.MissingReplaces) && in.RepeatSameRefusal, nil
}

func (DefaultHandlers) SplitDefectiveFirstRefusal(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.OwnerDecision && (in.InvalidExtension || in.MissingReplaces) && !in.RepeatSameRefusal, nil
}

func (DefaultHandlers) SplitDefectiveExtendApplied(_ context.Context, in SettleSplitExtendInput) (bool, error) {
	return !in.RunRunning && !in.NoTerminalRecord && !in.RunFailed && !in.MissingOutput && !in.OwnerDecision && !in.InvalidExtension && !in.MissingReplaces, nil
}

func (DefaultHandlers) KeepSplitExtendRunning(_ context.Context, _ SettleSplitExtendInput) (SettleSplitExtendOutput, error) {
	return SettleSplitExtendOutput{Action: "running"}, nil
}

func (DefaultHandlers) HoldSplitExtendLoopRetry(_ context.Context, _ SettleSplitExtendInput) (SettleSplitExtendOutput, error) {
	return SettleSplitExtendOutput{Action: "hold", HeldMover: "loop"}, nil
}

func (DefaultHandlers) HoldSplitExtendOperator(_ context.Context, _ SettleSplitExtendInput) (SettleSplitExtendOutput, error) {
	return SettleSplitExtendOutput{Action: "hold", HeldMover: "operator"}, nil
}

func (DefaultHandlers) RefuseSplitExtend(_ context.Context, _ SettleSplitExtendInput) (SettleSplitExtendOutput, error) {
	return SettleSplitExtendOutput{Action: "refuse"}, nil
}

func (DefaultHandlers) ApplySplitExtension(_ context.Context, _ SettleSplitExtendInput) (SettleSplitExtendOutput, error) {
	return SettleSplitExtendOutput{Action: "extend"}, nil
}

func (DefaultHandlers) HoldSplitExtendOwner(_ context.Context, _ SettleSplitExtendInput) (SettleSplitExtendOutput, error) {
	return SettleSplitExtendOutput{Action: "hold", HeldMover: "owner"}, nil
}
