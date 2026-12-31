package planner

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPendingHistoryCacheUsesOneEntryForSymlinkedStorePaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	st, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	alias := filepath.Join(dir, "alias.db")
	if err := os.Symlink(path, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if got, want := PendingHistoryCacheFor(path), PendingHistoryCacheFor(alias); got != want {
		t.Fatal("real and symlinked store paths created separate pending-history checkpoints")
	}
}

func TestReadPendingHistoryStateCachedFoldsOnlyAppendedSuffix(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const prefix, suffix = 12, 4
	appendWork := func(i int) error {
		itemID := "item-cache-" + string(rune('a'+i))
		runID := "run-cache-" + string(rune('a'+i))
		work := PendingWork{Decision: Decision{ItemID: itemID, RunRequest: &run.Request{RunID: runID, ItemID: itemID}}}
		return st.WriteTx(ctx, func(tx *store.Tx) error {
			return runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, runID, work, time.Unix(int64(1_800_000_000+i), 0).UTC())
		})
	}
	for i := 0; i < prefix; i++ {
		if err := appendWork(i); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		_, err := LoadFoldedPendingHistoryStateCached(r, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	entry := PendingHistoryCacheFor(path)
	before := entry.EventsFolded.Load()
	for i := prefix; i < prefix+suffix; i++ {
		if err := appendWork(i); err != nil {
			t.Fatal(err)
		}
	}
	var warm, cold *PendingHistoryState
	var incrementalFolded int64
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		if warm, err = LoadFoldedPendingHistoryStateCached(r, true); err != nil {
			return err
		}
		incrementalFolded = entry.EventsFolded.Load() - before
		cold = NewPendingHistoryState()
		return FoldPendingHistory(r, 0, cold, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if got := incrementalFolded; got != suffix {
		t.Fatalf("incremental fold processed %d events, want suffix only (%d)", got, suffix)
	}
	if !reflect.DeepEqual(warm, cold) {
		t.Fatalf("incremental state differs from cold fold:\nwarm=%+v\ncold=%+v", warm, cold)
	}
}

func TestReadPendingHistoryStateCachedExtendsReopenedItemWithoutFullRefold(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed 10 open items and 1 closed item (each with a dispatch.started event).
	seedItem := func(itemID, runID, itemState string, ts int64) error {
		work := PendingWork{Decision: Decision{ItemID: itemID, RunRequest: &run.Request{RunID: runID, ItemID: itemID}}}
		return st.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, updated_at) VALUES (?, ?, ?, 'build', 'a-00001', ?)`,
				itemID, itemID, itemState, ts); err != nil {
				return err
			}
			return runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, runID, work, time.Unix(ts, 0).UTC())
		})
	}
	for i := 0; i < 10; i++ {
		id := "item-open-" + string(rune('a'+i))
		rid := "run-open-" + string(rune('a'+i))
		if err := seedItem(id, rid, "in-queue", int64(1_800_000_000+i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := seedItem("item-reopen", "run-reopen", "in-queue", 1_800_000_100); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-reopen'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		_, err := LoadFoldedPendingHistoryStateCached(r, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	entry := PendingHistoryCacheFor(path)
	before := entry.EventsFolded.Load()

	// Reopen the closed item and advance eventHead with an unrelated event.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'in-queue' WHERE item_id = 'item-reopen'`); err != nil {
			return err
		}
		return runhistory.AppendEffect(tx, "drain.slot-idle", "drain", map[string]any{}, time.Unix(1_800_000_200, 0).UTC())
	}); err != nil {
		t.Fatal(err)
	}

	var warm, cold *PendingHistoryState
	var incrementalFolded int64
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		if warm, err = LoadFoldedPendingHistoryStateCached(r, true); err != nil {
			return err
		}
		incrementalFolded = entry.EventsFolded.Load() - before
		cold = NewPendingHistoryState()
		return FoldPendingHistory(r, 0, cold, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if incrementalFolded > 2 {
		t.Fatalf("reopening 1 item folded %d events (full refold?), want <= 2", incrementalFolded)
	}
	if warm.Works["item-reopen"] == nil {
		t.Fatal("reopened item missing from cached pending works")
	}
	if !reflect.DeepEqual(warm, cold) {
		t.Fatalf("incremental reopened state differs from cold fold:\nwarm=%+v\ncold=%+v", warm.Works["item-reopen"], cold.Works["item-reopen"])
	}
}
