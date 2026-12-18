package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A lander whose final landed receipt is durable but whose answer was lost (SQLITE_BUSY, exit 4)
// leaves the item held as land-harness-error. The receipt is proof of delivery, so the next
// reconcile must settle the item as landed and clear that hold rather than leave it in the queue.
func TestAHeldLandHarnessErrorWithFinalReceiptReconcilesToLanded(t *testing.T) {
	f, l := passFixture(t, "item-a")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "base")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "landed change")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			VALUES ('land-a', 'item-a', 'run-a', 'verdict-a', 'landed', ?, ?, ?, ?, 1)`, base, tip, base, tip)
		return err
	})
	ctx := context.Background()
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: "run-a"}, ReasonLandHarnessError, "the land program answered exit 4: store is busy"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.reconcileBeforeAdmission(ctx, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("reconcileBeforeAdmission: %v", err)
	}
	if got := itemStateOf(t, f.storePath, "item-a"); got != StateLanded {
		t.Fatalf("item-a state = %q, want %q", got, StateLanded)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults["item-a"]; held {
			t.Fatalf("item-a still held as %q after its final receipt landed, want the hold cleared", fault.Reason)
		}
		return nil
	})
}
