package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

const splitNoChangeFinding = `{"cause":"already on trunk","evidence":"checked trunk tree","why_no_change":"requirement already holds","evaluated_head":"abc123","worker_run":"run-nochange"}`

func TestSplitParentSatisfiedByNoChangeRequiredChild(t *testing.T) {
	f, l, _, parent, parts := splitClosingFixture(t)
	ctx := context.Background()

	landPartOnTrunk(t, f, parts["first"], "run-first", "first.txt", "A works\n", 101)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed', close_reason='no_change: requirement already holds', finding=? WHERE item_id=?`, splitNoChangeFinding, parts["second"])
		return err
	})

	why := parentWhyRow(t, ctx, l, f.storePath, parent)
	if why.Class == "needs you" || strings.Contains(why.Mover, "required part did not land") {
		t.Fatalf("no_change required child must not hold parent on owner: class=%q mover=%q why=%q", why.Class, why.Mover, why.Why)
	}
	if why.SplitParent == nil || why.SplitParent.RequiredLanded != 2 {
		t.Fatalf("no_change required child must count as satisfied: %+v", why.SplitParent)
	}
}

func TestSplitParentUnfinishedRequiredChildStillHoldsOwner(t *testing.T) {
	f, l, _, parent, parts := splitClosingFixture(t)
	ctx := context.Background()

	landPartOnTrunk(t, f, parts["first"], "run-first", "first.txt", "A works\n", 101)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DROP TRIGGER IF EXISTS items_sm_update`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state='abandoned', finding=? WHERE item_id=?`, splitNoChangeFinding, parts["second"])
		return err
	})

	why := parentWhyRow(t, ctx, l, f.storePath, parent)
	if why.SplitParent == nil || why.SplitParent.RequiredLanded != 1 {
		t.Fatalf("abandoned required child must not count as satisfied: %+v", why.SplitParent)
	}
	if why.Class == "ready" {
		t.Fatalf("parent must not be ready while an abandoned required child is unsatisfied: class=%q why=%q", why.Class, why.Why)
	}
}
