package holdlifecycle

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestTerminalAndStateValidity(t *testing.T) {
	t.Parallel()
	if !StateCleared.IsTerminal() || !StateStaleBaseRestage.IsTerminal() {
		t.Fatal("cleared and stale_base_restage must be terminal")
	}
	for _, st := range AllStates {
		if !st.Valid() {
			t.Fatalf("state %q reported invalid", st)
		}
		if st != StateCleared && st != StateStaleBaseRestage && st != StateRecoveryExhausted && st.IsTerminal() {
			t.Fatalf("state %q must not be terminal", st)
		}
	}

	ctx := context.Background()
	h := DefaultHandlers{}
	for _, ev := range []Event{
		EventRaiseFault,
		EventSettleStaleBase,
		EventAuthorizeRetry,
		EventAuthorizeRegate,
		EventEvaluatePlan,
		EventDispatchRetry,
		EventClearFault,
		EventExplainStatus,
	} {
		if !ev.Valid() {
			t.Fatalf("event %q reported invalid", ev)
		}
		_, err := Step(ctx, StateCleared, ev, ClearFaultInput{ItemID: "item-1"}, h)
		if !errors.Is(err, ErrUndeclaredTransition) {
			t.Fatalf("Step(StateCleared, %s) err = %v, want ErrUndeclaredTransition", ev, err)
		}
	}
}

func TestRaiseFaultAdapterStatemap(t *testing.T) {
	t.Parallel()
	res, err := Step(context.Background(), StateUnheld, EventRaiseFault, RaiseFaultInput{
		ItemID:      "item-adapter",
		FaultReason: ReasonAdapterRefused,
		FaultRunID:  "run-adapter",
	}, DefaultHandlers{})
	if err != nil {
		t.Fatalf("raise adapter refusal: %v", err)
	}
	if res.To != StateTriageFaultHeld {
		t.Fatalf("adapter refusal state = %s, want %s", res.To, StateTriageFaultHeld)
	}
}

func TestSettleStaleBaseStatemap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tests := []struct {
		name  string
		in    SettleStaleBaseInput
		state State
	}{
		{
			name:  "clean restage",
			in:    SettleStaleBaseInput{ItemID: "item-a", RunID: "run-a", LaneClean: true, RestartSafe: true},
			state: StateStaleBaseRestage,
		},
		{
			name:  "advanced restage",
			in:    SettleStaleBaseInput{ItemID: "item-a", RunID: "run-a", RestageAdvanced: true, RestartSafe: true},
			state: StateStaleBaseRestage,
		},
		{
			name:  "preserved dirty work",
			in:    SettleStaleBaseInput{ItemID: "item-a", RunID: "run-a", WorkPreserved: true},
			state: StateStaleBaseFaultHeld,
		},
		{
			name:  "preserved in-progress work",
			in:    SettleStaleBaseInput{ItemID: "item-a", RunID: "run-a", WorkPreserved: true},
			state: StateStaleBaseFaultHeld,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := Step(ctx, StateUnheld, EventSettleStaleBase, tt.in, DefaultHandlers{})
			if err != nil {
				t.Fatalf("settle stale base: %v", err)
			}
			if res.To != tt.state {
				t.Fatalf("state = %s, want %s", res.To, tt.state)
			}
		})
	}

	for _, in := range []SettleStaleBaseInput{
		{ItemID: "item-a", RunID: "run-a", LaneClean: true, WorkPreserved: true, RestartSafe: true},
		{ItemID: "item-a", RunID: "run-a", RestageAdvanced: true, WorkPreserved: true, RestartSafe: true},
	} {
		if _, err := Step(ctx, StateUnheld, EventSettleStaleBase, in, DefaultHandlers{}); !errors.Is(err, ErrUndeclaredTransition) {
			t.Fatalf("contradictory stale facts %+v err = %v, want ErrUndeclaredTransition", in, err)
		}
	}
}

func TestClassifyFaultState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		reason string
		want   State
	}{
		{"", StateUnheld},
		{ReasonResumeFailed, StateTransientFaultHeld},
		{ReasonSettleFailed, StateTransientFaultHeld},
		{ReasonInfrastructureRepeat, StateTransientFaultHeld},
		{ReasonGateHarnessError, StateCandidateFaultHeld},
		{ReasonGateStalled, StateCandidateFaultHeld},
		{ReasonInstalledGateFault, StateCandidateFaultHeld},
		{ReasonCandidateMismatch, StateCandidateFaultHeld},
		{ReasonLandHarnessError, StateCandidateFaultHeld},
		{ReasonLandRecordMissing, StateCandidateFaultHeld},
		{ReasonVerifyTriage, StateTriageFaultHeld},
		{ReasonAdapterRefused, StateTriageFaultHeld},
		{ReasonStageFailed, StateTriageFaultHeld},
		{ReasonRunReleaseFailed, StateTriageFaultHeld},
		{ReasonStaleBase, StateStaleBaseFaultHeld},
		{ReasonRetryJudged, StateRetryRefused},
		{ReasonRetryUnjudged, StateRetryRefused},
		{"preserve-failed", StateNonRetryableFaultHeld},
		{"decision-collision", StateNonRetryableFaultHeld},
	}
	for _, tc := range cases {
		if got := ClassifyFaultState(tc.reason); got != tc.want {
			t.Errorf("ClassifyFaultState(%q) = %s, want %s", tc.reason, got, tc.want)
		}
	}
}

func TestAuthorizeRetryTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}

	// Transient fault matching run clears fault and transitions to retry_authorized.
	res, err := Step(ctx, StateTransientFaultHeld, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-1",
		FaultReason: ReasonSettleFailed,
		FaultRunID:  "run-1",
		HasRunRow:   true,
	}, h)
	if err != nil {
		t.Fatalf("transient matching run: %v", err)
	}
	if res.To != StateRetryAuthorized {
		t.Fatalf("To = %s, want %s", res.To, StateRetryAuthorized)
	}
	if out := res.Output.(AuthorizeRetryOutput); !out.ClearFault {
		t.Fatal("expected ClearFault = true")
	}

	// Transient fault for a different run is refused.
	if _, err := Step(ctx, StateTransientFaultHeld, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-2",
		FaultReason: ReasonSettleFailed,
		FaultRunID:  "run-1",
		HasRunRow:   true,
	}, h); !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("transient mismatched run err = %v, want ErrUndeclaredTransition", err)
	}

	// verify-triage clears only on matching RunID.
	res, err = Step(ctx, StateTriageFaultHeld, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-1",
		FaultReason: ReasonVerifyTriage,
		FaultRunID:  "run-1",
		HasRunRow:   true,
	}, h)
	if err != nil || res.To != StateRetryAuthorized || !res.Output.(AuthorizeRetryOutput).ClearFault {
		t.Fatalf("verify-triage matching run: res=%+v err=%v", res, err)
	}
	if _, err := Step(ctx, StateTriageFaultHeld, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-2",
		FaultReason: ReasonVerifyTriage,
		FaultRunID:  "run-1",
		HasRunRow:   true,
	}, h); !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("verify-triage mismatched run err = %v, want ErrUndeclaredTransition", err)
	}

	// run-release-failed requires RunReleased == true.
	if _, err := Step(ctx, StateTriageFaultHeld, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-1",
		FaultReason: ReasonRunReleaseFailed,
		FaultRunID:  "run-1",
		RunReleased: false,
	}, h); !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("unreleased run-release-failed err = %v, want ErrUndeclaredTransition", err)
	}
	res, err = Step(ctx, StateTriageFaultHeld, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-1",
		FaultReason: ReasonRunReleaseFailed,
		FaultRunID:  "run-1",
		RunReleased: true,
	}, h)
	if err != nil || !res.Output.(AuthorizeRetryOutput).ReleaseLane {
		t.Fatalf("released run-release-failed: res=%+v err=%v", res, err)
	}

	// Candidate fault stays candidate_fault_held (cleared on supersession, not at authorize).
	res, err = Step(ctx, StateCandidateFaultHeld, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-1",
		FaultReason: ReasonGateStalled,
		HasRunRow:   true,
	}, h)
	if err != nil || res.To != StateCandidateFaultHeld {
		t.Fatalf("candidate fault authorize: res=%+v err=%v", res, err)
	}

	// Non-retryable fault refuses authorize_retry.
	if _, err := Step(ctx, StateNonRetryableFaultHeld, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-1",
		FaultReason: "preserve-failed",
		HasRunRow:   true,
	}, h); !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("non-retryable authorize_retry err = %v, want ErrUndeclaredTransition", err)
	}
}

func TestAuthorizeRegateTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}

	// Unheld regate succeeds without clearing a fault.
	res, err := Step(ctx, StateUnheld, EventAuthorizeRegate, AuthorizeRegateInput{
		ItemID: "item-1", RunID: "run-1",
	}, h)
	if err != nil || res.To != StateCleared || res.Output.(AuthorizeRegateOutput).ClearFault {
		t.Fatalf("unheld regate: res=%+v err=%v", res, err)
	}

	// verify-triage regate succeeds and clears the fault.
	res, err = Step(ctx, StateTriageFaultHeld, EventAuthorizeRegate, AuthorizeRegateInput{
		ItemID: "item-1", RunID: "run-1", FaultReason: ReasonVerifyTriage,
	}, h)
	if err != nil || res.To != StateCleared || !res.Output.(AuthorizeRegateOutput).ClearFault {
		t.Fatalf("verify-triage regate: res=%+v err=%v", res, err)
	}

	// Other fault states refuse regate.
	for _, st := range []State{StateTransientFaultHeld, StateCandidateFaultHeld, StateStaleBaseFaultHeld, StateNonRetryableFaultHeld} {
		if _, err := Step(ctx, st, EventAuthorizeRegate, AuthorizeRegateInput{
			ItemID: "item-1", RunID: "run-1", FaultReason: "other",
		}, h); !errors.Is(err, ErrUndeclaredTransition) {
			t.Fatalf("regate from %s err = %v, want ErrUndeclaredTransition", st, err)
		}
	}
}

func TestPlanAndDispatchTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}

	// Plan supersedes transient fault and pending work when retry matches.
	res, err := Step(ctx, StateTransientFaultHeld, EventEvaluatePlan, EvaluatePlanInput{
		ItemID:          "item-1",
		FaultReason:     ReasonResumeFailed,
		FaultRunID:      "run-1",
		HoldEnabled:     true,
		HasRetry:        true,
		RetryID:         "retry-1",
		SupersedesRunID: "run-1",
		HasWork:         true,
		WorkRunID:       "run-1",
	}, h)
	if err != nil || res.To != StateRetryAuthorized {
		t.Fatalf("plan transient supersede: res=%+v err=%v", res, err)
	}
	out := res.Output.(EvaluatePlanOutput)
	if !out.FaultSuperseded || !out.WorkSuperseded || out.FaultHeld {
		t.Fatalf("unexpected plan output: %+v", out)
	}

	// Plan supersedes candidate fault when work has candidate on matching run.
	res, err = Step(ctx, StateCandidateFaultHeld, EventEvaluatePlan, EvaluatePlanInput{
		ItemID:           "item-1",
		FaultReason:      ReasonGateStalled,
		HoldEnabled:      true,
		HasRetry:         true,
		RetryID:          "retry-1",
		SupersedesRunID:  "run-1",
		HasWork:          true,
		WorkHasCandidate: true,
		WorkRunID:        "run-1",
	}, h)
	if err != nil || res.To != StateRetryAuthorized {
		t.Fatalf("plan candidate supersede: res=%+v err=%v", res, err)
	}
	if !res.Output.(EvaluatePlanOutput).CandidateSupersededByRetry {
		t.Fatal("expected CandidateSupersededByRetry = true")
	}

	// Dispatch clears transient fault on ActionRetry matching run.
	res, err = Step(ctx, StateTransientFaultHeld, EventDispatchRetry, DispatchRetryInput{
		ItemID:          "item-1",
		Action:          ActionRetry,
		RetryID:         "retry-1",
		SupersedesRunID: "run-1",
		FaultReason:     ReasonResumeFailed,
		FaultRunID:      "run-1",
		HasWork:         true,
		WorkRunID:       "run-1",
	}, h)
	if err != nil || res.To != StateCleared {
		t.Fatalf("dispatch transient retry: res=%+v err=%v", res, err)
	}
	if dOut := res.Output.(DispatchRetryOutput); !dOut.ClearFault || !dOut.SupersedeWork {
		t.Fatalf("unexpected dispatch output: %+v", dOut)
	}

	// Dispatch refuses non-retryable fault hold.
	if _, err := Step(ctx, StateNonRetryableFaultHeld, EventDispatchRetry, DispatchRetryInput{
		ItemID:          "item-1",
		Action:          ActionRetry,
		RetryID:         "retry-1",
		SupersedesRunID: "run-1",
		FaultReason:     "preserve-failed",
	}, h); !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("dispatch non-retryable err = %v, want ErrUndeclaredTransition", err)
	}
}

func TestExplainStatusAndConcurrentRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := Step(ctx, StateRetryAuthorized, EventExplainStatus, ExplainStatusInput{
				ItemID:          "item-1",
				Action:          ActionRetry,
				RetryID:         "retry-1",
				SupersedesRunID: "run-1",
				LaneID:          "lane-1",
			}, h)
			if err != nil {
				t.Errorf("explain planned retry: %v", err)
				return
			}
			exp := res.Output.(ExplainStatusOutput)
			if exp.Why == "" || exp.Mover == "" {
				t.Errorf("expected non-empty Why and Mover, got %+v", exp)
			}

			res, err = Step(ctx, StateRetryRefused, EventExplainStatus, ExplainStatusInput{
				ItemID:          "item-1",
				Reason:          ReasonRetryJudged,
				SupersedesRunID: "run-1",
			}, h)
			if err != nil {
				t.Errorf("explain refused retry: %v", err)
				return
			}
			if res.Output.(ExplainStatusOutput).WaitingOnRunID != "run-1" {
				t.Errorf("expected WaitingOnRunID = run-1, got %+v", res.Output)
			}
		}()
	}
	wg.Wait()
}

func TestHoldLifecycleHeldStates(t *testing.T) {
	t.Parallel()
	for _, st := range []State{
		StateTransientFaultHeld,
		StateCandidateFaultHeld,
		StateTriageFaultHeld,
		StateNonRetryableFaultHeld,
	} {
		if !st.IsHeld() {
			t.Fatalf("state %q must be held", st)
		}
		if locks := st.HeldLocks(); locks != nil {
			t.Fatalf("state %q HeldLocks() = %v, want nil", st, locks)
		}
	}
	for _, st := range []State{StateUnheld, StateRetryAuthorized, StateRetryRefused, StateCleared} {
		if st.IsHeld() {
			t.Fatalf("state %q must not be held", st)
		}
	}
}

// guardSpyHandlers reports every fault reason as transient, candidate, triage,
// and non-retryable, and records each guard call so a test can prove that an
// ErrorClass match returns before any ordinary guard is consulted.
type guardSpyHandlers struct {
	DefaultHandlers
	calls int
}

func (h *guardSpyHandlers) IsTransientFaultReason(context.Context, RaiseFaultInput) (bool, error) {
	h.calls++
	return true, nil
}

func (h *guardSpyHandlers) IsCandidateFaultReason(context.Context, RaiseFaultInput) (bool, error) {
	h.calls++
	return true, nil
}

func (h *guardSpyHandlers) IsTriageFaultReason(context.Context, RaiseFaultInput) (bool, error) {
	h.calls++
	return true, nil
}

func (h *guardSpyHandlers) IsNonRetryableFaultReason(context.Context, RaiseFaultInput) (bool, error) {
	h.calls++
	return true, nil
}

func TestHoldLifecycleNonRetryableErrorPrecedence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		reason string
		want   ErrorClass
	}{
		{"exec-setup-refused", ErrorExecSetupRefused},
		{"preserve-failed", ErrorPreserveFailed},
		{"decision-collision", ErrorDecisionCollision},
		{"host-boundary-violation", ErrorHostBoundaryViolation},
	}
	for _, tc := range cases {
		h := &guardSpyHandlers{}
		res, err := Step(ctx, StateUnheld, EventRaiseFault, RaiseFaultInput{ItemID: "item-1", FaultReason: tc.reason}, h)
		if err != nil {
			t.Fatalf("Step(%q) err = %v", tc.reason, err)
		}
		if res.To != StateNonRetryableFaultHeld {
			t.Fatalf("Step(%q) To = %s, want %s", tc.reason, res.To, StateNonRetryableFaultHeld)
		}
		if res.ErrorClass != tc.want {
			t.Fatalf("Step(%q) ErrorClass = %q, want %q", tc.reason, res.ErrorClass, tc.want)
		}
		if h.calls != 0 {
			t.Fatalf("Step(%q) consulted %d ordinary guards before ErrorClass, want 0", tc.reason, h.calls)
		}
	}

}
