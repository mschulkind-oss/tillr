package itemfaultclear

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHoldLifecycleSweepSettlesAdmittedFault(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed the durable facts of a committed admission. Sweep must keep them while the
	// investigation is open and clear them through the router once it finishes.
	f := faults.Hold{ItemID: "held", Reason: holdlifecycle.ReasonStageFailed, ClearKind: "item", ClearItem: "investigation"}
	body, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at)
			VALUES ('held', 'Held item', 'in-queue', 1), ('investigation', 'Investigation', 'in-queue', 1)`); err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{Kind: faults.HeldKind, ObjectType: "item", ObjectID: &f.ItemID, Payload: body, At: at}); err != nil {
			return err
		}
		if _, err := item.RecordHold(tx, item.HoldRecord{ItemID: f.ItemID, Cause: item.HoldCauseItemFault, AuthorizedMover: "drain", ReleasePredicate: f.Reason}, at); err != nil {
			return err
		}
		return RecordEdge(tx, f)
	}); err != nil {
		t.Fatal(err)
	}

	sweep := func(wantCleared, wantHeld int) {
		t.Helper()
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			n, err := Sweep(tx, at.Add(time.Second), nil)
			if err != nil {
				return err
			}
			if n != wantCleared {
				return fmt.Errorf("sweep cleared %d faults, want %d", n, wantCleared)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			active, err := faults.Read(r)
			if err != nil {
				return err
			}
			var holds, edges int
			if err := r.QueryRow(`SELECT
				(SELECT count(*) FROM holds WHERE item_id=? AND cause=? AND state='active'),
				(SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=? AND kind='blocked_by')`,
				f.ItemID, item.HoldCauseItemFault, f.ItemID, f.ClearItem).Scan(&holds, &edges); err != nil {
				return err
			}
			if len(active) != wantHeld || holds != wantHeld || edges != wantHeld {
				return fmt.Errorf("active faults=%d, holds=%d, edges=%d; want %d of each", len(active), holds, edges, wantHeld)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	sweep(0, 1)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='resolved-elsewhere' WHERE item_id=?`, f.ClearItem)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sweep(1, 0)
	sweep(0, 0)
}
