package planner

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReadSplitPartStatesUsesRecordedIDs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const readable = "item-part-build-cache"
	legacy := item.SplitPartID("parent", "old")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SeedItems(tx,
			item.SeedItem{ItemID: readable, Title: "Build cache", State: "landed"},
			item.SeedItem{ItemID: legacy, Title: "Old part", State: "landed"},
		)
	}); err != nil {
		t.Fatal(err)
	}
	states := map[string]string{"parent": "blocked"}
	splits := map[string]item.SplitStatement{"parent": {Parts: []item.SplitPart{{Label: "new", ItemID: readable}, {Label: "old"}}}}
	if err := s.ReadTx(ctx, func(r *store.Reader) error { return readSplitPartStates(r, states, splits) }); err != nil {
		t.Fatal(err)
	}
	if len(states) != 3 || states[readable] != "landed" || states[legacy] != "landed" {
		t.Fatalf("states = %v, want both parts landed", states)
	}
}
