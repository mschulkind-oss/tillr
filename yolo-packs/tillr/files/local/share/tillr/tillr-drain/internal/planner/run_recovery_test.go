package planner

import (
	"context"
	"errors"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
)

func TestPlannerBreakerHoldUsesRunRecovery(t *testing.T) {
	old := runRecoveryStepOverride
	runRecoveryStepOverride = func(_ context.Context, state runrecovery.State, event runrecovery.Event, input any, _ runrecovery.Handlers) (runrecovery.TransitionResult, error) {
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
	t.Cleanup(func() { runRecoveryStepOverride = old })

	p := Planner{}
	decision := p.BreakerHoldDecision("item-a", "retry-circuit-breaker: auxiliary ceiling")
	if decision.Action != drainmodel.ActionHold || decision.Reason != "retry-circuit-breaker: auxiliary ceiling" {
		t.Fatalf("decision = %+v", decision)
	}
}

func TestPlannerRunRecoveryRouterErrorIsFatal(t *testing.T) {
	old := runRecoveryStepOverride
	runRecoveryStepOverride = func(context.Context, runrecovery.State, runrecovery.Event, any, runrecovery.Handlers) (runrecovery.TransitionResult, error) {
		return runrecovery.TransitionResult{}, runrecovery.ErrUndeclaredTransition
	}
	t.Cleanup(func() { runRecoveryStepOverride = old })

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

func TestRunRecoveryDecisionRejectsInvalidDisposition(t *testing.T) {
	old := runRecoveryStepOverride
	t.Cleanup(func() { runRecoveryStepOverride = old })
	for _, state := range []runrecovery.State{runrecovery.StateRunEnded, "not-declared", runrecovery.StateFreshAttempt} {
		runRecoveryStepOverride = func(context.Context, runrecovery.State, runrecovery.Event, any, runrecovery.Handlers) (runrecovery.TransitionResult, error) {
			return runrecovery.TransitionResult{To: state, Output: runrecovery.EvaluateRunOutput{Action: drainmodel.ActionHold, Reason: "valid-looking hold"}}, nil
		}
		decision, err := runRecoveryDecision("item-a", runrecovery.EventEvaluateRun, runrecovery.EvaluateRunInput{})
		if err == nil || decision.Action != "" {
			t.Errorf("state %q: got decision %+v, error %v; want an error and no action", state, decision, err)
		}
	}
}

func TestHasRecoveryGrantMatchesLatestFinishedWhenReaderFollowsWriter(t *testing.T) {
	const id = "item-a"
	grant := runhistory.RunRecoveryGrant{RunID: "run-item-a-a22-r1-n2", InvestigationID: "inv-1"}
	p := &planner{
		recoveryGrants: map[string]runhistory.RunRecoveryGrant{id: grant},
		Latest:         map[string]string{id: "run-item-a-a22-r1-n1"},
		LatestFinished: map[string]string{id: "run-item-a-a22-r1-n2"},
	}
	if !p.hasRecoveryGrant(id) {
		t.Fatal("hasRecoveryGrant = false when grant names LatestFinished post-gate reader run; want true")
	}
	// A newer running attempt clears LatestFinished and advances Latest, consuming the grant.
	p.Latest[id] = "run-item-a-a23-r1-n1"
	p.LatestFinished[id] = ""
	if p.hasRecoveryGrant(id) {
		t.Fatal("hasRecoveryGrant = true after newer running attempt started; want false")
	}
	// A newer finished attempt advances both Latest and LatestFinished, keeping the grant consumed.
	p.LatestFinished[id] = "run-item-a-a23-r1-n1"
	if p.hasRecoveryGrant(id) {
		t.Fatal("hasRecoveryGrant = true after newer attempt finished; want false")
	}
}
