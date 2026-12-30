package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

// TestReconcileLandedItemsHealsInQueueWithFinalReceipt checks that an in-queue item with a
// current, unreverted final landed receipt is moved to landed by one reconcile call, and that
// neither that call nor a second one records a drain.reconciliation-fault event.
func TestReconcileLandedItemsHealsInQueueWithFinalReceipt(t *testing.T) {
	f, l := passFixture(t, "item-landed", "item-open")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "base")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "landed change")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			VALUES ('land-1', 'item-landed', 'run-landed', 'verdict-1', 'landed', ?, ?, ?, ?, 1)`, base, tip, base, tip)
		return err
	})

	states := func() map[string]string {
		out := map[string]string{}
		fixtureRead(t, f, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT item_id, state FROM items`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, st string
				if err := rows.Scan(&id, &st); err != nil {
					return err
				}
				out[id] = st
			}
			return rows.Err()
		})
		return out
	}
	if got := states()["item-landed"]; got != StateInQueue {
		t.Fatalf("precondition: item-landed state = %q, want %q", got, StateInQueue)
	}

	for i := 0; i < 2; i++ {
		if _, err := l.reconcileBeforeAdmission(context.Background(), l.cfg.Now().UTC()); err != nil {
			t.Fatalf("reconcileBeforeAdmission #%d: %v", i+1, err)
		}
	}
	got := states()
	if got["item-landed"] != StateLanded {
		t.Fatalf("item-landed state = %q, want %q", got["item-landed"], StateLanded)
	}
	if got["item-open"] != StateInQueue {
		t.Fatalf("item-open state = %q, want %q (no landing)", got["item-open"], StateInQueue)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, statepartition.ReconciliationFaultKind).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("drain.reconciliation-fault events = %d, want 0", n)
		}
		return nil
	})
}

func TestReconcileLandedItemsClearsSettleFailedWithFinalReceipt(t *testing.T) {
	f, l := passFixture(t, "item-settle-stuck")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "base")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "landed change")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			VALUES ('land-settle-1', 'item-settle-stuck', 'run-settle-1', 'verdict-1', 'landed', ?, ?, ?, ?, 1)`, base, tip, base, tip)
		return err
	})
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-settle-stuck", RunID: "run-settle-1", LaneID: "lane-1"}, ReasonSettleFailed,
		"judge: tillr-item state item-settle-stuck landed: exit status 3"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}

	if _, err := l.reconcileBeforeAdmission(context.Background(), l.cfg.Now().UTC()); err != nil {
		t.Fatalf("reconcileBeforeAdmission: %v", err)
	}

	if got := itemStateInStore(t, f, "item-settle-stuck"); got != StateLanded {
		t.Fatalf("item-settle-stuck state = %q, want %q", got, StateLanded)
	}
	var faults map[string]ItemFault
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		faults, err = ReadItemFaults(r)
		return err
	})
	if f, held := faults["item-settle-stuck"]; held {
		t.Fatalf("settle-failed hold still active after landed reconciliation: %+v", f)
	}
}
