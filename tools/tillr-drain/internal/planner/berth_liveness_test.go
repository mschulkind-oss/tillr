package planner

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr/store"
)

// berthRunSpec describes one leased running row for the berth-liveness tests.
type berthRunSpec struct {
	itemID   string
	express  int
	runnerID int    // runner_pid; 0 writes NULL (a PID-less row)
	start    string // runner_start; empty writes NULL
	parked   bool   // item carries an active outside condition wait
}

// seedBerthRuns writes one item, one leased lane, and one running run per spec.
func seedBerthRuns(t *testing.T, s *store.Store, now time.Time, specs []berthRunSpec) {
	t.Helper()
	ctx := context.Background()
	nowMS := now.UnixMilli()
	leaseUntil := now.Add(5 * time.Minute).UnixMilli()
	startedAt := now.Add(-72 * time.Hour).UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO outside_conditions(condition_key, label, created_at) VALUES('ci-quota', 'CI quota', ?)`, now.Format(time.RFC3339)); err != nil {
			return err
		}
		for _, sp := range specs {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES(?, ?, 'in-queue', 'build', ?, ?)`, sp.itemID, sp.itemID, sp.express, nowMS); err != nil {
				return err
			}
			runID := "run-" + sp.itemID
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?, ?, ?, ?)`, sp.itemID, drainmodel.LaneStateLeased, runID, leaseUntil); err != nil {
				return err
			}
			var pid sql.NullInt64
			if sp.runnerID > 0 {
				pid = sql.NullInt64{Int64: int64(sp.runnerID), Valid: true}
			}
			var start sql.NullString
			if sp.start != "" {
				start = sql.NullString{String: sp.start, Valid: true}
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES(?, ?, 'agy-build', 'build', ?, 'running', ?, 0, 'running', ?, ?)`, runID, sp.itemID, sp.itemID, startedAt, pid, start); err != nil {
				return err
			}
			if sp.parked {
				if _, err := tx.Exec(`INSERT INTO item_condition_waits(item_id, condition_key, reason, source, held_run_id, created_at) VALUES(?, 'ci-quota', 'waiting', 'plan', ?, ?)`, sp.itemID, runID, now.Format(time.RFC3339)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// berthSnapshot collects the occupancy snapshot for the seeded rows; express
// items are passed through expressByID so they count against the express pool.
func berthSnapshot(t *testing.T, s *store.Store, now time.Time, specs []berthRunSpec, live map[string]bool) OccupancySnapshot {
	t.Helper()
	expressByID := map[string]bool{}
	for _, sp := range specs {
		if sp.express != 0 {
			expressByID[sp.itemID] = true
		}
	}
	var snap OccupancySnapshot
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		snap, err = CollectOccupancySnapshot(r, now, nil, nil, expressByID, true, nil, live)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return snap
}

const berthDeadPID = 2147483646

// TestConditionParkedDanglingRunFreesOrdinaryAndExpressBerths pins that a run
// whose item is condition-parked holds no berth once its runner is gone: the
// ordinary and the express pool both free for dispatch.
func TestConditionParkedDanglingRunFreesOrdinaryAndExpressBerths(t *testing.T) {
	t.Parallel()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	specs := []berthRunSpec{
		{itemID: "item-park-ord", express: 0, runnerID: berthDeadPID, start: "start-ord", parked: true},
		{itemID: "item-park-exp", express: 1, runnerID: berthDeadPID, start: "start-exp", parked: true},
	}
	seedBerthRuns(t, s, now, specs)
	snap := berthSnapshot(t, s, now, specs, map[string]bool{})
	if len(snap.Ordinary) != 0 {
		t.Fatalf("condition-parked dangling run holds an ordinary berth: %v", snap.Ordinary)
	}
	if len(snap.Express) != 0 {
		t.Fatalf("condition-parked dangling run holds an express berth: %v", snap.Express)
	}
}

// TestPIDLessRowWithLiveRunIDProcessKeepsBerth pins that a running row with no
// recorded PID keeps its berth while a live process carries its run ID, and
// frees it once no such process remains.
func TestPIDLessRowWithLiveRunIDProcessKeepsBerth(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		live     map[string]bool
		wantHold bool
	}{
		{name: "live run-ID process keeps the berth", live: map[string]bool{"run-item-pidless": true}, wantHold: true},
		{name: "no live run-ID process frees the berth", live: map[string]bool{}, wantHold: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
			specs := []berthRunSpec{{itemID: "item-pidless", express: 0}}
			seedBerthRuns(t, s, now, specs)
			snap := berthSnapshot(t, s, now, specs, tc.live)
			if got := len(snap.Ordinary) != 0; got != tc.wantHold {
				t.Fatalf("ordinary berth held = %v, want %v (snapshot %v)", got, tc.wantHold, snap.Ordinary)
			}
		})
	}
}

// TestDeadPositivePIDWithoutStartMarkerFreesBerth pins that a row whose recorded
// positive PID is gone, with no start marker, and with no live process carrying
// its run ID, releases its berth.
func TestStalePIDLessRunFromPriorDomainFreesBerth(t *testing.T) {
	t.Parallel()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	specs := []berthRunSpec{{itemID: "item-prior-domain"}}
	seedBerthRuns(t, s, now, specs)

	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	prior := *here
	prior.Domain = "prior-drain-domain"
	work := &PendingWork{Owner: &prior}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		noBerth, err := runHoldsNoPoolBerth(r, now, "run-item-prior-domain", work, map[string]bool{})
		if err != nil {
			return err
		}
		if !noBerth {
			t.Fatal("stale PID-less run from a prior domain still holds its pool berth")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDeadPositivePIDWithoutStartMarkerFreesBerth(t *testing.T) {
	t.Parallel()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	specs := []berthRunSpec{{itemID: "item-deadpid", express: 0, runnerID: berthDeadPID}}
	seedBerthRuns(t, s, now, specs)
	snap := berthSnapshot(t, s, now, specs, map[string]bool{})
	if len(snap.Ordinary) != 0 {
		t.Fatalf("dead positive PID without start marker holds an ordinary berth: %v", snap.Ordinary)
	}
}

// TestConditionParkedLiveWorkerFreesBerths pins that a condition-parked item's
// run frees both an ordinary and an express berth while its worker is live,
// whether the live worker shows as a recorded PID, as a run-ID process, or with
// liveness unknown. A non-parked row with the same live worker keeps its berth.
func TestConditionParkedLiveWorkerFreesBerths(t *testing.T) {
	t.Parallel()
	livePID := os.Getpid()
	cases := []struct {
		name      string
		parked    bool
		pid       int
		runIDLive bool
		unknown   bool // liveRuns is nil: liveness unknown
		wantHold  bool
	}{
		{name: "parked live PID frees berth", parked: true, pid: livePID, wantHold: false},
		{name: "parked live run-ID process frees berth", parked: true, runIDLive: true, wantHold: false},
		{name: "parked unknown liveness frees berth", parked: true, pid: livePID, unknown: true, wantHold: false},
		{name: "non-parked live PID keeps berth", parked: false, pid: livePID, wantHold: true},
		{name: "non-parked live run-ID process keeps berth", parked: false, runIDLive: true, wantHold: true},
	}
	for _, tc := range cases {
		for _, express := range []int{0, 1} {
			pool := map[int]string{0: "ordinary", 1: "express"}[express]
			t.Run(tc.name+" "+pool, func(t *testing.T) {
				t.Parallel()
				s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
				itemID := "item-live-park"
				specs := []berthRunSpec{{itemID: itemID, express: express, runnerID: tc.pid, parked: tc.parked}}
				var live map[string]bool
				if !tc.unknown {
					live = map[string]bool{}
					if tc.runIDLive {
						live["run-"+itemID] = true
					}
				}
				seedBerthRuns(t, s, now, specs)
				snap := berthSnapshot(t, s, now, specs, live)
				held := len(snap.Ordinary) != 0
				if express != 0 {
					held = len(snap.Express) != 0
				}
				if held != tc.wantHold {
					t.Fatalf("%s berth held = %v, want %v (ordinary %v, express %v)", pool, held, tc.wantHold, snap.Ordinary, snap.Express)
				}
			})
		}
	}
}
