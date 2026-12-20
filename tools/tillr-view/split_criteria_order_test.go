package main

import (
	"context"
	"encoding/json"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

// TestSplitViewOrdersParentCoverageNaturally checks that split.parent.coverage lists criterion
// IDs c1, c2, c10, c16 in numeric order rather than lexical order.
func TestSplitViewOrdersParentCoverageNaturally(t *testing.T) {
	h := newServeHarness(t)
	ctx := context.Background()
	const parentID = "item-split-order"

	st := splitStatement{
		Parts: []splitPart{{Label: "a", Title: "Part A", Share: "Deliver A", Required: boolPtr(true)}},
		Coverage: map[string][]splitCoverage{
			"c16": {{ClosingCheck: true}},
			"c10": {{ClosingCheck: true}},
			"c2":  {{ClosingCheck: true}},
			"c1":  {{ClosingCheck: true}},
		},
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	h.seed(item.SeedItem{ItemID: parentID, Title: "Parent", State: "blocked", Ignore: true})

	s, err := store.Open(ctx, h.store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS item_splits (parent_id TEXT PRIMARY KEY, statement BLOB NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_splits(parent_id, statement) VALUES (?,?)`, parentID, raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	rs, err := store.OpenRead(ctx, h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		view, err := readItemSplitView(r, parentID)
		if err != nil || view == nil || view.Parent == nil {
			t.Fatalf("view = %+v, %v", view, err)
		}
		want := []string{"c1", "c2", "c10", "c16"}
		if len(view.Parent.Coverage) != len(want) {
			t.Fatalf("coverage rows = %+v, want %d", view.Parent.Coverage, len(want))
		}
		for i, row := range view.Parent.Coverage {
			if row.CriterionID != want[i] {
				t.Fatalf("coverage[%d] = %s, want %s", i, row.CriterionID, want[i])
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
