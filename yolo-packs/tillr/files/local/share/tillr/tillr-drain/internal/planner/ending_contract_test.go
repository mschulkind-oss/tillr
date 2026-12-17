package planner_test

import (
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
)

// TestEndingContractStampedOnAgentRequest pins the drain half of the launch: an agent
// node's resolved ending rides its run.request, and a command node carries none.
func TestEndingContractStampedOnAgentRequest(t *testing.T) {
	t.Parallel()

	wf := &workflow.Workflow{
		Name:    "work-then-judge",
		Version: 1,
		Stages: []workflow.WorkflowStage{
			{ID: "work", Kind: "agent", Access: "write", Seat: "build", Ending: "land"},
			{ID: "judge", Kind: "agent", Access: "read_only", Seat: "review", Ending: "verdict"},
			{ID: "gate", Kind: "command", Seat: "", Command: []string{"true"}},
		},
	}
	for _, tc := range []struct {
		node      int
		wantKind  string
		wantTools []string
	}{
		{0, "land", []string{"land", "obstacle"}},
		{1, "verdict", []string{"verdict", "obstacle"}},
	} {
		req := &run.Request{RunID: "run-ending-stamp", Backend: "pi", Command: []string{"bin/pi"}}
		planner.StampDecisionRequest(planner.Decision{Workflow: wf, NodeIndex: tc.node, Seat: wf.Stages[tc.node].Seat}, req)
		if req.EndingContract == "" {
			t.Fatalf("stage %d: EndingContract is empty, want the resolved %s contract", tc.node, tc.wantKind)
		}
		var got workflow.EndingContract
		if err := json.Unmarshal([]byte(req.EndingContract), &got); err != nil {
			t.Fatalf("stage %d: EndingContract is not JSON: %v", tc.node, err)
		}
		if string(got.Kind) != tc.wantKind || len(got.RequiredTools) != len(tc.wantTools) || got.RequiredTools[0] != tc.wantTools[0] {
			t.Fatalf("stage %d: EndingContract = %+v, want kind %s tools %v", tc.node, got, tc.wantKind, tc.wantTools)
		}
		if got.MaxNudges != workflow.DefaultMaxNudges {
			t.Fatalf("stage %d: max_nudges = %d, want %d", tc.node, got.MaxNudges, workflow.DefaultMaxNudges)
		}
	}

	command := &run.Request{RunID: "run-ending-command", Backend: "command", Command: []string{"true"}}
	planner.StampDecisionRequest(planner.Decision{Workflow: wf, NodeIndex: 2}, command)
	if command.EndingContract != "" {
		t.Fatalf("command node EndingContract = %q, want none", command.EndingContract)
	}
}
