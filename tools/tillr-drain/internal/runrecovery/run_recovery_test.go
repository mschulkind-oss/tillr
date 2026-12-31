package runrecovery

import (
	"context"
	"errors"
	"testing"
)

func TestRunRecoveryRoutes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}
	cases := []struct {
		name   string
		event  Event
		input  any
		to     State
		action string
		reason string
	}{
		{"breaker hold", EventEvaluateBreaker, EvaluateBreakerInput{BreakerTripped: true, BreakerReason: "retry-circuit-breaker: exact detail"}, StateRetryBreakerHeld, "hold", "retry-circuit-breaker: exact detail"},
		{"breaker clear", EventEvaluateBreaker, EvaluateBreakerInput{}, StateGenerationCleared, "retry", ""},
		{"missing run row", EventEvaluateRun, EvaluateRunInput{MissingRun: true, Detail: "run-link-missing: no run row"}, StateRunLinkMissingHeld, "hold", "run-link-missing: no run row"},
		{"missing finish", EventEvaluateRun, EvaluateRunInput{MissingFinish: true, Detail: "run-link-missing: no finish"}, StateRunLinkMissingHeld, "hold", "run-link-missing: no finish"},
		{"finished without outcome", EventEvaluateRun, EvaluateRunInput{NoOutcome: true, Detail: "run-link-missing: no outcome"}, StateRunLinkMissingHeld, "hold", "run-link-missing: no outcome"},
		{"unjudged interrupted recovery", EventEvaluateRun, EvaluateRunInput{Unjudged: true, Interrupted: true}, StateGenerationCleared, "retry", "run-unjudged"},
		{"unjudged wall hold", EventEvaluateRun, EvaluateRunInput{Unjudged: true}, StateRunUnjudgedHeld, "hold", "run-unjudged"},
		{"recorded fresh repeating call", EventEvaluateRepeating, EvaluateRepeatingInput{RecordedRoute: "fresh"}, StateFreshAttempt, "fresh", ""},
		{"recorded repeating hold", EventEvaluateRepeating, EvaluateRepeatingInput{RecordedRoute: "hold"}, StateRepeatingCallHeld, "hold", "repeating-call"},
		{"first repeating call", EventSettleRepeating, SettleRepeatingInput{RepeatingCallCount: 0, Backend: "fixture"}, StateFreshAttempt, "fresh", ""},
		{"repeated after fresh hold", EventSettleRepeating, SettleRepeatingInput{RepeatingCallCount: 1, Backend: "fixture"}, StateRepeatingCallHeld, "hold", "repeating-call"},
		{"repeating after in-run recovery", EventSettleRepeating, SettleRepeatingInput{Recovered: true, Backend: "fixture"}, StateRepeatingCallHeld, "hold", "repeating-call"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Step(ctx, StateRunEnded, tc.event, tc.input, h)
			if err != nil {
				t.Fatal(err)
			}
			if res.To != tc.to {
				t.Fatalf("To = %s, want %s", res.To, tc.to)
			}
			switch out := res.Output.(type) {
			case EvaluateBreakerOutput:
				if out.Action != tc.action || out.Reason != tc.reason {
					t.Fatalf("output = %+v, want %s / %q", out, tc.action, tc.reason)
				}
			case EvaluateRunOutput:
				if out.Action != tc.action || out.Reason != tc.reason {
					t.Fatalf("output = %+v, want %s / %q", out, tc.action, tc.reason)
				}
			case EvaluateRepeatingOutput:
				if out.Action != tc.action || out.Reason != tc.reason {
					t.Fatalf("output = %+v, want %s / %q", out, tc.action, tc.reason)
				}
			case SettleRepeatingOutput:
				if out.Action != tc.action || out.Reason != tc.reason {
					t.Fatalf("output = %+v, want %s / %q", out, tc.action, tc.reason)
				}
			default:
				t.Fatalf("unexpected output type %T", res.Output)
			}
		})
	}
}

func TestRunRecoveryRejectsMalformedRepeatingInput(t *testing.T) {
	t.Parallel()
	_, err := Step(context.Background(), StateRunEnded, EventSettleRepeating, SettleRepeatingInput{
		RepeatingCallCount: -1,
		Backend:            "fixture",
	}, DefaultHandlers{})
	if !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("Step error = %v, want ErrUndeclaredTransition", err)
	}
}

func TestRunRecoveryHeldStatesHaveRecovery(t *testing.T) {
	t.Parallel()
	for _, state := range []State{StateEscalateWhale, StateRunLinkMissingHeld, StateRunUnjudgedHeld, StateRepeatingCallHeld} {
		if !state.IsHeld() {
			t.Fatalf("%s is not held", state)
		}
		res, err := Step(context.Background(), state, EventRecover, RecoverInput{ItemID: "item-a"}, DefaultHandlers{})
		if err != nil || res.To != StateGenerationCleared {
			t.Fatalf("recover %s = %+v, %v", state, res, err)
		}
	}
}

func TestBreakerTriageHasOneAttemptAndFiveExits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}
	for _, tc := range []struct {
		name  string
		input TriageBreakerInput
		want  State
	}{
		{"first", TriageBreakerInput{CompletedTriages: 0, MechanicAvailable: true}, StateMechanicTriaging},
		{"second", TriageBreakerInput{CompletedTriages: 1, MechanicAvailable: true}, StateEscalateWhale},
		{"unconfigured", TriageBreakerInput{CompletedTriages: 1}, StateEscalateWhale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Step(ctx, StateRetryBreakerHeld, EventTriageBreaker, tc.input, h)
			if err != nil || out.To != tc.want {
				t.Fatalf("got %+v, %v; want %s", out, err, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		input SettleMechanicInput
		want  State
	}{
		{"close", SettleMechanicInput{Verdict: "close_obsolete"}, StateCloseObsolete},
		{"retry", SettleMechanicInput{Verdict: "retry_with_brief"}, StateRetryWithBrief},
		{"amend", SettleMechanicInput{Verdict: "amend_or_split", MayAmend: true}, StateAmendOrSplit},
		{"self-hosted defect", SettleMechanicInput{Verdict: "file_defect_and_wait", FileTillrBug: true}, StateFileDefectAndWait},
		{"consumer defect", SettleMechanicInput{Verdict: "file_defect_and_wait"}, StateEscalateWhale},
		{"ineligible amendment", SettleMechanicInput{Verdict: "amend_or_split"}, StateEscalateWhale},
		{"explicit escalation", SettleMechanicInput{Verdict: "escalate_whale"}, StateEscalateWhale},
		{"malformed verdict", SettleMechanicInput{Verdict: ""}, StateEscalateWhale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Step(ctx, StateMechanicTriaging, EventSettleMechanic, tc.input, h)
			if err != nil || out.To != tc.want {
				t.Fatalf("got %+v, %v; want %s", out, err, tc.want)
			}
			wantReason := ""
			if tc.want == StateFileDefectAndWait {
				wantReason = "retry-circuit-breaker"
			}
			if result, ok := out.Output.(SettleMechanicOutput); !ok || result.Reason != wantReason {
				t.Fatalf("output = %+v; want mechanic result with reason %q", out.Output, wantReason)
			}
		})
	}
}
