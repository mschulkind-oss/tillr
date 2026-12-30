package flowgraph

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func openFlowgraphTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, ddl := range []string{
			`CREATE TABLE IF NOT EXISTS node_runs (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, run_id TEXT NOT NULL UNIQUE, outcome TEXT NOT NULL, seat TEXT, model TEXT, quick_way INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(item_id,attempt,node_id))`,
			`CREATE TABLE IF NOT EXISTS node_reused (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, source_attempt INTEGER NOT NULL, PRIMARY KEY(item_id,attempt,node_id))`,
		} {
			if _, err := tx.Exec(ddl); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNodeSourceAttemptFollowsMultiHopChain(t *testing.T) {
	t.Parallel()
	s := openFlowgraphTestStore(t)
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'1_implement_and_render','run-1','passed')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_reused(item_id,attempt,node_id,source_attempt) VALUES('item-a',4,'1_implement_and_render',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO node_reused(item_id,attempt,node_id,source_attempt) VALUES('item-a',5,'1_implement_and_render',4)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var got int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = NodeSourceAttempt(r, "item-a", 5, "1_implement_and_render")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("NodeSourceAttempt(attempt=5) = %d, want 1", got)
	}
}

func TestReturnedNodeSourceSkipsFailedAttempt(t *testing.T) {
	t.Parallel()
	s := openFlowgraphTestStore(t)
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,'1_implement_and_render','run-1','passed')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',4,'1_implement_and_render','run-4','failed')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var (
		got int
		ok  bool
	)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, ok, err = ReturnedNodeSource(r, "item-a", 4, 5, "1_implement_and_render")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !ok || got != 1 {
		t.Fatalf("ReturnedNodeSource(from=4, before=5) = (%d, %v), want (1, true)", got, ok)
	}
}
