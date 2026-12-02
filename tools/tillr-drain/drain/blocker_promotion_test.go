package drain

import (
	"context"
	"github.com/mschulkind-oss/tillr/definition"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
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

func TestConflictReturnRanksAheadOfOrdinaryBehindExpressAndBlockers(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c", "item-d", "item-e", "item-f")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// item-b is express.
		if _, err := tx.Exec(`UPDATE items SET express=1 WHERE item_id='item-b'`); err != nil {
			return err
		}
		// item-e blocks item-c (active blocker).
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES ('item-c', 'item-e', ?)`, item.EdgeKindBlockedBy); err != nil {
			return err
		}
		// item-d returned with RefusalConflict on its latest run.
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, route, state, end_cause, started_at, finished_at) VALUES ('run-item-d-a1', 'item-d', 'lane-1', 'fixture', 'fixture', ?, 'normal-exit', '2026-12-01T00:00:00Z', '2026-12-01T00:01:00Z')`, run.StateExited); err != nil {
			return err
		}
		if err := appendEffect(tx, RefusalKind, "run-item-d-a1", refusalPayload{Step: RefusalConflict, ItemID: "item-d"}, l.cfg.Now()); err != nil {
			return err
		}
		// item-f has an interrupted -cfix continuation.
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, route, state, started_at, finished_at) VALUES ('run-item-f-a1-cfix', 'item-f', 'lane-2', 'fixture', 'fixture', ?, '2026-12-01T00:00:00Z', '')`, run.StateInterrupted); err != nil {
			return err
		}
		return nil
	})
	st := openFixture(t, f.storePath)
	defer st.Close()
	var got []string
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
		if err != nil {
			return err
		}
		for _, row := range items {
			got = append(got, row.ItemID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Express (item-b) and active blocker (item-e) stay ahead of conflict-returning items (item-d, item-f),
	// which rank ahead of unstarted ordinary items (item-a, item-c).
	want := []string{"item-b", "item-e", "item-d", "item-f", "item-a", "item-c"}
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}
