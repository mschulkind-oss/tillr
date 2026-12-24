package item_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func syncSeatBlockAt(t *testing.T, s *store.Store, at time.Time, seat, criterion string) item.SyncReport {
	t.Helper()
	content := fmt.Sprintf(`# Plan

### Build the thing

<!-- tillr: item id="item-build-thing" paths="tools/thing/" seat=%q -->

- **c1:** %s
`, seat, criterion)
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Documents: []item.SyncDocument{doc("docs/work.md", content)},
			At:        at,
		})
		return err
	}); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	return report
}

func editBlockSeat(t *testing.T, s *store.Store, seat string, at time.Time) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.EditItem(context.Background(), tx, item.EditItemInput{
			ItemID: "item-build-thing",
			By:     "operator",
			Seat:   &seat,
			At:     at,
		})
		return err
	}); err != nil {
		t.Fatalf("edit seat: %v", err)
	}
}

func TestSyncBlockKeepsOperatorSeatOverrideAcrossReconciliations(t *testing.T) {
	s := syncStore(t)
	syncSeatBlockAt(t, s, syncAt, "build", "The thing builds.")
	editBlockSeat(t, s, "tricky", syncAt.Add(time.Second))

	report := syncSeatBlockAt(t, s, syncAt.Add(2*time.Second), "build", "The thing builds and is checked.")
	if len(report.Updated) != 1 || report.Updated[0] != "item-build-thing" {
		t.Fatalf("first reconciliation updated %v, want item-build-thing", report.Updated)
	}
	if got := column(t, s, `SELECT seat FROM items WHERE item_id='item-build-thing'`); got != "tricky" {
		t.Fatalf("seat after first reconciliation = %q, want tricky", got)
	}

	report = syncSeatBlockAt(t, s, syncAt.Add(3*time.Second), "design", "The thing builds and is checked.")
	if len(report.Unchanged) != 1 || report.Unchanged[0] != "item-build-thing" {
		t.Fatalf("second reconciliation unchanged %v, want item-build-thing", report.Unchanged)
	}
	if got := column(t, s, `SELECT seat FROM items WHERE item_id='item-build-thing'`); got != "tricky" {
		t.Fatalf("seat after repeated reconciliation = %q, want tricky", got)
	}
}

func TestSyncBlockKeepsNoopOperatorSeatOverride(t *testing.T) {
	s := syncStore(t)
	syncSeatBlockAt(t, s, syncAt, "build", "The thing builds.")
	editBlockSeat(t, s, "build", syncAt.Add(time.Second))

	syncSeatBlockAt(t, s, syncAt.Add(2*time.Second), "tricky", "The thing builds and is checked.")
	if got := column(t, s, `SELECT seat FROM items WHERE item_id='item-build-thing'`); got != "build" {
		t.Fatalf("seat after reconciliation = %q, want explicit no-op override build", got)
	}
	if got := column(t, s, `SELECT seat_override FROM items WHERE item_id='item-build-thing'`); got != "1" {
		t.Fatalf("seat_override after reconciliation = %q, want 1", got)
	}
}

func TestSyncBlockStillUpdatesSeatWithoutOperatorOverride(t *testing.T) {
	s := syncStore(t)
	syncSeatBlockAt(t, s, syncAt, "build", "The thing builds.")

	syncSeatBlockAt(t, s, syncAt.Add(time.Second), "tricky", "The thing builds and is checked.")
	if got := column(t, s, `SELECT seat FROM items WHERE item_id='item-build-thing'`); got != "tricky" {
		t.Fatalf("seat after block update = %q, want tricky", got)
	}
	if got := column(t, s, `SELECT seat_override FROM items WHERE item_id='item-build-thing'`); got != "0" {
		t.Fatalf("seat_override after block update = %q, want 0", got)
	}
}
