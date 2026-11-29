package graphstore

import (
	"sort"
)

// Finished says whether an item has no node left to run: every node is done. An item
// with no nodes is finished.
func Finished(g Graph) bool {
	for _, n := range g.Nodes {
		if n.CurrentState() != StateDone {
			return false
		}
	}
	return true
}

// Ready lists the nodes of g in fog whose sources are done, in node order.
func Ready(g Graph) []NodeID {
	var out []NodeID
	for _, id := range g.NodeIDs() {
		if g.Nodes[id].CurrentState() != StateFog {
			continue
		}
		if sourcesDone(g, id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// OrderedItems lists the queue's items by rank, ties by id.
func OrderedItems(q Queue) []QueueItem {
	items := append([]QueueItem(nil), q.Items...)
	sort.Slice(items, func(i, j int) bool {
		if items[i].Rank != items[j].Rank {
			return items[i].Rank < items[j].Rank
		}
		return items[i].ItemID < items[j].ItemID
	})
	return items
}

// heldByEdge says whether an inter-item edge holds item: some edge into it has a
// source item that is not finished.
func heldByEdge(q Queue, graphs map[string]Graph, item string) bool {
	for _, e := range q.Edges {
		if e.To != item {
			continue
		}
		if src, ok := graphs[e.From]; ok && !Finished(src) {
			return true
		}
	}
	return false
}

// ReadyNodes lists nodes in fog whose sources are done and which no inter-item edge
// holds, in rank order; limit <= 0 means no limit.
func ReadyNodes(q Queue, graphs map[string]Graph, limit int) []ReadyNode {
	var out []ReadyNode
	for _, it := range OrderedItems(q) {
		g, ok := graphs[it.ItemID]
		if !ok || heldByEdge(q, graphs, it.ItemID) {
			continue
		}
		for _, id := range Ready(g) {
			if limit > 0 && len(out) >= limit {
				return out
			}
			out = append(out, ReadyNode{ItemID: it.ItemID, NodeID: id, Kind: g.Nodes[id].Kind, Revision: g.Revision})
		}
	}
	return out
}

// CheckQueueChange refuses a queue change that is stale (against the queue revision
// read), that names an item the queue does not hold, that is not exactly one change,
// that closes a cycle between items, or that would put an edge on an item with a
// claimed node: an item with a running node cannot gain a new thing to wait for.
func CheckQueueChange(q Queue, graphs map[string]Graph, req ChangeQueueRequest) *Refusal {
	if req.Base != q.Revision {
		return refuse(ReasonStale, "queue computed against revision %d, stored revision is %d", req.Base, q.Revision)
	}
	c := req.Change
	n := 0
	for _, set := range []bool{c.SetRank != nil, c.AddEdge != nil, c.RemoveEdge != nil} {
		if set {
			n++
		}
	}
	if n != 1 {
		return refuse(ReasonMalformed, "a queue change is exactly one of set rank, add edge, remove edge")
	}
	has := func(id string) bool {
		for _, it := range q.Items {
			if it.ItemID == id {
				return true
			}
		}
		return false
	}
	switch {
	case c.SetRank != nil:
		if !has(c.SetRank.ItemID) {
			return refuse(ReasonNoSuchItem, "item %q is not in the queue", c.SetRank.ItemID)
		}
	case c.AddEdge != nil:
		e := *c.AddEdge
		if !has(e.From) || !has(e.To) {
			return refuse(ReasonNoSuchItem, "edge %s->%s names an item that is not in the queue", e.From, e.To)
		}
		if e.From == e.To {
			return refuse(ReasonMalformed, "edge %s->%s is a self edge", e.From, e.To)
		}
		for _, x := range q.Edges {
			if x == e {
				return refuse(ReasonMalformed, "edge %s->%s already exists", e.From, e.To)
			}
		}
		if g, ok := graphs[e.To]; ok {
			for _, id := range g.NodeIDs() {
				if g.Nodes[id].CurrentState() == StateFixed {
					return refuse(ReasonEdgeConstrains, "item %q has running node %q; an edge would constrain a claimed node", e.To, id)
				}
			}
		}
		if reachable(q.Edges, e.To, e.From) {
			return refuse(ReasonCycle, "edge %s->%s closes a cycle between items", e.From, e.To)
		}
	case c.RemoveEdge != nil:
		found := false
		for _, x := range q.Edges {
			if x == *c.RemoveEdge {
				found = true
			}
		}
		if !found {
			return refuse(ReasonMalformed, "edge %s->%s does not exist", c.RemoveEdge.From, c.RemoveEdge.To)
		}
	}
	return nil
}

func reachable(edges []QueueEdge, from, to string) bool {
	seen := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == to {
			return true
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		for _, e := range edges {
			if e.From == cur {
				stack = append(stack, e.To)
			}
		}
	}
	return false
}

// ApplyQueueChange returns the queue with the change applied and its revision advanced.
func ApplyQueueChange(q Queue, c QueueChange) Queue {
	out := q
	out.Items = append([]QueueItem(nil), q.Items...)
	out.Edges = append([]QueueEdge(nil), q.Edges...)
	switch {
	case c.SetRank != nil:
		for i := range out.Items {
			if out.Items[i].ItemID == c.SetRank.ItemID {
				out.Items[i].Rank = c.SetRank.Rank
			}
		}
	case c.AddEdge != nil:
		out.Edges = append(out.Edges, *c.AddEdge)
	case c.RemoveEdge != nil:
		kept := out.Edges[:0:0]
		for _, e := range out.Edges {
			if e != *c.RemoveEdge {
				kept = append(kept, e)
			}
		}
		out.Edges = kept
	}
	out.Revision++
	return out
}

// CheckFactKind refuses a fact whose kind is not declared.
func CheckFactKind(p Policy, kind string) *Refusal {
	if !p.FactKinds[kind] {
		return refuse(ReasonFactKind, "fact kind %q is not declared", kind)
	}
	return nil
}

// LanesInUse lists the lanes held by running nodes across the items.
func LanesInUse(graphs map[string]Graph) map[string]NodeRef {
	out := map[string]NodeRef{}
	for item, g := range graphs {
		for id, n := range g.Nodes {
			if n.CurrentState() == StateFixed && n.Claim != nil && n.Claim.Lane != "" {
				out[n.Claim.Lane] = NodeRef{ItemID: item, NodeID: id, By: n.Claim.By}
			}
		}
	}
	return out
}
