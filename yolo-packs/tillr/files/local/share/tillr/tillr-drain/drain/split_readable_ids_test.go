package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSplitParentCountsUseRecordedPartIDs(t *testing.T) {
	yes := true
	const landed, closed = "item-part-build-cache", "item-part-write-docs"
	legacy := item.SplitPartID("parent", "old")
	var def definition.Definition
	if err := openDrainScopedTestStore(t).ReadTx(context.Background(), func(r *store.Reader) error {
		rec, err := definition.ForReader(r)
		def = rec.Parsed
		return err
	}); err != nil {
		t.Fatal(err)
	}
	answer := WhyAnswer{Rows: []WhyRow{{ItemID: "parent", State: StateBlocked}}}
	decorateSplitParents(&answer,
		map[string]item.SplitStatement{"parent": {Parts: []item.SplitPart{
			{Label: "cache", ItemID: landed, Required: &yes},
			{Label: "docs", ItemID: closed, Required: &yes},
			{Label: "old", Required: &yes},
		}}},
		map[string]string{landed: StateLanded, closed: "closed", legacy: StateLanded},
		map[string]string{closed: "resolved elsewhere"},
		map[string]bool{}, map[string]splitclosing.State{}, def)
	sp := answer.Rows[0].SplitParent
	if sp == nil || sp.Landed != 2 || sp.Closed != 1 || sp.RequiredLanded != 3 || sp.Queued != 0 {
		t.Fatalf("SplitParent = %+v, want 2 landed and 1 closed, all satisfied", sp)
	}
}

func TestScopedWhyIncludesReadableSplitFamily(t *testing.T) {
	f, l, parent := splitFixture(t)
	ctx := context.Background()
	parts, err := FileSplit(ctx, f.root, f.storePath, parent, strings.NewReader(splitExample), l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	if parts["extra"] == item.SplitPartID(parent, "extra") {
		t.Fatalf("fixture filed a legacy id: %v", parts)
	}
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// The optional part has no dependency edge to the parent or its siblings, so only
	// the split statement connects them.
	for _, named := range []string{parent, parts["extra"]} {
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			rec, err := definition.ForReader(r)
			if err != nil {
				return err
			}
			rows, _, _, err := readScopedItemsForWhy(r, rec.Parsed, named, nil)
			if err != nil {
				return err
			}
			got := map[string]bool{}
			for _, row := range rows {
				got[row.ItemID] = true
			}
			for _, want := range []string{parent, parts["first"], parts["second"], parts["extra"]} {
				if !got[want] {
					t.Errorf("why %s: scope is missing %s", named, want)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
