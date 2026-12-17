package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// Guard: a ready trunk-repair item dispatches at once even when every ordinary lane is
// busy, while the queued ordinary item stays held on the full lane. It passed before the
// change; it locks in that the repair path does not wait behind ordinary work.
func TestTrunkRepairPreemptsFullOrdinaryLanes(t *testing.T) {
	f, l, fixer, _ := fixerRoutingFixture(t)
	l.cfg.Lanes = []string{"lane-1"}
	at := l.cfg.Now().UTC()
	busy := run.Request{RunID: "run-item-declared-a1", ItemID: "item-declared", LaneID: "lane-1", Backend: "fixture", Seat: "build"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.ClaimLease(context.Background(), tx, busy, "lane-1", at)
		return err
	})

	if d := planFor(t, l, fixer); d.Action != ActionDispatch {
		t.Fatalf("ready trunk-repair fixer behind full ordinary lanes = %+v, want dispatch", d)
	}
	if d := planFor(t, l, "item-spare"); d.Action == ActionDispatch {
		t.Fatalf("ordinary item dispatched onto full ordinary lanes = %+v", d)
	}
}
