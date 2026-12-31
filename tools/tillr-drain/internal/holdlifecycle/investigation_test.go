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

func TestHoldLifecycleAdmissionAndSettlement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}
	for _, c := range admissionCases {
		t.Run(string(c.state), func(t *testing.T) {
			in := AdmitInvestigationInput{ItemID: "item-1", FaultReason: c.reason}
			raised, err := Step(ctx, StateUnheld, EventRaiseFault, RaiseFaultInput{
				ItemID: in.ItemID, FaultReason: in.FaultReason,
			}, h)
			if err != nil || raised.To != c.state || ClassifyFaultState(c.reason) != c.state {
				t.Fatalf("raise fault: res=%+v err=%v, want %s", raised, err, c.state)
			}

			failed, err := Step(ctx, raised.To, EventAdmitInvestigation, in, h)
			if err != nil || failed.To != c.state || failed.Guard != "InvestigationNotCommitted" {
				t.Fatalf("failed admission: res=%+v err=%v, want self-loop via InvestigationNotCommitted", failed, err)
			}

			in.Committed = true
			admitted, err := Step(ctx, failed.To, EventAdmitInvestigation, in, h)
			if err != nil || admitted.To != StateInvestigating || admitted.Guard != "InvestigationCommitted" || admitted.Actor != "drain" {
				t.Fatalf("committed admission: res=%+v err=%v, want investigating via InvestigationCommitted by drain", admitted, err)
			}

			settled, err := Step(ctx, admitted.To, EventSettleInvestigation, SettleInvestigationInput{
				ItemID:          in.ItemID,
				FaultReason:     in.FaultReason,
				InvestigationID: "investigation-1",
				Resolution:      "landed",
			}, h)
			if err != nil || settled.To != StateCleared || settled.Guard != "" || settled.Actor != "drain" {
				t.Fatalf("settle investigation: res=%+v err=%v, want unguarded drain edge to cleared", settled, err)
			}
			if out, ok := settled.Output.(SettleInvestigationOutput); !ok || !out.Cleared {
				t.Fatalf("settle investigation output = %+v, want Cleared", settled.Output)
			}
		})
	}
}

func TestRefusedRetryWithdrawsToUnheld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}
	in := EvaluatePlanInput{ItemID: "item-1", HasRetry: true, RetryID: "retry-1", RetryRefusal: ReasonRetryUnjudged}
	refused, err := Step(ctx, StateUnheld, EventEvaluatePlan, in, h)
	if err != nil || refused.To != StateRetryRefused || refused.Actor != "view" {
		t.Fatalf("evaluate refused retry: res=%+v err=%v", refused, err)
	}
	res, err := Step(ctx, refused.To, EventWithdrawRefusedRetry, WithdrawRefusedRetryInput{
		ItemID:  in.ItemID,
		RetryID: in.RetryID,
		Refusal: in.RetryRefusal,
	}, h)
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

	for _, state := range []State{StateInvestigating, StateTriageFaultHeld} {
		if _, err := Step(ctx, state, EventClearFault, ClearFaultInput{ItemID: "item-1", FaultReason: ReasonVerifyTriage, By: "operator"}, h); !errors.Is(err, ErrUndeclaredTransition) {
			t.Fatalf("direct clear of verifier triage from %s: %v", state, err)
		}
		res, err := Step(ctx, state, EventClearFault, ClearFaultInput{ItemID: "item-1", FaultReason: ReasonStageFailed, By: "operator"}, h)
		if err != nil || res.To != StateCleared || res.Actor != "operator" {
			t.Fatalf("direct clear of stage fault from %s: res=%+v err=%v", state, res, err)
		}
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
