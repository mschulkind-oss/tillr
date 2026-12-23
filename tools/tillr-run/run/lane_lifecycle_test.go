package run_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// lifecycleOf reads lanes.lifecycle for laneID inside a read transaction.
func lifecycleOf(t *testing.T, s *store.Store, laneID string) string {
	t.Helper()
	var lc string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		lc, err = run.ReadLaneLifecycle(r, laneID)
		return err
	}); err != nil {
		t.Fatalf("ReadLaneLifecycle: %v", err)
	}
	return lc
}

func TestNewLaneRowDefaultsToActiveLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openRunTestStore(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return run.EnsureLaneFree(tx, "lane-1")
	}); err != nil {
		t.Fatalf("EnsureLaneFree: %v", err)
	}
	if got := lifecycleOf(t, s, "lane-1"); got != "active" {
		t.Fatalf("lifecycle = %q, want active", got)
	}
}

func TestLaneLifecycleCheckRejectsUndeclaredValues(t *testing.T) {
	ctx := context.Background()
	s := openRunTestStore(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, lifecycle) VALUES ('lane-bad', 'idle', 'free', 0, 'bogus')`)
		if err == nil {
			t.Fatalf("insert with lifecycle 'bogus' was accepted")
		}
		return nil
	}); err != nil {
		t.Fatalf("WriteTx: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return run.EnsureLaneFree(tx, "lane-1")
	}); err != nil {
		t.Fatalf("EnsureLaneFree: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET lifecycle = 'paused' WHERE lane_id = 'lane-1'`)
		if err == nil {
			t.Fatalf("update to lifecycle 'paused' was accepted")
		}
		return nil
	}); err != nil {
		t.Fatalf("WriteTx: %v", err)
	}
	for _, v := range []string{"draining", "retired"} {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE lanes SET lifecycle = ? WHERE lane_id = 'lane-1'`, v)
			return err
		}); err != nil {
			t.Fatalf("declared lifecycle %q rejected: %v", v, err)
		}
	}
}

// A store written before lifecycle existed has a lanes table without the column. Opening
// it for write adds the column additively, and every prior row reads as active.
func TestLifecycleMigratesExistingStoreAdditively(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE lanes (
  lane_id TEXT PRIMARY KEY,
  state TEXT NOT NULL,
  retention_state TEXT NOT NULL DEFAULT 'free',
  lease_epoch INTEGER NOT NULL DEFAULT 0,
  run_id TEXT,
  leased_until INTEGER
)`); err != nil {
		t.Fatalf("create legacy lanes: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO lanes (lane_id, state) VALUES ('legacy-lane', 'idle')`); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("store.Open on legacy store: %v", err)
	}
	defer func() { _ = s.Close() }()
	if got := lifecycleOf(t, s, "legacy-lane"); got != "active" {
		t.Fatalf("migrated legacy lifecycle = %q, want active", got)
	}
}

// A retired row is kept for history: reclaim returns false and the row stays put.
func TestReclaimIdleLaneKeepsRetiredRow(t *testing.T) {
	ctx := context.Background()
	s := openRunTestStore(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := run.EnsureLaneFree(tx, "lane-1"); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET lifecycle = 'retired' WHERE lane_id = 'lane-1'`)
		return err
	}); err != nil {
		t.Fatalf("retire lane-1: %v", err)
	}
	var reclaimed bool
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		reclaimed, err = run.ReclaimIdleLane(tx, "lane-1", time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC))
		return err
	}); err != nil {
		t.Fatalf("ReclaimIdleLane: %v", err)
	}
	if reclaimed {
		t.Fatalf("ReclaimIdleLane deleted a retired row")
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		_, _, _, _, found, err := run.ReadLaneEpoch(r, "lane-1")
		if err != nil || !found {
			t.Fatalf("retired row gone: found=%v err=%v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
	if got := lifecycleOf(t, s, "lane-1"); got != "retired" {
		t.Fatalf("lifecycle = %q, want retired", got)
	}
}
