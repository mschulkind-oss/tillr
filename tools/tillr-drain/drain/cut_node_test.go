package drain

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// objectionGraph records a build node that objected to the owner and applies the policy,
// which adds the cut (row 13).
func objectionGraph(t *testing.T, item string) (*Loop, graphwire.Writer) {
	t.Helper()
	l := &Loop{}
	l.cfg.Store = filepath.Join(t.TempDir(), "store.db")
	w := graphwire.Writer{Path: l.cfg.Store}
	s := graphwire.Stage{ItemID: item, Attempt: 1, StageID: "one", RunID: "run-1", Kind: graphstore.KindWork, Seat: "build", Write: true}
	if err := w.Record(context.Background(), s, graphstore.Ending{Cause: "objection", NextActor: "owner", Evidence: "docs/design/x.md#OQ-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(context.Background(), item, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	return l, w
}

func state(t *testing.T, w graphwire.Writer, item string, id graphstore.NodeID) graphstore.Node {
	t.Helper()
	g, err := w.ReadGraph(context.Background(), item)
	if err != nil {
		t.Fatal(err)
	}
	return g.Nodes[id]
}

// TestCutNodeEarlyLandingChain: the cut ends `cut`, its gate run and early land attempt
// follow with no take-in, and the owner question appears only after the landing.
func TestCutNodeEarlyLandingChain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const item = "item-cut"
	l, w := objectionGraph(t, item)
	cut := graphstore.NodeID("cut-of-a1/one")
	if n := state(t, w, item, cut); n.Kind != graphstore.KindCut || n.CurrentState() != graphstore.StateFog {
		t.Fatalf("row 13 added %+v", n)
	}
	waits, _ := w.Apply(ctx, item, graphpolicy.Facts{})
	if len(waits) != 0 {
		t.Fatalf("the item needs the owner before its question exists: %+v", waits)
	}
	l.recordEarlyCutGraph(ctx, item, "run-1", "cut", "abc")
	gate := graphstore.NodeID("gate-after-" + string(cut))
	if n := state(t, w, item, gate); n.Kind != graphstore.KindGateRun || n.Rule != "row-23" {
		t.Fatalf("gate = %+v", n)
	}
	// The trunk moved, yet a cut's gate takes nothing in.
	if _, err := w.Apply(ctx, item, graphpolicy.Facts{TrunkMoved: true}); err != nil {
		t.Fatal(err)
	}
	g, _ := w.ReadGraph(ctx, item)
	for id, n := range g.Nodes {
		if n.Kind == graphstore.KindTakeIn || n.Kind == graphstore.KindJudge {
			t.Fatalf("unexpected %s in the cut chain", id)
		}
	}
	l.recordEarlyCutGraph(ctx, item, "run-1", "landed", "")
	land := graphstore.NodeID("land-after-" + string(gate))
	if n := state(t, w, item, land); n.CurrentState() != graphstore.StateDone || n.Brief != graphpolicy.EarlyLanding || n.Ending.Cause != "landed" {
		t.Fatalf("land = %+v", n)
	}
	if n := state(t, w, item, "owner-question-of-"+land); n.Kind != graphstore.KindOwnerQuestion || n.Brief != "docs/design/x.md#OQ-1" {
		t.Fatalf("owner question = %+v", n)
	}
}

// TestCutNodeConflictReturnsToTheProducer: a cut conflict resumes the document writer,
// and its submission is cut again.
func TestCutNodeConflictReturnsToTheProducer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const item = "item-cutc"
	l, w := objectionGraph(t, item)
	l.recordEarlyCutGraph(ctx, item, "run-1", "conflict", "docs/design/x.md")
	re := graphstore.NodeID("resume-of-cut-of-a1/one")
	n := state(t, w, item, re)
	if n.Kind != graphstore.KindResume || n.Rule != "row-24" || n.Brief != "docs/design/x.md" {
		t.Fatalf("resume = %+v", n)
	}
	if err := w.Execute(ctx, item, re, graphwire.Execution{Run: "run-2"}, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, item, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	if n := state(t, w, item, "cut-after-"+re); n.Kind != graphstore.KindCut {
		t.Fatalf("want a new cut, got %+v", n)
	}
}

// TestCutNodeIgnoresTheItemsOwnGate: an item's ordinary gate run is not a cut's gate, so
// an early landing record never ends it.
func TestCutNodeIgnoresTheItemsOwnGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const item = "item-own"
	l := &Loop{}
	l.cfg.Store = filepath.Join(t.TempDir(), "store.db")
	w := graphwire.Writer{Path: l.cfg.Store}
	s := graphwire.Stage{ItemID: item, Attempt: 1, StageID: "one", RunID: "run-1", Kind: graphstore.KindWork, Seat: "build", Write: true}
	if err := w.Record(ctx, s, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, item, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	l.recordEarlyCutGraph(ctx, item, "run-1", "landed", "")
	if n := state(t, w, item, "gate-after-a1/one"); n.CurrentState() != graphstore.StateFog {
		t.Fatalf("the item's own gate was ended: %+v", n)
	}
}
