package drain

import (
	"context"
	"github.com/mschulkind-oss/tillr/definition"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func planOrder(t *testing.T, l *Loop) []string {
	t.Helper()
	var ids []string
	for _, p := range mustPlan(t, l) {
		ids = append(ids, p.decision.ItemID)
	}
	return ids
}

func TestBlockerPromotionPlansBlockerAheadOfWaiter(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES ('item-a', 'item-c', ?)`, item.EdgeKindBlockedBy)
		return err
	})
	got := planOrder(t, l)
	if len(got) != 3 || got[0] != "item-c" || got[1] != "item-a" || got[2] != "item-b" {
		t.Fatalf("order = %v, want item-c before item-a before item-b", got)
	}
}

func TestInheritedExpressMarksBlockerWhileWaiterUnfinished(t *testing.T) {
	f, _ := passFixture(t, "item-a", "item-b", "item-c")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET express=1 WHERE item_id='item-b'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES ('item-b', 'item-c', ?)`, item.EdgeKindBlockedBy)
		return err
	})
	var express bool
	st := openFixture(t, f.storePath)
	defer st.Close()
	err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		items, err := readItems(r)
		if err != nil {
			return err
		}
		edges, err := readEdges(r)
		if err != nil {
			return err
		}
		items, err = promoteBlockers(r, items, edges, definition.Definition{Finished: []string{"landed"}, Blocked: "blocked"})
		for _, row := range items {
			if row.ItemID == "item-c" {
				express = row.Express
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !express {
		t.Fatal("item-c did not inherit express from item-b")
	}
}

func TestWaitCycleOrderKeepsStoredOrder(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, e := range [][2]string{{"item-b", "item-c"}, {"item-c", "item-b"}} {
			if _, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES (?, ?, ?)`, e[0], e[1], item.EdgeKindBlockedBy); err != nil {
				return err
			}
		}
		return nil
	})
	got := planOrder(t, l)
	if len(got) != 3 || got[0] != "item-a" || got[1] != "item-b" || got[2] != "item-c" {
		t.Fatalf("order = %v", got)
	}
}
