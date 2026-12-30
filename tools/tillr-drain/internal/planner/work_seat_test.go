package planner

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
)

func TestRebindWorkThenJudgeSeatMovesWorkStageOnly(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	pol := &policyPkg.Policy{Seats: map[string]string{"build": "pi-build"}}
	wf := &flowgraph.Workflow{Name: "work-then-judge-long", Version: 1, Stages: []flowgraph.WorkflowStage{{ID: "work", Seat: "build"}}}
	if _, err := rebindWorkThenJudgeSeat(wf, "nosuch", pol); err == nil || !strings.Contains(err.Error(), "workflow-unknown-seat") {
		t.Fatalf("err = %v, want workflow-unknown-seat", err)
	}
}

func TestRebindWorkThenJudgeSeatLeavesOtherWorkflows(t *testing.T) {
	t.Parallel()
	wf := &flowgraph.Workflow{Name: "single-worker", Version: 1, Stages: []flowgraph.WorkflowStage{{ID: "work", Seat: "build"}}}
	got, err := rebindWorkThenJudgeSeat(wf, "tricky", nil)
	if err != nil || got != wf || got.Stages[0].Seat != "build" {
		t.Fatalf("single-worker changed: %v %v", err, got)
	}
}

func TestConvergingBuilderSeatRequiresLateProgressAndDistinctTrickyBackend(t *testing.T) {
	t.Parallel()
	pol := &policyPkg.Policy{
		Seats:    map[string]string{"build": "pi-build", "tricky": "pi-tricky"},
		Backends: map[string]policyPkg.Backend{"pi-build": {}, "pi-tricky": {}},
	}
	state := runhistory.CircuitBreakerState{Converging: true, FailedAttempts: 3, MaxTokens: 15_000_000}
	if got := convergingBuilderSeat(pol, "build", state); got != "tricky" {
		t.Fatalf("late converging build seat = %q, want tricky", got)
	}
	state.FailedAttempts = 2
	if got := convergingBuilderSeat(pol, "build", state); got != "" {
		t.Fatalf("early build seat = %q, want no escalation", got)
	}
	state.FailedAttempts = 3
	state.Converging = false
	if got := convergingBuilderSeat(pol, "build", state); got != "" {
		t.Fatalf("non-converging build seat = %q, want no escalation", got)
	}
	state.Converging = true
	pol.Seats["tricky"] = "pi-build"
	if got := convergingBuilderSeat(pol, "build", state); got != "" {
		t.Fatalf("same-tier build seat = %q, want no escalation", got)
	}
}

func TestRebindCurrentBuilderSeatClonesRetainedWorkflow(t *testing.T) {
	t.Parallel()
	wf := &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{
		{ID: "work", Seat: "build"},
		{ID: "judge", Seat: "review"},
	}}
	got := rebindCurrentBuilderSeat(wf, 0, "build", "tricky")
	if got == wf || got.Stages[0].Seat != "tricky" || got.Stages[1].Seat != "review" {
		t.Fatalf("promoted workflow = %+v", got)
	}
	if wf.Stages[0].Seat != "build" {
		t.Fatalf("retained workflow mutated: %+v", wf.Stages[0])
	}
}

func TestRebindRetainedWorkSeatDropsStaleSingleWorkerWhenSelectedChangesToWorkThenJudge(t *testing.T) {
	t.Parallel()
	pol := &policyPkg.Policy{Seats: map[string]string{"build": "pi-build", "review": "pi-review", "tricky": "pi-tricky"}}
	retained := &flowgraph.Workflow{Name: "single-worker", Version: 1, Stages: []flowgraph.WorkflowStage{
		{ID: "classify", Kind: "agent", Access: "read_only", Seat: "classify"},
		{ID: "work", Kind: "agent", Access: "write", Seat: "build"},
	}}
	selected := &flowgraph.Workflow{Name: "work-then-judge", Version: 1, Stages: []flowgraph.WorkflowStage{
		{ID: "work", Kind: "agent", Access: "write", Seat: "tricky"},
		{ID: "judge", Kind: "agent", Access: "read_only", Seat: "review"},
	}}
	got, ok, err := rebindRetainedWorkSeat(retained, selected, "tricky", pol)
	if err != nil || ok || got != nil {
		t.Fatalf("rebindRetainedWorkSeat(single-worker -> work-then-judge) = (%v, %v, %v), want (nil, false, nil)", got, ok, err)
	}
}

func TestRebindRetainedWorkSeatRebindsSingleWorkerWhenWorkflowMatches(t *testing.T) {
	t.Parallel()
	pol := &policyPkg.Policy{Seats: map[string]string{"build": "pi-build", "tricky": "pi-tricky"}}
	retained := &flowgraph.Workflow{Name: "single-worker", Version: 1, Stages: []flowgraph.WorkflowStage{
		{ID: "classify", Kind: "agent", Access: "read_only", Seat: "classify"},
		{ID: "work", Kind: "agent", Access: "write", Seat: "build"},
	}}
	selected := &flowgraph.Workflow{Name: "single-worker", Version: 1, Stages: []flowgraph.WorkflowStage{
		{ID: "classify", Kind: "agent", Access: "read_only", Seat: "classify"},
		{ID: "work", Kind: "agent", Access: "write", Seat: "tricky"},
	}}
	got, ok, err := rebindRetainedWorkSeat(retained, selected, "tricky", pol)
	if err != nil || !ok || got == nil {
		t.Fatalf("rebindRetainedWorkSeat(single-worker -> single-worker) = (%v, %v, %v), want non-nil, true, nil", got, ok, err)
	}
	if got.Stages[1].Seat != "tricky" || got.Stages[0].Seat != "classify" {
		t.Fatalf("seats classify=%s work=%s, want classify/tricky", got.Stages[0].Seat, got.Stages[1].Seat)
	}
	if retained.Stages[1].Seat != "build" {
		t.Fatalf("retained snapshot mutated: work seat %s", retained.Stages[1].Seat)
	}
}

func TestRebindRetainedWorkSeatDropsStaleWorkflowVersion(t *testing.T) {
	t.Parallel()
	retained := &flowgraph.Workflow{Name: "single-worker", Version: 1}
	selected := &flowgraph.Workflow{Name: "single-worker", Version: 2}
	if got, ok, err := rebindRetainedWorkSeat(retained, selected, "tricky", nil); got != nil || ok || err != nil {
		t.Fatalf("rebindRetainedWorkSeat(version 1 -> version 2) = (%v, %v, %v), want (nil, false, nil)", got, ok, err)
	}
}

func TestRebindItemWorkSeatRebindsSingleWorker(t *testing.T) {
	t.Parallel()
	w := &flowgraph.Workflow{Name: "single-worker", Version: 1, Stages: []flowgraph.WorkflowStage{
		{ID: "classify", Seat: "classify"}, {ID: "work", Seat: "build"},
	}}
	policy := &policyPkg.Policy{Seats: map[string]string{"tricky": "pi-tricky"}}
	got, err := rebindItemWorkSeat(w, "tricky", policy)
	if err != nil || got.Stages[0].Seat != "classify" || got.Stages[1].Seat != "tricky" || w.Stages[1].Seat != "build" {
		t.Fatalf("rebindItemWorkSeat = (%+v, %v), original stages %+v", got, err, w.Stages)
	}
}
