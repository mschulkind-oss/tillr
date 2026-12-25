package planner

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/pendingprojection"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const projectionNoteKind = "test.pending-projection-note"

func init() {
	if err := event.Register(projectionNoteKind, "planner-test"); err != nil {
		panic(err)
	}
	// The gate and land programs register these; this test binary may not link them.
	for _, kind := range []string{"gate.verdict", "land.landing"} {
		if _, err := event.Lookup(kind); err != nil {
			if err := event.Register(kind, "planner-test"); err != nil {
				panic(err)
			}
		}
	}
}

type projectionStore struct {
	t  *testing.T
	st *store.Store
}

func newProjectionStore(t *testing.T, items ...string) projectionStore {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := projectionStore{t, st}
	s.write(func(tx *store.Tx) error {
		for _, id := range items {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,?,'in-queue',1)`, id, id); err != nil {
				return err
			}
		}
		return nil
	})
	return s
}

func (s projectionStore) write(fn func(*store.Tx) error) {
	s.t.Helper()
	if err := s.st.WriteTx(context.Background(), fn); err != nil {
		s.t.Fatal(err)
	}
}

// start appends a drain.started event the way the drain does, through the projection hook.
func (s projectionStore) start(itemID, runID string) {
	s.t.Helper()
	work := PendingWork{Decision: Decision{ItemID: itemID, LaneID: itemID, Seat: "build", Attempt: 1,
		RunRequest: &run.Request{RunID: runID, ItemID: itemID, LaneID: itemID, Backend: "pi"}}}
	s.write(func(tx *store.Tx) error {
		return runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, runID, work, time.Now())
	})
}

func (s projectionStore) setState(itemID, state string, hooked bool) {
	s.t.Helper()
	s.write(func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, state, itemID); err != nil {
			return err
		}
		if !hooked {
			return rawAppend(tx, projectionNoteKind, "item", itemID, `{}`)
		}
		_, err := tx.Append(event.Event{Kind: projectionNoteKind, ObjectType: "item", ObjectID: &itemID, At: time.Now(), Payload: []byte(`{}`)})
		return err
	})
}

// unhooked appends an event as a program that does not link the projection does.
func (s projectionStore) unhooked(kind, objectType, objectID, payload string) {
	s.t.Helper()
	s.write(func(tx *store.Tx) error { return rawAppend(tx, kind, objectType, objectID, payload) })
}

func rawAppend(tx *store.Tx, kind, objectType, objectID, payload string) error {
	_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?,?,?,?,?)`,
		time.Now().UnixMilli(), kind, objectType, objectID, payload)
	return err
}

func (s projectionStore) wantKinds(step string, itemIDs []string, want ...string) {
	s.t.Helper()
	if err := s.st.ReadTx(context.Background(), func(r *store.Reader) error {
		events, err := pendingprojection.ReadEvents(r, itemIDs)
		if err != nil {
			return err
		}
		var got []string
		for _, e := range events {
			got = append(got, e.Kind)
		}
		if !slices.Equal(got, want) {
			s.t.Errorf("%s: projected kinds = %v, want %v", step, got, want)
		}
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
}

func (s projectionStore) wantStoredRows(step string, want int) {
	s.t.Helper()
	if err := s.st.ReadTx(context.Background(), func(r *store.Reader) error {
		var rows, behind int
		if err := r.QueryRow(`SELECT count(*) FROM active_item_pending_events`).Scan(&rows); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT (SELECT max(seq) FROM events) - CAST(value AS INTEGER) FROM meta WHERE key='projection_head_seq'`).Scan(&behind); err != nil {
			return err
		}
		if rows != want || behind != 0 {
			s.t.Errorf("%s: stored rows = %d with head %d behind, want %d rows and 0 behind", step, rows, behind, want)
		}
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
}

func TestPendingProjectionReopenedItemKeepsEarlierHistory(t *testing.T) {
	t.Parallel()
	s := newProjectionStore(t, "item-a", "item-b")
	s.start("item-a", "run-a1")
	s.start("item-b", "run-b1")
	// These name only the run, by object and by payload, and the run has no runs row.
	s.write(func(tx *store.Tx) error {
		id, landing := "run-a1", "landing-a1"
		if _, err := tx.Append(event.Event{Kind: "gate.verdict", ObjectType: "run", ObjectID: &id, At: time.Now(), Payload: []byte(`{}`)}); err != nil {
			return err
		}
		_, err := tx.Append(event.Event{Kind: "land.landing", ObjectType: "landing", ObjectID: &landing, At: time.Now(), Payload: []byte(`{"run_id":"run-a1"}`)})
		return err
	})
	s.unhooked("drain.examined", "run", "run-a1", `{}`)
	s.setState("item-a", "closed", true)
	s.wantKinds("closed", nil, "drain.started")

	s.setState("item-a", "in-queue", true)
	s.start("item-a", "run-a2")
	s.wantKinds("reopened", []string{"item-a"}, "drain.started", "gate.verdict", "land.landing", "drain.examined", "drain.started")
	s.wantStoredRows("reopened", 6)
}

func TestPendingProjectionReopenedItemReachesWarmCache(t *testing.T) {
	t.Parallel()
	s := newProjectionStore(t, "item-a", "item-b")
	s.start("item-a", "run-a1")
	s.start("item-b", "run-b1")
	s.unhooked("drain.examined", "run", "run-a1", `{}`)
	s.setState("item-a", "closed", true)
	read := func(step string, want bool) {
		t.Helper()
		if err := s.st.ReadTx(context.Background(), func(r *store.Reader) error {
			works, _, err := ReadPendingHistory(r)
			if err != nil {
				return err
			}
			if got := works["item-a"] != nil; got != want {
				t.Errorf("%s: item-a has pending work = %v, want %v", step, got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	read("closed", false)
	s.setState("item-a", "in-queue", true)
	read("reopened", true)
}

func TestPendingProjectionCatchesUpUnhookedEvents(t *testing.T) {
	t.Parallel()
	s := newProjectionStore(t, "item-a", "item-b")
	s.start("item-a", "run-a1")
	s.unhooked("gate.verdict", "run", "run-a1", `{}`)
	s.unhooked("land.landing", "landing", "landing-a1", `{"run_id":"run-a1"}`)
	s.wantKinds("before a hooked write", nil, "drain.started", "gate.verdict", "land.landing")
	s.wantKinds("other item", []string{"item-b"})

	s.start("item-b", "run-b1")
	s.wantKinds("after a hooked write", nil, "drain.started", "gate.verdict", "land.landing", "drain.started")
	s.wantStoredRows("after a hooked write", 4)
}

func TestPendingProjectionCatchesUpUnhookedReopen(t *testing.T) {
	t.Parallel()
	s := newProjectionStore(t, "item-a", "item-b", "item-c")
	s.start("item-a", "run-a1")
	s.start("item-c", "run-c1")
	s.setState("item-a", "closed", true)
	s.setState("item-a", "in-queue", false)
	s.setState("item-c", "closed", false)
	s.wantKinds("before a hooked write", []string{"item-a"}, "drain.started")

	s.start("item-b", "run-b1")
	s.wantKinds("after a hooked write", []string{"item-a"}, "drain.started")
	s.wantStoredRows("closed item-c is evicted", 2)
}

// A store written before the projection caught up unhooked events can have a row whose head
// has already passed them. The first read sees them, the first append rebuilds once.
func TestPendingProjectionHealsIncompleteRowsOnce(t *testing.T) {
	t.Parallel()
	s := newProjectionStore(t, "item-a", "item-b")
	s.start("item-a", "run-a1")
	s.unhooked("land.landing", "landing", "landing-a1", `{"run_id":"run-a1"}`)
	s.start("item-b", "run-b1")
	loseLanding := func() {
		t.Helper()
		s.write(func(tx *store.Tx) error {
			_, err := tx.Exec(`DELETE FROM active_item_pending_events WHERE kind='land.landing'`)
			return err
		})
	}
	loseLanding()
	s.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM meta WHERE key='pending_projection_rebuild_v2'`)
		return err
	})
	s.wantStoredRows("pre-fix store", 2)
	s.wantKinds("first read", []string{"item-a"}, "drain.started", "land.landing")
	s.wantKinds("first full read", nil, "drain.started", "land.landing", "drain.started")

	s.start("item-b", "run-b2")
	s.wantStoredRows("first append", 4)
	s.wantKinds("healed", []string{"item-a"}, "drain.started", "land.landing")

	// A second rebuild would restore the row deleted here.
	loseLanding()
	s.start("item-b", "run-b3")
	s.wantStoredRows("second append", 4)
	s.wantKinds("not rebuilt again", []string{"item-a"}, "drain.started")
}

func TestPendingProjectionBackfillsOnlyOutstandingTerminalDispatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	s := projectionStore{t, st}
	// Simulate a store written before the dispatch index existed.
	s.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP TABLE pending_dispatch_runs;
INSERT INTO items(item_id,title,state,updated_at)
VALUES ('item-a','a','in-queue',1),('item-b','b','in-queue',1)`)
		return err
	})
	s.start("item-a", "superseded")
	s.start("item-a", "settled")
	s.unhooked("drain.examined", "run", "settled", `{}`)
	s.setState("item-a", "closed", true)
	s.unhooked("drain.started", "run", "primary", `{"decision":{"item_id":"item-b","run_request":{"run_id":"primary"},"parallel":[{"run_request":{"run_id":"sibling"}}]}}`)
	s.setState("item-b", "closed", true)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s.st = st
	s.wantKinds("backfill", nil, "drain.started")
	s.wantKinds("settled", []string{"item-a"})
	s.wantStoredRows("closed items stay out of the active projection", 0)
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		works, byRun, err := ReadPendingHistoryForItems(r, []string{"item-a", "item-b"}, nil)
		if err != nil {
			return err
		}
		if work := works["item-b"]; len(works) != 1 || work == nil || work.Done || byRun["sibling"] != work {
			t.Fatalf("terminal work not recovered: works=%v, byRun=%v", works, byRun)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.unhooked("drain.examined", "run", "sibling", `{}`)
	s.wantKinds("sibling settled shared claim before hook catches up", nil)
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		works, _, err := ReadPendingHistory(r)
		if len(works) != 0 {
			t.Fatalf("cold fold loaded settled terminal work while head lagged: %v", works)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.setState("item-b", "closed", true)
	s.wantKinds("sibling settled shared claim after hook catches up", nil)
}
