package planner

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// seedColdHistoryStore builds a store with one active item and one terminal item whose
// pending history holds terminalEvents events. The terminal history is written without the
// append hook, so the projection never sees it, and the terminal item is set to landed.
// legacy also drops the projection watermark and rebuild marker, which is the state of a
// store that predates the projection: its history is only in the event log.
func seedColdHistoryStore(t *testing.T, terminalEvents int, legacy bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, id := range []string{"open-1", "done-1"} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,?,'in-queue',1)`, id, id); err != nil {
				return err
			}
		}
		for i := range terminalEvents {
			payload := `{"decision":{"item_id":"done-1"}}`
			if err := rawAppend(tx, "drain.started", "run", fmt.Sprintf("run-done-%d", i), payload); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='done-1'`); err != nil {
			return err
		}
		openRun := "run-open-1"
		if _, err := tx.Append(event.Event{Kind: "drain.started", ObjectType: "run", ObjectID: &openRun, At: time.Now(),
			Payload: []byte(`{"decision":{"item_id":"open-1"}}`)}); err != nil {
			return err
		}
		if legacy {
			_, err := tx.Exec(`DELETE FROM meta WHERE key IN ('projection_head_seq','pending_projection_rebuild_v2')`)
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

// coldPendingRead reads the cold pending history of path through a fresh read store and
// returns the number of SQL result rows this process read to do it. The counter is
// SQLRowsRead because the projection readers query raw rows that EventRowsRead does not see.
func coldPendingRead(t *testing.T, path string) (*PendingHistoryState, int64) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var state *PendingHistoryState
	before := store.SQLRowsRead()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		state, err = ReadPendingHistoryState(r)
		return err
	}); err != nil {
		t.Fatalf("cold pending read: %v", err)
	}
	return state, store.SQLRowsRead() - before
}

// TestColdPendingReadOnLegacyStoreVisitsNoTerminalHistory is the c1 regression: on a store
// without a projection watermark, a cold pending read must not fold terminal history from
// seq 0, and it must still return the active item's work.
func TestColdPendingReadOnLegacyStoreVisitsNoTerminalHistory(t *testing.T) {
	// Sequential: it counts rows on the process-wide store.SQLRowsRead counter.
	const terminal = 2000
	path := seedColdHistoryStore(t, terminal, true)
	state, rows := coldPendingRead(t, path)
	if rows >= terminal {
		t.Fatalf("cold read on a legacy store visited %d event rows; terminal history is %d (seq = 0 fold)", rows, terminal)
	}
	if state.Works["done-1"] != nil {
		t.Fatalf("terminal item done-1 was folded into the active state")
	}
	if state.Works["open-1"] == nil {
		t.Fatalf("active item open-1 missing from the cold read")
	}
}

// TestColdPendingReadWorkIsBoundedByActiveState is the c7 fixture: 100 versus 100,000
// historical terminal pending events must cost the same event-row work on a cold read.
func TestColdPendingReadWorkIsBoundedByActiveState(t *testing.T) {
	// Sequential: it counts rows on the process-wide store.SQLRowsRead counter.
	if testing.Short() {
		t.Skip("100000-event fixture is heavy-gate work")
	}
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%v", legacy), func(t *testing.T) {
			_, small := coldPendingRead(t, seedColdHistoryStore(t, 100, legacy))
			_, large := coldPendingRead(t, seedColdHistoryStore(t, 100000, legacy))
			t.Logf("event rows read: 100 terminal=%d, 100000 terminal=%d", small, large)
			const bound = 64 // active-only work: the open item's own events plus a constant
			if large > bound || small > bound {
				t.Fatalf("cold read work is not active-bounded: small=%d large=%d bound=%d", small, large, bound)
			}
			if large != small {
				t.Fatalf("cold read work grew with terminal history: small=%d large=%d", small, large)
			}
		})
	}
}
