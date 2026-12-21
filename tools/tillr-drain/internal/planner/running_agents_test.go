package planner

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestCollectActiveAgentPoolsHoldsBerthOnlyForCleanlyHandedOffNodes pins that an
// unleased workflow item whose current node ended uncleanly (timed out, interrupted,
// failed to start, or had its lease reclaimed) holds no ordinary berth, so dead items
// cannot starve the pool, while a node that exited (with any code, cleanly ended) keeps
// its berth across the handoff.
func TestCollectActiveAgentPoolsHoldsBerthOnlyForCleanlyHandedOffNodes(t *testing.T) {
	// Not parallel: it installs the paused-work hook that drain normally registers.
	prevPaused := pausedPendingWorkFn
	RegisterPausedPendingWork(func(*store.Reader, *PendingWork) (bool, error) { return false, nil })
	t.Cleanup(func() { pausedPendingWorkFn = prevPaused })
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	exit0, exit1 := 0, 1
	cases := []struct {
		itemID    string
		state     string
		exitCode  *int
		endCause  string
		wantHolds bool
	}{
		{"item-timed-out", run.StateTimedOut, nil, run.EndLeaseReclaimed, false},
		{"item-interrupted", run.StateInterrupted, nil, run.EndInterrupted, false},
		{"item-failed-start", run.StateFailedToStart, nil, run.EndFailedToStart, false},
		{"item-reclaimed-exit0", run.StateExited, &exit0, run.EndLeaseReclaimed, false},
		{"item-exit-nonzero", run.StateExited, &exit1, run.EndNormalExit, true},
		{"item-clean-exit", run.StateExited, &exit0, run.EndNormalExit, true},
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, tc := range cases {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'build', 0, ?)`, tc.itemID, tc.itemID, nowMS); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES(?, ?, 'agy-build', 'build', ?, 'running', ?, 0, 'running', 0, '')`, "run-"+tc.itemID, tc.itemID, tc.itemID, nowMS-1000); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE runs SET state=?, exit_code=?, end_cause=?, finished_at=? WHERE run_id=?`, tc.state, tc.exitCode, tc.endCause, nowMS, "run-"+tc.itemID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	works := map[string]*PendingWork{}
	for _, tc := range cases {
		runID := "run-" + tc.itemID
		works[tc.itemID] = &PendingWork{Decision: Decision{
			ItemID: tc.itemID, LaneID: tc.itemID, Seat: "build",
			Workflow: &flowgraph.Workflow{
				Name: "build-review", Version: 1,
				Stages: []flowgraph.WorkflowStage{{ID: "build", Seat: "build", Access: "write"}, {ID: "review", Seat: "review", Access: "read"}},
				Edges:  []flowgraph.WorkflowEdge{{From: "build", To: "review"}},
			},
			RunRequest: &run.Request{ItemID: tc.itemID, RunID: runID, Backend: "agy-build", Seat: "build"},
		}}
	}

	var ordinary map[string]string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		ordinary, _, rErr = CollectActiveAgentPools(r, now, works, nil, nil, map[string]bool{})
		return rErr
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		_, held := ordinary["run-"+tc.itemID]
		if held != tc.wantHolds {
			t.Errorf("%s (state=%s end_cause=%s) holds ordinary berth = %v, want %v", tc.itemID, tc.state, tc.endCause, held, tc.wantHolds)
		}
	}
}

// TestUnleasedDesignBlockedOnOpenOwnerQuestionReleasesBerth pins that an unleased ready
// item blocked on the design waiter with an open owner question holds no pool berth. The
// design seat must be able to dispatch on the next pass, so the item's run cannot keep
// an ordinary berth while it waits for the answer.
func TestUnleasedDesignBlockedOnOpenOwnerQuestionReleasesBerth(t *testing.T) {
	prevPaused := pausedPendingWorkFn
	RegisterPausedPendingWork(func(*store.Reader, *PendingWork) (bool, error) { return false, nil })
	t.Cleanup(func() { pausedPendingWorkFn = prevPaused })
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	const itemID = "item-tillr-storage-t1"
	const runID = "run-item-tillr-storage-t1-a7-n2"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'build', 0, ?)`, itemID, itemID, nowMS); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on=? WHERE item_id=?`, `{"waiter":"design","reason":"OQ-TS1 is open"}`, itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_question_waits(item_id, ref_key, doc_path, question_id, heading_slug, quoted_question, section_sha256, reason, source) VALUES(?, 'OQ-TS1', 'docs/design/storage.md', 'OQ-TS1', '', '', '', 'needs owner answer', 'state')`, itemID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES(?, ?, 'agy-build', 'build', ?, 'running', ?, 0, 'running', 0, '')`, runID, itemID, itemID, nowMS-1000)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	works := map[string]*PendingWork{itemID: {Ready: true, Decision: Decision{
		ItemID: itemID, LaneID: itemID, Seat: "build",
		Workflow: &flowgraph.Workflow{
			Name: "build-review", Version: 1,
			Stages: []flowgraph.WorkflowStage{{ID: "build", Seat: "build", Access: "write"}, {ID: "review", Seat: "review", Access: "read"}},
			Edges:  []flowgraph.WorkflowEdge{{From: "build", To: "review"}},
		},
		RunRequest: &run.Request{ItemID: itemID, RunID: runID, Backend: "agy-build", Seat: "build"},
	}}}

	var ordinary map[string]string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		ordinary, _, rErr = CollectActiveAgentPools(r, now, works, nil, nil, map[string]bool{})
		return rErr
	}); err != nil {
		t.Fatal(err)
	}
	if _, held := ordinary[runID]; held {
		t.Errorf("%s holds ordinary berth while blocked on design with an open owner question; want released", itemID)
	}
}
