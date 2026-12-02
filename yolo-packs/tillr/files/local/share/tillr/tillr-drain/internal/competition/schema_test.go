package competition

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestRegisterCompetitionDDL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO competition_rounds(item_id, attempt, round, state) VALUES('item-1', 1, 1, 'settled')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO competition_entries(item_id, attempt, entry_id, round) VALUES('item-1', 1, 'e1', 1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO competition_ratings(item_id, attempt, entry_id, round, overall_stars) VALUES('item-1', 1, 'e1', 1, 5)`); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("insert valid competition rows: %v", err)
	}

	// Verify CHECK (overall_stars BETWEEN 1 AND 5).
	for _, bad := range []int{0, 6} {
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO competition_ratings(item_id, attempt, entry_id, round, overall_stars) VALUES('item-1', 1, 'e1', 2, ?)`, bad)
			return err
		})
		if err == nil {
			t.Fatalf("expected CHECK constraint failure for overall_stars=%d", bad)
		}
	}
}
