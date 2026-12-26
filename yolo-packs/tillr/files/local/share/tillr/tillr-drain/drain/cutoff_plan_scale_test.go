package drain

import (
	"context"
	"fmt"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// seedCutoffPendingFixture ranks itemCount items, the first half inside v0.9 and the second half
// behind it, sets the v0.9 cutoff, and persists a Ready continuation for each item behind the
// cutoff, so each one is decided from its pending record.
func seedCutoffPendingFixture(t *testing.T, itemCount int) (refusalLoopFixture, *Loop) {
	t.Helper()
	ids := make([]string, itemCount)
	for i := range ids {
		ids[i] = fmt.Sprintf("item-scale-%03d", i)
	}
	f := newRefusalLoopFixtureWithLanes(t, 1, ids...)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.TmpUsagePath = t.TempDir()
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	holdWALKeeper(t, f.storePath)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i, id := range ids {
			milestone := "v0.9: Reliable local storage"
			if i >= itemCount/2 {
				milestone = "v1.0: Offline client"
			}
			if _, err := tx.Exec(`UPDATE items SET rank = ?, roadmap_milestone = ? WHERE item_id = ?`,
				fmt.Sprintf("%04d", i), milestone, id); err != nil {
				return err
			}
		}
		return nil
	})
	seedMilestoneIDs(t, f.storePath)
	if _, _, err := SetCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetCutoff(v0.9): %v", err)
	}
	at := l.cfg.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range ids[itemCount/2:] {
			req := &run.Request{RunID: "run-" + id + "-a1-n2", ItemID: id, LaneID: "lane-1", Backend: "fixture", NodeID: "build"}
			dec := Decision{ItemID: id, LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Seat: "build", RunRequest: req}
			if err := appendEffect(tx, nodeAdvancedKind, req.RunID, &pendingWork{Decision: dec, Ready: true}, at); err != nil {
				return err
			}
		}
		return nil
	})
	return f, l
}

// TestCutoffPendingPlanningScalesWithoutPerItemRereads pins that a planning pass decides the
// cutoff hold of each pending item from the pass's own cutoff snapshot. Re-reading the cutoff
// and every item per pending item made planning quadratic in the item count.
func TestCutoffPendingPlanningScalesWithoutPerItemRereads(t *testing.T) {
	for _, itemCount := range []int{20, 80} {
		t.Run(fmt.Sprintf("items=%d", itemCount), func(t *testing.T) {
			_, l := seedCutoffPendingFixture(t, itemCount)
			cutoffByIDLookups.Store(0)
			plans := mustPlan(t, l)
			if got := cutoffByIDLookups.Load(); got != 0 {
				t.Fatalf("planning re-read the cutoff for %d pending items; want 0 per-item re-reads", got)
			}
			seen := map[string]bool{}
			for _, p := range plans {
				if p.decision.ItemID == "" {
					continue
				}
				seen[p.decision.ItemID] = true
				var idx int
				if _, err := fmt.Sscanf(p.decision.ItemID, "item-scale-%03d", &idx); err != nil {
					t.Fatalf("unexpected item id %q", p.decision.ItemID)
				}
				behind := idx >= itemCount/2
				held := holdReasonMatches(p.decision.Reason, milestoneHoldReason)
				if behind && (p.decision.Action == ActionDispatch || p.decision.Action == ActionRetry) {
					t.Fatalf("item %s is behind the cutoff but planned %s (%s)", p.decision.ItemID, p.decision.Action, p.decision.Reason)
				}
				if behind && !held {
					t.Fatalf("item %s is behind the cutoff but reason = %q, want %q", p.decision.ItemID, p.decision.Reason, milestoneHoldReason)
				}
				if !behind && held {
					t.Fatalf("item %s is inside the cutoff but held with %q", p.decision.ItemID, p.decision.Reason)
				}
			}
			if len(seen) != itemCount {
				t.Fatalf("planned %d distinct items, want %d", len(seen), itemCount)
			}
		})
	}
}
