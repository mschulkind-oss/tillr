package planner

import (
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
)

// rebindWorkThenJudgeSeat gives the work stage of a work-then-judge workflow the item's
// current seat, cloning the workflow so a retained snapshot is never mutated in place.
// The judge stage keeps its own review seat. An unmapped seat fails as workflow-unknown-seat.
func rebindWorkThenJudgeSeat(w *flowgraph.Workflow, seat string, policy *policyPkg.Policy) (*flowgraph.Workflow, error) {
	if w == nil || seat == "" || (w.Name != "work-then-judge" && w.Name != "work-then-judge-long") {
		return w, nil
	}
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
