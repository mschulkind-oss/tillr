package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func itemFaultActive(t *testing.T, f refusalLoopFixture, id string) bool {
	t.Helper()
	var held bool
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		_, held = faults[id]
		return err
	})
	return held
}

func TestFaultClearedByItemRecordsBlockedByEdge(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return l.recordItemFaultTx(tx, ItemFault{ItemID: "item-a", Reason: ReasonStageFailed, Detail: "boom", ClearKind: "item", ClearItem: "item-b"})
	})
	var kind string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT kind FROM item_edges WHERE item_id='item-a' AND blocked_by='item-b'`).Scan(&kind)
	})
	if kind != "blocked_by" {
		t.Fatalf("edge kind %q", kind)
	}
}

func TestFaultClearedByItemClearsOnLandedOrResolvedElsewhereOnly(t *testing.T) {
	for _, tc := range []struct {
		state string
		clear bool
	}{{"landed", true}, {"resolved-elsewhere", true}, {"closed", false}, {"not-started", false}} {
		t.Run(tc.state, func(t *testing.T) {
			f, l := passFixture(t, "item-a", "item-b")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := l.recordItemFaultTx(tx, ItemFault{ItemID: "item-a", Reason: ReasonStageFailed, Detail: "boom", ClearKind: "item", ClearItem: "item-b"}); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-b'`, tc.state)
				return err
			})
			if err := l.clearLandedItemFaults(context.Background()); err != nil {
				t.Fatal(err)
			}
			if held := itemFaultActive(t, f, "item-a"); held == tc.clear {
				t.Fatalf("state %s: fault held = %v", tc.state, held)
			}
			if !tc.clear {
				return
			}
			var raw string
			fixtureRead(t, f, func(r *store.Reader) error {
				return r.QueryRow(`SELECT payload FROM events WHERE kind='drain.item-fault-cleared' ORDER BY seq DESC LIMIT 1`).Scan(&raw)
			})
			var p map[string]any
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				t.Fatal(err)
			}
			if p["by"] != "drain" || p["blocker_item"] != "item-b" || p["resolution"] != tc.state {
				t.Fatalf("payload %v", p)
			}
		})
	}
}

func TestFaultClearedByClosedToolingDefect(t *testing.T) {
	for _, state := range []string{"closed", StateLanded, StateResolvedElsewhere} {
		t.Run(state, func(t *testing.T) {
			const defectID = "defect-tooling-fixed"
			f, l := passFixture(t, "item-a", defectID)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := l.recordItemFaultTx(tx, ItemFault{ItemID: "item-a", Reason: ReasonStageFailed, Detail: "broken tool", ClearKind: "item", ClearItem: defectID}); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, state, defectID)
				return err
			})

			if err := l.clearLandedItemFaults(context.Background()); err != nil {
				t.Fatal(err)
			}
			if held := itemFaultActive(t, f, "item-a"); held {
				t.Fatalf("tooling defect state %s did not release item-a fault", state)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var count int
				if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id='item-a' AND blocked_by=?`, defectID).Scan(&count); err != nil {
					return err
				}
				if count != 0 {
					t.Fatalf("stale blocked_by edge to %s remains after %s", defectID, state)
				}
				return nil
			})
		})
	}
}
