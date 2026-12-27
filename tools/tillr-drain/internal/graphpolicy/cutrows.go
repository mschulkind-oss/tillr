package graphpolicy

import (
	"sort"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// EarlyLanding is the brief of a land attempt that lands a cut's documents ahead of the
// item's own deliverable.
const EarlyLanding = "early"

// chain walks the premise trail of n (the node each rule-added node answers) from n
// toward its origin, yielding each node once.
func chain(g graphstore.Graph, n graphstore.Node, visit func(graphstore.Node) bool) {
	seen := map[graphstore.NodeID]bool{}
	for len(n.Premises) > 0 && !seen[n.ID] {
		seen[n.ID] = true
		p, ok := g.Nodes[n.Premises[0].Node]
		if !ok || visit(p) {
			return
		}
		n = p
	}
}

// cutOf is the cut a gate run or land attempt gates or lands, found through the nodes
// rows 23 and 8 added after it.
func cutOf(g graphstore.Graph, n graphstore.Node) (cut graphstore.Node, ok bool) {
	if n.Kind != graphstore.KindGateRun && n.Kind != graphstore.KindLandAttempt {
		return cut, false
	}
	chain(g, n, func(p graphstore.Node) bool {
		switch p.Kind {
		case graphstore.KindCut:
			cut, ok = p, true
			return true
		case graphstore.KindGateRun, graphstore.KindLandAttempt:
			return false
		}
		return true
	})
	return cut, ok
}

// repairsCut reports that resume n repairs a refused or conflicting cut, so its next
// submission is cut again rather than gated as the item's deliverable (row 24).
func repairsCut(g graphstore.Graph, n graphstore.Node) bool {
	if kindOf(g, n) != graphstore.KindResume {
		return false
	}
	repairs := false
	chain(g, n, func(p graphstore.Node) bool {
		switch p.Kind {
		case graphstore.KindCut:
			repairs = true
		case graphstore.KindGateRun, graphstore.KindLandAttempt:
			_, repairs = cutOf(g, p)
		case graphstore.KindResume:
			return false
		}
		return true
	})
	return repairs
}

// ownerObjector is the node that ended with an objection naming the owner, which the
// premise trail of n leads back to.
func ownerObjector(g graphstore.Graph, n graphstore.Node) (obj graphstore.Node, ok bool) {
	if isOwnerObjection(n) {
		return n, true
	}
	chain(g, n, func(p graphstore.Node) bool {
		if isOwnerObjection(p) {
			obj, ok = p, true
			return true
		}
		return false
	})
	return obj, ok
}

func isOwnerObjection(n graphstore.Node) bool {
	return n.Ending != nil && n.Ending.Cause == "objection" && n.Ending.NextActor == "owner"
}

// ownerQuestion adds the owner question node after n, which landed or emptied the cut of
// an owner objection. Its brief is the question the objector named.
func ownerQuestion(g graphstore.Graph, n graphstore.Node, rule string) ([]graphstore.Node, []graphstore.Edge, bool) {
	obj, ok := ownerObjector(g, n)
	if !ok {
		return nil, nil, false
	}
	id := graphstore.NodeID("owner-question-of-" + string(n.ID))
	node := graphstore.Node{
		ID: id, Kind: graphstore.KindOwnerQuestion, Command: "owner-question",
		Brief: obj.Ending.Evidence, Rule: rule, Premises: premiseOf(n.ID),
	}
	return []graphstore.Node{node}, []graphstore.Edge{{Type: graphstore.EdgeAfter, From: n.ID, To: id}}, true
}

// answeredOwnerQuestion is row 13's way back: the answer is committed on the trunk, so
// a take-in brings it to the item branch and the objector resumes in its own session
// with the answer text, which the question's ending carries as its evidence.
func answeredOwnerQuestion(g graphstore.Graph, q graphstore.Node) ([]graphstore.Node, []graphstore.Edge, bool) {
	obj, ok := ownerObjector(g, q)
	if !ok || !isAgent(obj.Kind) {
		return nil, nil, false
	}
	takeIn := graphstore.NodeID("take-in-of-" + string(q.ID))
	resumeID := graphstore.NodeID("resume-of-" + string(q.ID))
	return []graphstore.Node{
		{ID: takeIn, Kind: graphstore.KindTakeIn, Command: "take-in", Rule: "row-13", Premises: premiseOf(q.ID)},
		{ID: resumeID, Kind: graphstore.KindResume, Seat: obj.Seat, Write: obj.Write, Brief: q.Ending.Evidence, Rule: "row-13", Premises: premiseOf(q.ID)},
	}, []graphstore.Edge{
		{Type: graphstore.EdgeAfter, From: q.ID, To: takeIn},
		{Type: graphstore.EdgeAfter, From: takeIn, To: resumeID},
		{Type: graphstore.EdgeResumes, From: obj.ID, To: resumeID},
	}, true
}

// ownerQuestionWaits is where an item enters "Needs you": an owner question node that
// is ready (every predecessor done) or active (claimed), and not yet answered.
func ownerQuestionWaits(g graphstore.Graph) []Wait {
	var waits []Wait
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.Kind != graphstore.KindOwnerQuestion || n.CurrentState() == graphstore.StateDone {
			continue
		}
		ready := true
		for _, e := range g.Edges {
			if e.To == id && e.Type == graphstore.EdgeAfter && g.Nodes[e.From].CurrentState() != graphstore.StateDone {
				ready = false
			}
		}
		if ready {
			waits = append(waits, Wait{Reason: WaitOwner, Mover: "the owner's answer to " + n.Brief, Node: id, Detail: n.Brief})
		}
	}
	sort.Slice(waits, func(i, j int) bool { return waits[i].Node < waits[j].Node })
	return waits
}

func designCutNode(d graphstore.Node, paths []string) (graphstore.Node, graphstore.Edge) {
	id := graphstore.NodeID("cut-of-" + string(d.ID))
	node := graphstore.Node{
		ID: id, Kind: graphstore.KindCut, Command: "cut", Rule: "row-27",
		Assets: append([]string(nil), paths...), Premises: premiseOf(d.ID),
	}
	return node, graphstore.Edge{Type: graphstore.EdgeAfter, From: d.ID, To: id}
}

func scheduleDesignCuts(g graphstore.Graph, t Transformation, changed map[graphstore.NodeID][]string) ([]graphstore.Node, []graphstore.Edge) {
	inAdd := map[graphstore.NodeID]bool{}
	for _, n := range t.Add {
		inAdd[n.ID] = true
	}
	var add []graphstore.Node
	var edges []graphstore.Edge
	for _, id := range g.NodeIDs() {
		paths := changed[id]
		if len(paths) == 0 {
			continue
		}
		n := g.Nodes[id]
		if n.Kind != graphstore.KindDesignAnswer || n.CurrentState() != graphstore.StateDone || n.Ending == nil || n.Ending.Cause != "answered" {
			continue
		}
		cutID := graphstore.NodeID("cut-of-" + string(id))
		if _, exists := g.Nodes[cutID]; exists || inAdd[cutID] {
			continue
		}
		if hasSubmittedAfter(g, id) {
			continue
		}
		cnode, cedge := designCutNode(n, paths)
		add = append(add, cnode)
		edges = append(edges, cedge)
	}
	return add, edges
}

func hasSubmittedAfter(g graphstore.Graph, start graphstore.NodeID) bool {
	seen := map[graphstore.NodeID]bool{start: true}
	queue := []graphstore.NodeID{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, e := range g.Edges {
			if e.From != cur || e.Type != graphstore.EdgeAfter || seen[e.To] {
				continue
			}
			seen[e.To] = true
			n, ok := g.Nodes[e.To]
			if !ok {
				continue
			}
			if isWriterKind(n.Kind) && !repairsCut(g, n) && n.CurrentState() == graphstore.StateDone && n.Ending != nil && n.Ending.Cause == "submitted" {
				return true
			}
			queue = append(queue, e.To)
		}
	}
	return false
}

// cancelFogCuts implements row 26: when a deliverable submits while any cut of the item
// is still in fog, those unstarted cuts (and any fog followers) are removed.
func cancelFogCuts(g graphstore.Graph) []graphstore.NodeID {
	rem := map[graphstore.NodeID]bool{}
	var queue []graphstore.NodeID
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.Kind == graphstore.KindCut && n.CurrentState() == graphstore.StateFog {
			rem[id] = true
			queue = append(queue, id)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, e := range g.Edges {
			if e.From != cur || e.Type != graphstore.EdgeAfter || rem[e.To] {
				continue
			}
			if n, ok := g.Nodes[e.To]; ok && n.CurrentState() == graphstore.StateFog {
				rem[e.To] = true
				queue = append(queue, e.To)
			}
		}
	}
	out := make([]graphstore.NodeID, 0, len(rem))
	for id := range rem {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func isCutChainNode(g graphstore.Graph, n graphstore.Node) bool {
	if n.Kind == graphstore.KindCut || repairsCut(g, n) {
		return true
	}
	_, ok := cutOf(g, n)
	return ok
}

func hasAfterEdge(g graphstore.Graph, from, to graphstore.NodeID) bool {
	for _, e := range g.Edges {
		if e.Type == graphstore.EdgeAfter && e.From == from && e.To == to {
			return true
		}
	}
	return false
}

func reachesAfter(g graphstore.Graph, from, target graphstore.NodeID) bool {
	seen := map[graphstore.NodeID]bool{from: true}
	queue := []graphstore.NodeID{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == target {
			return true
		}
		for _, e := range g.Edges {
			if e.Type == graphstore.EdgeAfter && e.From == cur && !seen[e.To] {
				seen[e.To] = true
				queue = append(queue, e.To)
			}
		}
	}
	return false
}

// serializeFogCuts ensures at most one cut gates/lands per item at a time by wiring
// any fog cut after earlier active or fog cut-chain nodes.
func serializeFogCuts(g graphstore.Graph, t *Transformation) {
	after := graphstore.ApplyTransform(g, graphstore.TransformRequest{
		Add: t.Add, AddEdges: t.AddEdges, Remove: t.Remove, RemoveEdges: t.RemoveEdges,
	})
	var fogCuts []graphstore.NodeID
	var chainNodes []graphstore.NodeID
	for _, id := range after.NodeIDs() {
		n := after.Nodes[id]
		if n.CurrentState() == graphstore.StateDone {
			continue
		}
		if n.Kind == graphstore.KindCut && n.CurrentState() == graphstore.StateFog {
			fogCuts = append(fogCuts, id)
		}
		if isCutChainNode(after, n) {
			chainNodes = append(chainNodes, id)
		}
	}
	if len(fogCuts) == 0 {
		return
	}
	for _, fc := range fogCuts {
		for _, u := range chainNodes {
			if u == fc {
				continue
			}
			un := after.Nodes[u]
			if un.Kind == graphstore.KindCut && un.CurrentState() == graphstore.StateFog && u > fc && un.Rule != "row-24" {
				continue
			}
			if reachesAfter(after, fc, u) || hasAfterEdge(after, u, fc) {
				continue
			}
			e := graphstore.Edge{Type: graphstore.EdgeAfter, From: u, To: fc}
			t.AddEdges = append(t.AddEdges, e)
			after.Edges = append(after.Edges, e)
		}
	}
}
