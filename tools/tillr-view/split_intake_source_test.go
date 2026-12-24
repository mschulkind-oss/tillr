package main

import (
	"context"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFillItemIntakeSourcesLabelsUnstampedSplitParts(t *testing.T) {
	h := newServeHarness(t)
	const readable = "item-part-build-cache"
	legacy := splitPartID("item-parent", "old")
	h.exec(`CREATE TABLE IF NOT EXISTS item_splits (parent_id TEXT PRIMARY KEY, statement BLOB NOT NULL)`)
	h.seed(
		item.SeedItem{ItemID: "item-parent", Title: "Parent", State: "blocked"},
		item.SeedItem{ItemID: readable, Title: "Build cache", State: "in-queue"},
		item.SeedItem{ItemID: legacy, Title: "Old part", State: "in-queue"},
		item.SeedItem{ItemID: "item-part-stray", Title: "Not in a split", State: "in-queue"},
	)
	h.exec(`INSERT INTO item_splits(parent_id, statement) VALUES ('item-parent', '{"parts":[{"label":"new","item_id":"item-part-build-cache","required":true},{"label":"old","required":true}]}')`)

	items := []storeItem{{ItemID: readable}, {ItemID: legacy}, {ItemID: "item-part-stray"}}
	s, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error { return fillItemIntakeSources(r, items) }); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"split", "split", "apply"} {
		if got := items[i].IntakeSource; got != want {
			t.Errorf("%s intake source = %q, want %q", items[i].ItemID, got, want)
		}
	}
}
