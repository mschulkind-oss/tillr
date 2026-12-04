package item_test

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A Destination{To: "last"} placement lands after every roadmap-ranked (r-...)
// item, whichever other items are in the order: with a ranked neighbor, with an
// unranked in-order tail (a crowded-order respace), and across repeated placements.
func TestPlaceLastLandsAfterRoadmapRankBand(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items [][2]string // id, rank
	}{
		{"ranked-only", [][2]string{{"item-r1", "r-00010"}, {"item-r2", "r-00020"}, {"item-old", "5000"}}},
		{"roadmap-only", [][2]string{{"item-r1", "r-00010"}, {"item-r2", "r-00020"}}},
		{"unranked-tail", [][2]string{{"item-r1", "r-00010"}, {"item-r2", "r-00020"}, {"item-unranked", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := syncStore(t)
			for _, it := range tc.items {
				exec(t, s, `INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES(?,?,?,?,?,0)`,
					it[0], it[0], "in-queue", it[1], map[bool]string{true: "docs/tillr/roadmap.md"}[len(it[1]) > 1 && it[1][0] == 'r'])
			}
			for _, id := range []string{"item-last-1", "item-last-2"} {
				exec(t, s, `INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?,?,0)`, id, id, "in-queue", "0001")
				if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
					_, err := item.Place(context.Background(), tx, id, item.Destination{To: "last"}, syncAt, "owner", "cli")
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-r1'`); got != "r-00010" {
				t.Fatalf("roadmap rank rewritten: %q", got)
			}
			if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-r2'`); got != "r-00020" {
				t.Fatalf("roadmap rank rewritten: %q", got)
			}
			for _, id := range []string{"item-last-1", "item-last-2"} {
				if got := column(t, s, `SELECT rank FROM items WHERE item_id=?`, id); got <= "r-00020" {
					t.Fatalf("%s rank %q is not after the roadmap band", id, got)
				}
			}
			if a, b := column(t, s, `SELECT rank FROM items WHERE item_id='item-last-1'`), column(t, s, `SELECT rank FROM items WHERE item_id='item-last-2'`); a >= b {
				t.Fatalf("second last placement %q not after first %q", b, a)
			}
		})
	}
}
