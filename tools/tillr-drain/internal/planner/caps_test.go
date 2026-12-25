package planner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCollectOccupancySnapshotCountsBlockedConflictLeasesOnRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	leaseUntil := now.Add(5 * time.Minute).UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES('item-blocked', 'Blocked conflict', 'in-queue', 'design', 0, ?)`, nowMS); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-blocked'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-blocked', ?, 'run-conflict-1', ?)`, drainmodel.LaneStateLeased, leaseUntil); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at) VALUES('run-conflict-1', 'item-blocked', 'agy-designer', 'design', 'item-blocked', 'running', ?, 0)`, nowMS); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES('item-exp-blocked', 'Express blocked', 'in-queue', 'build', 1, ?)`, nowMS); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-exp-blocked'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-exp-blocked', ?, 'run-exp-1', ?)`, drainmodel.LaneStateLeased, leaseUntil); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at) VALUES('run-exp-1', 'item-exp-blocked', 'agy-build', 'build', 'item-exp-blocked', 'running', ?, 0)`, nowMS); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var snap OccupancySnapshot
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		// Simulate loop restart: works and byRun are nil, so leases are read directly from store.
		// The blocked conflict workers are live processes (their run IDs are marked live), so they keep their berths.
		liveRuns := map[string]bool{"run-conflict-1": true, "run-exp-1": true}
		snap, rErr = CollectOccupancySnapshot(r, now, nil, nil, map[string]bool{"item-exp-blocked": true}, true, []ActiveRun{
			{RunID: "triage-1", LaneID: "triage-1", ItemID: "alrt-1", Backend: "agy-build", Seat: "triage", Pool: "triage"},
		}, liveRuns)
		return rErr
	}); err != nil {
		t.Fatal(err)
	}

	if snap.Ordinary["run-conflict-1"] != "item-blocked" {
		t.Fatalf("Ordinary = %v, want run-conflict-1 -> item-blocked", snap.Ordinary)
	}
	if snap.Express["run-exp-1"] != "item-exp-blocked" {
		t.Fatalf("Express = %v, want run-exp-1 -> item-exp-blocked", snap.Express)
	}
	if snap.ByBackend["agy-designer"] != 1 {
		t.Fatalf("ByBackend[agy-designer] = %d, want 1", snap.ByBackend["agy-designer"])
	}
	if snap.ByBackend["agy-build"] != 2 {
		t.Fatalf("ByBackend[agy-build] = %d, want 2 (express + triage)", snap.ByBackend["agy-build"])
	}
	if snap.BySeat["design"] != 1 || snap.BySeat["build"] != 1 || snap.BySeat["triage"] != 1 {
		t.Fatalf("BySeat = %v, want design=1, build=1, triage=1", snap.BySeat)
	}
}

func TestCollectOccupancySnapshotIgnoresOwnerWaitingDrainingLaneOnRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	leaseUntil := now.Add(5 * time.Minute).UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES('item-owner-wait', 'Owner wait', 'in-queue', 'build', 0, ?)`, nowMS); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on='{"waiter":"owner","reason":"needs a decision"}' WHERE item_id='item-owner-wait'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-owner-wait', ?, 'run-owner-wait-1', ?)`, drainmodel.LaneStateLeased, leaseUntil); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at) VALUES('run-owner-wait-1', 'item-owner-wait', 'agy-build', 'build', 'item-owner-wait', 'running', ?, 0)`, nowMS)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var snap OccupancySnapshot
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		snap, rErr = CollectOccupancySnapshot(r, now, nil, nil, nil, true, nil, map[string]bool{})
		return rErr
	}); err != nil {
		t.Fatal(err)
	}
	if owner, ok := snap.Ordinary["run-owner-wait-1"]; ok {
		t.Fatalf("owner-waiting draining lane holds an ordinary berth: %s", owner)
	}
}

func TestExpressBonusAndBackendSeatCapsEnforcement(t *testing.T) {
	t.Parallel()

	p := &planner{
		Tick: Pass{
			ItemWorktrees:   true,
			ExpressLimit:    1,
			ExpressLimitSet: true,
		},
		RunningAgentLimit:     1,
		ActiveOrdinaryAgents:  map[string]string{"run-ord-1": "item-ord-1"},
		ActiveExpressAgents:   map[string]string{},
		activeMechanicAgents:  map[string]string{},
		mechanicMaxConcurrent: 1,
		backendCaps:           map[string]int{"agy-build": 2, "agy-designer": 1},
		seatCaps:              map[string]int{"design": 1},
		activeByBackend:       map[string]int{"agy-build": 1},
		activeBySeat:          map[string]int{"build": 1},
		activeRuns: map[string]ActiveRun{
			"run-ord-1": {RunID: "run-ord-1", LaneID: "item-ord-1", Backend: "agy-build", Seat: "build", Pool: "ordinary"},
		},
	}

	// Ordinary pool is full (1/1).
	if p.agentSlotOpenFor(false, false, false, "run-ord-2", "agy-build", "build", WorkClaim{}) {
		t.Fatal("ordinary slot should be closed when ordinary pool is 1/1")
	}
	if !strings.Contains(p.lastCapHold, "ordinary pool cap (1/1)") {
		t.Fatalf("lastCapHold = %q, want ordinary pool cap (1/1)", p.lastCapHold)
	}

	// Express bonus slot is still open above ordinary_lanes (0/1), and agy-build is 1/2, build seat has no cap.
	if !p.agentSlotOpenFor(true, false, false, "run-exp-1", "agy-build", "build", WorkClaim{}) {
		t.Fatalf("express bonus slot should be open above ordinary_lanes; hold=%q", p.lastCapHold)
	}
	p.claimAgentSlotFor(true, false, false, "item-exp-1", "run-exp-1", "agy-build", "build", WorkClaim{ItemID: "item-exp-1"})

	// Next express item hits express pool cap (1/1).
	if p.agentSlotOpenFor(true, false, false, "run-exp-2", "agy-build", "build", WorkClaim{}) {
		t.Fatal("second express slot should be closed when express pool is 1/1")
	}
	if !strings.Contains(p.lastCapHold, "express pool cap (1/1)") {
		t.Fatalf("lastCapHold = %q, want express pool cap (1/1)", p.lastCapHold)
	}

	// Mechanic run on agy-build is blocked by backend cap agy-build (2/2) even though mechanic pool is 0/1.
	if p.agentSlotOpenFor(false, true, false, "run-mech-1", "agy-build", "mechanic", WorkClaim{}) {
		t.Fatal("mechanic slot should be blocked by backend cap agy-build (2/2)")
	}
	if p.lastCapHold != "backend cap agy-build (2/2)" {
		t.Fatalf("lastCapHold = %q, want backend cap agy-build (2/2)", p.lastCapHold)
	}

	// Design seat cap (1/1) blocks a second design run.
	if !p.capCheckOpen("agy-designer", "design", "run-des-1", WorkClaim{}) {
		t.Fatalf("first design run should be open; hold=%q", p.lastCapHold)
	}
	p.claimCapSlot("agy-designer", "design", "item-des-1", "ordinary", "run-des-1", WorkClaim{ItemID: "item-des-1"})
	if p.capCheckOpen("other-backend", "design", "run-des-2", WorkClaim{}) {
		t.Fatal("second design run should be blocked by seat cap design (1/1)")
	}
	if p.lastCapHold != "seat cap design (1/1)" {
		t.Fatalf("lastCapHold = %q, want seat cap design (1/1)", p.lastCapHold)
	}
}

func TestJudgeUsesOneDedicatedSlotAboveOrdinaryPoolCap(t *testing.T) {
	t.Parallel()

	p := &planner{
		Tick:                 Pass{ItemWorktrees: true},
		RunningAgentLimit:    3,
		ActiveOrdinaryAgents: map[string]string{"run-a": "item-a", "run-b": "item-b", "run-c": "item-c"},
		backendCaps:          map[string]int{"agy-review": 4},
		seatCaps:             map[string]int{"review": 4},
		activeByBackend:      map[string]int{"agy-review": 3},
		activeBySeat:         map[string]int{"review": 3},
		activeRuns:           map[string]ActiveRun{},
	}

	if !p.judgeAgentSlotOpen(false, "run-d-judge", "agy-review", "review", WorkClaim{}) {
		t.Fatalf("first judge slot self-deferred: %q", p.lastCapHold)
	}
	p.claimJudgeAgentSlot("item-d", "run-d-judge", "agy-review", "review", WorkClaim{ItemID: "item-d"})
	if p.judgeAgentSlotOpen(false, "run-e-judge", "agy-review", "review", WorkClaim{}) {
		t.Fatal("second judge took the same dedicated slot")
	}
	if got := len(p.ActiveOrdinaryAgents); got != 3 {
		t.Fatalf("dedicated judge changed ordinary occupancy to %d, want 3", got)
	}
	if p.ordinaryAgentSlotOpen(false, false, "run-f") {
		t.Fatal("ordinary build took a slot above its own pool cap")
	}
}

func TestLiveJudgeDoesNotConsumeOrdinaryBuildSlot(t *testing.T) {
	t.Parallel()
	p := &planner{
		RunningAgentLimit: 3,
		ActiveOrdinaryAgents: map[string]string{
			"run-a": "item-a", "run-b": "item-b", "run-c-judge": "item-c",
		},
		activeJudgeAgents: map[string]string{"run-c-judge": "item-c"},
	}
	if !p.ordinaryAgentSlotOpen(false, false, "run-d") {
		t.Fatalf("live judge consumed the ordinary pool: %q", p.lastCapHold)
	}
}

func TestPlanUnboundedExpressCountsLiveLeaseTowardBackendAndSeatCaps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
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

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	leaseUntil := now.Add(5 * time.Minute).UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES('item-exp-blocked', 'Express blocked', 'in-queue', 'build', 1, ?)`, nowMS); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-exp-blocked'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-exp-blocked', ?, 'run-exp-1', ?)`, drainmodel.LaneStateLeased, leaseUntil); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at) VALUES('run-exp-1', 'item-exp-blocked', 'agy-build', 'build', 'item-exp-blocked', 'running', ?, 0)`, nowMS); err != nil {
			return err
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
			"agy-build": {Adapter: "bin/pi"},
		},
		Seats: map[string]string{"build": "agy-build"},
	}
	lanes := []string{"lane-1"}
	pass := Pass{
		Now:            now.Format(time.RFC3339Nano),
		ItemWorktrees:  true,
		AvailableLanes: &lanes,
		BackendCaps:    map[string]int{"agy-build": 1},
	}
	if pass.ExpressBounded() {
		t.Fatal("expected ExpressBounded() == false for unbounded express pool")
	}

	var byItem = map[string]Decision{}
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
			byItem[d.ItemID] = d
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	got := byItem["item-queued"]
	if got.Action != drainmodel.ActionHold || got.Reason != drainmodel.ReasonBackendCapped {
		t.Fatalf("item-queued = %+v, want hold/%s when unbounded express lease fills backend cap", got, drainmodel.ReasonBackendCapped)
	}
	if got.CapHold != "backend cap agy-build (1/1)" {
		t.Fatalf("item-queued CapHold = %q, want backend cap agy-build (1/1)", got.CapHold)
	}
}

func TestRenameClaimedAgentSlotUpdatesActiveRuns(t *testing.T) {
	t.Parallel()
	p := &planner{
		RunningAgentLimit:    2,
		ActiveOrdinaryAgents: map[string]string{},
		backendCaps:          map[string]int{"agy-build": 1},
		seatCaps:             map[string]int{"build": 1},
		activeByBackend:      map[string]int{},
		activeBySeat:         map[string]int{},
		activeRuns:           map[string]ActiveRun{},
	}
	oldKey := "run-item-1-a1"
	newKey := "run-item-1-a1-n1"
	p.claimAgentSlotFor(false, false, false, "item-1", oldKey, "agy-build", "build", WorkClaim{ItemID: "item-1"})
	p.renameClaimedAgentSlot(oldKey, newKey)

	if _, exists := p.activeRuns[oldKey]; exists {
		t.Fatalf("activeRuns still contains stale key %q", oldKey)
	}
	ar, exists := p.activeRuns[newKey]
	if !exists {
		t.Fatalf("activeRuns missing renamed key %q", newKey)
	}
	if ar.RunID != newKey {
		t.Fatalf("activeRuns[%q].RunID = %q, want %q", newKey, ar.RunID, newKey)
	}
	if !p.capCheckOpen("agy-build", "build", newKey, WorkClaim{}) {
		t.Fatalf("capCheckOpen should deduplicate renamed runKey %q", newKey)
	}
	if p.capCheckOpen("agy-build", "build", "run-item-2-a1", WorkClaim{}) {
		t.Fatal("capCheckOpen should block second run at backend cap (1/1)")
	}
	if p.lastCapDeferred != newKey {
		t.Fatalf("lastCapDeferred = %q, want %q", p.lastCapDeferred, newKey)
	}
}

func TestCommentsMaxRunningClampedToOrdinaryLanes(t *testing.T) {
	t.Parallel()
	if got := commentsMaxRunning(&settings.Comments{MaxRunning: 5}, 2); got != 2 {
		t.Fatalf("explicit max_running 5 with 2 ordinary lanes = %d, want clamp to 2", got)
	}
	if got := commentsMaxRunning(&settings.Comments{MaxRunning: 1}, 2); got != 1 {
		t.Fatalf("explicit max_running 1 with 2 ordinary lanes = %d, want 1", got)
	}
}

func TestCommentDeskSlotCountsAgainstOrdinaryPool(t *testing.T) {
	t.Parallel()
	p := &planner{
		RunningAgentLimit:    2,
		ActiveOrdinaryAgents: map[string]string{"run-ord-1": "item-ord-1"},
		ActiveExpressAgents:  map[string]string{},
		activeMechanicAgents: map[string]string{},
		Held:                 map[string]bool{"desk-a": true},
		activeRuns: map[string]ActiveRun{
			"run-desk-a": {RunID: "run-desk-a", LaneID: "desk-a", Pool: "desk"},
		},
	}
	if p.agentSlotOpenFor(false, false, false, "run-ord-2", "agy-build", "build", WorkClaim{}) {
		t.Fatal("ordinary slot should be closed: 1 ordinary run plus 1 running desk fill ordinary_lanes=2")
	}
	if p.lastCapHold != "ordinary pool cap (2/2)" {
		t.Fatalf("lastCapHold = %q, want ordinary pool cap (2/2)", p.lastCapHold)
	}
}

// TestPolicyBaselineBackendCapHoldsPlannerPreview is the live-lease scenario above with the
// backend cap set only in the policy file's backend_caps and nothing stored, and no Pass
// override: the preview must hold the queued build at the baseline cap.
func TestPolicyBaselineBackendCapHoldsPlannerPreview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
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

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	leaseUntil := now.Add(5 * time.Minute).UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES('item-exp-blocked', 'Express blocked', 'in-queue', 'build', 1, ?)`, nowMS); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-exp-blocked'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-exp-blocked', ?, 'run-exp-1', ?)`, drainmodel.LaneStateLeased, leaseUntil); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at) VALUES('run-exp-1', 'item-exp-blocked', 'agy-build', 'build', 'item-exp-blocked', 'running', ?, 0)`, nowMS); err != nil {
			return err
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
			"agy-build": {Adapter: "bin/pi"},
		},
		Seats:       map[string]string{"build": "agy-build"},
		BackendCaps: map[string]int{"agy-build": 1},
	}
	lanes := []string{"lane-1"}
	pass := Pass{
		Now:            now.Format(time.RFC3339Nano),
		ItemWorktrees:  true,
		AvailableLanes: &lanes,
	}

	var byItem = map[string]Decision{}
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
			byItem[d.ItemID] = d
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	got := byItem["item-queued"]
	if got.Action != drainmodel.ActionHold {
		t.Fatalf("item-queued = %+v, want hold when the policy baseline caps agy-build at 1 and a lease fills it", got)
	}
	if got.CapHold != "backend cap agy-build (1/1)" {
		t.Fatalf("item-queued CapHold = %q, want backend cap agy-build (1/1) from the policy baseline", got.CapHold)
	}
}
