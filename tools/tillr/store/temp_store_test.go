package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func readTempStorePragma(t *testing.T, ctx context.Context, s *store.Store) int {
	t.Helper()
	var mode int
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`PRAGMA temp_store`)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			t.Fatal("PRAGMA temp_store returned no row")
		}
		if err := rows.Scan(&mode); err != nil {
			return err
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("PRAGMA temp_store failed: %v", err)
	}
	return mode
}

func TestOpenSetsTempStoreMemory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")

	w, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if got := readTempStorePragma(t, ctx, w); got != 2 {
		_ = w.Close()
		t.Fatalf("writable store PRAGMA temp_store = %d, want 2 (MEMORY)", got)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close writable store: %v", err)
	}

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	if got := readTempStorePragma(t, ctx, ro); got != 2 {
		_ = ro.Close()
		t.Fatalf("OpenRead PRAGMA temp_store = %d, want 2 (MEMORY)", got)
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("close OpenRead store: %v", err)
	}

	if err := store.ReadWithoutCreating(ctx, path, func(s *store.Store) error {
		if got := readTempStorePragma(t, ctx, s); got != 2 {
			t.Fatalf("ReadWithoutCreating PRAGMA temp_store = %d, want 2 (MEMORY)", got)
		}
		return nil
	}); err != nil {
		t.Fatalf("store.ReadWithoutCreating: %v", err)
	}
}
