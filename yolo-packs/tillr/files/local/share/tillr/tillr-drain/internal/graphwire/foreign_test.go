package graphwire_test

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func TestForeignPolicy(t *testing.T) {
	t.Run("applies through checked store", func(t *testing.T) {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "graph.db")
		gs, err := graphstore.OpenSQLite(ctx, path, graphwire.Policy())
		if err != nil {
			t.Fatal(err)
		}
		defer gs.Close()
		if result, err := gs.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: "create", ItemID: "item"}); err != nil || !result.Applied {
			t.Fatal(result, err)
		}
		output := []byte(`{"transformation":{"rule":"foreign-test","facts":["backend"],"add":[{"id":"work","kind":"work","seat":"build"}],"add_edges":[],"remove":[],"remove_edges":[]},"waits":[{"reason":"backend","mover":"provider","node":"work"}]}`)
		invoke := func(_ context.Context, stdin []byte) ([]byte, error) {
			req, err := graphpolicy.DecodeForeignRequest(stdin)
			if err != nil {
				t.Fatal(err)
			}
			if req.Graph.ItemID != "item" || !req.Facts.TrunkMoved {
				t.Fatalf("request: %+v", req)
			}
			return output, nil
		}
		waits, err := graphwire.ApplyForeign(ctx, path, "item", invoke, graphpolicy.Facts{TrunkMoved: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(waits) != 1 || waits[0].Mover != "provider" {
			t.Fatalf("waits: %+v", waits)
		}
		v, err := gs.ReadItem(ctx, "item", 0)
		if err != nil || v.Graph.Nodes["work"].Seat != "build" {
			t.Fatal(v, err)
		}
	})
	t.Run("store refusal is atomic", func(t *testing.T) {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "graph.db")
		gs, err := graphstore.OpenSQLite(ctx, path, graphwire.Policy())
		if err != nil {
			t.Fatal(err)
		}
		defer gs.Close()
		if result, err := gs.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: "create", ItemID: "item"}); err != nil || !result.Applied {
			t.Fatal(result, err)
		}
		before, err := gs.ReadItem(ctx, "item", 0)
		if err != nil {
			t.Fatal(err)
		}
		invoke := func(context.Context, []byte) ([]byte, error) {
			return []byte(`{"transformation":{"rule":"bad-seat","facts":[],"add":[{"id":"bad","kind":"work","seat":"undeclared"}],"add_edges":[],"remove":[],"remove_edges":[]},"waits":[{"reason":"owner","mover":"owner","node":""}]}`), nil
		}
		waits, err := graphwire.ApplyForeign(ctx, path, "item", invoke, graphpolicy.Facts{})
		if err == nil || !strings.Contains(err.Error(), "graph-policy") || waits != nil {
			t.Fatalf("waits=%v error=%v", waits, err)
		}
		after, err := gs.ReadItem(ctx, "item", 0)
		if err != nil || !reflect.DeepEqual(before.Graph, after.Graph) {
			t.Fatalf("refusal changed graph: %v, %v", after, err)
		}
	})
}
