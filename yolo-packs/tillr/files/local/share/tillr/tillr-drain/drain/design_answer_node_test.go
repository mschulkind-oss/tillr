package drain

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// TestDesignAnswerNodeRoundTrip routes a design-bound objection through the store: row 12
// adds a design answer on the item branch, and when it ends answered the objector
// resumes (same session, a resumes edge from the objector) from the design's commit,
// with no fresh worker node and no second work node.
func TestDesignAnswerNodeRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	const item = "item-da"
	s := graphwire.Stage{ItemID: item, Attempt: 1, StageID: "one", RunID: "run-da1", Kind: graphstore.KindWork, Seat: "build", Write: true}
	if err := w.Record(ctx, s, graphstore.Ending{Cause: "objection", NextActor: "design", Evidence: "docs/design/x.md#d1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, item, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	g, _ := w.ReadGraph(ctx, item)
	da := graphstore.NodeID("design-of-a1/one")
	if n := g.Nodes[da]; n.Kind != graphstore.KindDesignAnswer || n.Rule != "row-12" || n.CurrentState() != graphstore.StateFog {
		t.Fatalf("design answer = %+v in %v", n, g.NodeIDs())
	}
	if err := w.Execute(ctx, item, da, graphwire.Execution{Run: "run-da2", Result: "answered"}, graphstore.Ending{Cause: "answered", Evidence: "amended docs/design/x.md#d1 at abc123"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, item, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	g, _ = w.ReadGraph(ctx, item)
	re := g.Nodes["resume-of-"+da]
	if re.Kind != graphstore.KindResume || re.Seat != "build" || !re.Write || re.Brief != "amended docs/design/x.md#d1 at abc123" {
		t.Fatalf("resume = %+v in %v", re, g.NodeIDs())
	}
	var resumes graphstore.NodeID
	for _, e := range g.Edges {
		if e.To == re.ID && e.Type == graphstore.EdgeResumes {
			resumes = e.From
		}
	}
	if resumes != "a1/one" {
		t.Fatalf("the resume continues %q, want the objector's own session", resumes)
	}
	for id, n := range g.Nodes {
		if n.Kind == graphstore.KindWork && id != "a1/one" {
			t.Fatalf("a fresh work node %s replaced the objector", id)
		}
	}
	// A second pass adds nothing: the answered ending has its resume.
	before := len(g.Nodes)
	if _, err := w.Apply(ctx, item, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	if g, _ = w.ReadGraph(ctx, item); len(g.Nodes) != before {
		t.Fatalf("second apply added nodes: %v", g.NodeIDs())
	}
}

// TestDesignAnswerNodeForksLastDesigner: a second design objection forks the first
// design answer's session instead of starting a fresh designer.
func TestDesignAnswerNodeForksLastDesigner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	const item = "item-df"
	s := graphwire.Stage{ItemID: item, Attempt: 1, StageID: "one", RunID: "run-df1", Kind: graphstore.KindWork, Seat: "build", Write: true}
	if err := w.Record(ctx, s, graphstore.Ending{Cause: "objection", NextActor: "design", Evidence: "x.md#a"}); err != nil {
		t.Fatal(err)
	}
	w.Apply(ctx, item, graphpolicy.Facts{})
	da := graphstore.NodeID("design-of-a1/one")
	if err := w.Execute(ctx, item, da, graphwire.Execution{Run: "run-df2"}, graphstore.Ending{Cause: "answered", Evidence: "e"}); err != nil {
		t.Fatal(err)
	}
	w.Apply(ctx, item, graphpolicy.Facts{})
	re := graphstore.NodeID("resume-of-" + string(da))
	if err := w.Execute(ctx, item, re, graphwire.Execution{Run: "run-df3"}, graphstore.Ending{Cause: "objection", NextActor: "design", Evidence: "x.md#b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, item, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	g, _ := w.ReadGraph(ctx, item)
	next := graphstore.NodeID("design-of-" + string(re))
	forked := false
	for _, e := range g.Edges {
		forked = forked || (e.Type == graphstore.EdgeForks && e.From == da && e.To == next)
	}
	if !forked {
		t.Fatalf("no fork of %s into %s: %+v", da, next, g.Edges)
	}
}
