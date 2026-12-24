package planner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestPlanPendingWorkLaneHoldFollowsAbandonedPendingWork pins that unfinished pending work holds
// the single ordinary lane while its run is live or awaits examination or judgment. Refused, ended,
// superseded, and settled pending work releases the lane, so a ready item dispatches onto it.
func TestPlanPendingWorkLaneHoldFollowsAbandonedPendingWork(t *testing.T) {
	t.Parallel()
	livePID := os.Getpid()
	liveStart, err := run.ProcessStart(livePID)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		runState   string
		seat       string
		livePID    bool
		candidate  bool
		finish     bool
		secondLane bool
		newerRun   bool
		settleKind string
		itemState  string
		faultKind  string
		holdKind   string
		wantHeld   bool
	}{
		{name: "gate-failed releases", runState: "gate-failed", seat: "build", candidate: true},
		{name: "timed-out with candidate releases", runState: "timed-out", seat: "build", candidate: true},
		{name: "finished review releases", runState: "exited", seat: "review", candidate: true},
		{name: "finished plan releases", runState: "exited", seat: "plan", candidate: true},
		{name: "finished design releases", runState: "exited", seat: "design", candidate: true},
		{name: "superseded by newer run releases", runState: "exited", seat: "build", candidate: true, newerRun: true},
		{name: "already refused releases", runState: "exited", seat: "build", candidate: true, settleKind: "drain.refusal"},
		{name: "owner-blocked item releases", runState: "exited", seat: "build", candidate: true, itemState: "blocked"},
		{name: "candidate-record-mismatch hold releases", runState: "exited", seat: "build", candidate: true, faultKind: "candidate-record-mismatch"},
		{name: "settle-failed hold releases", runState: "exited", seat: "build", candidate: true, faultKind: "settle-failed"},
		{name: "settle-failed hold with live runner holds", runState: "running", seat: "build", livePID: true, candidate: true, faultKind: "settle-failed", wantHeld: true},
		{name: "backend-window hold releases", runState: "exited", seat: "build", candidate: true, holdKind: "backend-window"},
		{name: "backend-window hold with live runner holds", runState: "running", seat: "build", livePID: true, candidate: true, holdKind: "backend-window", wantHeld: true},
		{name: "intake-source-paused hold releases", runState: "exited", seat: "build", candidate: true, holdKind: "intake-source-paused: generated"},
		{name: "intake-source-paused hold with live runner holds", runState: "running", seat: "build", livePID: true, candidate: true, holdKind: "intake-source-paused: generated", wantHeld: true},
		{name: "condition-wait hold releases", runState: "exited", seat: "build", candidate: true, holdKind: "condition-wait: dependency ready"},
		{name: "condition-wait hold with live runner holds", runState: "running", seat: "build", livePID: true, candidate: true, holdKind: "condition-wait: dependency ready", wantHeld: true},
		{name: "conflict-design hold releases", runState: "exited", seat: "build", candidate: true, holdKind: "conflict-design"},
		{name: "conflict-design hold with live runner holds", runState: "running", seat: "build", livePID: true, candidate: true, holdKind: "conflict-design", wantHeld: true},
		{name: "live runner holds", runState: "running", seat: "build", livePID: true, candidate: true, wantHeld: true},
		{name: "exited build candidate awaiting land holds", runState: "exited", seat: "build", candidate: true, wantHeld: true},
		{name: "stale exited row releases", runState: "exited", seat: "build"},
		{name: "exited finish awaiting examination holds", runState: "exited", seat: "build", finish: true, wantHeld: true},
		{name: "exited finish does not hold a second lane", runState: "exited", seat: "build", finish: true, wantHeld: true, secondLane: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dir := t.TempDir()
			adapterPath := filepath.Join(dir, "bin", "pi")
			if err := os.MkdirAll(filepath.Dir(adapterPath), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
				t.Fatal(err)
			}
			s, err := store.Open(ctx, filepath.Join(dir, "state.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()

			now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
			nowMS := now.UnixMilli()
			const deadPID = 2147483646
			pid, start := deadPID, "start-pend"
			if tc.livePID {
				pid, start = livePID, liveStart
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES('item-pend', 'item-pend', 'in-queue', 'build', 0, ?)`, nowMS); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES('item-queued', 'item-queued', 'in-queue', 'build', 0, ?)`, nowMS); err != nil {
					return err
				}
				if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", "item-queued", map[string]any{"item_id": "item-queued", "state": "in-queue"}, now); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES('run-pend', 'item-pend', 'agy-build', ?, 'lane-1', 'running', ?, 0, 'running', ?, ?)`, tc.seat, nowMS-1000, pid, start); err != nil {
					return err
				}
				if tc.runState != "running" {
					if _, err := tx.Exec(`UPDATE runs SET state=?, finished_at=? WHERE run_id='run-pend'`, tc.runState, nowMS); err != nil {
						return err
					}
				}
				if tc.newerRun {
					if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state) VALUES('run-newer', 'item-pend', 'agy-build', 'build', 'lane-2', 'running', ?, 0, 'running')`, nowMS); err != nil {
						return err
					}
				}
				payload, err := json.Marshal(map[string]any{
					"decision": map[string]any{
						"item_id":     "item-pend",
						"lane_id":     "lane-1",
						"run_request": map[string]any{"run_id": "run-pend", "backend": "agy-build"},
					},
				})
				if err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES(?, 'drain.started', 'run', 'run-pend', ?)`, nowMS, string(payload)); err != nil {
					return err
				}
				if tc.finish {
					code := 0
					if err := runhistory.AppendEffect(tx, run.FinishKind, "run-pend", run.Record{
						RunID: "run-pend", ItemID: "item-pend", LaneID: "lane-1", Backend: "agy-build", Seat: tc.seat,
						State: run.StateExited, ExitCode: &code, StartedAt: now.Add(-time.Second).Format(time.RFC3339), FinishedAt: now.Format(time.RFC3339),
					}, now); err != nil {
						return err
					}
				}
				if tc.candidate {
					if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES(?, 'drain.red-cap', 'run', 'run-pend', '{"candidate":{}}')`, nowMS); err != nil {
						return err
					}
				}
				if tc.settleKind != "" {
					if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES(?, ?, 'run', 'run-pend', '{}')`, nowMS, tc.settleKind); err != nil {
						return err
					}
				}
				if tc.itemState != "" {
					if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-pend'`, tc.itemState); err != nil {
						return err
					}
				}
				if tc.faultKind != "" {
					if err := runhistory.AppendEffectOn(tx, "drain.item-fault", "item", "item-pend", map[string]any{"item_id": "item-pend", "run_id": "run-pend", "reason": tc.faultKind, "detail": "test"}, now); err != nil {
						return err
					}
				}
				if tc.holdKind != "" {
					if _, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at) VALUES(?,?,?,?,?)`, "hold-"+tc.name, "item-pend", "hold", tc.holdKind, nowMS); err != nil {
						return err
					}
				}
				_, err = tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES('lane-1', 'free')`)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			pol := &policyPkg.Policy{
				Root:     dir,
				Backends: map[string]policyPkg.Backend{"agy-build": {Adapter: "bin/pi"}},
				Seats:    map[string]string{"build": "agy-build"},
			}
			lanes := []string{"lane-1"}
			wantLane := "lane-1"
			if tc.secondLane {
				lanes = append(lanes, "lane-2")
				wantLane = "lane-2"
			}
			pass := Pass{Now: now.Format(time.RFC3339Nano), AvailableLanes: &lanes}
			var got Decision
			var held map[string]lanestate.HeldLane
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				var hErr error
				held, hErr = lanestate.HeldByLane(r)
				if hErr != nil {
					return hErr
				}
				envs, rErr := Plan(r, pass, pol, nil)
				if rErr != nil {
					return rErr
				}
				for _, env := range envs {
					var d Decision
					if err := json.Unmarshal(env.Payload, &d); err != nil {
						return err
					}
					if d.ItemID == "item-queued" {
						got = d
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			_, isHeld := held["lane-1"]
			if isHeld != tc.wantHeld {
				t.Fatalf("HeldByLane lane-1 held = %v, want %v (%+v)", isHeld, tc.wantHeld, held["lane-1"])
			}
			if tc.wantHeld && !tc.secondLane {
				if got.Action == drainmodel.ActionDispatch {
					t.Fatalf("item-queued action=%s reason=%s lane=%s, want no dispatch while the pending work holds lane-1", got.Action, got.Reason, got.LaneID)
				}
				return
			}
			if got.Action != drainmodel.ActionDispatch || got.LaneID != wantLane {
				t.Fatalf("item-queued action=%s reason=%s lane=%s, want dispatch on %s", got.Action, got.Reason, got.LaneID, wantLane)
			}
		})
	}
}
