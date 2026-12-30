package planner

import (
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
)

// convergingBuilderSeat selects the stronger builder seat for a late, converging build.
// The escalation is deliberately opt-in by policy shape: tricky must exist and map to a
// distinct backend. It never applies to a different original seat.
func convergingBuilderSeat(policy *policyPkg.Policy, seat string, cb runhistory.CircuitBreakerState) string {
	if policy == nil || seat != "build" || !cb.Converging || cb.FailedAttempts < 3 || cb.EscalatedBuildAttempts >= 2 {
		return ""
	}
	if cb.Tripped || (cb.MaxTokens > 0 && cb.CumulativeTokens >= cb.MaxTokens) {
		return ""
	}
	build, tricky := policy.Seats["build"], policy.Seats["tricky"]
	if build == "" || tricky == "" || build == tricky {
		return ""
	}
	if _, ok := policy.Backends[build]; !ok {
		return ""
	}
	if _, ok := policy.Backends[tricky]; !ok {
		return ""
	}
	return "tricky"
}

// rebindCurrentBuilderSeat clones the workflow before promoting the active writer stage.
// A retained worker snapshot remains immutable and can therefore continue to describe its
// original build run for diagnostics.
func rebindCurrentBuilderSeat(w *flowgraph.Workflow, node int, from, to string) *flowgraph.Workflow {
	if w == nil || node < 0 || node >= len(w.Stages) || from == "" || to == "" || w.Stages[node].Seat != from {
		return w
	}
	copy := *w
	copy.Stages = append([]flowgraph.WorkflowStage(nil), w.Stages...)
	copy.Stages[node].Seat = to
	return &copy
}

func isWorkThenJudge(w *flowgraph.Workflow) bool {
	return w != nil && (w.Name == "work-then-judge" || w.Name == "work-then-judge-long")
}

// rebindWorkThenJudgeSeat gives the work stage of a work-then-judge workflow the item's
// current seat, cloning the workflow so a retained snapshot is never mutated in place.
// The judge stage keeps its own review seat. An unmapped seat fails as workflow-unknown-seat.
func rebindWorkThenJudgeSeat(w *flowgraph.Workflow, seat string, policy *policyPkg.Policy) (*flowgraph.Workflow, error) {
	if seat == "" || !isWorkThenJudge(w) {
		return w, nil
	}
	return rebindWorkStageSeat(w, seat, policy)
}

// rebindRetainedWorkSeat reconciles a retained worker workflow with the item's current
// seat and freshly selected workflow. When the item's seat changed to one whose selected
// workflow differs (for example, build/single-worker -> tricky/work-then-judge), the stale
// workflow is not retained (ok=false) so the newly selected workflow wins. When the
// workflow identity still matches, the work stage is rebound to the item's current seat.
func rebindRetainedWorkSeat(retained, selected *flowgraph.Workflow, seat string, policy *policyPkg.Policy) (*flowgraph.Workflow, bool, error) {
	if retained == nil {
		return nil, false, nil
	}
	if selected != nil && (retained.Name != selected.Name || flowgraph.CanonicalWorkflowRef(retained) != flowgraph.CanonicalWorkflowRef(selected)) {
		return nil, false, nil
	}
	rw, err := rebindItemWorkSeat(retained, seat, policy)
	return rw, err == nil, err
}

func singleWorkerWorkSeat(w *flowgraph.Workflow) string {
	if w != nil && w.Name == "single-worker" {
		for _, stage := range w.Stages {
			if stage.ID == "work" {
				return stage.Seat
			}
		}
	}
	return ""
}

func rebindItemWorkSeat(w *flowgraph.Workflow, seat string, policy *policyPkg.Policy) (*flowgraph.Workflow, error) {
	if w == nil || w.Name != "single-worker" {
		return rebindWorkThenJudgeSeat(w, seat, policy)
	}
	if seat == "" {
		return w, nil
	}
	return rebindWorkStageSeat(w, seat, policy)
}

func rebindWorkStageSeat(w *flowgraph.Workflow, seat string, policy *policyPkg.Policy) (*flowgraph.Workflow, error) {
	if policy != nil && policy.Seats[seat] == "" {
		return nil, fmt.Errorf("workflow-unknown-seat: work: seat %s is not mapped by policy; %s", seat, policy.SeatDeclaration())
	}
	copy := *w
	copy.Stages = append([]flowgraph.WorkflowStage(nil), w.Stages...)
	for i := range copy.Stages {
		if copy.Stages[i].ID == "work" {
			copy.Stages[i].Seat = seat
		}
	}
	return &copy, nil
}
