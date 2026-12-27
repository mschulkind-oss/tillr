package fogdispatch

import (
	"context"
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// NodeKey names one node of one item.
type NodeKey struct {
	Item string
	Node graphstore.NodeID
}

// Select lists, in rank order, at most one node per graph-driven item that the dispatcher
// should run now. driven maps each graph-driven item to its start node ("" for the whole
// graph); an item absent from driven gets nothing. Per item, a node is chosen only when no
// node of the item is running, the item is not held by an inter-item edge, and the node:
//   - is in a kind runnable declares,
//   - follows the start node by edges or premises (or is the start node),
//   - is not named by a wait.
//
// The candidate is a claimed node that has not ended and is not running (a run lost to a
// restart), in node order, or else the first ready fog node.
func Select(q graphstore.Queue, graphs map[string]graphstore.Graph, driven map[string]graphstore.NodeID,
	runnable map[graphstore.Kind]bool, waits []graphpolicy.Wait, running map[NodeKey]bool) []graphstore.ReadyNode {
	waited := map[graphstore.NodeID]bool{}
	for _, w := range waits {
		waited[w.Node] = true
	}
	var out []graphstore.ReadyNode
	for _, it := range graphstore.OrderedItems(q) {
		start, ok := driven[it.ItemID]
		if !ok || heldByEdge(q, graphs, it.ItemID) {
			continue
		}
		g, ok := graphs[it.ItemID]
		if !ok || anyRunning(running, it.ItemID) {
			continue
		}
		follows := followers(g, start)
		if id, ok := pick(g, follows, runnable, waited, running, it.ItemID); ok {
			out = append(out, graphstore.ReadyNode{ItemID: it.ItemID, NodeID: id, Kind: g.Nodes[id].Kind, Revision: g.Revision})
		}
	}
	return out
}

// pick is the first candidate node of g: a lost claim first, else a ready fog node.
func pick(g graphstore.Graph, follows map[graphstore.NodeID]bool, runnable map[graphstore.Kind]bool,
	waited map[graphstore.NodeID]bool, running map[NodeKey]bool, item string) (graphstore.NodeID, bool) {
	eligible := func(id graphstore.NodeID) bool {
		n := g.Nodes[id]
		return runnable[n.Kind] && follows[id] && !waited[id] && !running[NodeKey{Item: item, Node: id}]
	}
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.CurrentState() == graphstore.StateFixed && n.Ending == nil && n.Claim != nil && eligible(id) {
			return id, true
		}
	}
	for _, id := range graphstore.Ready(g) {
		if eligible(id) {
			return id, true
		}
	}
	return "", false
}

// followers is the set of nodes that are start or follow it: reached from start by an edge
// or whose premise names a node already in the set. An empty start is the whole graph.
func followers(g graphstore.Graph, start graphstore.NodeID) map[graphstore.NodeID]bool {
	set := map[graphstore.NodeID]bool{}
	if start == "" {
		for id := range g.Nodes {
			set[id] = true
		}
		return set
	}
	if _, ok := g.Nodes[start]; !ok {
		return set
	}
	set[start] = true
	for changed := true; changed; {
		changed = false
		for _, id := range g.NodeIDs() {
			if set[id] {
				continue
			}
			if reaches(g, set, id) {
				set[id] = true
				changed = true
			}
		}
	}
	return set
}

// reaches says node id has an edge from a node in set, or a premise on one.
func reaches(g graphstore.Graph, set map[graphstore.NodeID]bool, id graphstore.NodeID) bool {
	for _, e := range g.Edges {
		if e.To == id && set[e.From] {
			return true
		}
	}
	for _, p := range g.Nodes[id].Premises {
		if set[p.Node] {
			return true
		}
	}
	return false
}

// heldByEdge says an inter-item edge into item comes from an item that is not finished.
func heldByEdge(q graphstore.Queue, graphs map[string]graphstore.Graph, item string) bool {
	for _, e := range q.Edges {
		if e.To != item {
			continue
		}
		if src, ok := graphs[e.From]; ok && !graphstore.Finished(src) {
			return true
		}
	}
	return false
}

func anyRunning(running map[NodeKey]bool, item string) bool {
	for k, on := range running {
		if on && k.Item == item {
			return true
		}
	}
	return false
}

// Runner runs one kind of node. Choose names the seat, backend, model and effort the run
// is chosen on; the claim records them before Run is called. Run does the work and says how
// it ended. An error from Run leaves the node claimed with no ending.
type Runner struct {
	Choose func(n graphstore.Node) graphwire.Choice
	Run    func(ctx context.Context, item string, n graphstore.Node) (Outcome, error)
}

// Outcome is what a runner's run produced: the execution data and the node's ending.
type Outcome struct {
	Execution graphwire.Execution
	Ending    graphstore.Ending
}

// Facts gives the facts the policy function reads after a node ends, from the node and what
// its run produced.
type Facts func(ctx context.Context, n graphstore.Node, out Outcome) (graphpolicy.Facts, error)

// Run runs one selected node: it claims the node unless it is already claimed, calls the
// runner, ends the node with the runner's outcome, then applies the policy with the facts
// facts returns. It returns the waits the policy derived. A runner error is returned with
// the node claimed and not ended, so a later Select runs it again.
func Run(ctx context.Context, w graphwire.Writer, sel graphstore.ReadyNode, runners map[graphstore.Kind]Runner, facts Facts) ([]graphpolicy.Wait, error) {
	r, ok := runners[sel.Kind]
	if !ok || r.Run == nil || r.Choose == nil {
		return nil, fmt.Errorf("fogdispatch: no runner for kind %s", sel.Kind)
	}
	g, err := w.ReadGraph(ctx, sel.ItemID)
	if err != nil {
		return nil, err
	}
	n, ok := g.Nodes[sel.NodeID]
	if !ok {
		return nil, fmt.Errorf("fogdispatch: item %s has no node %s", sel.ItemID, sel.NodeID)
	}
	if n.CurrentState() == graphstore.StateFog {
		if err := w.Claim(ctx, sel.ItemID, n.ID, r.Choose(n)); err != nil {
			return nil, err
		}
	}
	out, err := r.Run(ctx, sel.ItemID, n)
	if err != nil {
		return nil, err
	}
	if err := w.Execute(ctx, sel.ItemID, n.ID, out.Execution, out.Ending); err != nil {
		return nil, err
	}
	f, err := facts(ctx, n, out)
	if err != nil {
		return nil, err
	}
	return w.Apply(ctx, sel.ItemID, f)
}
