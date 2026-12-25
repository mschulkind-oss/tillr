package faults

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mschulkind-oss/tillr-drain/schema"

	"github.com/mschulkind-oss/tillr/store"
)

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

	// 3. Appending an unrelated event advances MAX(seq) without re-parsing faults.
	appendEvent("drain.loop-pass", "loop", "loop-1", map[string]any{"pass": 1})
	got = readAll()
	if len(got) != 1 || got["item-1"].Detail != "initial" {
		t.Fatalf("after unrelated event Read = %+v, want item-1", got)
	}
	if defaultFaultCache.hits.Load() != 2 || defaultFaultCache.fullRebuilds.Load() != 1 || defaultFaultCache.incremental.Load() != 0 {
		t.Fatalf("counters after unrelated event = hits:%d inc:%d full:%d, want 2/0/1",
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
	if defaultFaultCache.fullRebuilds.Load() != 2 {
		t.Fatalf("fullRebuilds after store replacement = %d, want 2", defaultFaultCache.fullRebuilds.Load())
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
