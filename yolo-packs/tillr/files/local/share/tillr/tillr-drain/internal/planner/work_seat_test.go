package planner

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
)

func TestRebindWorkThenJudgeSeatMovesWorkStageOnly(t *testing.T) {
	pol := &policyPkg.Policy{Seats: map[string]string{"build": "pi-build", "review": "pi-review", "tricky": "pi-tricky"}}
	snapshot := &flowgraph.Workflow{Name: "work-then-judge", Version: 1, Stages: []flowgraph.WorkflowStage{
		{ID: "work", Kind: "agent", Access: "write", Seat: "build"},
		{ID: "judge", Kind: "agent", Access: "read_only", Seat: "review"},
	}}
	got, err := rebindWorkThenJudgeSeat(snapshot, "tricky", pol)
	if err != nil {
		t.Fatalf("rebind: %v", err)
	}
	if got.Stages[0].Seat != "tricky" || got.Stages[1].Seat != "review" {
		t.Fatalf("seats work=%s judge=%s, want tricky/review", got.Stages[0].Seat, got.Stages[1].Seat)
	}
	if snapshot.Stages[0].Seat != "build" {
		t.Fatalf("retained snapshot mutated: work seat %s", snapshot.Stages[0].Seat)
	}
}

func TestRebindWorkThenJudgeSeatRejectsUnmappedSeat(t *testing.T) {
	pol := &policyPkg.Policy{Seats: map[string]string{"build": "pi-build"}}
	wf := &flowgraph.Workflow{Name: "work-then-judge-long", Version: 1, Stages: []flowgraph.WorkflowStage{{ID: "work", Seat: "build"}}}
	if _, err := rebindWorkThenJudgeSeat(wf, "nosuch", pol); err == nil || !strings.Contains(err.Error(), "workflow-unknown-seat") {
		t.Fatalf("err = %v, want workflow-unknown-seat", err)
	}
}

func TestRebindWorkThenJudgeSeatLeavesOtherWorkflows(t *testing.T) {
	wf := &flowgraph.Workflow{Name: "single-worker", Version: 1, Stages: []flowgraph.WorkflowStage{{ID: "work", Seat: "build"}}}
	got, err := rebindWorkThenJudgeSeat(wf, "tricky", nil)
	if err != nil || got != wf || got.Stages[0].Seat != "build" {
		t.Fatalf("single-worker changed: %v %v", err, got)
	}
}
