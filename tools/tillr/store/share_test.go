package store_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestSharedStoreHandleOneWriterPerPath(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	before := store.SecondWriterOpens()
	first, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	opens := store.WritableOpens(path)
	var wg sync.WaitGroup
	handles := make([]*store.Store, 8)
	for i := range handles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if i%2 == 0 {
				handles[i], err = store.Open(ctx, path, false)
			} else {
				handles[i], err = store.OpenMigrated(ctx, path)
			}
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := store.WritableOpens(path); got != opens {
		t.Fatalf("writable opens = %d after sharing, want %d", got, opens)
	}
	if got := store.SecondWriterOpens(); got != before {
		t.Fatalf("a second writable pool opened concurrently (%d)", got-before)
	}
	for _, h := range handles {
		if h != nil {
			h.Close()
		}
	}
	// The first handle still works after the others closed.
	if _, err := first.SchemaVersion(); err != nil {
		t.Fatalf("shared handle broke when other leases closed: %v", err)
	}
	r1, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	r1.Close()
	r1.Close() // closing twice gives the lease back once
	if _, err := r2.SchemaVersion(); err != nil {
		t.Fatalf("shared read pool closed under a live lease: %v", err)
	}
	r2.Close()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// With every lease closed, the next open makes a new pool.
	again, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if got := store.WritableOpens(path); got != opens+1 {
		t.Fatalf("writable opens = %d after the last close, want %d", got, opens+1)
	}
	if got := store.SecondWriterOpens(); got != before {
		t.Fatalf("second writer opens = %d", got-before)
	}
}

func TestSharedStoreHandleLeaseKeepsPoolOpen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	release, err := store.Lease(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	opens := store.WritableOpens(path)
	for i := 0; i < 3; i++ {
		s, err := store.Open(ctx, path, true)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	if got := store.WritableOpens(path); got != opens {
		t.Fatalf("opens under a lease = %d, want %d", got, opens)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

// Leases share one writer pool, so a lease's data version must come from a connection of its
// own: a commit by another lease on the pooled connection still has to move it.
func TestSharedStoreHandleDataVersionSeesAnotherLeasesCommit(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	a, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	version := func() int64 {
		var v int64
		if err := a.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			v, err = r.DataVersion()
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := version()
	if err := b.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('share-probe', 'v')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if after := version(); after == before {
		t.Fatalf("data version stayed %d after another lease committed", before)
	}
}
