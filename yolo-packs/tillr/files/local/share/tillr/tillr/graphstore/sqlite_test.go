package graphstore_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/graphstore/storetest"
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
