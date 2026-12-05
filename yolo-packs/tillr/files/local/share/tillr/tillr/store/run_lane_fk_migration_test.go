package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

func TestDropRunLaneForeignKeysPreservesRowsAndAllowsLaneDeletion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-fk.db")

	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`
CREATE TABLE lanes (
  lane_id TEXT PRIMARY KEY,
  state TEXT NOT NULL,
  run_id TEXT,
  leased_until INTEGER
);
CREATE TABLE runs (
  run_id TEXT PRIMARY KEY,
  item_id TEXT,
  lane_id TEXT NOT NULL REFERENCES lanes(lane_id),
  backend TEXT NOT NULL,
  state TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  finished_at INTEGER NOT NULL
);
CREATE TABLE read_only_runs (
  run_id TEXT PRIMARY KEY,
  group_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  lane_id TEXT NOT NULL REFERENCES lanes(lane_id),
  settled INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX read_only_group_members ON read_only_runs(group_id, settled);
INSERT INTO lanes(lane_id, state) VALUES ('item-ended', 'idle');
INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at)
  VALUES ('run-1', 'item-ended', 'item-ended', 'fixture', 'exited', 1, 2);
INSERT INTO read_only_runs(run_id, group_id, item_id, lane_id, settled)
  VALUES ('ro-1', 'grp-1', 'item-ended', 'item-ended', 1);`)
		return err
	})
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	// Before migration, deleting the idle lanes row must fail due to the legacy FK.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM lanes WHERE lane_id = 'item-ended'`)
		return err
	}); err == nil {
		s.Close()
		t.Fatal("expected legacy FK to block deleting lanes row before migration")
	}
	if err := s.ForgetMigrations(); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	// Reopening runs migrate(), which drops the legacy foreign keys on runs and read_only_runs.
	migrated, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()

	if err := migrated.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM lanes WHERE lane_id = 'item-ended'`); err != nil {
			return err
		}
		var runCount, roCount, idxCount int
		if err := tx.QueryRow(`SELECT count(*) FROM runs WHERE run_id = 'run-1'`).Scan(&runCount); err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT count(*) FROM read_only_runs WHERE run_id = 'ro-1'`).Scan(&roCount); err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='read_only_group_members'`).Scan(&idxCount); err != nil {
			return err
		}
		if runCount != 1 || roCount != 1 || idxCount != 1 {
			t.Fatalf("after migration: runs=%d read_only_runs=%d idx=%d, want 1/1/1", runCount, roCount, idxCount)
		}
		return nil
	}); err != nil {
		t.Fatalf("deleting idle lane row after migration: %v", err)
	}
}

func TestMigrateItemEdgesTypedPKPreservesDependencies(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-edges.db")

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`
		CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL);
		INSERT INTO schema_migrations (version, applied_at) VALUES (8, 0);
		CREATE TABLE items (item_id TEXT PRIMARY KEY);
		INSERT INTO items (item_id) VALUES ('item-a'), ('item-b'), ('item-c');
		CREATE TABLE item_edges (
			item_id    TEXT NOT NULL REFERENCES items(item_id),
			blocked_by TEXT NOT NULL REFERENCES items(item_id),
			kind       TEXT NOT NULL DEFAULT 'blocked_by',
			PRIMARY KEY (item_id, blocked_by)
		);
		INSERT INTO item_edges (item_id, blocked_by, kind) VALUES
			('item-a', 'item-b', 'blocked_by'),
			('item-a', 'item-c', 'after'),
			('item-b', 'item-c', '');
	`)
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	raw.Close()

	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("migrating store.Open: %v", err)
	}
	defer s.Close()

	// Verify existing dependencies are preserved intact.
	type edge struct{ id, target, kind string }
	var got []edge
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id, blocked_by, kind FROM item_edges ORDER BY item_id, blocked_by, kind`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e edge
			if err := rows.Scan(&e.id, &e.target, &e.kind); err != nil {
				return err
			}
			got = append(got, e)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	want := []edge{
		{"item-a", "item-b", "blocked_by"},
		{"item-a", "item-c", "after"},
		{"item-b", "item-c", "blocked_by"},
	}
	if len(got) != len(want) {
		t.Fatalf("migrated edges = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("migrated edge[%d] = %v, want %v", i, got[i], want[i])
		}
	}

	// Verify blocked_by and derived_from to the same target do not collide,
	// and idx_item_derived_parent rejects a second derived_from edge.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-a', 'item-b', 'derived_from')`); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("inserting derived_from alongside blocked_by to same target: %v", err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-a', 'item-c', 'derived_from')`)
		return err
	})
	if err == nil {
		t.Fatal("expected partial unique index idx_item_derived_parent to reject second derived_from edge")
	}
	s.Close()

	// Re-open must be idempotent.
	s2, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("reopening migrated store: %v", err)
	}
	s2.Close()
}

// TestMigrateItemEdgesPreKindStorePreservesDependencies opens a store shaped like the
// pre-change fixtures (item_edges holds only item_id, blocked_by) through store.Open and
// checks that every dependency survives with kind blocked_by.
func TestMigrateItemEdgesPreKindStorePreservesDependencies(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "prekind-edges.db")

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`
		CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL);
		INSERT INTO schema_migrations (version, applied_at) VALUES (8, 0);
		CREATE TABLE items (item_id TEXT PRIMARY KEY);
		INSERT INTO items (item_id) VALUES ('item-a'), ('item-b'), ('item-c');
		CREATE TABLE item_edges (
			item_id    TEXT NOT NULL REFERENCES items(item_id),
			blocked_by TEXT NOT NULL REFERENCES items(item_id),
			PRIMARY KEY (item_id, blocked_by)
		);
		INSERT INTO item_edges (item_id, blocked_by) VALUES
			('item-a', 'item-b'), ('item-a', 'item-c'), ('item-b', 'item-c');
	`)
	raw.Close()
	if err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("opening pre-kind store: %v", err)
	}
	defer s.Close()

	var got []string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id, blocked_by, kind FROM item_edges ORDER BY item_id, blocked_by`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a, b, k string
			if err := rows.Scan(&a, &b, &k); err != nil {
				return err
			}
			got = append(got, a+">"+b+":"+k)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"item-a>item-b:blocked_by", "item-a>item-c:blocked_by", "item-b>item-c:blocked_by"}
	if len(got) != len(want) {
		t.Fatalf("edges = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("edge[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-a', 'item-b', 'derived_from')`)
		return err
	})
	if err != nil {
		t.Fatalf("derived_from beside blocked_by: %v", err)
	}
}
