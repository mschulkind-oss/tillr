package alertrouting

import (
	"context"
	"errors"
	"testing"
)

type stubHandlers struct {
	escalateRepeatCalls int
	recordFailureCalls  int
}

func (s *stubHandlers) HasRunnableTriageSeat(_ context.Context, _ ClaimInput) (bool, error) {
	return true, nil
}

func (s *stubHandlers) ClaimAndStageTriage(_ context.Context, _ ClaimInput) (ClaimOutput, error) {
	return ClaimOutput{Slot: "triage-1"}, nil
}

func (s *stubHandlers) EpisodeSettledRepeatFlood(_ context.Context, in FinishInput) (bool, error) {
	return in.Found && in.ActiveTriageRunID == "" && in.TriageState == "settled" &&
		in.TriageOutcome == "linked" && in.TrackingItemID != "" &&
		in.ReopenCountForItem >= 3 && in.ItemOpen && !in.Silenced, nil
}

func (s *stubHandlers) EpisodeAlreadySettled(_ context.Context, in FinishInput) (bool, error) {
	return in.Found && in.ActiveTriageRunID == "" && in.TriageState == "settled", nil
}

func (s *stubHandlers) EpisodeAlreadyEscalated(_ context.Context, in FinishInput) (bool, error) {
	return in.Found && in.ActiveTriageRunID == "" && in.TriageState == "escalated", nil
}

func (s *stubHandlers) RunFailedOrUnrecorded(_ context.Context, in FinishInput) (bool, error) {
	unrecorded := !in.Found || in.ActiveTriageRunID != "" || (in.TriageState != "settled" && in.TriageState != "escalated")
	return in.HasRunErr || in.NonZeroExit || in.TimedOut || unrecorded, nil
}

func (s *stubHandlers) EscalateRepeatFlood(_ context.Context, _ FinishInput) (FinishOutput, error) {
	s.escalateRepeatCalls++
	return FinishOutput{Action: "repeat-flood"}, nil
}

func (s *stubHandlers) RecordTriageFailureAndDefect(_ context.Context, _ FinishInput) (FinishOutput, error) {
	s.recordFailureCalls++
	return FinishOutput{DefectItemID: "defect-1", Action: "triage-failed"}, nil
}

func TestAlertTriageTerminalMonotonicity(t *testing.T) {
	ctx := context.Background()
	h := &stubHandlers{}

	if !StateSettled.IsTerminal() || !StateEscalated.IsTerminal() {
		t.Fatal("settled and escalated must be terminal states")
	}
	if StateEligible.IsTerminal() || StateClaimed.IsTerminal() {
		t.Fatal("eligible and claimed must not be terminal states")
	}

	// Terminal states forbid any outgoing transition.
	for _, st := range []State{StateSettled, StateEscalated} {
		_, err := Step(ctx, st, EventFinish, FinishInput{HasRunErr: true, NonZeroExit: true, TimedOut: true}, h)
		if !errors.Is(err, ErrUndeclaredTransition) {
			t.Fatalf("Step(%s, finish) err = %v, want ErrUndeclaredTransition", st, err)
		}
	}

	// Already-settled episode with teardown error/timeout stays settled without recording failure.
	res, err := Step(ctx, StateClaimed, EventFinish, FinishInput{
		AlertID:     "alert-1",
		RunID:       "run-1",
		Found:       true,
		TriageState: "settled",
		HasRunErr:   true,
		NonZeroExit: true,
		TimedOut:    true,
	}, h)
	if err != nil {
		t.Fatalf("Step(claimed, finish) for settled episode failed: %v", err)
	}
	if res.To != StateSettled {
		t.Fatalf("got next state %s, want %s", res.To, StateSettled)
	}
	if h.recordFailureCalls != 0 {
		t.Fatalf("RecordTriageFailureAndDefect called %d times for already-settled episode, want 0", h.recordFailureCalls)
	}

	// Repeat-flood backstop fires for settled linked alert with >= 3 reopens.
	res, err = Step(ctx, StateClaimed, EventFinish, FinishInput{
		AlertID:            "alert-2",
		RunID:              "run-2",
		Found:              true,
		TriageState:        "settled",
		TriageOutcome:      "linked",
		TrackingItemID:     "item-1",
		ReopenCountForItem: 3,
		ItemOpen:           true,
		Silenced:           false,
	}, h)
	if err != nil {
		t.Fatalf("Step(claimed, finish) for repeat-flood failed: %v", err)
	}
	if res.To != StateEscalated || h.escalateRepeatCalls != 1 {
		t.Fatalf("got to=%s repeatCalls=%d, want escalated/1", res.To, h.escalateRepeatCalls)
	}

	// Unrecorded/failed run escalates via RecordTriageFailureAndDefect.
	res, err = Step(ctx, StateClaimed, EventFinish, FinishInput{
		AlertID:           "alert-3",
		RunID:             "run-3",
		Found:             true,
		ActiveTriageRunID: "run-3",
		TriageState:       "pending",
		NonZeroExit:       true,
	}, h)
	if err != nil {
		t.Fatalf("Step(claimed, finish) for failed run failed: %v", err)
	}
	if res.To != StateEscalated || h.recordFailureCalls != 1 {
		t.Fatalf("got to=%s failureCalls=%d, want escalated/1", res.To, h.recordFailureCalls)
	}
}

func TestAlertTriageHeldStatesAndLocks(t *testing.T) {
	if locks := StateClaimed.HeldLocks(); len(locks) != 1 || locks[0] != "triage_claim" {
		t.Fatalf("StateClaimed.HeldLocks() = %v, want [triage_claim]", locks)
	}
	if StateClaimed.IsHeld() {
		t.Fatalf("StateClaimed.IsHeld() = true, want false")
	}
	if !StateEscalated.IsHeld() {
		t.Fatalf("StateEscalated.IsHeld() = false, want true")
	}
	for _, st := range []State{StateEligible, StateSettled} {
		if st.IsHeld() {
			t.Fatalf("state %q IsHeld() = true, want false", st)
		}
		if locks := st.HeldLocks(); locks != nil {
			t.Fatalf("state %q HeldLocks() = %v, want nil", st, locks)
		}
	}
}
