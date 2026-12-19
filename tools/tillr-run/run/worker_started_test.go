package run_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// handOffRequest is one run of a workflow on lane-hand, named by its node and attempt.
func handOffRequest(runID, node string, attempt int, command []string) run.Request {
	return run.Request{
		RunID: runID, ItemID: "item-hand", LaneID: "lane-hand", Backend: "fixture",
		Workflow: "wf-hand", Node: node, Attempt: attempt,
		Command: command, WorkingDir: ".",
	}
}

// startedEndedRun answers the ended_run_id a run's run.worker-started event carries, and
// whether such an event exists at all.
func startedEndedRun(t *testing.T, s *store.Store, runID string) (string, bool) {
	t.Helper()
	events, err := eventsOf(t, s)
	if err != nil {
		t.Fatalf("reading the events failed: %v", err)
	}
	for _, e := range events {
		if e.Kind != run.WorkerStartedKind {
			continue
		}
		var body struct {
			RunID      string `json:"run_id"`
			EndedRunID string `json:"ended_run_id"`
		}
		if err := json.Unmarshal(e.Payload, &body); err != nil {
			t.Fatalf("reading a %s event failed: %v", run.WorkerStartedKind, err)
		}
		if body.RunID == runID {
			return body.EndedRunID, true
		}
	}
	return "", false
}

// The drain claims the next node before it dispatches the worker. The exec claim that
// follows refreshes that allocation, so the start must still name the run that held the lane.
func TestWorkerStartedNamesCleanPredecessor(t *testing.T) {
	for _, tc := range []struct {
		name     string
		command  []string
		nodeB    string
		attemptB int
		want     string
	}{
		{"clean hand-off", []string{"/bin/true"}, "n2", 1, "run-a"},
		{"nonzero predecessor exit", []string{"/bin/sh", "-c", "exit 7"}, "n2", 1, ""},
		{"same node", []string{"/bin/true"}, "n1", 1, ""},
		{"different attempt", []string{"/bin/true"}, "n2", 2, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, root := leaseFixture(t)
			opts := run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()}
			if _, err := run.Exec(context.Background(), s, handOffRequest("run-a", "n1", 1, tc.command), opts); err != nil {
				t.Fatalf("Exec run-a: %v", err)
			}
			b := handOffRequest("run-b", tc.nodeB, tc.attemptB, []string{"/bin/true"})
			if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
				_, err := run.ClaimLease(context.Background(), tx, b, "lane-hand", time.Now().UTC())
				return err
			}); err != nil {
				t.Fatalf("claiming run-b: %v", err)
			}
			if _, err := run.Exec(context.Background(), s, b, opts); err != nil {
				t.Fatalf("Exec run-b: %v", err)
			}
			got, found := startedEndedRun(t, s, "run-b")
			if !found {
				t.Fatal("run-b wrote no run.worker-started event")
			}
			if got != tc.want {
				t.Errorf("run-b ended_run_id %q, want %q", got, tc.want)
			}
		})
	}
}
