package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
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
	}{{"landed", true}, {"resolved-elsewhere", true}, {"closed", true}, {"not-started", false}} {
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

// A settle-failed hold for a request that cannot be placed past a 64-byte tail is filed
// as a defect the drain clears once it lands, and a later request then files after the
// tail without changing the roadmap rank.
func TestSettleFailedPlacementHoldClearsWhenDefectLandsAndRequestFiles(t *testing.T) {
	const heldID = "item-request-held"
	tailRank := "r-00500" + strings.Repeat("m", 57)
	f, l := passFixture(t, heldID)
	admissionLoop(t, f, l)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-500','r','in-queue','r-00500','docs/roadmap.md',0)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-tail','tail','in-queue',?,0)`, tailRank)
		return err
	})
	if len(tailRank) != 64 {
		t.Fatalf("tail rank is %d bytes, want 64", len(tailRank))
	}

	detail := fmt.Sprintf("settle: cannot place item %q without changing a roadmap rank", heldID)
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: heldID}, ReasonSettleFailed, detail); err != nil {
		t.Fatal(err)
	}
	fault, held := activeFault(t, f, heldID)
	if !held || fault.Reason != ReasonSettleFailed {
		t.Fatalf("hold = %+v, held %v; want a settle-failed hold", fault, held)
	}
	if fault.ClearKind != "item" || fault.ClearItem == "" {
		t.Fatalf("hold has no clearing defect: %+v", fault)
	}
	defectID := fault.ClearItem

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, defectID)
		return err
	})
	if err := l.clearLandedItemFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, held := activeFault(t, f, heldID); held {
		t.Fatalf("settle-failed hold stands after defect %s landed", defectID)
	}

	var newID string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		env, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
			Words: []byte("Follow up after the tail."), Title: "Follow up after the tail",
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC), By: "owner", Via: "cli",
		})
		if err != nil {
			return fmt.Errorf("file request last after the tail: %w", err)
		}
		var body struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &body); err != nil {
			return err
		}
		newID = body.ItemID
		return nil
	})
	var newRank, roadmapRank, storedTail string
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT rank FROM items WHERE item_id=?`, newID).Scan(&newRank); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT rank FROM items WHERE item_id='item-roadmap-500'`).Scan(&roadmapRank); err != nil {
			return err
		}
		return r.QueryRow(`SELECT rank FROM items WHERE item_id='item-tail'`).Scan(&storedTail)
	})
	if newRank == "" || len(newRank) > 64 || newRank <= storedTail {
		t.Fatalf("request rank %q does not follow tail %q", newRank, storedTail)
	}
	if roadmapRank != "r-00500" {
		t.Fatalf("roadmap rank changed to %q", roadmapRank)
	}
}
