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
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestCollectOccupancyExcludesFinishedAndDeadPIDRunsFromPoolCaps pins that a
// finished exited-0 run and a stale run whose runner PID is dead hold no
// ordinary or express berth, so they cannot block dispatch on the pool cap.
func TestCollectOccupancyExcludesFinishedAndDeadPIDRunsFromPoolCaps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	staleMS := now.Add(-72 * time.Hour).UnixMilli()
	leaseUntil := now.Add(5 * time.Minute).UnixMilli()
	const deadPID = 2147483646
	exit0 := 0
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, item := range []struct {
			id      string
			express int
		}{{"item-fin", 0}, {"item-stale", 0}, {"item-exp-fin", 1}, {"item-exp-stale", 1}} {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'build', ?, ?)`, item.id, item.id, item.express, nowMS); err != nil {
				return err
			}
			lane := item.id
			run := "run-" + item.id
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?, ?, ?, ?)`, lane, drainmodel.LaneStateLeased, run, leaseUntil); err != nil {
				return err
			}
		}
		// Finished: the process exited 0 and the record says so, but the lane lease remains.
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES('run-item-fin', 'item-fin', 'agy-build', 'build', 'item-fin', 'running', ?, 0, 'running', ?, 'start-fin')`, nowMS-1000, deadPID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET state='exited', exit_code=?, machine_state='succeeded', finished_at=? WHERE run_id='run-item-fin'`, exit0, nowMS); err != nil {
			return err
		}
		// Stale: still marked running, but its runner PID is dead and the run began days ago.
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES('run-item-stale', 'item-stale', 'agy-build', 'build', 'item-stale', 'running', ?, 0, 'running', ?, 'start-stale')`, staleMS, deadPID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES('run-item-exp-fin', 'item-exp-fin', 'agy-build', 'build', 'item-exp-fin', 'running', ?, 0, 'running', ?, 'start-exp-fin')`, nowMS-1000, deadPID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET state='exited', exit_code=?, machine_state='succeeded', finished_at=? WHERE run_id='run-item-exp-fin'`, exit0, nowMS); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES('run-item-exp-stale', 'item-exp-stale', 'agy-build', 'build', 'item-exp-stale', 'running', ?, 0, 'running', ?, 'start-exp-stale')`, staleMS, deadPID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var snap OccupancySnapshot
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		snap, rErr = CollectOccupancySnapshot(r, now, nil, nil, map[string]bool{"item-exp-fin": true, "item-exp-stale": true}, true, nil, map[string]bool{})
		return rErr
	}); err != nil {
		t.Fatal(err)
	}
	if len(snap.Ordinary) != 0 {
		t.Fatalf("finished or dead-PID stale runs hold ordinary berths: %v", snap.Ordinary)
	}
	if len(snap.Express) != 0 {
		t.Fatalf("finished or dead-PID stale runs hold express berths: %v", snap.Express)
	}
}

// TestPlanDispatchesWithIdleDocumentDeskLeasesAtPoolCapacity pins that document
// desks keep their held lane leases without consuming ordinary running-agent capacity
// after their workers are gone.
func TestPlanDispatchesWithIdleDocumentDeskLeasesAtPoolCapacity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	dir := t.TempDir()
	adapterPath := filepath.Join(dir, "bin", "pi")
	if err := os.MkdirAll(filepath.Dir(adapterPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	leaseUntil := now.Add(5 * time.Minute).UnixMilli()
	const deadPID = 2147483646
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 5; i++ {
			itemID := "comment-design-" + string(rune('a'+i))
			lane := "desk-idle-" + string(rune('a'+i))
			runID := "run-" + itemID
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'design', 0, ?)`, itemID, itemID, nowMS); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id=?`, itemID); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?, ?, ?, ?)`, lane, drainmodel.LaneStateLeased, runID, leaseUntil); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES(?, ?, 'agy-design', 'design', ?, 'running', ?, 0, 'running', ?, ?)`, runID, itemID, lane, nowMS-1000, deadPID, "dead-start"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES('item-queued', 'Queued build', 'in-queue', 'build', 0, ?)`, nowMS); err != nil {
			return err
		}
		if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", "item-queued", map[string]any{"item_id": "item-queued", "state": "in-queue"}, now); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES('lane-1', 'free')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	pol := &policyPkg.Policy{
		Root: dir,
		Backends: map[string]policyPkg.Backend{
			"agy-build":  {Adapter: "bin/pi"},
			"agy-design": {Adapter: "bin/pi"},
		},
		Seats: map[string]string{"build": "agy-build", "design": "agy-design"},
	}
	lanes := []string{"lane-1"}
	pass := Pass{Now: now.Format(time.RFC3339Nano), ItemWorktrees: true, AvailableLanes: &lanes, LiveRunIDs: map[string]bool{}}
	var got Decision
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		snap, err := CollectOccupancySnapshot(r, now, nil, nil, nil, true, nil, map[string]bool{})
		if err != nil {
			return err
		}
		for runID, active := range snap.Runs {
			if active.Pool == "desk" {
				t.Fatalf("idle held desk entered occupancy as %s: %+v", runID, active)
			}
		}
		held, err := readLanes(r, now)
		if err != nil {
			return err
		}
		for i := 0; i < 5; i++ {
			lane := "desk-idle-" + string(rune('a'+i))
			if !held[lane] {
				t.Fatalf("idle document desk %s lost its held lane lease", lane)
			}
		}
		envs, err := Plan(r, pass, pol, nil)
		if err != nil {
			return err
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
	if got.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-queued = %+v, want dispatch: idle held desks must not consume the 1/1 ordinary cap", got)
	}
	if got.CapHold == "ordinary pool cap (5/1)" {
		t.Fatal("idle document desk leases still surfaced as ordinary pool capacity")
	}
}

// TestPlanDispatchesWhileOnlyFinishedAndDeadPIDRunsHoldOrdinaryLane pins that a
// Plan pass dispatches a ready item onto the only ordinary lane when the sole
// other leases belong to an already-exited run and a stale dead-PID run, and
// that a live runner on the same lane still holds the cap.
func TestPlanDispatchesWhileOnlyFinishedAndDeadPIDRunsHoldOrdinaryLane(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		liveRun  bool
		wantHold bool
	}{
		{name: "finished and stale runs free the berth", liveRun: false, wantHold: false},
		{name: "live runner keeps the berth", liveRun: true, wantHold: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()

			dir := t.TempDir()
			adapterPath := filepath.Join(dir, "bin", "pi")
			if err := os.MkdirAll(filepath.Dir(adapterPath), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
				t.Fatal(err)
			}

			now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
			nowMS := now.UnixMilli()
			staleMS := now.Add(-72 * time.Hour).UnixMilli()
			leaseUntil := now.Add(5 * time.Minute).UnixMilli()
			const deadPID = 2147483646
			livePID := os.Getpid()
			liveStart, err := run.ProcessStart(livePID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				for _, id := range []string{"item-fin", "item-stale", "item-queued"} {
					if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'build', 0, ?)`, id, id, nowMS); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES('run-item-fin', 'item-fin', 'agy-build', 'build', 'item-fin', 'running', ?, 0, 'running', ?, 'start-fin')`, nowMS-1000, deadPID); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE runs SET state='exited', exit_code=0, machine_state='succeeded', finished_at=? WHERE run_id='run-item-fin'`, nowMS); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-fin', ?, 'run-item-fin', ?)`, drainmodel.LaneStateLeased, leaseUntil); err != nil {
					return err
				}
				stalePID, staleStart := deadPID, "start-stale"
				if tc.liveRun {
					stalePID, staleStart = livePID, liveStart
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES('run-item-stale', 'item-stale', 'agy-build', 'build', 'item-stale', 'running', ?, 0, 'running', ?, ?)`, staleMS, stalePID, staleStart); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-stale', ?, 'run-item-stale', ?)`, drainmodel.LaneStateLeased, leaseUntil); err != nil {
					return err
				}
				if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", "item-queued", map[string]any{"item_id": "item-queued", "state": "in-queue"}, now); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES('lane-1', 'free')`)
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
			pass := Pass{Now: now.Format(time.RFC3339Nano), ItemWorktrees: true, AvailableLanes: &lanes}
			var got Decision
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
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
			if tc.wantHold {
				if got.Action != drainmodel.ActionHold || got.Reason != drainmodel.ReasonAgentLimit {
					t.Fatalf("item-queued = %+v, want hold/%s with a live runner", got, drainmodel.ReasonAgentLimit)
				}
				return
			}
			if got.Action != drainmodel.ActionDispatch {
				t.Fatalf("item-queued = %+v, want dispatch when finished and dead-PID runs hold no berth", got)
			}
		})
	}
}

// TestPlanDispatchesExpressWhileOnlyFinishedAndDeadPIDRunsHoldExpressLane pins
// that a Plan pass dispatches a ready express item when the express pool's only
// other berths belong to an already-exited express run and a stale dead-PID
// express run, and that a live express runner still holds the express cap.
func TestPlanDispatchesExpressWhileOnlyFinishedAndDeadPIDRunsHoldExpressLane(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		liveRun  bool
		wantHold bool
	}{
		{name: "finished and stale express runs free the berth", liveRun: false, wantHold: false},
		{name: "live express runner keeps the berth", liveRun: true, wantHold: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()

			dir := t.TempDir()
			adapterPath := filepath.Join(dir, "bin", "pi")
			if err := os.MkdirAll(filepath.Dir(adapterPath), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
				t.Fatal(err)
			}

			now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
			nowMS := now.UnixMilli()
			staleMS := now.Add(-72 * time.Hour).UnixMilli()
			leaseUntil := now.Add(5 * time.Minute).UnixMilli()
			const deadPID = 2147483646
			livePID := os.Getpid()
			liveStart, err := run.ProcessStart(livePID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				for _, id := range []string{"item-exp-fin", "item-exp-stale", "item-exp-queued"} {
					if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'build', 1, ?)`, id, id, nowMS); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES('run-item-exp-fin', 'item-exp-fin', 'agy-build', 'build', 'item-exp-fin', 'running', ?, 0, 'running', ?, 'start-exp-fin')`, nowMS-1000, deadPID); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE runs SET state='exited', exit_code=0, machine_state='succeeded', finished_at=? WHERE run_id='run-item-exp-fin'`, nowMS); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-exp-fin', ?, 'run-item-exp-fin', ?)`, drainmodel.LaneStateLeased, leaseUntil); err != nil {
					return err
				}
				stalePID, staleStart := deadPID, "start-exp-stale"
				if tc.liveRun {
					stalePID, staleStart = livePID, liveStart
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES('run-item-exp-stale', 'item-exp-stale', 'agy-build', 'build', 'item-exp-stale', 'running', ?, 0, 'running', ?, ?)`, staleMS, stalePID, staleStart); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-exp-stale', ?, 'run-item-exp-stale', ?)`, drainmodel.LaneStateLeased, leaseUntil); err != nil {
					return err
				}
				if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", "item-exp-queued", map[string]any{"item_id": "item-exp-queued", "state": "in-queue", "express": 1}, now); err != nil {
					return err
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			pol := &policyPkg.Policy{
				Root:     dir,
				Backends: map[string]policyPkg.Backend{"agy-build": {Adapter: "bin/pi"}},
				Seats:    map[string]string{"build": "agy-build"},
			}
			// No ordinary lanes: express work is bounded by its own express cap alone.
			lanes := []string{}
			pass := Pass{Now: now.Format(time.RFC3339Nano), ItemWorktrees: true, AvailableLanes: &lanes, ExpressLimit: 1, ExpressLimitSet: true}
			var got Decision
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				envs, rErr := Plan(r, pass, pol, nil)
				if rErr != nil {
					return rErr
				}
				for _, env := range envs {
					var d Decision
					if err := json.Unmarshal(env.Payload, &d); err != nil {
						return err
					}
					if d.ItemID == "item-exp-queued" {
						got = d
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if tc.wantHold {
				if got.Action != drainmodel.ActionHold || got.Reason != drainmodel.ReasonAgentLimit {
					t.Fatalf("item-exp-queued action=%s reason=%s lane=%q, want hold/%s with a live express runner", got.Action, got.Reason, got.LaneID, drainmodel.ReasonAgentLimit)
				}
				return
			}
			if got.Action != drainmodel.ActionDispatch {
				t.Fatalf("item-exp-queued = %+v, want dispatch when finished and dead-PID express runs hold no berth", got)
			}
		})
	}
}

// TestPlanCountsLiveStaleHeldAndForeignDomainWorkersAgainstMaxAgents pins that
// an already-running live ordinary worker is counted against --max-agents even
// when the item has a stale-base/owner-waiting hold or belongs to another loop
// domain whose PID cannot be probed in local /proc, preventing over-cap 3/2
// dispatch.
func TestPlanCountsLiveStaleHeldAndForeignDomainWorkersAgainstMaxAgents(t *testing.T) {
	t.Parallel()
	here, err := presence.CurrentOwner()
	if err != nil || here == nil {
		t.Fatalf("presence.CurrentOwner() = %v, %v", here, err)
	}
	livePID := os.Getpid()
	liveStart, err := run.ProcessStart(livePID)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		mode string
	}{
		{name: "live runner with stale-base hold", mode: "stale-base"},
		{name: "live runner with owner-wait blocked state", mode: "owner-wait"},
		{name: "foreign-domain live worker", mode: "foreign-domain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()

			dir := t.TempDir()
			adapterPath := filepath.Join(dir, "bin", "pi")
			if err := os.MkdirAll(filepath.Dir(adapterPath), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
				t.Fatal(err)
			}

			now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
			nowMS := now.UnixMilli()
			const existingID = "item-request-c782eabc01"
			const existingRunID = "run-item-request-c782eabc01-a1-n2"
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, 'Existing build', 'in-queue', 'build', 0, ?)`, existingID, nowMS); err != nil {
					return err
				}
				for _, id := range []string{"item-plan-1", "item-plan-2", "item-plan-3"} {
					if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'build', 0, ?)`, id, id, nowMS); err != nil {
						return err
					}
					if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", id, map[string]any{"item_id": id, "state": "in-queue"}, now); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?, ?, ?, NULL)`, existingID, drainmodel.LaneStateLeased, existingRunID); err != nil {
					return err
				}
				pid, start := livePID, liveStart
				if tc.mode == "foreign-domain" {
					pid, start = 2147483646, "foreign-start"
					otherOwner := *here
					otherOwner.Domain = here.Domain + "-other"
					if err := runhistory.AppendEffectOn(tx, runhistory.DispatchStartedKind, "run", existingRunID, map[string]any{
						"loop_owner": otherOwner,
						"decision": map[string]any{
							"item_id": existingID,
							"lane_id": existingID,
							"action":  drainmodel.ActionDispatch,
							"attempt": 1,
							"run_request": map[string]any{
								"run_id":  existingRunID,
								"item_id": existingID,
								"lane_id": existingID,
								"backend": "agy-build",
							},
						},
					}, now); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES(?, ?, 'agy-build', 'build', ?, 'running', ?, 0, 'running', ?, ?)`, existingRunID, existingID, existingID, nowMS, pid, start); err != nil {
					return err
				}
				switch tc.mode {
				case "stale-base":
					if err := runhistory.AppendEffectOn(tx, runhistory.ItemFaultKind, "item", existingID, map[string]any{
						"item_id": existingID,
						"run_id":  existingRunID,
						"reason":  drainmodel.ReasonStaleBase,
					}, now); err != nil {
						return err
					}
				case "owner-wait":
					if _, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on='{"waiter":"owner","reason":"needs a decision"}' WHERE item_id=?`, existingID); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			pol := &policyPkg.Policy{
				Root:     dir,
				Backends: map[string]policyPkg.Backend{"agy-build": {Adapter: "bin/pi"}},
				Seats:    map[string]string{"build": "agy-build"},
			}
			// --max-agents 2
			lanes := []string{"lane-1", "lane-2"}
			pass := Pass{Now: now.Format(time.RFC3339Nano), ItemWorktrees: true, AvailableLanes: &lanes}
			dispatched := 0
			holds := map[string]Decision{}
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				envs, rErr := Plan(r, pass, pol, nil)
				if rErr != nil {
					return rErr
				}
				for _, env := range envs {
					var d Decision
					if err := json.Unmarshal(env.Payload, &d); err != nil {
						return err
					}
					if d.Action == drainmodel.ActionDispatch {
						dispatched++
					}
					holds[d.ItemID] = d
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if dispatched != 1 {
				t.Fatalf("dispatched = %d, want 1 (existing live worker + 1 new = 2/2 cap); decisions=%+v", dispatched, holds)
			}
			for _, id := range []string{"item-plan-2", "item-plan-3"} {
				d := holds[id]
				if d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonAgentLimit || d.CapHold != "ordinary pool cap (2/2)" {
					t.Fatalf("%s = %+v, want hold/agent-limit ordinary pool cap (2/2)", id, d)
				}
			}
		})
	}
}
