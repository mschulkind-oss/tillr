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

// A closed historical roadmap-governed item that still holds its old rank key
// (e.g. r-00040) is not in the active queue order and must not block a narrowed
// sync from placing a new plan slice after a source sharing that key, even when
// the new item's id does not sort between the two neighbors.
func TestNarrowedSyncPlacesAfterSourceSharingKeyWithClosedRoadmapNeighbor(t *testing.T) {
	s := syncStore(t)
	runSync(t, s, "", doc("docs/seed.md",
		fromBlock("item-source", "")+fromBlock("item-tie", "")+fromBlock("item-next", "")))
	exec(t, s, `UPDATE items SET rank='r-00040', roadmap_file='docs/roadmap.md' WHERE item_id='item-source'`)
	exec(t, s, `UPDATE items SET state='closed', rank='r-00040', roadmap_file='docs/roadmap.md' WHERE item_id='item-tie'`)
	exec(t, s, `UPDATE items SET rank='r-00050', roadmap_file='docs/roadmap.md' WHERE item_id='item-next'`)

	// Narrowed sync reads only the new plan document; both item-source and the
	// closed roadmap-governed item-tie are unread, and item-first sorts before
	// item-source so a tie-key fallback cannot apply.
	in := item.SyncInput{
		Partial: true,
		At:      syncAt,
		Documents: []item.SyncDocument{
			doc("docs/plan.md", fromBlock("item-first", "item-source")),
		},
	}
	preview, perr, written, werr := previewAndWrite(t, s, in)
	if perr != nil || werr != nil {
		t.Fatalf("preview %v, write %v", perr, werr)
	}
	if !reflect.DeepEqual(preview.Placed, written.Placed) {
		t.Fatalf("preview %v, written %v", preview.Placed, written.Placed)
	}
	gotNew := column(t, s, `SELECT rank FROM items WHERE item_id='item-first'`)
	if !(gotNew > "r-00040" && gotNew < "r-00050") {
		t.Fatalf("new slice rank %q, want strictly between r-00040 and r-00050", gotNew)
	}
	for id, want := range map[string]string{
		"item-source": "r-00040",
		"item-tie":    "r-00040",
		"item-next":   "r-00050",
	} {
		if got := column(t, s, `SELECT rank FROM items WHERE item_id='`+id+`'`); got != want {
			t.Fatalf("%s rank %q, want %q", id, got, want)
		}
	}
}

// When a closed/landed unread source shares its historical rank key (r-00040)
// with an active unread neighbor, narrowed sync places new plan slices just
// below the tie in the active queue without modifying either unread row.
func TestNarrowedSyncPlacesAfterClosedSourceSharingKeyWithActiveUnreadNeighbor(t *testing.T) {
	s := syncStore(t)
	runSync(t, s, "", doc("docs/seed.md",
		fromBlock("item-prev", "")+fromBlock("item-source", "")+fromBlock("item-tie", "")))
	exec(t, s, `UPDATE items SET rank='r-00030', roadmap_file='docs/roadmap.md' WHERE item_id='item-prev'`)
	exec(t, s, `UPDATE items SET state='closed', rank='r-00040', roadmap_file='docs/roadmap.md' WHERE item_id='item-source'`)
	exec(t, s, `UPDATE items SET rank='r-00040', roadmap_file='docs/roadmap.md' WHERE item_id='item-tie'`)

	in := item.SyncInput{
		Partial: true,
		At:      syncAt,
		Documents: []item.SyncDocument{
			doc("docs/plan.md", fromBlock("item-first", "item-source")+fromBlock("item-second", "item-source")),
		},
	}
	preview, perr, written, werr := previewAndWrite(t, s, in)
	if perr != nil || werr != nil {
		t.Fatalf("preview %v, write %v", perr, werr)
	}
	if !reflect.DeepEqual(preview.Placed, written.Placed) {
		t.Fatalf("preview %v, written %v", preview.Placed, written.Placed)
	}
	firstRank := column(t, s, `SELECT rank FROM items WHERE item_id='item-first'`)
	secondRank := column(t, s, `SELECT rank FROM items WHERE item_id='item-second'`)
	if !("r-00030" < firstRank && firstRank < secondRank && secondRank < "r-00040") {
		t.Fatalf("slice ranks first=%q second=%q, want r-00030 < first < second < r-00040", firstRank, secondRank)
	}
	for id, want := range map[string]string{
		"item-prev":   "r-00030",
		"item-source": "r-00040",
		"item-tie":    "r-00040",
	} {
		if got := column(t, s, `SELECT rank FROM items WHERE item_id='`+id+`'`); got != want {
			t.Fatalf("%s rank %q, want %q", id, got, want)
		}
	}
}
