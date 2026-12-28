package faults

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-drain/schema"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	for _, kind := range []string{HeldKind, ClearedKind, "boundary.check"} {
		_ = event.Register(kind, "faults-test")
	}
}

func TestReadForItems(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	appendEvent := func(kind, objType, objID string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, ?, ?, ?, ?)`, kind, objType, objID, string(raw))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// item-a: active fault held.
	appendEvent(HeldKind, "item", "item-a", Hold{ItemID: "item-a", RunID: "run-a", Reason: "dirty-worktree", Detail: "untracked file"})
	// item-b: out-of-scope active fault held.
	appendEvent(HeldKind, "item", "item-b", Hold{ItemID: "item-b", RunID: "run-b", Reason: "dirty-worktree", Detail: "other item"})
	// item-c: held then cleared.
	appendEvent(HeldKind, "item", "item-c", Hold{ItemID: "item-c", RunID: "run-c", Reason: "dirty-worktree", Detail: "cleared later"})
	appendEvent(ClearedKind, "item", "item-c", Hold{Reason: "dirty-worktree"})
	// item-d: dirty boundary.check conviction referencing item-d and item-b.
	appendEvent("boundary.check", "run", "run-d", map[string]any{
		"clean": false,
		"runs": []map[string]string{
			{"item_id": "item-d", "run_id": "run-d"},
			{"item_id": "item-b", "run_id": "run-b"},
		},
		"first_violation": map[string]string{
			"kind":   "path",
			"target": "/outside",
			"detail": "wrote outside target",
		},
	})

	ro, err := store.OpenRead(ctx, s.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		qBefore := store.SQLQueriesIssued()
		empty, err := ReadForItems(r, nil, nil)
		if err != nil {
			return err
		}
		if len(empty) != 0 {
			t.Fatalf("empty ReadForItems = %+v, want empty", empty)
		}
		if got := store.SQLQueriesIssued() - qBefore; got != 0 {
			t.Fatalf("empty ReadForItems issued %d queries, want 0", got)
		}

		got, err := ReadForItems(r, []string{"item-a", "item-c", "item-d"}, []string{"run-a", "run-d"})
		if err != nil {
			return err
		}
		if len(got) != 2 {
			t.Fatalf("ReadForItems returned %d holds, want 2: %+v", len(got), got)
		}
		if got["item-a"].Reason != "dirty-worktree" {
			t.Fatalf("item-a = %+v, want dirty-worktree", got["item-a"])
		}
		if got["item-d"].Reason != "host-boundary-violation" {
			t.Fatalf("item-d = %+v, want host-boundary-violation", got["item-d"])
		}
		if _, ok := got["item-b"]; ok {
			t.Fatalf("unexpected out-of-scope item-b in holds: %+v", got)
		}
		if _, ok := got["item-c"]; ok {
			t.Fatalf("cleared item-c still present in holds: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadItemFaultsCachingAndInvalidation(t *testing.T) {
	defaultFaultCache.reset()
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	appendEvent := func(kind, objType, objID string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, ?, ?, ?, ?)`, kind, objType, objID, string(raw))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendEvent(HeldKind, "item", "item-1", Hold{ItemID: "item-1", RunID: "run-1", Reason: "settle-failed", Detail: "initial"})

	ro, err := store.OpenRead(ctx, s.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	readAll := func() map[string]Hold {
		t.Helper()
		var got map[string]Hold
		if err := ro.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			got, err = Read(r)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	// 1. Cold read triggers one full rebuild.
	got := readAll()
	if len(got) != 1 || got["item-1"].Detail != "initial" {
		t.Fatalf("cold Read = %+v, want item-1", got)
	}
	if defaultFaultCache.fullRebuilds.Load() != 1 {
		t.Fatalf("fullRebuilds = %d, want 1", defaultFaultCache.fullRebuilds.Load())
	}

	// Mutate caller's map to verify cache isolation.
	delete(got, "item-1")
	got["bogus"] = Hold{ItemID: "bogus"}

	// 2. Repeated read with unchanged store is an exact cache hit.
	got = readAll()
	if len(got) != 1 || got["item-1"].Detail != "initial" {
		t.Fatalf("warm Read = %+v, want isolated item-1", got)
	}
	if defaultFaultCache.hits.Load() != 1 || defaultFaultCache.fullRebuilds.Load() != 1 || defaultFaultCache.incremental.Load() != 0 {
		t.Fatalf("counters after hit = hits:%d inc:%d full:%d, want 1/0/1",
			defaultFaultCache.hits.Load(), defaultFaultCache.incremental.Load(), defaultFaultCache.fullRebuilds.Load())
	}

	// 3. Appending unrelated events and mutating/touching the WAL never re-fold faults.
	appendEvent("drain.loop-pass", "loop", "loop-1", map[string]any{"pass": 1})
	appendEvent("drain.checkpoint-not-restarted", "drain", "drain-1", map[string]any{"checkpoint": 1})
	appendEvent("drain.quota-updated", "drain", "drain-1", map[string]any{"quota": 1})
	walPath := s.Path() + "-wal"
	if _, err := os.Stat(walPath); err == nil {
		now := time.Now()
		if err := os.Chtimes(walPath, now, now); err != nil {
			t.Fatal(err)
		}
	}
	got = readAll()
	if len(got) != 1 || got["item-1"].Detail != "initial" {
		t.Fatalf("after unrelated event Read = %+v, want item-1", got)
	}
	if defaultFaultCache.hits.Load() != 2 || defaultFaultCache.fullRebuilds.Load() != 1 || defaultFaultCache.incremental.Load() != 0 {
		t.Fatalf("counters after unrelated events/WAL touch = hits:%d inc:%d full:%d, want 2/0/1",
			defaultFaultCache.hits.Load(), defaultFaultCache.incremental.Load(), defaultFaultCache.fullRebuilds.Load())
	}

	// 4. Appending a new fault event incrementally folds only the delta.
	appendEvent(HeldKind, "item", "item-2", Hold{ItemID: "item-2", RunID: "run-2", Reason: "stage-failed", Detail: "second"})
	got = readAll()
	if len(got) != 2 || got["item-2"].Reason != "stage-failed" {
		t.Fatalf("after second fault Read = %+v, want item-1 and item-2", got)
	}
	if defaultFaultCache.incremental.Load() != 1 || defaultFaultCache.fullRebuilds.Load() != 1 {
		t.Fatalf("counters after new fault = inc:%d full:%d, want 1/1",
			defaultFaultCache.incremental.Load(), defaultFaultCache.fullRebuilds.Load())
	}

	// 5. Clearing a fault incrementally updates the cached state.
	appendEvent(ClearedKind, "item", "item-1", Hold{Reason: "settle-failed"})
	got = readAll()
	if len(got) != 1 || got["item-2"].Reason != "stage-failed" {
		t.Fatalf("after clear Read = %+v, want only item-2", got)
	}
	if defaultFaultCache.incremental.Load() != 2 || defaultFaultCache.fullRebuilds.Load() != 1 {
		t.Fatalf("counters after clear = inc:%d full:%d, want 2/1",
			defaultFaultCache.incremental.Load(), defaultFaultCache.fullRebuilds.Load())
	}

	// 6. Writable Tx.Reader() sees uncommitted appends and does not pollute cache on rollback.
	sentinelErr := errors.New("rollback")
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		raw, _ := json.Marshal(Hold{ItemID: "item-uncommitted", Reason: "settle-failed", Detail: "temp"})
		if _, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, ?, 'item', 'item-uncommitted', ?)`, HeldKind, string(raw)); err != nil {
			return err
		}
		inTx, err := Read(tx.Reader())
		if err != nil {
			return err
		}
		if _, ok := inTx["item-uncommitted"]; !ok {
			t.Fatalf("Read(tx.Reader()) missed uncommitted fault: %+v", inTx)
		}
		return sentinelErr
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("WriteTx err = %v, want sentinel", err)
	}
	got = readAll()
	if _, ok := got["item-uncommitted"]; ok {
		t.Fatalf("rolled-back fault leaked into cache: %+v", got)
	}

	// 7. Replacing the store file at the same path invalidates and triggers a full rebuild.
	storePath := s.Path()
	ro.Close()
	s.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(storePath + suffix)
	}
	s2, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	ro2, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro2.Close()
	if err := ro2.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = Read(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("after store replacement Read = %+v, want empty", got)
	}
	if defaultFaultCache.fullRebuilds.Load() != 1 {
		t.Fatalf("fullRebuilds after store replacement = %d, want 1 (new store read came from its current projection)", defaultFaultCache.fullRebuilds.Load())
	}
}

func TestReadItemFaultsUsesCurrentProjection(t *testing.T) {
	defaultFaultCache.reset()
	ctx := context.Background()
	st, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	append := func(kind, itemID string, payload Hold) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				At: time.UnixMilli(int64(len(raw))), Kind: kind, ObjectType: "item",
				ObjectID: &itemID, Payload: raw,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// A realistic long history with only a small active set is the shape that made every
	// drain tick re-read and re-decode completed fault events.
	for i := range 500 {
		id := fmt.Sprintf("item-%04d", i)
		append(HeldKind, id, Hold{
			ItemID: id, RunID: "run-" + id, LaneID: "lane-1", HeadSHA: "abc123",
			WorkerHeadSHA: "def456", Reason: "settle-failed", Detail: "realistic diagnostic detail",
			ClearKind: "check-and-commit", ClearChecks: "go-test", ClearCommit: "abc123",
		})
		if i >= 25 {
			append(ClearedKind, id, Hold{Reason: "settle-failed"})
		}
	}

	assertParity := func(stage string) {
		t.Helper()
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			want, err := readUncached(tx.Reader())
			if err != nil {
				return err
			}
			beforeReads := store.EventLogReads()
			got, err := Read(tx.Reader())
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s projected Read differs from full fold\ngot:  %+v\nwant: %+v", stage, got, want)
			}
			if n := store.EventLogReads() - beforeReads; n != 0 {
				t.Fatalf("%s Read made %d event-log queries through queryEvents, want 0", stage, n)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	assertParity("unchanged")
	assertParity("repeat unchanged")
	append(HeldKind, "item-new", Hold{ItemID: "item-new", RunID: "run-new", Reason: "stage-failed", Detail: "new"})
	assertParity("new hold")
	boundaryPayload, err := json.Marshal(map[string]any{
		"clean": false,
		"runs":  []Hold{{ItemID: "item-boundary", RunID: "run-boundary", LaneID: "lane-2"}},
		"first_violation": map[string]string{
			"kind": "path", "target": "/outside", "detail": "wrote outside target",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		id := "run-boundary"
		_, err := tx.Append(event.Event{At: time.UnixMilli(3), Kind: "boundary.check", ObjectType: "run", ObjectID: &id, Payload: boundaryPayload})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertParity("boundary conviction")
	append(ClearedKind, "item-0000", Hold{Reason: "settle-failed"})
	assertParity("clear")
	append(HeldKind, "item-0001", Hold{ItemID: "item-0001", RunID: "run-1-new", Reason: "stage-failed", Detail: "superseding reason"})
	assertParity("new reason")

	if got := defaultFaultCache.fullRebuilds.Load(); got != 0 {
		t.Fatalf("projected reads performed %d full fault folds, want 0", got)
	}
}

func setupFaultBenchmarkStore(b *testing.B, faultCount int) (*store.Store, *store.Store) {
	b.Helper()
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := range faultCount {
			itemID := fmt.Sprintf("item-%03d", i)
			raw, err := json.Marshal(Hold{
				ItemID: itemID,
				RunID:  fmt.Sprintf("run-%03d", i),
				Reason: "settle-failed",
				Detail: "benchmark fault payload with realistic diagnostic detail",
			})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, ?, 'item', ?, ?)`, HeldKind, itemID, string(raw)); err != nil {
				return err
			}
			if i%2 == 0 {
				clr, _ := json.Marshal(Hold{Reason: "settle-failed"})
				if _, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (2, ?, 'item', ?, ?)`, ClearedKind, itemID, string(clr)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	ro, err := store.OpenRead(ctx, s.Path())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		ro.Close()
		s.Close()
	})
	return s, ro
}

func BenchmarkReadItemFaultsUncached(b *testing.B) {
	_, ro := setupFaultBenchmarkStore(b, 200)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if err := ro.ReadTx(ctx, func(r *store.Reader) error {
			_, err := readUncached(r)
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadItemFaultsCached(b *testing.B) {
	defaultFaultCache.reset()
	_, ro := setupFaultBenchmarkStore(b, 200)
	ctx := context.Background()
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		_, err := Read(r)
		return err
	}); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		if err := ro.ReadTx(ctx, func(r *store.Reader) error {
			_, err := Read(r)
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func setupProjectedFaultBenchmarkStore(b *testing.B) *store.Store {
	b.Helper()
	ctx := context.Background()
	st, err := store.InitFixture(ctx, filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { st.Close() })
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`)
		if err != nil {
			return err
		}
		for i := range 1000 {
			id := fmt.Sprintf("item-%04d", i)
			hold := Hold{ItemID: id, RunID: "run-" + id, Reason: "settle-failed", Detail: "benchmark fault payload with realistic diagnostic detail"}
			raw, err := json.Marshal(hold)
			if err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{At: time.UnixMilli(1), Kind: HeldKind, ObjectType: "item", ObjectID: &id, Payload: raw}); err != nil {
				return err
			}
			if i >= 10 {
				clear, err := json.Marshal(Hold{Reason: "settle-failed"})
				if err != nil {
					return err
				}
				if _, err := tx.Append(event.Event{At: time.UnixMilli(2), Kind: ClearedKind, ObjectType: "item", ObjectID: &id, Payload: clear}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	return st
}

func BenchmarkReadItemFaultsFullFold2000(b *testing.B) {
	st := setupProjectedFaultBenchmarkStore(b)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := readUncached(tx.Reader())
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadItemFaultsProjected(b *testing.B) {
	defaultFaultCache.reset()
	st := setupProjectedFaultBenchmarkStore(b)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := Read(tx.Reader())
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestDirtyBoundaryQueryPlanUsesPartialIndex(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var id, parent, unused int
		var plan string
		if err := r.QueryRow("EXPLAIN QUERY PLAN "+dirtyBoundarySelect+dirtyBoundaryIndexHint+dirtyBoundaryWhere, 0).
			Scan(&id, &parent, &unused, &plan); err != nil {
			return err
		}
		if !strings.Contains(plan, "SEARCH events USING INDEX events_boundary_dirty") {
			t.Errorf("dirty boundary plan does not seek the partial index: %s", plan)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
