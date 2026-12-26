package holdlifecycle

import (
	"context"
	"errors"
	"testing"
)

// admissionCase pairs each *_fault_held state with a fault reason that classifies into it.
var admissionCases = []struct {
	state  State
	reason string
}{
	{StateTransientFaultHeld, ReasonSettleFailed},
	{StateCandidateFaultHeld, "gate-stalled"},
	{StateTriageFaultHeld, ReasonVerifyTriage},
	{StateStaleBaseFaultHeld, ReasonStaleBase},
	{StateNonRetryableFaultHeld, "exec-setup-refused"},
}

func TestAdmissionPairOnEveryFaultHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}
	for _, c := range admissionCases {
		in := AdmitInvestigationInput{ItemID: "item-1", FaultReason: c.reason}

		in.Committed = true
		res, err := Step(ctx, c.state, EventAdmitInvestigation, in, h)
		if err != nil {
			t.Fatalf("%s committed admission: %v", c.state, err)
		}
		if res.To != StateInvestigating || res.Guard != "InvestigationCommitted" {
			t.Fatalf("%s committed admission: To=%s Guard=%q, want investigating via InvestigationCommitted", c.state, res.To, res.Guard)
		}
		if res.Actor != "drain" {
			t.Fatalf("%s committed admission actor = %q, want drain", c.state, res.Actor)
		}

		in.Committed = false
		res, err = Step(ctx, c.state, EventAdmitInvestigation, in, h)
		if err != nil {
			t.Fatalf("%s failed admission: %v", c.state, err)
		}
		if res.To != c.state || res.Guard != "InvestigationNotCommitted" {
			t.Fatalf("%s failed admission: To=%s Guard=%q, want self-loop via InvestigationNotCommitted", c.state, res.To, res.Guard)
		}
	}
}

func TestInvestigatingSettlesToCleared(t *testing.T) {
	t.Parallel()
	res, err := Step(context.Background(), StateInvestigating, EventSettleInvestigation, SettleInvestigationInput{
		ItemID:          "item-1",
		FaultReason:     ReasonVerifyTriage,
		InvestigationID: "investigation-1",
		Resolution:      "landed",
	}, DefaultHandlers{})
	if err != nil {
		t.Fatalf("settle_investigation: %v", err)
	}
	if res.To != StateCleared || res.Guard != "" || res.Actor != "drain" {
		t.Fatalf("settle_investigation: To=%s Guard=%q Actor=%q, want unguarded drain edge to cleared", res.To, res.Guard, res.Actor)
	}
	if out, ok := res.Output.(SettleInvestigationOutput); !ok || !out.Cleared {
		t.Fatalf("settle_investigation output = %+v, want Cleared", res.Output)
	}
}

func TestRefusedRetryWithdrawsToUnheld(t *testing.T) {
	t.Parallel()
	res, err := Step(context.Background(), StateRetryRefused, EventWithdrawRefusedRetry, WithdrawRefusedRetryInput{
		ItemID:  "item-1",
		RetryID: "retry-1",
		Refusal: "retry-unjudged",
	}, DefaultHandlers{})
	if err != nil {
		t.Fatalf("withdraw_refused_retry: %v", err)
	}
	if res.To != StateUnheld || res.Guard != "" || res.Actor != "drain" {
		t.Fatalf("withdraw_refused_retry: To=%s Guard=%q Actor=%q, want unguarded drain edge to unheld", res.To, res.Guard, res.Actor)
	}
	if out, ok := res.Output.(WithdrawRefusedRetryOutput); !ok || !out.Withdrawn {
		t.Fatalf("withdraw_refused_retry output = %+v, want Withdrawn", res.Output)
	}
}

func TestInvestigatingKeepsManualEdges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}

	res, err := Step(ctx, StateInvestigating, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-1",
		FaultReason: ReasonVerifyTriage,
		FaultRunID:  "run-1",
		HasRunRow:   true,
	}, h)
	if err != nil || res.To != StateRetryAuthorized || !res.Output.(AuthorizeRetryOutput).ClearFault {
		t.Fatalf("operator retry from investigating: res=%+v err=%v", res, err)
	}

	if _, err := Step(ctx, StateInvestigating, EventAuthorizeRetry, AuthorizeRetryInput{
		ItemID:      "item-1",
		RunID:       "run-2",
		FaultReason: ReasonVerifyTriage,
		FaultRunID:  "run-1",
		HasRunRow:   true,
	}, h); !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("mismatched operator retry from investigating err = %v, want ErrUndeclaredTransition", err)
	}

	res, err = Step(ctx, StateInvestigating, EventAuthorizeRegate, AuthorizeRegateInput{
		ItemID:      "item-1",
		FaultReason: ReasonVerifyTriage,
	}, h)
	if err != nil || res.To != StateCleared {
		t.Fatalf("regate from investigating: res=%+v err=%v", res, err)
	}

	res, err = Step(ctx, StateInvestigating, EventClearFault, ClearFaultInput{ItemID: "item-1", FaultReason: ReasonVerifyTriage, By: "operator"}, h)
	if err != nil || res.To != StateCleared || res.Actor != "operator" {
		t.Fatalf("clear_fault from investigating: res=%+v err=%v", res, err)
	}
}

func TestInvestigatingRejectsRaiseFault(t *testing.T) {
	t.Parallel()
	if _, err := Step(context.Background(), StateInvestigating, EventRaiseFault, RaiseFaultInput{
		ItemID:      "item-1",
		FaultReason: ReasonVerifyTriage,
	}, DefaultHandlers{}); !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("raise_fault from investigating err = %v, want ErrUndeclaredTransition", err)
	}
}
