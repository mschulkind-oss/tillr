package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestConflictCacheParityZeroRowsUnchangedAndDeltaOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Unix(100, 0)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := range 10 {
			id := fmt.Sprintf("item-%02d", i)
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?, 'Work', 'in-queue', 1)`, id); err != nil {
				return err
			}
			if err := item.RecordConflict(tx, item.Conflict{ConflictID: "c-" + id, ItemID: id, RunID: "run-" + id, Text: "conflict", WaitingOn: "design", Status: "raised"}, at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	read := func(cached bool) map[string]item.Conflict {
		t.Helper()
		r, err := store.OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var got map[string]item.Conflict
		if err := r.ReadTx(ctx, func(rd *store.Reader) error {
			var err error
			if cached {
				got, err = readConflictsCached(rd)
			} else {
				got, err = item.ReadConflicts(rd)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	warm := read(true)
	if uncached := read(false); !reflect.DeepEqual(warm, uncached) {
		t.Fatalf("warm projection differs from uncached read")
	}
	now := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	before := store.EventRowsRead()
	if again := read(true); !reflect.DeepEqual(warm, again) {
		t.Fatal("unchanged warm projection changed")
	}
	if got := store.EventRowsRead() - before; got != 0 {
		t.Fatalf("unchanged conflict cache read visited %d event rows, want 0", got)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-new','New','in-queue',1)`); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, item.Conflict{ConflictID: "c-new", ItemID: "item-new", RunID: "run-new", Text: "new conflict", WaitingOn: "design", Status: "raised"}, at.Add(time.Second)); err != nil {
			return err
		}
		objectID := "item-new"
		_, err := tx.Append(event.Event{Kind: "item.update", ObjectType: "item", ObjectID: &objectID, Payload: []byte(`{"state":"in-queue"}`), At: at.Add(2 * time.Second)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before = store.EventRowsRead()
	updated := read(true)
	if got := store.EventRowsRead() - before; got != 1 {
		t.Fatalf("incremental conflict cache read visited %d event rows, want the 1 conflict delta", got)
	}
	if updated["item-new"].ConflictID != "c-new" {
		t.Fatalf("delta missing: %+v", updated["item-new"])
	}
	if uncached := read(false); !reflect.DeepEqual(updated, uncached) {
		t.Fatal("incremental projection differs from uncached read")
	}
}

func TestConflictCacheRebuildsAfterStoreReset(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reset.db")
	create := func(id string) {
		s, err := store.Open(ctx, path, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?, 'Work', 'in-queue', 1)`, id); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{ConflictID: "c-" + id, ItemID: id, RunID: "run", Text: "conflict", WaitingOn: "design", Status: "raised"}, time.Unix(1, 0))
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	read := func() map[string]item.Conflict {
		r, err := store.OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var got map[string]item.Conflict
		if err := r.ReadTx(ctx, func(rd *store.Reader) error { var e error; got, e = readConflictsCached(rd); return e }); err != nil {
			t.Fatal(err)
		}
		return got
	}
	create("old")
	if got := read(); got["old"].ItemID != "old" {
		t.Fatalf("cold = %v", got)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	create("new")
	if got := read(); len(got) != 1 || got["new"].ItemID != "new" {
		t.Fatalf("after reset = %v", got)
	}
}
