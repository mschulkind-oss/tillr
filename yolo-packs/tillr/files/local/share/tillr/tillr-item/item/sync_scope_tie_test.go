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

// Neither the source nor its tied neighbor is in the sync's scope, so neither side
// of the tie can be re-keyed: the new item takes the tie key and no unread item
// changes. The dry run and the sync agree.
func TestNarrowedSyncPlacesBetweenTwoUnreadTiedNeighborsWithTheTieKey(t *testing.T) {
	s := tiedFixture(t)
	in := item.SyncInput{Partial: true, At: syncAt, Documents: []item.SyncDocument{
		doc("docs/new.md", fromBlock("item-sp", "item-source")),
	}}
	preview, perr, written, werr := previewAndWrite(t, s, in)
	if perr != nil || werr != nil {
		t.Fatalf("preview %v, write %v", perr, werr)
	}
	if !reflect.DeepEqual(preview.Placed, written.Placed) {
		t.Fatalf("preview %v, written %v", preview.Placed, written.Placed)
	}
	for id, want := range map[string]string{"item-sp": "aa", "item-source": "aa", "item-tie": "aa", "item-out": "c"} {
		if got := column(t, s, `SELECT rank FROM items WHERE item_id='`+id+`'`); got != want {
			t.Fatalf("%s rank %q, want %q", id, got, want)
		}
	}
}

// A narrowed sync that read the source but not the source's tied neighbor places
// beside the source by re-keying the source side of the tie, below it, so the
// unread neighbor keeps its key.
func TestNarrowedSyncPlacesBesideReadSourceWhenUnreadNeighborSharesItsKey(t *testing.T) {
	s := tiedFixture(t)
	in := item.SyncInput{Partial: true, At: syncAt, Documents: []item.SyncDocument{
		doc("docs/seed.md", fromBlock("item-source", "")+fromBlock("item-sp", "item-source")),
	}}
	preview, perr, written, werr := previewAndWrite(t, s, in)
	if perr != nil || werr != nil {
		t.Fatalf("preview %v, write %v", perr, werr)
	}
	if !reflect.DeepEqual(preview.Placed, written.Placed) {
		t.Fatalf("preview %v, written %v", preview.Placed, written.Placed)
	}
	assertFromOrder(t, s, "item-source,item-sp,item-tie,item-out")
	if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-tie'`); got != "aa" {
		t.Fatalf("unread neighbor re-keyed to %q", got)
	}
}

// An id that sorts outside the tie would land elsewhere than beside its source, so
// the tie key is not used and the narrowed sync still refuses, naming the placement.
func TestNarrowedSyncStillRefusesTieKeyPlacementThatIdOrderWouldMove(t *testing.T) {
	s := tiedFixture(t)
	in := item.SyncInput{Partial: true, At: syncAt, Documents: []item.SyncDocument{
		doc("docs/new.md", fromBlock("item-first", "item-source")),
	}}
	_, perr, _, werr := previewAndWrite(t, s, in)
	if perr == nil || werr == nil || perr.Error() != werr.Error() {
		t.Fatalf("preview %v, write %v: want the same refusal", perr, werr)
	}
	if !strings.Contains(werr.Error(), `unread item "item-tie"`) {
		t.Fatalf("refusal %q does not name the unread item", werr)
	}
}
