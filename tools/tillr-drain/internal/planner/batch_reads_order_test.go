package planner

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// TestReadStoredBlockFieldsOrdersCriteriaNaturally checks that the planner's batch criteria
// read returns c<N> criteria in filing order (c2 before c10), not lexical criterion_id order.
func TestReadStoredBlockFieldsOrdersCriteriaNaturally(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ids := []string{"c1", "c2", "c10", "c16"}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, express, updated_at) VALUES('item-order', 'Order', 'in-queue', 'build', 0, 1)`); err != nil {
			return err
		}
		// Insert out of filing order so only the ORDER BY can put them in sequence.
		for _, id := range []string{"c16", "c10", "c2", "c1"} {
			if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES('item-order', ?, ?, '')`, id, "text "+id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var got []string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		fields, err := readStoredBlockFieldsForItems(r, []string{"item-order"})
		if err != nil {
			return err
		}
		for _, c := range fields["item-order"].Criteria {
			got = append(got, c[0])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, ids) {
		t.Fatalf("criteria order = %v, want %v", got, ids)
	}
}
