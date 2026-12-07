package heavy

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/checkresult"
)

// DefaultHandlers implements Handlers with pure, stateless guard and effect
// evaluation matching heavy-proof.sm.
type DefaultHandlers struct{}

var _ Handlers = DefaultHandlers{}

// --- Trunk-proof guards & effects ---

func (DefaultHandlers) CanStartProof(_ context.Context, in BeginProofInput) (bool, error) {
	return !in.CleanupUnconfirmed &&
		!in.ReusedRed &&
		!in.LockBusy &&
		!in.ExclusiveActive &&
		!in.RestartPending &&
		in.CadenceDue &&
		!in.TipEqualsBase, nil
}

func (DefaultHandlers) HasUnconfirmedCleanup(_ context.Context, in BeginProofInput) (bool, error) {
	return in.CleanupUnconfirmed, nil
}

func (DefaultHandlers) ShouldReuseCompletedRed(_ context.Context, in BeginProofInput) (bool, error) {
	return !in.CleanupUnconfirmed && in.ReusedRed, nil
}

func (DefaultHandlers) ShouldDeferProofStart(_ context.Context, in BeginProofInput) (bool, error) {
	return !in.CleanupUnconfirmed &&
		!in.ReusedRed &&
		(in.LockBusy || in.ExclusiveActive || in.RestartPending || !in.CadenceDue || in.TipEqualsBase), nil
}

func (DefaultHandlers) StartProofAttempt(_ context.Context, _ BeginProofInput) (BeginProofOutput, error) {
	return BeginProofOutput{Proceed: true, Result: "running"}, nil
}

func (DefaultHandlers) RecordCleanupFault(_ context.Context, _ BeginProofInput) (BeginProofOutput, error) {
	return BeginProofOutput{Proceed: false, Result: "unknown"}, nil
}

func (DefaultHandlers) ReuseCompletedRed(_ context.Context, _ BeginProofInput) (BeginProofOutput, error) {
	return BeginProofOutput{Proceed: false, Result: "red"}, nil
}

func (DefaultHandlers) DeferProofStart(_ context.Context, _ BeginProofInput) (BeginProofOutput, error) {
	return BeginProofOutput{Proceed: false}, nil
}

func (DefaultHandlers) IsProofRunSuperseded(_ context.Context, in FinishProofInput) (bool, error) {
	return in.Superseded, nil
}

func (DefaultHandlers) IsProofRunFaulted(_ context.Context, in FinishProofInput) (bool, error) {
	return !in.Superseded && (in.RunnerFault || in.Cancelled), nil
}

func (DefaultHandlers) IsProofRunGreen(_ context.Context, in FinishProofInput) (bool, error) {
	return !in.Superseded && !in.RunnerFault && !in.Cancelled && (in.RunResult == "green" || in.RunResult == "passed"), nil
}

func (DefaultHandlers) IsProofRunRed(_ context.Context, in FinishProofInput) (bool, error) {
	return !in.Superseded && !in.RunnerFault && !in.Cancelled && in.RunResult == "red", nil
}

func (DefaultHandlers) IsProofRunUnknown(_ context.Context, in FinishProofInput) (bool, error) {
	return !in.Superseded && !in.RunnerFault && !in.Cancelled &&
		in.RunResult != "green" && in.RunResult != "passed" && in.RunResult != "red", nil
}

func (DefaultHandlers) CompleteProofGreen(_ context.Context, in FinishProofInput) (FinishProofOutput, error) {
	res := in.RunResult
	if res == "" {
		res = "green"
	}
	return FinishProofOutput{
		Result:                 res,
		ShouldClearReleaseMode: true,
		ShouldAdvanceGreen:     true,
	}, nil
}

func (DefaultHandlers) CompleteProofRed(_ context.Context, _ FinishProofInput) (FinishProofOutput, error) {
	return FinishProofOutput{Result: "red"}, nil
}

func (DefaultHandlers) CompleteProofSuperseded(_ context.Context, _ FinishProofInput) (FinishProofOutput, error) {
	return FinishProofOutput{Result: "superseded"}, nil
}

func (DefaultHandlers) CompleteProofFaulted(_ context.Context, _ FinishProofInput) (FinishProofOutput, error) {
	return FinishProofOutput{Result: "faulted"}, nil
}

func (DefaultHandlers) CompleteProofUnknown(_ context.Context, _ FinishProofInput) (FinishProofOutput, error) {
	return FinishProofOutput{Result: "unknown"}, nil
}

func (DefaultHandlers) IsStatusActiveRunning(_ context.Context, in ProjectStatusInput) (bool, error) {
	return in.ActiveRunning, nil
}

func (DefaultHandlers) IsStatusRunGreen(_ context.Context, in ProjectStatusInput) (bool, error) {
	return !in.ActiveRunning && (in.RunResult == "green" || in.RunResult == "passed"), nil
}

func (DefaultHandlers) IsStatusRunRed(_ context.Context, in ProjectStatusInput) (bool, error) {
	return !in.ActiveRunning && in.RunResult == "red", nil
}

func (DefaultHandlers) IsStatusRunUnknown(_ context.Context, in ProjectStatusInput) (bool, error) {
	return !in.ActiveRunning && in.RunResult != "" && in.RunResult != "unjudged" &&
		in.RunResult != "green" && in.RunResult != "passed" && in.RunResult != "red", nil
}

func (DefaultHandlers) IsStatusUnjudged(_ context.Context, in ProjectStatusInput) (bool, error) {
	return !in.ActiveRunning && (in.RunResult == "" || in.RunResult == "unjudged"), nil
}

func (DefaultHandlers) ProjectRunningStatus(_ context.Context, in ProjectStatusInput) (ProjectStatusOutput, error) {
	detail := in.RewriteDetail
	if detail == "" {
		tip := in.RunningTip
		if len(tip) > 12 {
			tip = tip[:12]
		}
		if tip != "" {
			detail = "proving " + tip
		}
	}
	return ProjectStatusOutput{Result: "running", Detail: detail}, nil
}

func (DefaultHandlers) ProjectRunStatus(_ context.Context, in ProjectStatusInput) (ProjectStatusOutput, error) {
	detail := in.RewriteDetail
	if in.RunDetail != "" {
		detail = in.RunDetail
	}
	return ProjectStatusOutput{Result: in.RunResult, Detail: detail}, nil
}

func (DefaultHandlers) ProjectUnjudgedStatus(_ context.Context, in ProjectStatusInput) (ProjectStatusOutput, error) {
	detail := in.RewriteDetail
	if in.RunDetail != "" {
		detail = in.RunDetail
	}
	return ProjectStatusOutput{Result: "unjudged", Detail: detail}, nil
}

// --- Per-check watermark guards & effects ---

func watermarkWithVerdictMetadata(in AdvanceWatermarkInput) CheckWatermark {
	next := in.Prior
	if in.Verdict.CheckID != "" {
		next.CheckID = in.Verdict.CheckID
	}
	if in.Verdict.Reads != nil {
		next.Reads = slices.Clone(in.Verdict.Reads)
	}
	if in.Verdict.Remember != nil {
		next.Remember = in.Verdict.Remember
	}
	return next
}

func canCarryForwardWatermark(in AdvanceWatermarkInput) bool {
	if in.Verdict.Outcome != "" {
		return false
	}
	if in.Prior.Status != "green" || in.Prior.GreenCommit == "" || in.Tip == "" || in.Tip == in.Prior.GreenCommit {
		return false
	}
	next := watermarkWithVerdictMetadata(in)
	if next.Remember != nil && !*next.Remember {
		return false
	}
	eff := in.Prior.EffectiveReads
	if len(eff) == 0 {
		eff = EffectiveCheckReads("green", next.Reads, nil)
	}
	if isWholeTreeReads(eff) {
		return false
	}
	if overlap, _ := ScopesOverlap(in.ChangedSincePrior, eff); overlap {
		return false
	}
	return true
}

func (DefaultHandlers) IsWatermarkPass(_ context.Context, in AdvanceWatermarkInput) (bool, error) {
	return in.Verdict.Outcome == checkresult.Pass, nil
}

func (DefaultHandlers) IsWatermarkFail(_ context.Context, in AdvanceWatermarkInput) (bool, error) {
	return in.Verdict.Outcome == checkresult.Fail, nil
}

func (DefaultHandlers) IsWatermarkUnknown(_ context.Context, in AdvanceWatermarkInput) (bool, error) {
	return in.Verdict.Outcome != "" && in.Verdict.Outcome != checkresult.Pass && in.Verdict.Outcome != checkresult.Fail, nil
}

func (DefaultHandlers) CanCarryForwardWatermark(_ context.Context, in AdvanceWatermarkInput) (bool, error) {
	return canCarryForwardWatermark(in), nil
}

func (DefaultHandlers) IsWatermarkCarrySkipped(_ context.Context, in AdvanceWatermarkInput) (bool, error) {
	return in.Verdict.Outcome == "" && !canCarryForwardWatermark(in), nil
}

func (DefaultHandlers) IsWatermarkUnknownOrCarryNoop(_ context.Context, in AdvanceWatermarkInput) (bool, error) {
	return in.Verdict.Outcome == "" || (in.Verdict.Outcome != checkresult.Pass && in.Verdict.Outcome != checkresult.Fail), nil
}

func (DefaultHandlers) ApplyWatermarkPass(_ context.Context, in AdvanceWatermarkInput) (AdvanceWatermarkOutput, error) {
	next := watermarkWithVerdictMetadata(in)
	now := time.Unix(0, in.NowUnixNano).UTC()
	next.Status = "green"
	next.GreenCommit = in.Tip
	next.GreenTreeSHA = in.TipTree
	next.ProvedAt = now
	next.LastJudgedCommit = in.Tip
	next.CarriedFrom = ""
	next.RedSinceCommit = ""
	next.RedSinceAt = time.Time{}
	next.FailingUnits = nil
	next.FixerItem = ""
	next.ObservedReads = nil
	next.EffectiveReads = EffectiveCheckReads("green", next.Reads, nil)
	return AdvanceWatermarkOutput{Next: next}, nil
}

func (DefaultHandlers) ApplyWatermarkFail(_ context.Context, in AdvanceWatermarkInput) (AdvanceWatermarkOutput, error) {
	next := watermarkWithVerdictMetadata(in)
	now := time.Unix(0, in.NowUnixNano).UTC()
	next.Status = "red"
	next.LastJudgedCommit = in.Tip
	if in.Prior.Status != "red" || in.Prior.RedSinceCommit == "" {
		next.RedSinceCommit = in.Tip
		next.RedSinceAt = now
	}
	next.ObservedReads = slices.Clone(in.Verdict.ObservedReads)
	next.EffectiveReads = EffectiveCheckReads("red", next.Reads, next.ObservedReads)
	next.FailingUnits = slices.Clone(in.Verdict.FailingUnits)
	if in.Verdict.FixerItem != "" {
		next.FixerItem = in.Verdict.FixerItem
	}
	return AdvanceWatermarkOutput{Next: next}, nil
}

func (DefaultHandlers) CarryForwardWatermark(_ context.Context, in AdvanceWatermarkInput) (AdvanceWatermarkOutput, error) {
	next := watermarkWithVerdictMetadata(in)
	eff := in.Prior.EffectiveReads
	if len(eff) == 0 {
		eff = EffectiveCheckReads("green", next.Reads, nil)
	}
	next.GreenCommit = in.Tip
	next.GreenTreeSHA = in.TipTree
	next.CarriedFrom = in.Prior.GreenCommit
	next.LastJudgedCommit = in.Tip
	next.EffectiveReads = slices.Clone(eff)
	return AdvanceWatermarkOutput{Next: next}, nil
}

func (DefaultHandlers) KeepPriorWatermark(_ context.Context, in AdvanceWatermarkInput) (AdvanceWatermarkOutput, error) {
	return AdvanceWatermarkOutput{Next: in.Prior}, nil
}

func (DefaultHandlers) ApplyWatermarkUnknown(_ context.Context, in AdvanceWatermarkInput) (AdvanceWatermarkOutput, error) {
	next := watermarkWithVerdictMetadata(in)
	next.Status = "unknown"
	next.LastJudgedCommit = in.Tip
	next.ObservedReads = nil
	next.EffectiveReads = EffectiveCheckReads("unknown", next.Reads, nil)
	return AdvanceWatermarkOutput{Next: next}, nil
}

func (h DefaultHandlers) KeepOrMarkWatermarkUnknown(ctx context.Context, in AdvanceWatermarkInput) (AdvanceWatermarkOutput, error) {
	if in.Verdict.Outcome == "" {
		return h.KeepPriorWatermark(ctx, in)
	}
	return h.ApplyWatermarkUnknown(ctx, in)
}

// --- Green-ref guards & effects ---

func (DefaultHandlers) IsGreenCommitEmpty(_ context.Context, in EvaluateGreenRefInput) (bool, error) {
	return in.GreenCommit == "", nil
}

func (DefaultHandlers) IsGreenAtTip(_ context.Context, in EvaluateGreenRefInput) (bool, error) {
	return in.GreenCommit != "" && in.IsAncestor && in.GreenCommit == in.TipCommit, nil
}

func (DefaultHandlers) IsGreenBehindTip(_ context.Context, in EvaluateGreenRefInput) (bool, error) {
	return in.GreenCommit != "" && in.IsAncestor && in.GreenCommit != in.TipCommit, nil
}

func (DefaultHandlers) IsGreenRewritten(_ context.Context, in EvaluateGreenRefInput) (bool, error) {
	return in.GreenCommit != "" && !in.IsAncestor, nil
}

func (DefaultHandlers) MarkGreenAbsent(_ context.Context, _ EvaluateGreenRefInput) (EvaluateGreenRefOutput, error) {
	return EvaluateGreenRefOutput{AtGreen: false}, nil
}

func (DefaultHandlers) MarkGreenAtTip(_ context.Context, _ EvaluateGreenRefInput) (EvaluateGreenRefOutput, error) {
	return EvaluateGreenRefOutput{AtGreen: true}, nil
}

func (DefaultHandlers) MarkGreenBehind(_ context.Context, _ EvaluateGreenRefInput) (EvaluateGreenRefOutput, error) {
	return EvaluateGreenRefOutput{AtGreen: false}, nil
}

func (DefaultHandlers) MarkGreenRewritten(_ context.Context, _ EvaluateGreenRefInput) (EvaluateGreenRefOutput, error) {
	return EvaluateGreenRefOutput{
		AtGreen: false,
		Detail:  "green pointer is not an ancestor of trunk; trunk rewritten",
	}, nil
}

func canAdvanceGreen(in AdvanceGreenRefInput) bool {
	if in.CandidateGreen == "" || in.CandidateGreen == in.OldGreen {
		return false
	}
	if in.OldGreen != "" && !in.IsAncestorOfOld {
		return false
	}
	return true
}

func (DefaultHandlers) CanAdvanceGreenToTip(_ context.Context, in AdvanceGreenRefInput) (bool, error) {
	return canAdvanceGreen(in) && in.CandidateGreen == in.TipCommit, nil
}

func (DefaultHandlers) CanAdvanceGreenBehindTip(_ context.Context, in AdvanceGreenRefInput) (bool, error) {
	return canAdvanceGreen(in) && in.CandidateGreen != in.TipCommit, nil
}

func (DefaultHandlers) CannotAdvanceGreenRef(_ context.Context, in AdvanceGreenRefInput) (bool, error) {
	return !canAdvanceGreen(in), nil
}

func (DefaultHandlers) AdvanceGreenRef(_ context.Context, in AdvanceGreenRefInput) (AdvanceGreenRefOutput, error) {
	casOld := in.OldGreen
	if casOld == "" {
		casOld = strings.Repeat("0", len(in.CandidateGreen))
	}
	return AdvanceGreenRefOutput{
		ShouldAdvance: true,
		TargetCommit:  in.CandidateGreen,
		CASOld:        casOld,
	}, nil
}

func (DefaultHandlers) SkipGreenRefAdvance(_ context.Context, _ AdvanceGreenRefInput) (AdvanceGreenRefOutput, error) {
	return AdvanceGreenRefOutput{ShouldAdvance: false}, nil
}

// --- Release-mode guards & effects ---

func (DefaultHandlers) WantReleaseModeEnabled(_ context.Context, in SetReleaseModeInput) (bool, error) {
	return in.Enabled, nil
}

func (DefaultHandlers) WantReleaseModeDisabled(_ context.Context, in SetReleaseModeInput) (bool, error) {
	return !in.Enabled, nil
}

func (DefaultHandlers) EnableReleaseMode(_ context.Context, _ SetReleaseModeInput) (SetReleaseModeOutput, error) {
	return SetReleaseModeOutput{Enabled: true, Changed: true}, nil
}

func (DefaultHandlers) KeepReleaseModeDisabled(_ context.Context, _ SetReleaseModeInput) (SetReleaseModeOutput, error) {
	return SetReleaseModeOutput{Enabled: false, Changed: false}, nil
}

func (DefaultHandlers) DisableReleaseMode(_ context.Context, _ SetReleaseModeInput) (SetReleaseModeOutput, error) {
	return SetReleaseModeOutput{Enabled: false, Changed: true}, nil
}

func (DefaultHandlers) KeepReleaseModeEnabled(_ context.Context, _ SetReleaseModeInput) (SetReleaseModeOutput, error) {
	return SetReleaseModeOutput{Enabled: true, Changed: false}, nil
}

func (DefaultHandlers) IsHeavyGreenForReleaseClear(_ context.Context, in ClearReleaseModeOnGreenInput) (bool, error) {
	return in.RunResult == "green" || in.RunResult == "passed", nil
}

func (DefaultHandlers) IsHeavyNotGreenForReleaseClear(_ context.Context, in ClearReleaseModeOnGreenInput) (bool, error) {
	return in.RunResult != "green" && in.RunResult != "passed", nil
}

func (DefaultHandlers) ClearReleaseModeOnGreen(_ context.Context, _ ClearReleaseModeOnGreenInput) (ClearReleaseModeOnGreenOutput, error) {
	return ClearReleaseModeOnGreenOutput{ShouldClear: true}, nil
}

func (DefaultHandlers) RetainReleaseModeOnNonGreen(_ context.Context, _ ClearReleaseModeOnGreenInput) (ClearReleaseModeOnGreenOutput, error) {
	return ClearReleaseModeOnGreenOutput{ShouldClear: false}, nil
}

func (DefaultHandlers) ReleaseModeAlreadyInactive(_ context.Context, _ ClearReleaseModeOnGreenInput) (ClearReleaseModeOnGreenOutput, error) {
	return ClearReleaseModeOnGreenOutput{ShouldClear: false}, nil
}

func (DefaultHandlers) IsNonStabilizationItem(_ context.Context, in EvaluateReleaseGateInput) (bool, error) {
	return !in.IsStabilizationItem, nil
}

func (DefaultHandlers) IsStabilizationItemAllowed(_ context.Context, in EvaluateReleaseGateInput) (bool, error) {
	return in.IsStabilizationItem, nil
}

func (DefaultHandlers) HoldOrdinaryLandingInReleaseMode(_ context.Context, _ EvaluateReleaseGateInput) (EvaluateReleaseGateOutput, error) {
	return EvaluateReleaseGateOutput{HoldLanding: true, DecoupleHeavyFailures: false}, nil
}

func (DefaultHandlers) AllowStabilizationLandingInReleaseMode(_ context.Context, _ EvaluateReleaseGateInput) (EvaluateReleaseGateOutput, error) {
	return EvaluateReleaseGateOutput{HoldLanding: false, DecoupleHeavyFailures: false}, nil
}

func (DefaultHandlers) AllowNormalLandingOutsideReleaseMode(_ context.Context, in EvaluateReleaseGateInput) (EvaluateReleaseGateOutput, error) {
	return EvaluateReleaseGateOutput{HoldLanding: false, DecoupleHeavyFailures: in.DecoupleTrunkPolicy}, nil
}

func (DefaultHandlers) RetireLifecycle(_ context.Context, _ RetireLifecycleInput) (RetireLifecycleOutput, error) {
	return RetireLifecycleOutput{Retired: true}, nil
}

// --- Convenience state mappers & Step wrappers ---

// WatermarkStateForStatus maps a CheckWatermark.Status string to its statemap State.
func WatermarkStateForStatus(status string) State {
	switch status {
	case "green":
		return StateWmGreen
	case "red":
		return StateWmRed
	default:
		return StateWmUnknown
	}
}

// ReleaseModeStateForEnabled maps a boolean release-mode flag to its statemap State.
func ReleaseModeStateForEnabled(enabled bool) State {
	if enabled {
		return StateReleaseActive
	}
	return StateReleaseInactive
}

// GreenRefStateForCommit maps current green-ref status to its statemap State.
func GreenRefStateForCommit(greenCommit, tipCommit string, isAncestor bool) State {
	if greenCommit == "" {
		return StateGreenRefAbsent
	}
	if !isAncestor {
		return StateGreenRefRewritten
	}
	if greenCommit == tipCommit {
		return StateGreenRefAtTip
	}
	return StateGreenRefBehind
}
