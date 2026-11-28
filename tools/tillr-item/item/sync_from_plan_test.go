package item

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// placeFrom runs inside sync's write transaction, once for each created item placed from
// a source. On 2026-11-28 its order query evaluated a subquery for every item, each one
// scanning every item.update event's payload (591 items by 1,986 updates), so one sync that
// created 13 items held the store's write lock for about 49 seconds and the drain loop's
// session heartbeat failed behind it. The siblings must be read in one pass over the
// update events, not once per item.
func TestPlaceFromOrderReadsTheUpdateEventsOnce(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var plan []string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`EXPLAIN QUERY PLAN `+placeFromOrder, UpdateKind, "item-source")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plan = append(plan, detail)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	for _, step := range plan {
		if strings.Contains(step, "CORRELATED") {
			t.Fatalf("placeFrom's order query reads the update events once per item:\n%s", strings.Join(plan, "\n"))
		}
	}
}
