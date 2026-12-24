package planner

import (
	"context"
	"errors"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
)

func TestPlannerBreakerHoldUsesRunRecovery(t *testing.T) {
	old := runRecoveryStep
	runRecoveryStep = func(_ context.Context, state runrecovery.State, event runrecovery.Event, input any, _ runrecovery.Handlers) (runrecovery.TransitionResult, error) {
		if state != runrecovery.StateRunEnded || event != runrecovery.EventEvaluateBreaker {
			t.Fatalf("Step called with state/event %s/%s", state, event)
		}
		in, ok := input.(runrecovery.EvaluateBreakerInput)
		if !ok || !in.BreakerTripped || in.BreakerReason != "retry-circuit-breaker: auxiliary ceiling" {
			t.Fatalf("Step input = %#v", input)
		}
		return runrecovery.TransitionResult{
			To:     runrecovery.StateRetryBreakerHeld,
			Output: runrecovery.EvaluateBreakerOutput{Action: drainmodel.ActionHold, Reason: in.BreakerReason},
		}, nil
	}
	t.Cleanup(func() { runRecoveryStep = old })

	p := Planner{}
	decision := p.BreakerHoldDecision("item-a", "retry-circuit-breaker: auxiliary ceiling")
	if decision.Action != drainmodel.ActionHold || decision.Reason != "retry-circuit-breaker: auxiliary ceiling" {
		t.Fatalf("decision = %+v", decision)
	}
}

func TestPlannerRunRecoveryRouterErrorIsFatal(t *testing.T) {
	old := runRecoveryStep
	runRecoveryStep = func(context.Context, runrecovery.State, runrecovery.Event, any, runrecovery.Handlers) (runrecovery.TransitionResult, error) {
		return runrecovery.TransitionResult{}, runrecovery.ErrUndeclaredTransition
	}
	t.Cleanup(func() { runRecoveryStep = old })

	decision, err := runRecoveryDecision("item-a", runrecovery.EventEvaluateRun, runrecovery.EvaluateRunInput{
		MissingRun: true,
		Detail:     "run-link-missing: missing row",
	})
	if !errors.Is(err, runrecovery.ErrUndeclaredTransition) {
		t.Fatalf("error = %v, want ErrUndeclaredTransition", err)
	}
	if decision.Action == drainmodel.ActionHold {
		t.Fatalf("router error emitted a hold: %+v", decision)
	}
}
