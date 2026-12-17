package watch

import (
	"context"
	"strings"
)

// episodeHandlers implements the statemap-generated Handlers interface for
// watch-episode.sm.
type episodeHandlers struct{}

var _ Handlers = episodeHandlers{}

// episodeStateFor maps stored alert_episodes (state, settlement_state) and
// item-linked quiet-hold status onto the declared statemap State.
func episodeStateFor(state, settlementState string, quietActive bool) State {
	switch state {
	case "":
		return StateUnopened
	case "open":
		if quietActive {
			return StateHolding
		}
		return StateFiring
	case "acknowledged":
		return StateAcknowledged
	case "silenced":
		return StateSilenced
	case "resolved":
		if settlementState == "settled" {
			return StateSettled
		}
		return StateResolved
	default:
		return StateUnopened
	}
}

func (episodeHandlers) HasActiveSilence(_ context.Context, in FireInput) (bool, error) {
	return in.HasActiveSilence, nil
}

func (episodeHandlers) NoActiveSilence(_ context.Context, in FireInput) (bool, error) {
	return !in.HasActiveSilence, nil
}

func (episodeHandlers) IsQuietHoldActive(_ context.Context, in HoldInput) (bool, error) {
	return in.QuietActive, nil
}

func (episodeHandlers) ShouldWakeHeldEpisode(_ context.Context, in WakeInput) (bool, error) {
	return in.ShouldEmitWake || in.WakeCause != "", nil
}

func (episodeHandlers) CanAcknowledgeEpisode(_ context.Context, in AcknowledgeInput) (bool, error) {
	return in.By != "", nil
}

func (episodeHandlers) SilenceKeepsResolved(_ context.Context, in SilenceInput) (bool, error) {
	return in.KeepResolved, nil
}

func (episodeHandlers) CanInvestigateEpisode(_ context.Context, in InvestigateInput) (bool, error) {
	if in.SettlementState == "settled" {
		return false, nil
	}
	cause := strings.TrimSpace(in.Cause)
	return strings.TrimSpace(in.By) != "" &&
		cause != "" &&
		!strings.EqualFold(cause, "unknown") &&
		strings.TrimSpace(in.Evidence) != "", nil
}

func (episodeHandlers) CanSettleEpisode(_ context.Context, in SettleInput) (bool, error) {
	if in.SettlementState == "settled" {
		return false, nil
	}
	if strings.TrimSpace(in.By) == "" {
		return false, nil
	}
	if in.Outcome != "fix-rule" && in.Outcome != "fix-fault" && in.Outcome != OutcomeExternalFix && in.Outcome != OutcomeNoChange {
		return false, nil
	}
	if in.InlineInvestigate {
		return true, nil
	}
	return in.SettlementState == "investigated", nil
}

func (h episodeHandlers) CanAutoOrManualSettleResolved(ctx context.Context, in SettleInput) (bool, error) {
	if in.AutoSettle {
		return in.SettlementState == "investigated" &&
			(in.ItemState == "landed" || in.ItemState == "resolved-elsewhere"), nil
	}
	return h.CanSettleEpisode(ctx, in)
}

func (episodeHandlers) IsEpisodeSettled(_ context.Context, in ResolveInput) (bool, error) {
	return in.SettlementState == "settled", nil
}

func (episodeHandlers) IsEpisodeUnsettled(_ context.Context, in ResolveInput) (bool, error) {
	return in.SettlementState != "settled", nil
}

func (episodeHandlers) CanReopenFiringEpisode(_ context.Context, in ReopenInput) (bool, error) {
	return in.Cause != "" && (in.SettlementState == "settled" || strings.HasPrefix(in.Cause, "linked-item-") || strings.HasPrefix(in.Cause, "recurred-after-item-")), nil
}

func (episodeHandlers) HasReopenCause(_ context.Context, in ReopenInput) (bool, error) {
	return in.Cause != "", nil
}

func (episodeHandlers) ReuseResolvedUnderSilence(_ context.Context, in ReopenInput) (bool, error) {
	return in.HasActiveSilence, nil
}

func (episodeHandlers) ReuseResolvedToFiring(_ context.Context, in ReopenInput) (bool, error) {
	return !in.HasActiveSilence, nil
}

func (episodeHandlers) IsReminderDue(_ context.Context, in RemindInput) (bool, error) {
	if in.SettlementState == "settled" {
		return false, nil
	}
	if in.EscalatedTo == "owner" || (in.EscalationRung == 1 && in.EscalatedTo == "") || in.ActiveTriageRunID != "" {
		return false, nil
	}
	if in.QuietActive || in.RemindedRecently {
		return false, nil
	}
	return in.RemindAfterMS > 0 && in.ElapsedMS >= in.RemindAfterMS, nil
}

func (episodeHandlers) OpenSilencedEpisode(_ context.Context, _ FireInput) (FireOutput, error) {
	return FireOutput{
		EpisodeState:    "silenced",
		SettlementState: "settled",
	}, nil
}

func (episodeHandlers) OpenFiringEpisode(_ context.Context, _ FireInput) (FireOutput, error) {
	return FireOutput{
		EpisodeState:    "open",
		SettlementState: "uninvestigated",
	}, nil
}

func (episodeHandlers) HoldBehindFixItem(_ context.Context, in HoldInput) (HoldOutput, error) {
	reason := in.QuietReason
	if reason == "" {
		reason = QuietReasonActiveFixItem
	}
	return HoldOutput{
		QuietActive: true,
		QuietReason: reason,
	}, nil
}

func (episodeHandlers) WakeHeldEpisode(_ context.Context, in WakeInput) (WakeOutput, error) {
	return WakeOutput{
		EmitWake:       in.ShouldEmitWake,
		WakeCause:      in.WakeCause,
		ClearQuietWake: !in.ShouldEmitWake && in.WakeCause == "",
	}, nil
}

func (episodeHandlers) AcknowledgeEpisode(_ context.Context, in AcknowledgeInput) (AcknowledgeOutput, error) {
	nextSettlement := in.SettlementState
	if in.HasSettlementCols && (nextSettlement == "" || nextSettlement == "uninvestigated") {
		nextSettlement = "investigating"
	}
	return AcknowledgeOutput{
		EpisodeState:        "acknowledged",
		NextSettlementState: nextSettlement,
	}, nil
}

func (episodeHandlers) SilenceActiveEpisode(_ context.Context, _ SilenceInput) (SilenceOutput, error) {
	return SilenceOutput{
		EpisodeState:    "silenced",
		SettlementState: "settled",
		Outcome:         "silence",
	}, nil
}

func (episodeHandlers) SilenceResolvedEpisode(_ context.Context, _ SilenceInput) (SilenceOutput, error) {
	return SilenceOutput{
		EpisodeState:    "resolved",
		SettlementState: "settled",
		Outcome:         "silence",
	}, nil
}

func (episodeHandlers) RecordInvestigation(_ context.Context, _ InvestigateInput) (InvestigateOutput, error) {
	return InvestigateOutput{SettlementState: "investigated"}, nil
}

func (episodeHandlers) SettleEpisode(_ context.Context, in SettleInput) (SettleOutput, error) {
	return SettleOutput{
		SettlementState: "settled",
		Outcome:         in.Outcome,
		ClearUnsettled:  true,
	}, nil
}

func (episodeHandlers) SettleResolvedEpisode(_ context.Context, in SettleInput) (SettleOutput, error) {
	outcome := in.Outcome
	if in.AutoSettle && outcome == "" {
		outcome = "fix-fault"
	}
	return SettleOutput{
		SettlementState: "settled",
		Outcome:         outcome,
		ClearUnsettled:  true,
	}, nil
}

func (episodeHandlers) ResolveSettledEpisode(_ context.Context, _ ResolveInput) (ResolveOutput, error) {
	return ResolveOutput{EpisodeState: "resolved"}, nil
}

func (episodeHandlers) ResolveUnsettledEpisode(_ context.Context, _ ResolveInput) (ResolveOutput, error) {
	return ResolveOutput{EpisodeState: "resolved"}, nil
}

func (episodeHandlers) ReopenEpisode(_ context.Context, _ ReopenInput) (ReopenOutput, error) {
	return ReopenOutput{
		EpisodeState:    "open",
		ClearSilence:    true,
		ClearAck:        true,
		ResetSettlement: true,
	}, nil
}

func (episodeHandlers) ReopenSilencedEpisode(_ context.Context, _ ReopenInput) (ReopenOutput, error) {
	return ReopenOutput{
		EpisodeState:    "open",
		ClearSilence:    true,
		ClearAck:        true,
		ResetSettlement: true,
	}, nil
}

func (episodeHandlers) ReuseResolvedEpisodeUnderSilence(_ context.Context, _ ReopenInput) (ReopenOutput, error) {
	return ReopenOutput{
		EpisodeState: "silenced",
		ClearAck:     true,
	}, nil
}

func (episodeHandlers) ReuseResolvedEpisode(_ context.Context, in ReopenInput) (ReopenOutput, error) {
	return ReopenOutput{
		EpisodeState:    "open",
		ClearSilence:    true,
		ClearAck:        true,
		ResetSettlement: in.SettlementState == "investigating",
	}, nil
}

func (episodeHandlers) MarkEpisodeReminded(_ context.Context, _ RemindInput) (RemindOutput, error) {
	return RemindOutput{Due: true}, nil
}
