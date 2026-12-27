package fogdispatch

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// fakeGraph builds an item's graph of nodes with edges between them.
func fakeGraph(item string, nodes []graphstore.Node, edges ...graphstore.Edge) graphstore.Graph {
	g := graphstore.Graph{ItemID: item, Revision: 3, Nodes: map[graphstore.NodeID]graphstore.Node{}, Edges: edges}
	for _, n := range nodes {
		g.Nodes[n.ID] = n
	}
	return g
}

func fog(id graphstore.NodeID, k graphstore.Kind) graphstore.Node {
	return graphstore.Node{ID: id, Kind: k}
}

func after(from, to graphstore.NodeID) graphstore.Edge {
	return graphstore.Edge{Type: graphstore.EdgeAfter, From: from, To: to}
}

// TestSelect: each rule of Select, one case at a time.
func TestSelect(t *testing.T) {
	gate := map[graphstore.Kind]bool{graphstore.KindGateRun: true}
	queue := func(items ...string) graphstore.Queue {
		var q graphstore.Queue
		for i, it := range items {
			q.Items = append(q.Items, graphstore.QueueItem{ItemID: it, Rank: int64(i + 1)})
		}
		return q
	}
	cases := []struct {
		name     string
		queue    graphstore.Queue
		graphs   map[string]graphstore.Graph
		driven   map[string]graphstore.NodeID
		runnable map[graphstore.Kind]bool
		waits    []graphpolicy.Wait
		running  map[NodeKey]bool
		want     []graphstore.NodeID
	}{
		{
			name:     "an item without the fact gets nothing",
			queue:    queue("plain"),
			graphs:   map[string]graphstore.Graph{"plain": fakeGraph("plain", []graphstore.Node{fog("g", graphstore.KindGateRun)})},
			driven:   map[string]graphstore.NodeID{},
			runnable: gate,
		},
		{
			name:     "the start node is selected once it is ready",
			queue:    queue("it"),
			graphs:   map[string]graphstore.Graph{"it": fakeGraph("it", []graphstore.Node{fog("s", graphstore.KindGateRun), fog("a", graphstore.KindGateRun)}, after("s", "a"))},
			driven:   map[string]graphstore.NodeID{"it": "s"},
			runnable: gate,
			want:     []graphstore.NodeID{"s"},
		},
		{
			name:  "a node before the start node is not selected",
			queue: queue("it"),
			graphs: map[string]graphstore.Graph{"it": fakeGraph("it", []graphstore.Node{
				fog("pre", graphstore.KindGateRun), fog("s", graphstore.KindGateRun),
			}, after("pre", "s"))},
			driven:   map[string]graphstore.NodeID{"it": "s"},
			runnable: gate,
		},
		{
			name:  "a node that follows the start by premise is selected",
			queue: queue("it"),
			graphs: map[string]graphstore.Graph{"it": fakeGraph("it", []graphstore.Node{
				{ID: "s", Kind: graphstore.KindGateRun, State: graphstore.StateDone, Ending: &graphstore.Ending{Cause: "pass"}},
				{ID: "p", Kind: graphstore.KindGateRun, Premises: []graphstore.Premise{{Node: "s"}}},
			})},
			driven:   map[string]graphstore.NodeID{"it": "s"},
			runnable: gate,
			want:     []graphstore.NodeID{"p"},
		},
		{
			name:     "a node a wait names is not selected",
			queue:    queue("it"),
			graphs:   map[string]graphstore.Graph{"it": fakeGraph("it", []graphstore.Node{fog("g", graphstore.KindGateRun)})},
			driven:   map[string]graphstore.NodeID{"it": ""},
			runnable: gate,
			waits:    []graphpolicy.Wait{{Reason: "x", Node: "g"}},
		},
		{
			name:     "a kind with no runner is not selected",
			queue:    queue("it"),
			graphs:   map[string]graphstore.Graph{"it": fakeGraph("it", []graphstore.Node{fog("l", graphstore.KindLandAttempt)})},
			driven:   map[string]graphstore.NodeID{"it": ""},
			runnable: gate,
		},
		{
			name:     "an item with a node running gets nothing else",
			queue:    queue("it"),
			graphs:   map[string]graphstore.Graph{"it": fakeGraph("it", []graphstore.Node{fog("a", graphstore.KindGateRun), fog("b", graphstore.KindGateRun)})},
			driven:   map[string]graphstore.NodeID{"it": ""},
			runnable: gate,
			running:  map[NodeKey]bool{{Item: "it", Node: "a"}: true},
		},
		{
			name:  "a claimed node whose run was lost is selected",
			queue: queue("it"),
			graphs: map[string]graphstore.Graph{"it": fakeGraph("it", []graphstore.Node{
				{ID: "l", Kind: graphstore.KindGateRun, State: graphstore.StateFixed, Claim: &graphstore.ClaimRecord{By: "gone"}},
			})},
			driven:   map[string]graphstore.NodeID{"it": ""},
			runnable: gate,
			want:     []graphstore.NodeID{"l"},
		},
		{
			name:  "an item held by an inter-item edge gets nothing",
			queue: graphstore.Queue{Items: []graphstore.QueueItem{{ItemID: "held", Rank: 1}, {ItemID: "src", Rank: 2}}, Edges: []graphstore.QueueEdge{{From: "src", To: "held"}}},
			graphs: map[string]graphstore.Graph{
				"held": fakeGraph("held", []graphstore.Node{fog("g", graphstore.KindGateRun)}),
				"src":  fakeGraph("src", []graphstore.Node{fog("x", graphstore.KindGateRun)}),
			},
			driven:   map[string]graphstore.NodeID{"held": "", "src": ""},
			runnable: gate,
			want:     []graphstore.NodeID{"x"},
		},
		{
			name:  "one node per item, in rank order",
			queue: queue("second", "first"),
			graphs: map[string]graphstore.Graph{
				"first":  fakeGraph("first", []graphstore.Node{fog("f1", graphstore.KindGateRun), fog("f2", graphstore.KindGateRun)}),
				"second": fakeGraph("second", []graphstore.Node{fog("s1", graphstore.KindGateRun)}),
			},
			driven:   map[string]graphstore.NodeID{"first": "", "second": ""},
			runnable: gate,
			want:     []graphstore.NodeID{"s1", "f1"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Select(c.queue, c.graphs, c.driven, c.runnable, c.waits, c.running)
			var ids []graphstore.NodeID
			for _, r := range got {
				ids = append(ids, r.NodeID)
			}
			if !reflect.DeepEqual(ids, c.want) && !(len(ids) == 0 && len(c.want) == 0) {
				t.Fatalf("Select = %v, want %v", ids, c.want)
			}
		})
	}
}

// TestRun: a real store, fake runners. The claim is stored before the runner is called; the
// policy receives the facts the facts function returned; a runner error leaves the node
// claimed with no ending, and a later selection runs the same node again.
func TestRun(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	const item = "item-run"
	if _, err := w.CreateDefectItem(ctx, item, graphstore.Definition{Title: "run"}); err != nil {
		t.Fatalf("CreateDefectItem: %v", err)
	}
	g1 := graphstore.Node{ID: "g1", Kind: graphstore.KindGateRun, Command: "gate", Seat: "gate"}
	g2 := graphstore.Node{ID: "g2", Kind: graphstore.KindGateRun, Command: "gate", Seat: "gate"}
	tmpl := graphpolicy.Template{Nodes: []graphstore.Node{g1, g2}, Edges: []graphstore.Edge{after("g1", "g2")}}
	if err := w.Seed(ctx, item, graphpolicy.Facts{}, tmpl); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if err := w.RecordGraphDriven(ctx, "drive:"+item, item, ""); err != nil {
		t.Fatalf("RecordGraphDriven: %v", err)
	}

	claimedBeforeRun := false
	var seenFacts []graphstore.NodeID
	ok := Runner{
		Choose: func(graphstore.Node) graphwire.Choice {
			return graphwire.Choice{Run: "run-1", Seat: "build", Backend: "b1", Model: "m1", Effort: "high"}
		},
		Run: func(ctx context.Context, it string, n graphstore.Node) (Outcome, error) {
			g, err := w.ReadGraph(ctx, it)
			if err != nil {
				return Outcome{}, err
			}
			claimedBeforeRun = g.Nodes[n.ID].Claim != nil && g.Nodes[n.ID].CurrentState() == graphstore.StateFixed
			return Outcome{
				Execution: graphwire.Execution{Run: "run-1", Command: "gate", Result: "pass"},
				Ending:    graphstore.Ending{Cause: "pass"},
			}, nil
		},
	}
	failing := Runner{
		Choose: ok.Choose,
		Run: func(context.Context, string, graphstore.Node) (Outcome, error) {
			return Outcome{}, errors.New("runner crashed")
		},
	}
	facts := func(_ context.Context, n graphstore.Node, out Outcome) (graphpolicy.Facts, error) {
		seenFacts = append(seenFacts, n.ID)
		if out.Ending.Cause != "pass" {
			t.Errorf("facts saw ending %q, want pass", out.Ending.Cause)
		}
		return graphpolicy.Facts{}, nil
	}

	// First node: runs to an ending; the policy is applied with the facts function's facts.
	q, _ := w.ReadQueue(ctx)
	driven := map[string]graphstore.NodeID{item: ""}
	graphs := map[string]graphstore.Graph{}
	g, err := w.ReadGraph(ctx, item)
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	graphs[item] = g
	sel := Select(q, graphs, driven, map[graphstore.Kind]bool{graphstore.KindGateRun: true}, nil, nil)
	if len(sel) != 1 || sel[0].NodeID != "g1" {
		t.Fatalf("first Select = %+v, want g1", sel)
	}
	if _, err := Run(ctx, w, sel[0], map[graphstore.Kind]Runner{graphstore.KindGateRun: ok}, facts); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !claimedBeforeRun {
		t.Fatalf("runner saw no claim: the claim must be stored before the runner is called")
	}
	if !reflect.DeepEqual(seenFacts, []graphstore.NodeID{"g1"}) {
		t.Fatalf("facts function saw %v, want [g1]", seenFacts)
	}
	g, _ = w.ReadGraph(ctx, item)
	if n := g.Nodes["g1"]; n.CurrentState() != graphstore.StateDone || n.Claim.Chosen.Backend != "b1" {
		t.Fatalf("g1 after Run = %+v, want done with backend b1", n)
	}

	// Second node: the runner errors, so the node stays claimed with no ending.
	q, _ = w.ReadQueue(ctx)
	g, _ = w.ReadGraph(ctx, item)
	graphs[item] = g
	sel = Select(q, graphs, driven, map[graphstore.Kind]bool{graphstore.KindGateRun: true}, nil, nil)
	if len(sel) != 1 || sel[0].NodeID != "g2" {
		t.Fatalf("second Select = %+v, want g2", sel)
	}
	if _, err := Run(ctx, w, sel[0], map[graphstore.Kind]Runner{graphstore.KindGateRun: failing}, facts); err == nil {
		t.Fatalf("Run with a failing runner: want an error")
	}
	g, _ = w.ReadGraph(ctx, item)
	if n := g.Nodes["g2"]; n.CurrentState() != graphstore.StateFixed || n.Claim == nil || n.Ending != nil {
		t.Fatalf("g2 after a runner error = %+v, want claimed and not ended", n)
	}

	// A later selection runs the same node again.
	q, _ = w.ReadQueue(ctx)
	graphs[item] = g
	sel = Select(q, graphs, driven, map[graphstore.Kind]bool{graphstore.KindGateRun: true}, nil, nil)
	if len(sel) != 1 || sel[0].NodeID != "g2" {
		t.Fatalf("Select after a runner error = %+v, want g2 again", sel)
	}
	if _, err := Run(ctx, w, sel[0], map[graphstore.Kind]Runner{graphstore.KindGateRun: ok}, facts); err != nil {
		t.Fatalf("Run again: %v", err)
	}
	g, _ = w.ReadGraph(ctx, item)
	if g.Nodes["g2"].CurrentState() != graphstore.StateDone {
		t.Fatalf("g2 after the second Run = %v, want done", g.Nodes["g2"].CurrentState())
	}
}
