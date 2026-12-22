package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
)

type narrowReadBarrier struct {
	queryer
	entered chan struct{}
	release chan struct{}
	reads   atomic.Int32
}

func (q *narrowReadBarrier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "FROM events WHERE seq >") {
		q.reads.Add(1)
		q.entered <- struct{}{}
		<-q.release
	}
	return q.queryer.QueryContext(ctx, query, args...)
}

func TestReadNarrowCoalescesConcurrentColdQueries(t *testing.T) {
	const kind = "store.narrow_concurrency_test"
	if err := event.Register(kind, "store"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "narrow_concurrency.sqlite3")
	s, err := InitFixture(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.WriteTx(context.Background(), func(tx *Tx) error {
		for i := 0; i < 1000; i++ {
			if _, err := tx.Append(event.Event{Kind: kind, Payload: []byte(`{}`), At: time.Unix(int64(i), 0).UTC()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	oldTotal, oldKey := narrowCacheMaxBytes.Load(), narrowKeyMaxBytes.Load()
	narrowCacheMaxBytes.Store(1)
	narrowKeyMaxBytes.Store(1)
	t.Cleanup(func() {
		narrowCacheMaxBytes.Store(oldTotal)
		narrowKeyMaxBytes.Store(oldKey)
	})

	const readers = 4
	barrier := &narrowReadBarrier{
		queryer: s.db,
		entered: make(chan struct{}, readers),
		release: make(chan struct{}),
	}
	cache := &eventCache{}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, err := cache.readNarrow(context.Background(), barrier, 0, true, EventSelection{Kinds: []string{kind}})
			if err != nil {
				t.Errorf("readNarrow: %v", err)
			} else if len(got) != 1000 {
				t.Errorf("readNarrow returned %d events, want 1000", len(got))
			}
		}()
	}
	close(start)

	// Hold the first SQLite tail query open long enough for competing cold readers to
	// reach it. A cache-miss stampede produces one entrant per reader; coalescing leaves
	// the other readers waiting outside SQLite until the fill is complete.
	select {
	case <-barrier.entered:
	case <-time.After(100 * time.Millisecond):
		close(barrier.release)
		wg.Wait()
		t.Fatal("no selected-event query reached SQLite")
	}
	time.Sleep(50 * time.Millisecond)
	close(barrier.release)
	wg.Wait()
	if got := barrier.reads.Load(); got != 1 {
		t.Fatalf("concurrent cold reads issued %d selected-event queries, want one shared cache fill", got)
	}
}
