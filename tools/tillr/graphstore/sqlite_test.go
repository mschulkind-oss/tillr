package graphstore_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/graphstore/storetest"
	"github.com/mschulkind-oss/tillr/notify"
)

func TestSQLiteConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T, p graphstore.Policy) graphstore.Store {
		s, err := graphstore.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "graph.db"), p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestSQLiteReopenKeepsTheRecord(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "graph.db")
	s, err := graphstore.OpenSQLite(ctx, path, storetest.Policy())
	if err != nil {
		t.Fatal(err)
	}
	if r, err := s.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: "r1", ItemID: "a"}); err != nil || !r.Applied {
		t.Fatal(r, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = graphstore.OpenSQLite(ctx, path, storetest.Policy())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	again, err := s.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: "r1", ItemID: "a"})
	if err != nil || !again.Applied || again.Seq != 1 {
		t.Fatalf("a request sent again after a reopen answers the first: %+v, %v", again, err)
	}
	if h, _ := s.Head(ctx); h != 1 {
		t.Fatalf("head %d", h)
	}
}

// TestSQLiteReopenDoesNotWakeQueueSubscribers pins that reopening an existing graph
// store, whose schema and seed row are already present, publishes no queue.changed:
// the open writes nothing a queue subscriber could observe.
func TestSQLiteReopenDoesNotWakeQueueSubscribers(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	path := filepath.Join(t.TempDir(), "graph.db")
	ctx := context.Background()
	first, err := graphstore.OpenSQLite(ctx, path, graphstore.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })

	relayCtx, cancelRelay := context.WithCancel(ctx)
	defer cancelRelay()
	ready := make(chan string, 1)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- notify.Serve(relayCtx, notify.ServeConfig{
			StorePath: path,
			IdleExit:  time.Minute,
			Ready:     ready,
		})
	}()
	select {
	case sockPath := <-ready:
		t.Cleanup(func() { _ = os.Remove(notify.LockPath(sockPath)) })
	case err := <-serveDone:
		t.Fatalf("relay did not become ready: Serve returned %v", err)
	case <-time.After(time.Minute):
		t.Fatal("relay did not become ready")
	}

	sub, err := notify.Subscribe(relayCtx, path, notify.TopicQueueChanged)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	second, err := graphstore.OpenSQLite(ctx, path, graphstore.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })

	waitCtx, cancelWait := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancelWait()
	if frame, err := sub.Next(waitCtx); err == nil {
		t.Fatalf("reopening an existing graph store published %q; want no wake", frame.Topic)
	}
}
