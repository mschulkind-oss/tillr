package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

// A conflict-answer@v1 landing that returns its parent item to in-queue (answerBlock) must
// record a non-final landing kind. A final receipt on an open item is the
// final-receipt-on-open-item fault that wedges the item in invalid-tuple (TILLR-167).
func TestConflictAnswerLandingKindKeepsReconcileClean(t *testing.T) {
	f, l, _, base := designAnswerFixture(t)
	c := landedAnswer(t, base, "item-a")

	kind := "final"
	args := landArgs(c)
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--kind" {
			kind = args[i+1]
		}
	}
	if kind != "early" {
		t.Fatalf("landArgs for a BlockConflict candidate = %q, want --kind early", args)
	}

	// Record the landing as tillr-land records it for that kind.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,kind,event_seq) VALUES('land-ca-item-a',?,?,'verdict-ca','landed',?,?,?,?,?,1)`,
			c.ItemID, c.RunID, base, base, base, base, kind)
		return err
	})
	if err := l.answerBlock(context.Background(), c); err != nil {
		t.Fatalf("answerBlock: %v", err)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-a'`).Scan(&state); err != nil {
			return err
		}
		if state == StateLanded {
			t.Fatalf("item-a state = %q, a conflict answer must not land the parent item", state)
		}
		blast, err := statepartition.AssessSnapshot(r)
		if err != nil {
			return err
		}
		for _, fault := range blast.Faults {
			if fault.Kind == statepartition.FaultFinalReceiptOpen {
				t.Fatalf("reconcile fault %+v on item-a, want zero FaultFinalReceiptOpen", fault)
			}
		}
		return nil
	})

	// Subsequent dispatch is clean: admission is not refused for item-a.
	blast, err := l.reconcileBeforeAdmission(context.Background(), l.cfg.Now().UTC())
	if err != nil {
		t.Fatalf("reconcileBeforeAdmission: %v", err)
	}
	if !blast.AllowsItem("item-a") {
		t.Fatalf("item-a not admitted after the conflict-answer landing: faults=%+v", blast.Faults)
	}
}
