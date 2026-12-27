package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A settle-failed hold that routeEscalation wrote for a repeated OBSTACLE: seat is filed
// against an investigation item and clears on its own once that item lands, with no
// release sweep of its own.
func TestSettleFailedSeatDiagnosisClearsWhenInvestigationLands(t *testing.T) {
	const heldID = "item-a"
	const detail = "conflict conflict-item-a needs drain diagnosis: OBSTACLE: seat TRIED: read the section MISSING: a tricky-seat route"
	f, l := passFixture(t, heldID, "item-investigation")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return l.recordItemFaultTx(tx, ItemFault{ItemID: heldID, Reason: ReasonSettleFailed, Detail: detail, ClearKind: "item", ClearItem: "item-investigation"})
	})
	if _, held := activeFault(t, f, heldID); !held {
		t.Fatal("seat diagnosis hold was not recorded")
	}
	if err := l.clearLandedItemFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, held := activeFault(t, f, heldID); !held {
		t.Fatal("hold cleared before the investigation item landed")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-investigation'`)
		return err
	})
	if err := l.clearLandedItemFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, held := activeFault(t, f, heldID); held {
		t.Fatal("seat diagnosis hold stands after the investigation item landed")
	}
}
