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
	if n.Kind != graphstore.KindResume {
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
