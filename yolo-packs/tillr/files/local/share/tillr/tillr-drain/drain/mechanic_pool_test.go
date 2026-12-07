package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func setItemSeat(t *testing.T, f refusalLoopFixture, itemID, seat string) {
	t.Helper()
	s, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat = ? WHERE item_id = ?`, seat, itemID)
		return err
	}); err != nil {
		t.Fatalf("setting seat %q on %s: %v", seat, itemID, err)
	}
}

func TestMechanicPoolRunsOutsideOrdinaryMaxAgents(t *testing.T) {
	f, l := passFixture(t, "item-ord-1", "item-ord-2", "item-mech-1", "item-mech-2")
	l.cfg.Policy.Seats = map[string]string{item.SeatMechanic: "fixture"}
	setItemSeat(t, f, "item-mech-1", item.SeatMechanic)
	setItemSeat(t, f, "item-mech-2", item.SeatMechanic)

	at := l.cfg.Now().UTC()
	lanes := []string{"lane-1"} // ordinary --max-agents = 1
	mechSettings := &settings.MechanicSettings{MaxConcurrent: 1}

	got := planDecisionByItem(t, f, Pass{
		Now:            at.Format(time.RFC3339Nano),
		AvailableLanes: &lanes,
		ItemWorktrees:  true,
		Mechanic:       mechSettings,
		Build:          l.plannerBuild(),
	}, l.cfg.Policy)

	if got["item-ord-1"].Action != ActionDispatch {
		t.Fatalf("item-ord-1 = %+v, want dispatch", got["item-ord-1"])
	}
	if got["item-ord-2"].Action != ActionHold || got["item-ord-2"].Reason != ReasonAgentLimit {
		t.Fatalf("item-ord-2 = %+v, want hold/%s", got["item-ord-2"], ReasonAgentLimit)
	}
	// Mechanic item 1 dispatches even though ordinary --max-agents (1) is full.
	if got["item-mech-1"].Action != ActionDispatch || got["item-mech-1"].Seat != item.SeatMechanic {
		t.Fatalf("item-mech-1 = %+v, want mechanic dispatch outside ordinary lanes", got["item-mech-1"])
	}
	// Second mechanic item waits on the dedicated max_concurrent=1 mechanic pool.
	if got["item-mech-2"].Action != ActionHold || got["item-mech-2"].Reason != ReasonAgentLimit {
		t.Fatalf("item-mech-2 = %+v, want hold/%s", got["item-mech-2"], ReasonAgentLimit)
	}
	if got["item-mech-2"].DeferredBy != got["item-mech-1"].RunRequest.RunID {
		t.Fatalf("item-mech-2 DeferredBy = %q, want %q", got["item-mech-2"].DeferredBy, got["item-mech-1"].RunRequest.RunID)
	}
}
