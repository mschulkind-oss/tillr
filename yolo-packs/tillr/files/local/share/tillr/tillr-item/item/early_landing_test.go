package item_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCurrentLandingIgnoresEarlyLandings(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "board.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE landings (landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL, result TEXT NOT NULL, trunk_after TEXT NOT NULL, event_seq INTEGER NOT NULL, kind TEXT NOT NULL DEFAULT 'final');
			INSERT INTO landings VALUES ('l-early', 'a', 'r1', 'landed', 'c1', 1, 'early'), ('l-final', 'b', 'r2', 'landed', 'c2', 2, 'final')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if got, err := item.CurrentLanding(r, "a"); err != nil || got != nil {
			t.Errorf("early-only item: %+v, %v", got, err)
		}
		if got, err := item.CurrentLanding(r, "b"); err != nil || got == nil || got.LandingID != "l-final" {
			t.Errorf("final item: %+v, %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
