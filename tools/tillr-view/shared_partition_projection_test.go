package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/shadowpartition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSharedPartitionProjection(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, lane_id TEXT NOT NULL, backend TEXT NOT NULL, state TEXT NOT NULL, started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL)`,
			`CREATE TABLE IF NOT EXISTS holds (hold_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, state TEXT NOT NULL, generation INTEGER NOT NULL, cause TEXT NOT NULL, authorized_mover TEXT NOT NULL, release_after_attempt INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`,
			`INSERT INTO items (item_id, title, state, created_at, updated_at) VALUES ('item-ready', 'ready', 'in-queue', 1, 1)`,
			`INSERT INTO items (item_id, title, state, created_at, updated_at) VALUES ('item-active', 'active', 'in-queue', 1, 1)`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-1', 'item-active', 'lane-1', 'pi', 'running', 1, 0)`,
			`INSERT INTO items (item_id, title, state, created_at, updated_at) VALUES ('item-held', 'held', 'in-queue', 1, 1)`,
			`INSERT INTO holds (hold_id, item_id, state, generation, cause, authorized_mover, created_at, updated_at) VALUES ('hold-1', 'item-held', 'active', 1, 'gate-stall', 'operator', 1, 1)`,
			`INSERT INTO items (item_id, title, state, created_at, updated_at) VALUES ('item-bad', 'bad', 'blocked', 1, 1)`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-2', 'item-bad', 'lane-2', 'pi', 'running', 1, 0)`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var part shadowpartition.Partition
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		part, err = shadowpartition.PartitionSnapshot(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	items := []storeItem{
		{ItemID: "item-ready", State: "in-queue"},
		{ItemID: "item-active", State: "in-queue"},
		{ItemID: "item-held", State: "in-queue"},
		{ItemID: "item-bad", State: "blocked"},
	}
	runs := []storeRun{
		{RunID: "run-1", ItemID: "item-active", State: "running"},
		{RunID: "run-2", ItemID: "item-bad", State: "running"},
	}
	counts := boardCountsOfWithPartition(part, items, runs, nil, nil, nil, nil, nil)
	if counts.ByState["in_queue"] != 1 {
		t.Fatalf("ByState[in_queue] = %d, want 1", counts.ByState["in_queue"])
	}
	if counts.ByState["working"] != 1 {
		t.Fatalf("ByState[working] = %d, want 1", counts.ByState["working"])
	}
	if counts.ByState["blocked"] != 2 {
		t.Fatalf("ByState[blocked] = %d, want 2 (held + invalid-tuple)", counts.ByState["blocked"])
	}
	badProj := ProjectItemStateFromPartition(part.Of("item-bad"), storeItem{ItemID: "item-bad", State: "blocked"}, nil, nil, nil, "")
	if badProj.Hold != shadowpartition.BucketInvalid {
		t.Fatalf("item-bad Hold = %q, want %q", badProj.Hold, shadowpartition.BucketInvalid)
	}
}
