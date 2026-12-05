package item_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// tiedFixture holds a source and its next neighbor on one key, and an item beyond
// them on a later key that no narrowed sync reads.
func tiedFixture(t *testing.T) *store.Store {
	t.Helper()
	s := syncStore(t)
	runSync(t, s, "", doc("docs/seed.md", fromBlock("item-source", "")+fromBlock("item-tie", "")))
	exec(t, s, `UPDATE items SET rank='aa' WHERE item_id IN ('item-source','item-tie')`)
	exec(t, s, `INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-out','Out','in-queue','c',0)`)
	return s
}

func previewAndWrite(t *testing.T, s *store.Store, in item.SyncInput) (item.SyncReport, error, item.SyncReport, error) {
	t.Helper()
	var preview, written item.SyncReport
	perr := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		preview, err = item.Sync(context.Background(), r, nil, in)
		return err
	})
	werr := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		written, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	})
	return preview, perr, written, werr
}

func TestNarrowedSyncPlacesBesideSourceWhoseNeighborSharesItsKey(t *testing.T) {
	s := tiedFixture(t)
	content := "[Seed](seed.md)\n" + fromBlock("item-first", "item-source") + fromBlock("item-second", "item-source")
	in := item.SyncInput{Partial: true, Roadmaps: []string{"docs/roadmap.md"}, At: syncAt, Documents: []item.SyncDocument{
		doc("docs/roadmap.md", content), doc("docs/seed.md", fromBlock("item-source", "")+fromBlock("item-tie", "")),
	}}
	preview, perr, written, werr := previewAndWrite(t, s, in)
	if perr != nil || werr != nil {
		t.Fatalf("preview %v, write %v", perr, werr)
	}
	if !reflect.DeepEqual(preview.Placed, written.Placed) {
		t.Fatalf("preview %v, written %v", preview.Placed, written.Placed)
	}
	assertFromOrder(t, s, "item-out,item-source,item-first,item-second,item-tie")
	if column(t, s, `SELECT rank FROM items WHERE item_id='item-out'`) != "c" || column(t, s, `SELECT rank FROM items WHERE item_id='item-source'`) != "r-00010" {
		t.Fatal("placement changed unread rank or failed to assign roadmap rank")
	}
}

func TestNarrowedSyncRefusalNamesThePlacementAndDryRunReportsIt(t *testing.T) {
	s := tiedFixture(t)
	// Neither the source's neighbor nor the source is in the sync's scope.
	in := item.SyncInput{Partial: true, Roadmaps: []string{"docs/roadmap.md"}, At: syncAt, Documents: []item.SyncDocument{
		doc("docs/roadmap.md", fromBlock("item-first", "item-source")),
	}}
	before := column(t, s, `SELECT group_concat(item_id||'='||rank) FROM (SELECT * FROM items ORDER BY item_id)`)
	_, perr, _, werr := previewAndWrite(t, s, in)
	if perr == nil || werr == nil {
		t.Fatalf("preview %v, write %v: want both refused", perr, werr)
	}
	if perr.Error() != werr.Error() {
		t.Fatalf("dry run %q differs from the sync %q", perr, werr)
	}
	for _, want := range []string{`item "item-first"`, `source "item-source"`, `"item-source" (key "aa")`, `"item-tie" (key "aa")`, `unread item "item-tie"`} {
		if !strings.Contains(werr.Error(), want) {
			t.Fatalf("refusal %q lacks %q", werr, want)
		}
	}
	if after := column(t, s, `SELECT group_concat(item_id||'='||rank) FROM (SELECT * FROM items ORDER BY item_id)`); after != before {
		t.Fatalf("a refused sync changed ranks: %s -> %s", before, after)
	}
}

// A narrowed sync that read the source but not the source's tied neighbor places
// beside the source by re-keying the source side of the tie, below it, so the
// unread neighbor keeps its key.
func TestNarrowedSyncPlacesBesideReadSourceWhenUnreadNeighborSharesItsKey(t *testing.T) {
	s := tiedFixture(t)
	in := item.SyncInput{Partial: true, At: syncAt, Documents: []item.SyncDocument{
		doc("docs/seed.md", fromBlock("item-source", "")+fromBlock("item-first", "item-source")),
	}}
	preview, perr, written, werr := previewAndWrite(t, s, in)
	if perr != nil || werr != nil {
		t.Fatalf("preview %v, write %v", perr, werr)
	}
	if !reflect.DeepEqual(preview.Placed, written.Placed) {
		t.Fatalf("preview %v, written %v", preview.Placed, written.Placed)
	}
	assertFromOrder(t, s, "item-source,item-first,item-tie,item-out")
	if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-tie'`); got != "aa" {
		t.Fatalf("unread neighbor re-keyed to %q", got)
	}
}
