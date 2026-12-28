package conflictcache

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func readCached(t *testing.T, ctx context.Context, path string) map[string]item.Conflict {
	t.Helper()
	r, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var got map[string]item.Conflict
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		got, err = Read(rd)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReadIdenticalHeadDoesNotReadConflictsAndClones(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','A','in-queue',1)`); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "c-a", ItemID: "item-a", RunID: "run-a", Text: "conflict",
			WaitingOn: "design", Status: "raised", BlockedCriteria: []string{"one"},
			CitedDecisionIDs: []string{"D-1"}, CitedDecisions: []item.CitedDecision{{ID: "D-1", Summary: "kept"}},
		}, time.Unix(1, 0))
	}); err != nil {
		t.Fatal(err)
	}

	defaultCache = &cache{entries: map[string]*entry{}}
	first := readCached(t, ctx, path)
	first["item-a"].BlockedCriteria[0] = "mutated"
	first["item-a"].CitedDecisionIDs[0] = "mutated"
	first["item-a"].CitedDecisions[0].Summary = "mutated"

	before := store.EventRowsRead()
	for range 5 {
		got := readCached(t, ctx, path)
		if got["item-a"].BlockedCriteria[0] != "one" {
			t.Fatal("caller mutation corrupted cached blocked criteria")
		}
		if got["item-a"].CitedDecisionIDs[0] != "D-1" || got["item-a"].CitedDecisions[0].Summary != "kept" {
			t.Fatal("caller mutation corrupted cached cited decisions")
		}
	}
	if got := store.EventRowsRead() - before; got != 0 {
		t.Fatalf("identical-head cache repeated item.ReadConflicts: %d event rows", got)
	}
}

func TestReadInvalidatesOnConflictAndClearingEvents(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','A','in-queue',1)`); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{ConflictID: "c-a", ItemID: "item-a", RunID: "run-a", Text: "one", WaitingOn: "design", Status: "raised"}, time.Unix(1, 0))
	}); err != nil {
		t.Fatal(err)
	}

	defaultCache = &cache{entries: map[string]*entry{}}
	if got := readCached(t, ctx, path); got["item-a"].Text != "one" {
		t.Fatalf("cold = %+v", got)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{ConflictID: "c-a", ItemID: "item-a", RunID: "run-a", Text: "closed", WaitingOn: "design", Status: "closed"}, time.Unix(2, 0))
	}); err != nil {
		t.Fatal(err)
	}
	if got := readCached(t, ctx, path); got["item-a"].Status != "closed" || got["item-a"].Text != "closed" {
		t.Fatalf("clearing event not visible: %+v", got["item-a"])
	}
}

func TestReadMissesOnStoreReplacement(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	create := func(text string) {
		s, err := store.Open(ctx, path, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','A','in-queue',1)`); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{ConflictID: "c-a", ItemID: "item-a", RunID: "run-a", Text: text, WaitingOn: "design", Status: "raised"}, time.Unix(1, 0))
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	defaultCache = &cache{entries: map[string]*entry{}}
	create("old")
	if got := readCached(t, ctx, path); got["item-a"].Text != "old" {
		t.Fatal("old store miss")
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	create("new")
	if got := readCached(t, ctx, path); got["item-a"].Text != "new" {
		t.Fatalf("store replacement not rebuilt: %+v", got["item-a"])
	}
}
