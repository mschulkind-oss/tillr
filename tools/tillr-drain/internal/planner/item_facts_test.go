package planner

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReadItemFactsPreservesExclusiveExpressAndSkipsFenceDecode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY,
			kind TEXT,
			intake_source TEXT,
			repair_kind TEXT,
			trunk_repair INTEGER DEFAULT 0,
			roadmap_file TEXT,
			title TEXT,
			state TEXT NOT NULL,
			rank TEXT,
			allowed_paths TEXT,
			design_doc TEXT,
			express INTEGER DEFAULT 0,
			exclusive INTEGER DEFAULT 0
		)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, rank, allowed_paths, express, exclusive, updated_at) VALUES('item-excl', 'Exclusive item', 'in-queue', '001', '{not-valid-json', 1, 1, '2026-12-31T00:00:00Z')`)
		return err
	}); err != nil {
		t.Fatalf("seed items: %v", err)
	}

	var got []ItemRow
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadItemFacts(r)
		return err
	}); err != nil {
		t.Fatalf("ReadItemFacts failed (must skip decodeFence): %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len(ReadItemFacts) = %d, want 1", len(got))
	}
	if got[0].ItemID != "item-excl" || !got[0].Express || !got[0].Exclusive || got[0].State != "in-queue" {
		t.Fatalf("got item fact %+v, want ItemID=item-excl Express=true Exclusive=true State=in-queue", got[0])
	}
}
