package storelog

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestWALKeeperSizeGatedTruncateRetriesPinnedWAL(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	seed, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	writer, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	value := strings.Repeat("w", 4000)
	if err := writer.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 8500; i++ {
			if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES (?,?)`, fmt.Sprintf("large-%d", i), value); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	owner, err := OpenWALKeeper(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	reader, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	started, release := make(chan struct{}), make(chan struct{})
	readDone := make(chan error, 1)
	go func() {
		readDone <- reader.ReadTx(ctx, func(r *store.Reader) error {
			var count int
			if err := r.QueryRow(`SELECT count(*) FROM meta`).Scan(&count); err != nil {
				return err
			}
			close(started)
			<-release
			return nil
		})
	}()
	<-started
	if err := writer.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta(key,value) VALUES ('later','preserved')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var busy store.Checkpointed
	if err := CheckpointIfDue(ctx, CheckpointParams{Owner: owner, Due: true, Now: time.Now(), AfterCheckpoint: func(c store.Checkpointed) { busy = c }}); err != nil {
		t.Fatal(err)
	}
	if !busy.TruncateAttempted || !busy.TruncateBusy || busy.Truncated {
		t.Fatalf("pinned WAL outcome = %+v, want busy non-truncated", busy)
	}
	close(release)
	if err := <-readDone; err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	var done store.Checkpointed
	if err := CheckpointIfDue(ctx, CheckpointParams{Owner: owner, Due: true, Now: time.Now(), AfterCheckpoint: func(c store.Checkpointed) { done = c }}); err != nil {
		t.Fatal(err)
	}
	if !done.Truncated || done.TruncateBusy || done.LogBytes >= store.WALTruncateThreshold {
		t.Fatalf("retry outcome = %+v, want truncated below threshold", done)
	}
	if err := writer.ReadTx(ctx, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM meta WHERE key LIKE 'large-%'`).Scan(&count); err != nil {
			return err
		}
		if count != 8500 {
			t.Errorf("read %d base commits, want 8500", count)
		}
		var later string
		return r.QueryRow(`SELECT value FROM meta WHERE key='later'`).Scan(&later)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWALKeeperDoesNotTruncateBelowThreshold(t *testing.T) {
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
	var got store.Checkpointed
	if err := CheckpointIfDue(ctx, CheckpointParams{Owner: owner, Due: true, Now: time.Now(), AfterCheckpoint: func(c store.Checkpointed) { got = c }}); err != nil {
		t.Fatal(err)
	}
	if got.TruncateAttempted {
		t.Fatalf("small WAL triggered TRUNCATE: %+v", got)
	}
}

func TestWALKeeperWaitsForLongAndBackToBackReaders(t *testing.T) {
	t.Parallel()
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
	reader, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	opened := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- ReadWALFenced(ctx, path, func() error {
			return reader.ReadTx(ctx, func(r *store.Reader) error {
				var n int
				if err := r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
					return err
				}
				close(opened)
				time.Sleep(300 * time.Millisecond)
				return nil
			})
		})
	}()
	<-opened

	stop := make(chan struct{})
	nextStarted := make(chan struct{})
	var nextOnce sync.Once
	var next sync.WaitGroup
	next.Add(1)
	go func() {
		defer next.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := ReadWALFenced(ctx, path, func() error {
				return reader.ReadTx(ctx, func(r *store.Reader) error {
					nextOnce.Do(func() { close(nextStarted) })
					var n int
					if err := r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
						return err
					}
					time.Sleep(250 * time.Millisecond)
					return nil
				})
			}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	<-nextStarted

	var checkpointed store.Checkpointed
	err = CheckpointIfDue(ctx, CheckpointParams{
		Owner: owner, FencePath: path, Due: true, Now: time.Now(),
		AfterCheckpoint: func(c store.Checkpointed) { checkpointed = c },
	})
	close(stop)
	next.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if !checkpointed.Restarted || checkpointed.FenceTimedOut {
		t.Fatalf("checkpoint with a 300ms reader and continuous 250ms readers = %+v, want RESTART with no fence timeout", checkpointed)
	}
}

func TestWALKeeperFencesConcurrentReadersAndRestarts(t *testing.T) {
	t.Parallel()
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
