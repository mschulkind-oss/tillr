package pendingprojection_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/pendingprojection"
	"github.com/mschulkind-oss/tillr/store"
)

// Restoring an item's history runs inside a write transaction, so it must reach the item's
// events through indexes rather than scan the log.
func TestHistoryQueryDoesNotScanEvents(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// The columns and index of the real runs table that the query uses.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS runs(run_id TEXT PRIMARY KEY, item_id TEXT, started_at INTEGER);
CREATE INDEX IF NOT EXISTS runs_item_started ON runs(item_id, started_at)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		query, err := pendingprojection.HistorySQLForTest(r)
		if err != nil {
			return err
		}
		rows, err := r.Query(`EXPLAIN QUERY PLAN `+query, "item", 1)
		if err != nil {
			return err
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plan = append(plan, detail)
		}
		text := strings.Join(plan, "\n")
		for _, index := range []string{"events_pending_item (<expr>=?)", "(object_id=?", "idx_events_payload_run_id"} {
			if !strings.Contains(text, index) {
				t.Errorf("plan does not use %s:\n%s", index, text)
			}
		}
		if strings.Contains(text, "SCAN events") || strings.Contains(text, "SEARCH events USING INDEX events_by_kind") {
			t.Errorf("plan reads the log by scan or by kind:\n%s", text)
		}
		if strings.Count(text, "events_pending_item") != 1 {
			t.Errorf("a run lookup walks every event that names no item:\n%s", text)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
}

// A store already at the current schema version predates the history index, so an ordinary
// writable open has to add it.
func TestExistingStoreGainsHistoryIndex(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP INDEX events_pending_item`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err = store.Open(ctx, path, true); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='events_pending_item'`).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("history index count after reopening = %d, want 1", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
