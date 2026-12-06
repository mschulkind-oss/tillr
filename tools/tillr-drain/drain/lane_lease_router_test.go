package drain

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanelease"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

func openLaneLeaseTestStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`,
			`CREATE TABLE IF NOT EXISTS lanes (lane_id TEXT PRIMARY KEY, state TEXT NOT NULL, retention_state TEXT NOT NULL DEFAULT 'free', lease_epoch INTEGER NOT NULL DEFAULT 0, run_id TEXT, leased_until INTEGER)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT NOT NULL)`,
			`CREATE TABLE IF NOT EXISTS read_only_runs (run_id TEXT PRIMARY KEY, group_id TEXT NOT NULL, item_id TEXT NOT NULL, lane_id TEXT NOT NULL, settled INTEGER NOT NULL DEFAULT 0)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed schema: %v", err)
	}
	return s, path
}

func TestPostGateReadOnlyGroupHandoffRestoreParityWithStatePartition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 7, 0, 0, 0, time.UTC)
	s, path := openLaneLeaseTestStore(t)

	cand := Candidate{ItemID: "item-pgr", LaneID: "lane-1", RunID: "run-cand-1"}
	group := "run-cand-1-pgr-group"

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES ('item-pgr', 'post-gate review', 'in-queue', 1)`); err != nil {
			return err
		}
		if _, err := run.LeaseLane(tx, cand.LaneID, cand.RunID, nil, now); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed lane: %v", err)
	}

	loop := &Loop{cfg: LoopConfig{Store: path, Now: func() time.Time { return now }}}

	// 1. Handoff from candidate examination lease -> read-only group.
	transferred, err := loop.handoffPostGateLaneLease(ctx, cand, group)
	if err != nil {
		t.Fatalf("handoffPostGateLaneLease: %v", err)
	}
	if !transferred {
		t.Fatal("expected handoffPostGateLaneLease to transfer lease")
	}

	// Register two concurrent read-only post-gate readers in the group.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, rid := range []string{"reader-compliance", "reader-landing"} {
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES (?, 'item-pgr', 'lane-1', 'b', 'running', 1, 0)`, rid); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO read_only_runs(run_id, group_id, item_id, lane_id, settled) VALUES (?, ?, 'item-pgr', 'lane-1', 0)`, rid, group); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed readers: %v", err)
	}

	// Verify statepartition sees StateReadOnlyGroup and reports zero faults.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		snap, err := statepartition.ReadSnapshot(r)
		if err != nil {
			return err
		}
		if len(snap.Checkouts) != 1 || snap.Checkouts[0].LeaseState != statepartition.LeaseState(lanelease.StateReadOnlyGroup) {
			t.Fatalf("checkouts = %+v, want single checkout in StateReadOnlyGroup", snap.Checkouts)
		}
		blast, err := statepartition.AssessSnapshot(r)
		if err != nil {
			return err
		}
		if blast.HasFaults() {
			t.Fatalf("expected zero faults during read-only-group handoff, got %+v", blast.Faults)
		}
		return nil
	}); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}

	// 2. Restore while lane is still leased to the read-only group.
	if err := loop.restorePostGateLaneLease(ctx, cand, group); err != nil {
		t.Fatalf("restorePostGateLaneLease (from group): %v", err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		retState, _, curRunID, leasedUntil, found, err := run.ReadLaneEpoch(r, cand.LaneID)
		if err != nil {
			return err
		}
		if !found || retState != run.LaneRetentionLeased || curRunID == nil || *curRunID != cand.RunID || leasedUntil != nil {
			t.Fatalf("after restore from group: found=%v retState=%q runID=%v until=%v, want leased/%s/nil", found, retState, curRunID, leasedUntil, cand.RunID)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify restore from group: %v", err)
	}

	// 3. Handoff again, simulate last reader settling and freeing the lane, then restore from free -> examining.
	transferred, err = loop.handoffPostGateLaneLease(ctx, cand, group)
	if err != nil || !transferred {
		t.Fatalf("second handoff: transferred=%v err=%v", transferred, err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := run.ReleaseLaneByRun(tx, cand.LaneID, group, false, now)
		return err
	}); err != nil {
		t.Fatalf("release group lane: %v", err)
	}
	if err := loop.restorePostGateLaneLease(ctx, cand, group); err != nil {
		t.Fatalf("restorePostGateLaneLease (from free): %v", err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		retState, _, curRunID, leasedUntil, found, err := run.ReadLaneEpoch(r, cand.LaneID)
		if err != nil {
			return err
		}
		if !found || retState != run.LaneRetentionLeased || curRunID == nil || *curRunID != cand.RunID || leasedUntil != nil {
			t.Fatalf("after restore from free: found=%v retState=%q runID=%v until=%v, want leased/%s/nil", found, retState, curRunID, leasedUntil, cand.RunID)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify restore from free: %v", err)
	}

	// 4. Refusal: handoff does not steal a lane leased to another run, and restore does not steal an unrelated lease.
	other := Candidate{ItemID: "item-pgr", LaneID: "lane-1", RunID: "unrelated-run"}
	transferred, err = loop.handoffPostGateLaneLease(ctx, other, "other-group")
	if err != nil || transferred {
		t.Fatalf("handoff by unrelated run: transferred=%v err=%v, want false/nil", transferred, err)
	}
	if err := loop.restorePostGateLaneLease(ctx, other, "other-group"); err != nil {
		t.Fatalf("restore by unrelated run err = %v, want nil", err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		_, _, curRunID, _, _, err := run.ReadLaneEpoch(r, cand.LaneID)
		if err != nil {
			return err
		}
		if curRunID == nil || *curRunID != cand.RunID {
			t.Fatalf("lane lease stolen by unrelated run: got %v, want %s", curRunID, cand.RunID)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify lease preserved: %v", err)
	}
}

func TestPostGateHandoffRestoreRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 7, 5, 0, 0, time.UTC)
	s, path := openLaneLeaseTestStore(t)

	cand := Candidate{ItemID: "item-race", LaneID: "lane-race", RunID: "run-race-1"}
	group := "run-race-1-pgr-group"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES ('item-race', 'race test', 'in-queue', 1)`); err != nil {
			return err
		}
		_, err := run.LeaseLane(tx, cand.LaneID, cand.RunID, nil, now)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	loop := &Loop{cfg: LoopConfig{Store: path, Now: func() time.Time { return now }}}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if _, err := loop.handoffPostGateLaneLease(ctx, cand, group); err != nil {
				t.Errorf("handoff: %v", err)
				return
			}
			if err := loop.restorePostGateLaneLease(ctx, cand, group); err != nil {
				t.Errorf("restore: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				_, err := statepartition.AssessSnapshot(r)
				return err
			}); err != nil {
				t.Errorf("AssessSnapshot: %v", err)
				return
			}
		}
	}()
	wg.Wait()
}
