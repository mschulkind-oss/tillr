package planner

import (
	"context"
	"errors"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
)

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
