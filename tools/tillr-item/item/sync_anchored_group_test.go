package item_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// syncRoadmap runs a partial sync of one roadmap document.
func syncRoadmap(t *testing.T, s *store.Store, body string) item.SyncReport {
	t.Helper()
	in := item.SyncInput{Partial: true, Roadmaps: []string{"docs/tillr/roadmap.md"}, Documents: []item.SyncDocument{doc("docs/tillr/roadmap.md", body)}, At: syncAt}
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return report
}

// addAnchored files n non-roadmap siblings anchored before target.
func addAnchored(t *testing.T, s *store.Store, prefix string, n int, target string) []string {
	t.Helper()
	var ids []string
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("item-%s-%02d", prefix, i)
		exec(t, s, `INSERT INTO items(item_id,title,state,rank,rank_before,updated_at) VALUES(?,?, 'in-queue','',?,0)`, id, id, target)
		ids = append(ids, id)
	}
	return ids
}

// assertStrictlyBetween checks each id's rank is strictly inside (lo, hi) and ascending
// in the order given.
func assertStrictlyBetween(t *testing.T, s *store.Store, ids []string, lo, hi string) {
	t.Helper()
	prev := lo
	for _, id := range ids {
		got := column(t, s, `SELECT rank FROM items WHERE item_id=?`, id)
		if got <= prev || got >= hi {
			t.Fatalf("%s rank %q not strictly between %q and %q (prev %q)", id, got, lo, hi, prev)
		}
		prev = got
	}
}

// Crowded siblings anchored before a roadmap item are grouped and allocated strictly
// inside the roadmap band; a repeat sync writes nothing.
func TestAnchoredSiblingsGroupInsideRoadmapBandAndStayStable(t *testing.T) {
	s := syncStore(t)
	body := "## Next\n" + fromBlock("item-a", "") + fromBlock("item-b", "") + fromBlock("item-c", "")
	syncRoadmap(t, s, body)
	ids := addAnchored(t, s, "crowd", 70, "item-b")
	syncRoadmap(t, s, body)

	assertStrictlyBetween(t, s, ids, column(t, s, `SELECT rank FROM items WHERE item_id='item-a'`), column(t, s, `SELECT rank FROM items WHERE item_id='item-b'`))
	for _, id := range ids {
		if column(t, s, `SELECT rank_before FROM items WHERE item_id=?`, id) != "item-b" {
			t.Fatalf("%s lost its rank_before anchor", id)
		}
	}
	events := count(t, s, `SELECT count(*) FROM events`)
	report := syncRoadmap(t, s, body)
	if got := count(t, s, `SELECT count(*) FROM events`); got != events || report.UpdatedCount != 0 {
		t.Fatalf("unchanged sync appended %d events, updated %d", got-events, report.UpdatedCount)
	}
}

// Reordering the roadmap moves the anchored group with its target and keeps the
// anchor rank of each roadmap item unchanged within a sync.
func TestAnchoredGroupFollowsReorderedTarget(t *testing.T) {
	s := syncStore(t)
	syncRoadmap(t, s, "## Next\n"+fromBlock("item-a", "")+fromBlock("item-b", "")+fromBlock("item-c", ""))
	ids := addAnchored(t, s, "mv", 3, "item-b")
	syncRoadmap(t, s, "## Next\n"+fromBlock("item-a", "")+fromBlock("item-b", "")+fromBlock("item-c", ""))
	syncRoadmap(t, s, "## Next\n"+fromBlock("item-c", "")+fromBlock("item-a", "")+fromBlock("item-b", ""))
	assertStrictlyBetween(t, s, ids, column(t, s, `SELECT rank FROM items WHERE item_id='item-a'`), column(t, s, `SELECT rank FROM items WHERE item_id='item-b'`))
	assertFromOrder(t, s, strings.Join(append(append([]string{"item-c", "item-a"}, ids...), "item-b"), ","))
}

// The first roadmap item's group stays at or above the "r-" band floor.
func TestAnchoredGroupBeforeFirstRoadmapItemClampsToBandFloor(t *testing.T) {
	s := syncStore(t)
	exec(t, s, `INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-urgent','u','in-queue','0001',0)`)
	syncRoadmap(t, s, "## Next\n"+fromBlock("item-a", "")+fromBlock("item-b", ""))
	ids := addAnchored(t, s, "first", 2, "item-a")
	syncRoadmap(t, s, "## Next\n"+fromBlock("item-a", "")+fromBlock("item-b", ""))
	assertStrictlyBetween(t, s, ids, "r-", column(t, s, `SELECT rank FROM items WHERE item_id='item-a'`))
	if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-urgent'`); got != "0001" {
		t.Fatalf("urgent item rank changed to %q", got)
	}
	if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-a'`); got != "r-00010" {
		t.Fatalf("roadmap anchor changed to %q", got)
	}
}
