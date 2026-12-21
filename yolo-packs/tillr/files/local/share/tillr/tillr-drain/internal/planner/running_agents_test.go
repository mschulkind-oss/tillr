package planner

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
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

// TestCollectActiveAgentPoolsReleasesIntakePausedTimedOutLandingCall pins the pool
// regression where an unleased, ready workflow still names a timed-out worker because an
// older landing call parked its session. Intake pause means there is no handoff to resume;
// the stale run must not occupy the ordinary pool's fifth berth. A genuine clean-exit
// handoff, on the other hand, keeps its place between nodes.
func TestCollectActiveAgentPoolsReleasesIntakePausedTimedOutLandingCall(t *testing.T) {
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
	const abandonedItem = "item-abandoned-land"
	const abandonedRun = "run-item-abandoned-land"
	const handoffItem = "item-clean-handoff"
	const handoffRun = "run-item-clean-handoff"
	liveRuns := map[string]bool{}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 1; i <= 4; i++ {
			itemID := "item-live-" + string(rune('0'+i))
			runID := "run-" + itemID
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'build', 0, ?)`, itemID, itemID, nowMS); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES(?, ?, 'agy-build', 'build', ?, 'running', ?, 0, 'running', 0, '')`, runID, itemID, itemID, nowMS-1000); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?, 'leased', ?, ?)`, itemID, runID, nowMS+60000); err != nil {
				return err
			}
			liveRuns[runID] = true
		}
		for _, spec := range []struct {
			itemID string
			runID  string
			state  string
			cause  string
		}{
			{abandonedItem, abandonedRun, run.StateTimedOut, run.EndLeaseReclaimed},
			{handoffItem, handoffRun, run.StateExited, run.EndNormalExit},
		} {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'build', 0, ?)`, spec.itemID, spec.itemID, nowMS); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES(?, ?, 'agy-build', 'build', ?, 'running', ?, 0, 'running', 0, '')`, spec.runID, spec.itemID, spec.itemID, nowMS-2000); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE runs SET state = ?, exit_code = NULL, end_cause = ?, finished_at = ? WHERE run_id = ?`, spec.state, spec.cause, nowMS, spec.runID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO dispatches(decision_id, item_id, action, reason, dispatched_at) VALUES(?, ?, 'hold', ?, ?)`, "hold-abandoned", abandonedItem, "intake-source-paused: generated", nowMS); err != nil {
			return err
		}
		callID := "call-older-parked-land"
		_, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES(?, 'call.offered', 'call', ?, ?)`, nowMS-3000, callID, `{"run_id":"`+abandonedRun+`","item_id":"`+abandonedItem+`"}`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	workflow := func() *flowgraph.Workflow {
		return &flowgraph.Workflow{
			Name: "build-review", Version: 1,
			Stages: []flowgraph.WorkflowStage{{ID: "build", Seat: "build", Access: "write"}, {ID: "review", Seat: "review", Access: "read"}},
			Edges:  []flowgraph.WorkflowEdge{{From: "build", To: "review"}},
		}
	}
	workFor := func(itemID, runID string) *PendingWork {
		return &PendingWork{Ready: true, Decision: Decision{
			ItemID: itemID, LaneID: itemID, Seat: "build", Workflow: workflow(),
			RunRequest: &run.Request{ItemID: itemID, RunID: runID, Backend: "agy-build", Seat: "build"},
		}}
	}
	collect := func(t *testing.T, works map[string]*PendingWork) map[string]string {
		t.Helper()
		var ordinary map[string]string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			ordinary, _, err = CollectActiveAgentPools(r, now, works, nil, nil, liveRuns)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ordinary
	}

	ordinary := collect(t, map[string]*PendingWork{abandonedItem: workFor(abandonedItem, abandonedRun)})
	if len(ordinary) != 4 {
		t.Fatalf("intake-paused timed-out parked land call holds ghost berth: active ordinary runs = %v, want 4 live workers", ordinary)
	}
	if _, held := ordinary[abandonedRun]; held {
		t.Fatalf("abandoned timed-out run %s still holds an ordinary berth", abandonedRun)
	}

	ordinary = collect(t, map[string]*PendingWork{handoffItem: workFor(handoffItem, handoffRun)})
	if _, held := ordinary[handoffRun]; !held {
		t.Fatalf("genuine clean-exit handoff %s lost its fifth ordinary berth", handoffRun)
	}
	if len(ordinary) != 5 {
		t.Fatalf("genuine clean-exit handoff changed ordinary occupancy to %d, want 5", len(ordinary))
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

// TestCollectActiveAgentPoolsHoldsNoBerthForUnleasedItemBehindMilestoneCutoff pins that an
// unleased ready workflow item ranked behind the active milestone cutoff holds no ordinary
// berth: the planner holds it (held behind milestone cutoff), so its dormant node must not
// steal a berth from dispatchable work. An item at or ahead of the cutoff, and every item
// once the cutoff is cleared, keep the berth; a live leased run keeps it regardless.
func TestCollectActiveAgentPoolsHoldsNoBerthForUnleasedItemBehindMilestoneCutoff(t *testing.T) {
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
	cases := []struct {
		itemID string
		rank   string
		leased bool
	}{
		{"item-ahead", "r-00050", false},
		{"item-cutoff", "r-00090", false},
		{"item-behind", "r-00860", false},
		{"item-behind-leased", "r-00861", true},
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key, value_json, source, updated_at, updated_by) VALUES(?, ?, 'operator', '', 'test')`,
			heavy.CutoffKey, `{"target":"item-cutoff","kind":"item","rank":"r-00090","item_id":"item-cutoff"}`); err != nil {
			return err
		}
		for _, tc := range cases {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, rank, seat, express, updated_at) VALUES(?, ?, 'in-queue', ?, 'build', 0, ?)`, tc.itemID, tc.itemID, tc.rank, nowMS); err != nil {
				return err
			}
			if tc.leased {
				if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?, 'leased', ?, ?)`, tc.itemID, "run-"+tc.itemID, nowMS+60000); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	works := map[string]*PendingWork{}
	for _, tc := range cases {
		works[tc.itemID] = &PendingWork{Ready: true, Decision: Decision{
			ItemID: tc.itemID, LaneID: tc.itemID, Seat: "build",
			Workflow: &flowgraph.Workflow{
				Name: "build-review", Version: 1,
				Stages: []flowgraph.WorkflowStage{{ID: "build", Seat: "build", Access: "write"}, {ID: "review", Seat: "review", Access: "read"}},
				Edges:  []flowgraph.WorkflowEdge{{From: "build", To: "review"}},
			},
			RunRequest: &run.Request{ItemID: tc.itemID, RunID: "run-" + tc.itemID, Backend: "agy-build", Seat: "build"},
		}}
	}

	wantHolds := map[string]bool{"item-ahead": true, "item-cutoff": true, "item-behind": false, "item-behind-leased": true}
	check := func(t *testing.T, want map[string]bool) {
		t.Helper()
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
			if held != want[tc.itemID] {
				t.Errorf("%s holds ordinary berth = %v, want %v", tc.itemID, held, want[tc.itemID])
			}
		}
	}
	t.Run("cutoff set", func(t *testing.T) { check(t, wantHolds) })

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM drain_runtime_config WHERE key = ?`, heavy.CutoffKey)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Run("cutoff cleared", func(t *testing.T) {
		check(t, map[string]bool{"item-ahead": true, "item-cutoff": true, "item-behind": true, "item-behind-leased": true})
	})
}
