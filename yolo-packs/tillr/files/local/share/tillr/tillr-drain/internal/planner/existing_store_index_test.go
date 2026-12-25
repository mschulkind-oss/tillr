package planner

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// An existing store written before items_plannable_terminal and runs_plannable_terminal
// existed carries neither index. Planning must not name either index in a query (a hard
// INDEXED BY on a missing index fails every prepare, so the drain crash-looped before it
// could dispatch), and a migrating open of the same store must add both indexes without
// touching its rows, idempotently.
func TestExistingStoreWithoutPlannerIndexesPlansAndMigratesCleanly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tillr.db")
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

	// Build the store with the current schema, insert one queued item and one terminal
	// item that the terminal index covers, then drop the two indexes to reproduce a store
	// written before they existed.
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct{ id, state string }{{"item-queued", "in-queue"}, {"item-done", "landed"}}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, updated_at) VALUES (?, ?, 'in-queue', 'build', 1)`, r.id, r.id); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", r.id, map[string]any{"item_id": r.id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'landed', recur_interval_ms = 1000 WHERE item_id = 'item-done'`); err != nil {
			return err
		}
		for _, stmt := range []string{`DROP INDEX IF EXISTS items_plannable_terminal`, `DROP INDEX IF EXISTS runs_plannable_terminal`} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	indexes := func(t *testing.T, s *store.Store) map[string]bool {
		t.Helper()
		got := map[string]bool{}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			for _, name := range []string{"items_plannable_terminal", "runs_plannable_terminal"} {
				var n int
				if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&n); err != nil {
					return err
				}
				got[name] = n == 1
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// plan reads the planning facts and runs a full Plan, which is what a drain pass does.
	plan := func(t *testing.T, s *store.Store) map[string]planningItemState {
		t.Helper()
		var states map[string]planningItemState
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			states, err = readPlanningItemStates(r)
			if err != nil {
				return err
			}
			_, err = Plan(r, Pass{Now: "2026-12-25T00:00:00Z"}, nil, nil)
			return err
		}); err != nil {
			t.Fatalf("planning an existing store without planner indexes: %v", err)
		}
		return states
	}
	checkRows := func(t *testing.T, states map[string]planningItemState) {
		t.Helper()
		if got := states["item-queued"]; got.state != "in-queue" {
			t.Errorf("queued item after open = %+v, want state in-queue", got)
		}
		if got := states["item-done"]; got.state != "landed" || !got.keepTerminal {
			t.Errorf("terminal item after open = %+v, want landed and kept", got)
		}
	}

	// A read-only open of the not-yet-migrated store must read and plan without crashing,
	// and must not migrate: the indexes stay absent.
	ro, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatalf("read-only open of pre-index store: %v", err)
	}
	checkRows(t, plan(t, ro))
	if got := indexes(t, ro); got["items_plannable_terminal"] || got["runs_plannable_terminal"] {
		t.Fatalf("read-only open migrated the store: indexes present = %v", got)
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}

	// The drain startup path opens with create=true, which migrates and must add both
	// indexes while keeping every row.
	for pass := 1; pass <= 2; pass++ {
		s, err := store.Open(ctx, path, true)
		if err != nil {
			t.Fatalf("migrating open %d of pre-index store: %v", pass, err)
		}
		got := indexes(t, s)
		if !got["items_plannable_terminal"] || !got["runs_plannable_terminal"] {
			t.Fatalf("migrating open %d: indexes present = %v, want both", pass, got)
		}
		checkRows(t, plan(t, s))
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
