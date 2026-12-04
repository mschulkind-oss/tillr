package item_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

func TestContractSetCriterionText(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(scratch(t), "criterion-text.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SeedItems(tx, item.SeedItem{
			ItemID: "item-a", Title: "A", State: itemmeta.StateInQueue,
			Criteria: []item.SeedCriterion{{CriterionID: "c1", Text: "old", State: "not-done"}, {CriterionID: "c2", Text: "keep", State: "not-done"}},
		})
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error { return item.SetCriterionText(tx, "item-a", "c1", "new") }); err != nil {
		t.Fatalf("SetCriterionText: %v", err)
	}
	var c1, c1State, c2 string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT text, state FROM item_criteria WHERE item_id='item-a' AND criterion_id='c1'`).Scan(&c1, &c1State); err != nil {
			return err
		}
		return r.QueryRow(`SELECT text FROM item_criteria WHERE item_id='item-a' AND criterion_id='c2'`).Scan(&c2)
	}); err != nil {
		t.Fatal(err)
	}
	if c1 != "new" || c1State != "not-done" || c2 != "keep" {
		t.Fatalf("got c1=%q state=%q c2=%q, want new / not-done / keep", c1, c1State, c2)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error { return item.SetCriterionText(tx, "item-a", "nope", "x") })
	if !errors.Is(err, item.ErrCriterionMissing) {
		t.Fatalf("missing criterion: got %v, want ErrCriterionMissing", err)
	}
}
