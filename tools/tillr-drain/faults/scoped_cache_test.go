package faults

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func initScopedCacheStore(t *testing.T, ctx context.Context, path string) *store.Store {
	t.Helper()
	st, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// The projection hook that appends write through needs the items table, as the
	// current-projection read test sets it up.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func appendScopedFaultEvent(t *testing.T, st *store.Store, kind, itemID string, payload Hold) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{At: time.UnixMilli(1), Kind: kind, ObjectType: "item", ObjectID: &itemID, Payload: raw})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func readScopedFaults(t *testing.T, ro *store.Store, itemIDs, runIDs []string) map[string]Hold {
	t.Helper()
	var got map[string]Hold
	if err := ro.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		got, err = ReadForItems(r, itemIDs, runIDs)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReadForItemsScopedCacheHitsOnIdenticalHeadWithoutEventLogReads(t *testing.T) {
	scopedFaultCache.reset()
	ctx := context.Background()
	st := initScopedCacheStore(t, ctx, filepath.Join(t.TempDir(), "state.db"))
	defer st.Close()
	appendScopedFaultEvent(t, st, HeldKind, "item-a", Hold{ItemID: "item-a", RunID: "run-a", Reason: "dirty-worktree", Detail: "held"})

	ro, err := store.OpenRead(ctx, st.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	scope := []string{"item-a", "item-none"}
	first := readScopedFaults(t, ro, scope, nil)
	if _, ok := first["item-a"]; !ok {
		t.Fatalf("cold ReadForItems = %+v, want item-a", first)
	}

	hitsBefore := scopedFaultCache.hits.Load()
	eventLogsBefore := store.EventLogReads()
	for range 3 {
		got := readScopedFaults(t, ro, scope, nil)
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("identical-head ReadForItems = %+v, want %+v", got, first)
		}
	}
	if n := scopedFaultCache.hits.Load() - hitsBefore; n != 3 {
		t.Fatalf("identical-head scoped hits = %d, want 3", n)
	}
	if n := store.EventLogReads() - eventLogsBefore; n != 0 {
		t.Fatalf("identical-head scoped reads made %d event-log queries, want 0", n)
	}

	// An empty result is a successful answer, so it is cached like any other.
	empty := readScopedFaults(t, ro, []string{"item-none"}, nil)
	if len(empty) != 0 {
		t.Fatalf("empty scope ReadForItems = %+v, want empty", empty)
	}
	hitsBefore = scopedFaultCache.hits.Load()
	if got := readScopedFaults(t, ro, []string{"item-none"}, nil); len(got) != 0 {
		t.Fatalf("repeated empty scope ReadForItems = %+v, want empty", got)
	}
	if n := scopedFaultCache.hits.Load() - hitsBefore; n != 1 {
		t.Fatalf("repeated empty scope hits = %d, want 1", n)
	}
}

func TestReadForItemsScopedCacheIsFreshAfterHoldAndClear(t *testing.T) {
	scopedFaultCache.reset()
	ctx := context.Background()
	st := initScopedCacheStore(t, ctx, filepath.Join(t.TempDir(), "state.db"))
	defer st.Close()
	ro, err := store.OpenRead(ctx, st.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	scope := []string{"item-a"}
	if got := readScopedFaults(t, ro, scope, nil); len(got) != 0 {
		t.Fatalf("cold empty ReadForItems = %+v, want empty", got)
	}
	if got := readScopedFaults(t, ro, scope, nil); len(got) != 0 {
		t.Fatalf("repeated empty ReadForItems = %+v, want empty", got)
	}

	appendScopedFaultEvent(t, st, HeldKind, "item-a", Hold{ItemID: "item-a", RunID: "run-a", Reason: "dirty-worktree", Detail: "new hold"})
	got := readScopedFaults(t, ro, scope, nil)
	if held, ok := got["item-a"]; !ok || held.Detail != "new hold" {
		t.Fatalf("ReadForItems after new hold = %+v, want item-a held", got)
	}

	appendScopedFaultEvent(t, st, ClearedKind, "item-a", Hold{Reason: "dirty-worktree"})
	if got := readScopedFaults(t, ro, scope, nil); len(got) != 0 {
		t.Fatalf("ReadForItems after clear = %+v, want empty", got)
	}
}

func TestReadForItemsScopedCacheMissesOnScopeChangeAndStoreReplacement(t *testing.T) {
	scopedFaultCache.reset()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	st := initScopedCacheStore(t, ctx, storePath)
	appendScopedFaultEvent(t, st, HeldKind, "item-a", Hold{ItemID: "item-a", RunID: "run-a", Reason: "dirty-worktree", Detail: "original"})
	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}

	if got := readScopedFaults(t, ro, []string{"item-a"}, nil); len(got) != 1 {
		t.Fatalf("cold ReadForItems = %+v, want item-a", got)
	}

	hitsBefore := scopedFaultCache.hits.Load()
	if got := readScopedFaults(t, ro, []string{"item-a", "item-b"}, nil); len(got) != 1 || got["item-a"].Detail != "original" {
		t.Fatalf("widened scope ReadForItems = %+v, want item-a", got)
	}
	if n := scopedFaultCache.hits.Load() - hitsBefore; n != 0 {
		t.Fatalf("widened scope hit the narrower entry %d times, want 0", n)
	}

	// Scope is normalized: the same object set in another order is the same key.
	hitsBefore = scopedFaultCache.hits.Load()
	if got := readScopedFaults(t, ro, []string{"item-b", "item-a"}, nil); len(got) != 1 {
		t.Fatalf("reordered scope ReadForItems = %+v, want item-a", got)
	}
	if n := scopedFaultCache.hits.Load() - hitsBefore; n != 1 {
		t.Fatalf("reordered scope hits = %d, want 1", n)
	}

	// Replacing the file at the same path with a store whose head is also seq 1 must not
	// answer from the old store's hold.
	st.Close()
	ro.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(storePath + suffix)
	}
	replaced := initScopedCacheStore(t, ctx, storePath)
	defer replaced.Close()
	appendScopedFaultEvent(t, replaced, HeldKind, "item-z", Hold{ItemID: "item-z", RunID: "run-z", Reason: "dirty-worktree", Detail: "replacement"})
	ro, err = store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	hitsBefore = scopedFaultCache.hits.Load()
	if got := readScopedFaults(t, ro, []string{"item-a"}, nil); len(got) != 0 {
		t.Fatalf("after store replacement ReadForItems = %+v, want empty", got)
	}
	if n := scopedFaultCache.hits.Load() - hitsBefore; n != 0 {
		t.Fatalf("after store replacement hits = %d, want 0", n)
	}
}

func TestReadForItemsScopedCacheCallerMutationDoesNotCorruptCache(t *testing.T) {
	scopedFaultCache.reset()
	ctx := context.Background()
	st := initScopedCacheStore(t, ctx, filepath.Join(t.TempDir(), "state.db"))
	defer st.Close()
	appendScopedFaultEvent(t, st, HeldKind, "item-a", Hold{ItemID: "item-a", RunID: "run-a", Reason: "dirty-worktree", Detail: "held"})
	ro, err := store.OpenRead(ctx, st.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	scope := []string{"item-a"}
	cold := readScopedFaults(t, ro, scope, nil)
	cold["item-a"] = Hold{ItemID: "item-a", Reason: "tampered"}
	cold["bogus"] = Hold{ItemID: "bogus"}
	delete(cold, "item-a")

	warm := readScopedFaults(t, ro, scope, nil)
	if got := warm["item-a"]; got.Reason != "dirty-worktree" || got.Detail != "held" {
		t.Fatalf("warm ReadForItems after cold caller mutation = %+v, want original hold", warm)
	}
	if _, ok := warm["bogus"]; ok {
		t.Fatalf("warm ReadForItems leaked caller insertion: %+v", warm)
	}

	warm["item-a"] = Hold{ItemID: "item-a", Reason: "tampered"}
	again := readScopedFaults(t, ro, scope, nil)
	if got := again["item-a"]; got.Reason != "dirty-worktree" {
		t.Fatalf("cache hit after warm caller mutation = %+v, want original hold", again)
	}
}

func appendScopedEvent(t *testing.T, st *store.Store, e event.Event) {
	t.Helper()
	if err := event.Register(e.Kind, "faults-test"); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(e)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Telemetry and quota events never change a scoped answer, so appending them must keep
// the entry: the read is a cache hit and makes no event-log query.
func TestReadForItemsScopedCacheIgnoresUnrelatedEvents(t *testing.T) {
	for _, kind := range []string{"drain.checkpoint-not-restarted", "drain.quota-updated"} {
		t.Run(kind, func(t *testing.T) {
			scopedFaultCache.reset()
			ctx := context.Background()
			st := initScopedCacheStore(t, ctx, filepath.Join(t.TempDir(), "state.db"))
			defer st.Close()
			appendScopedFaultEvent(t, st, HeldKind, "item-a", Hold{ItemID: "item-a", RunID: "run-a", Reason: "dirty-worktree", Detail: "held"})
			ro, err := store.OpenRead(ctx, st.Path())
			if err != nil {
				t.Fatal(err)
			}
			defer ro.Close()

			scope := []string{"item-a"}
			first := readScopedFaults(t, ro, scope, nil)
			appendScopedEvent(t, st, event.Event{At: time.UnixMilli(2), Kind: kind, ObjectType: "drain", Payload: json.RawMessage(`{}`)})

			hitsBefore := scopedFaultCache.hits.Load()
			eventLogsBefore := store.EventLogReads()
			got := readScopedFaults(t, ro, scope, nil)
			if !reflect.DeepEqual(got, first) {
				t.Fatalf("ReadForItems after %s = %+v, want %+v", kind, got, first)
			}
			if n := scopedFaultCache.hits.Load() - hitsBefore; n != 1 {
				t.Fatalf("ReadForItems after %s hits = %d, want 1 (no re-fold)", kind, n)
			}
			if n := store.EventLogReads() - eventLogsBefore; n != 0 {
				t.Fatalf("ReadForItems after %s made %d event-log queries, want 0", kind, n)
			}
		})
	}
}

// Every kind Fold reads must invalidate the entry at once: the next read is a miss and
// shows the new fault state.
func TestReadForItemsScopedCacheInvalidatesOnFaultFrontierKinds(t *testing.T) {
	dirtyCheck := func(t *testing.T, st *store.Store) {
		t.Helper()
		raw := json.RawMessage(`{"clean":false,"runs":[{"item_id":"item-a","run_id":"run-a","lane_id":"lane-a","head_sha":"abc"}],"first_violation":{"kind":"tree","target":"x","detail":"dirty"}}`)
		objectID := "boundary"
		appendScopedEvent(t, st, event.Event{At: time.UnixMilli(2), Kind: "boundary.check", ObjectType: "boundary", ObjectID: &objectID, Payload: raw})
	}
	cases := []struct {
		name    string
		append  func(t *testing.T, st *store.Store)
		wantHas bool
	}{
		{"hold", func(t *testing.T, st *store.Store) {
			appendScopedFaultEvent(t, st, HeldKind, "item-a", Hold{ItemID: "item-a", RunID: "run-a", Reason: "stage-failed", Detail: "new hold"})
		}, true},
		{"clear", func(t *testing.T, st *store.Store) {
			appendScopedFaultEvent(t, st, ClearedKind, "item-a", Hold{Reason: "dirty-worktree"})
		}, false},
		{"dirty boundary check", dirtyCheck, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scopedFaultCache.reset()
			ctx := context.Background()
			st := initScopedCacheStore(t, ctx, filepath.Join(t.TempDir(), "state.db"))
			defer st.Close()
			appendScopedFaultEvent(t, st, HeldKind, "item-a", Hold{ItemID: "item-a", RunID: "run-a", Reason: "dirty-worktree", Detail: "held"})
			ro, err := store.OpenRead(ctx, st.Path())
			if err != nil {
				t.Fatal(err)
			}
			defer ro.Close()

			scope := []string{"item-a"}
			readScopedFaults(t, ro, scope, nil)
			tc.append(t, st)

			hitsBefore := scopedFaultCache.hits.Load()
			got := readScopedFaults(t, ro, scope, nil)
			if n := scopedFaultCache.hits.Load() - hitsBefore; n != 0 {
				t.Fatalf("read after %s hit the stale entry %d times, want 0", tc.name, n)
			}
			_, has := got["item-a"]
			if has != tc.wantHas {
				t.Fatalf("read after %s has item-a = %v (%+v), want %v", tc.name, has, got, tc.wantHas)
			}
		})
	}
}

// The projection evicts an item's holds when an item-named event arrives after the item is
// terminal. That eviction is not a fault kind, so the cached hold must not survive it.
func TestReadForItemsScopedCacheDropsHoldAfterItemTurnsTerminal(t *testing.T) {
	scopedFaultCache.reset()
	ctx := context.Background()
	st := initScopedCacheStore(t, ctx, filepath.Join(t.TempDir(), "state.db"))
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, state) VALUES ('item-a', 'open')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	appendScopedFaultEvent(t, st, HeldKind, "item-a", Hold{ItemID: "item-a", RunID: "run-a", Reason: "dirty-worktree", Detail: "held"})
	ro, err := store.OpenRead(ctx, st.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	scope := []string{"item-a"}
	if got := readScopedFaults(t, ro, scope, nil); len(got) != 1 {
		t.Fatalf("cold ReadForItems = %+v, want item-a", got)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = 'item-a'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	itemID := "item-a"
	appendScopedEvent(t, st, event.Event{At: time.UnixMilli(2), Kind: "item.note", ObjectType: "item", ObjectID: &itemID, Payload: json.RawMessage(`{}`)})

	hitsBefore := scopedFaultCache.hits.Load()
	if got := readScopedFaults(t, ro, scope, nil); len(got) != 0 {
		t.Fatalf("ReadForItems after item turned terminal = %+v, want empty", got)
	}
	if n := scopedFaultCache.hits.Load() - hitsBefore; n != 0 {
		t.Fatalf("ReadForItems after item turned terminal hit the stale entry %d times, want 0", n)
	}
}
