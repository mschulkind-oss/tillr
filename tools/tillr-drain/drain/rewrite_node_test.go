package drain

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func rewriteTemplate() graphpolicy.Template {
	return graphpolicy.Template{
		Nodes: []graphstore.Node{
			{ID: "build", Kind: graphstore.KindWork, Seat: "build", Write: true},
			{ID: "verify", Kind: graphstore.KindJudge, Seat: "verify"},
		},
		Edges: []graphstore.Edge{{Type: graphstore.EdgeAfter, From: "build", To: "verify"}},
	}
}

// TestRewriteNodeRunsAheadOfTheTemplate seeds an item whose intake reported a prose
// finding, runs the rewrite node, and reads back that the template waits behind it and
// that the policy adds no standalone item or gate for the rewrite's ending.
func TestRewriteNodeRunsAheadOfTheTemplate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	if err := w.Seed(ctx, "item-p", graphpolicy.Facts{IntakeFinding: "prose-unmarked"}, rewriteTemplate()); err != nil {
		t.Fatal(err)
	}
	if err := w.Seed(ctx, "item-p", graphpolicy.Facts{IntakeFinding: "prose-unmarked"}, rewriteTemplate()); err != nil {
		t.Fatalf("second seed must be a no-op: %v", err)
	}
	g, err := w.ReadGraph(ctx, "item-p")
	if err != nil {
		t.Fatal(err)
	}
	rw := g.Nodes[graphpolicy.RewriteNodeID]
	if rw.Kind != graphstore.KindRewrite || rw.Seat != graphpolicy.RewriteSeat || rw.CurrentState() != graphstore.StateFog {
		t.Fatalf("rewrite node = %+v", rw)
	}
	if len(g.Nodes) != 3 {
		t.Fatalf("nodes = %d, want rewrite plus the two template nodes", len(g.Nodes))
	}
	ready := func(id graphstore.NodeID) bool {
		for _, e := range g.Edges {
			if e.Type == graphstore.EdgeAfter && e.To == id && g.Nodes[e.From].CurrentState() != graphstore.StateDone {
				return false
			}
		}
		return true
	}
	if !ready(graphpolicy.RewriteNodeID) || ready("build") {
		t.Fatalf("the template must wait on the rewrite: %+v", g.Edges)
	}
	if err := w.Execute(ctx, "item-p", graphpolicy.RewriteNodeID, graphwire.Execution{Run: "run-rw"}, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, "item-p", graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	g, _ = w.ReadGraph(ctx, "item-p")
	if len(g.Nodes) != 3 {
		t.Fatalf("a rewrite ending added nodes beyond its template: %v", g.NodeIDs())
	}
	if !ready("build") {
		t.Fatal("the template did not start after the rewrite ended")
	}
}

// TestDefinitionOnBranchPrecedesTrunkSync: a rewrite node's branch edit is the definition
// in force, and a later trunk sync definition is recorded apart without replacing it.
func TestDefinitionOnBranchPrecedesTrunkSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	if err := w.Seed(ctx, "item-d", graphpolicy.Facts{IntakeFinding: "prose-shape"}, rewriteTemplate()); err != nil {
		t.Fatal(err)
	}
	if err := w.RecordTrunkDefinition(ctx, "item-d", graphstore.Definition{Title: "Add a thing", Body: "unmarked"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := w.DefinitionInForce(ctx, "item-d"); d.Title != "Add a thing" || d.By != "" {
		t.Fatalf("before the rewrite the trunk definition is in force: %+v", d)
	}
	if err := w.ReviseDefinition(ctx, "item-d", graphpolicy.RewriteNodeID, graphstore.Definition{Title: "Add a thing clearly", Body: "marked"}); err != nil {
		t.Fatal(err)
	}
	if err := w.RecordTrunkDefinition(ctx, "item-d", graphstore.Definition{Title: "Add a thing", Body: "unmarked, resynced"}); err != nil {
		t.Fatal(err)
	}
	d, err := w.DefinitionInForce(ctx, "item-d")
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "Add a thing clearly" || d.Body != "marked" || d.By != graphpolicy.RewriteNodeID {
		t.Fatalf("the branch edit is not in force: %+v", d)
	}
	if d.Trunk == nil || d.Trunk.Body != "unmarked, resynced" {
		t.Fatalf("the trunk sync definition is not kept apart: %+v", d.Trunk)
	}
	// A work node may not edit the definition.
	if err := w.ReviseDefinition(ctx, "item-d", "build", graphstore.Definition{Title: "x"}); err == nil {
		t.Fatal("a work node revised the definition")
	}
}
