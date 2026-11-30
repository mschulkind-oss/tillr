package trials

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/graphstore/storetest"
)

func TestMain(m *testing.M) {
	if code, ran := MaybeRole(); ran {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// Every structure passes graphstore's conformance suite.
func TestAConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T, p graphstore.Policy) graphstore.Store {
		s, err := graphstore.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "graph.db"), p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestLConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T, p graphstore.Policy) graphstore.Store {
		s, err := OpenLog(LogOptions{Dir: t.TempDir(), Policy: p})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

// B and L are also conformant through the socket, behind a writer elected by flock.
func TestBAndLConformanceThroughTheSocket(t *testing.T) {
	for _, kind := range []string{StructB, StructL} {
		t.Run(kind, func(t *testing.T) {
			storetest.Run(t, func(t *testing.T, p graphstore.Policy) graphstore.Store {
				dir := t.TempDir()
				ctx, cancel := context.WithCancel(context.Background())
				ready := make(chan struct{})
				done := make(chan error, 1)
				go func() {
					done <- RunWriter(ctx, WriterConfig{Dir: dir, Kind: kind, Ready: func(Recovery) { close(ready) }})
				}()
				select {
				case <-ready:
				case err := <-done:
					t.Fatal(err)
				}
				t.Cleanup(func() { cancel(); <-done })
				return NewClient(ClientConfig{Dir: dir, Kind: kind})
			})
		})
	}
}
