package main

import (
	"testing"
	"time"
)

func TestRunAttemptFromID(t *testing.T) {
	cases := map[string]int{
		"run-item-x-a3":                      3,
		"run-item-x-a16":                     16,
		"run-item-x-a9-n2-pgr-compliance-1":  9,
		"run-item-x-a14-n2-pgr-compliance-1": 14,
		"run-item-x-a4-n1":                   4,
		"run-item-no-attempt":                0,
	}
	for id, want := range cases {
		if got := runAttemptFromID(id); got != want {
			t.Fatalf("runAttemptFromID(%q) = %d, want %d", id, got, want)
		}
	}
}

func TestTraceDAGReusedRunGetsUniqueNodeAndTrueAttempt(t *testing.T) {
	now := time.Now().UnixMilli()
	planA4 := "run-item-x-a4-n1"
	runs := []storeRun{
		{RunID: planA4, ItemID: "item-x", Node: "plan", Backend: "pi", StartedAtMS: now - 2000, FinishedAtMS: now - 1000, State: "exited"},
		{RunID: "run-item-x-a5-n2", ItemID: "item-x", Node: "work", Backend: "pi", StartedAtMS: now - 900, FinishedAtMS: now, State: "exited"},
	}
	attempts := []itemGraphAttempt{
		{Attempt: 4, Nodes: []itemGraphNode{{ID: "plan", Kind: "agent", State: "exited", Level: 0, Runs: []string{planA4}}}},
		{Attempt: 5, Nodes: []itemGraphNode{
			{ID: "plan", Kind: "agent", State: "exited", Level: 0, Runs: []string{planA4}},
			{ID: "work", Kind: "agent", State: "exited", Level: 1, Runs: []string{"run-item-x-a5-n2"}},
		}},
	}
	dag := (&server{}).buildTraceDAG(runs, attempts, nil, 0, now)

	byID := map[string]traceDagNode{}
	for _, n := range dag.Nodes {
		if _, dup := byID[n.ID]; dup {
			t.Fatalf("duplicate DAG node id %q", n.ID)
		}
		byID[n.ID] = n
	}

	reused, ok := byID["a5-reused-"+planA4]
	if !ok {
		t.Fatalf("missing reused node a5-reused-%s; ids=%v", planA4, byID)
	}
	if reused.RunID != planA4 {
		t.Fatalf("reused node run_id = %q, want real run %q", reused.RunID, planA4)
	}
	if reused.Attempt != 5 || reused.ReusedFromAttempt != 4 {
		t.Fatalf("reused node attempt=%d reused_from_attempt=%d, want 5 and 4", reused.Attempt, reused.ReusedFromAttempt)
	}

	original, ok := byID[planA4]
	if !ok {
		t.Fatalf("missing original node %q", planA4)
	}
	if original.Attempt != 4 || original.ReusedFromAttempt != 0 {
		t.Fatalf("original node attempt=%d reused_from_attempt=%d, want 4 and 0", original.Attempt, original.ReusedFromAttempt)
	}
}

func TestTraceDAGUnplacedRunsKeepTrueAttempt(t *testing.T) {
	now := time.Now().UnixMilli()
	runIDs := []string{
		"run-item-x-a3",
		"run-item-x-a16",
		"run-item-x-a9-n2-pgr-compliance-1",
		"run-item-x-a14-n2-pgr-compliance-1",
	}
	var runs []storeRun
	for _, id := range runIDs {
		runs = append(runs, storeRun{RunID: id, ItemID: "item-x", Node: "verify", Backend: "pi", StartedAtMS: now - 1000, FinishedAtMS: now, State: "exited"})
	}
	dag := (&server{}).buildTraceDAG(runs, nil, nil, 0, now)
	if len(dag.Nodes) != len(runIDs) {
		t.Fatalf("got %d nodes, want %d", len(dag.Nodes), len(runIDs))
	}
	want := map[string]int{
		"run-item-x-a3":                      3,
		"run-item-x-a16":                     16,
		"run-item-x-a9-n2-pgr-compliance-1":  9,
		"run-item-x-a14-n2-pgr-compliance-1": 14,
	}
	for _, n := range dag.Nodes {
		if n.Attempt != want[n.RunID] {
			t.Fatalf("node %q attempt=%d, want %d", n.RunID, n.Attempt, want[n.RunID])
		}
	}
}
