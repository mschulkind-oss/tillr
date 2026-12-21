package storelog

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestWALKeeperFencesConcurrentReadersAndRestarts(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	seed, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	owner, err := OpenWALKeeper(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	writer, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES ('wal-keeper-concurrent-readers', '1')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	ready := make(chan struct{}, 16)
	var readers sync.WaitGroup
	for range 16 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			r, err := store.OpenRead(ctx, path)
			if err != nil {
				t.Error(err)
				return
			}
			defer r.Close()
			first := true
			for {
				select {
				case <-stop:
					return
				default:
				}
				err := r.ReadTx(ctx, func(rd *store.Reader) error {
					var n int
					if err := rd.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
						return err
					}
					if first {
						first = false
						ready <- struct{}{}
					}
					select {
					case <-time.After(20 * time.Millisecond):
						return nil
					case <-stop:
						return nil
					}
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for range 16 {
		<-ready
	}

	var got store.Checkpointed
	if err := CheckpointIfDue(ctx, CheckpointParams{
		Owner: owner,
		Due:   true,
		Now:   time.Now(),
		AfterCheckpoint: func(c store.Checkpointed) {
			got = c
		},
	}); err != nil {
		close(stop)
		readers.Wait()
		t.Fatal(err)
	}
	close(stop)
	readers.Wait()
	if !got.Restarted || got.FenceTimedOut {
		t.Fatalf("checkpoint with 16 concurrent readers = %+v, want RESTART with no fence timeout", got)
	}
}
