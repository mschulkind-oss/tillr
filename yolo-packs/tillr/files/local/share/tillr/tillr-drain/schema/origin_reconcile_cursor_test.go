package schema_test

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A store that predates origin_reconcile_cursor has no such table and no record that this
// schema was applied. Opening it with this program creates the table and leaves every
// other table's rows as they were.
func TestOpeningAStorePredatingTheCursorTableCreatesOnlyThatTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "drain.db")

	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("creating the store: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO trunk_proofs (trunk_sha, proof_epoch, state, updated_at) VALUES ('sentinel-sha', 1, 'unproved', 7)`); err != nil {
			return err
		}
		// Make the store look as an older program left it: no cursor table, and no
		// applied-schema record, so the next open has to migrate.
		if _, err := tx.Exec(`DROP TABLE origin_reconcile_cursor`); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM meta WHERE key LIKE 'schema.applied.%'`)
		return err
	}); err != nil {
		t.Fatalf("making the store predate the cursor table: %v", err)
	}
	before, err := s.TableCounts()
	if err != nil {
		t.Fatalf("counting tables before the reopen: %v", err)
	}
	if _, ok := before["origin_reconcile_cursor"]; ok {
		t.Fatal("the cursor table still exists before the reopen; the fixture does not predate it")
	}
	if err := s.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}

	s, err = store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("reopening a store that predates the cursor table: %v", err)
	}
	defer s.Close()

	after, err := s.TableCounts()
	if err != nil {
		t.Fatalf("counting tables after the reopen: %v", err)
	}
	if after["origin_reconcile_cursor"] != 0 {
		t.Fatalf("origin_reconcile_cursor rows after reopen = %d, want a created empty table", after["origin_reconcile_cursor"])
	}
	// meta holds the applied-schema record that the reopen rewrites, so only its own
	// rows may differ; every other table must keep the counts it had.
	delete(after, "origin_reconcile_cursor")
	delete(before, "origin_reconcile_cursor")
	delete(after, "meta")
	delete(before, "meta")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("table row counts changed across the reopen:\nbefore %v\nafter  %v", before, after)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var updatedAt int64
		if err := r.QueryRow(`SELECT updated_at FROM trunk_proofs WHERE trunk_sha = 'sentinel-sha'`).Scan(&updatedAt); err != nil {
			return err
		}
		if updatedAt != 7 {
			t.Fatalf("sentinel row updated_at = %d, want 7", updatedAt)
		}
		return nil
	}); err != nil {
		t.Fatalf("reading the sentinel row: %v", err)
	}
}

// The cursor is a singleton: its only row is id 1, and a second row is refused.
func TestOriginReconcileCursorIsASingleton(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "drain.db"), true)
	if err != nil {
		t.Fatalf("creating the store: %v", err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO origin_reconcile_cursor (id, cursor_sha, updated_at) VALUES (2, 'abc', 1)`)
		return err
	}); err == nil {
		t.Fatal("a cursor row with id 2 was accepted")
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO origin_reconcile_cursor (id, cursor_sha, updated_at) VALUES (1, 'abc', 1)`)
		return err
	}); err != nil {
		t.Fatalf("the singleton row was refused: %v", err)
	}
}
