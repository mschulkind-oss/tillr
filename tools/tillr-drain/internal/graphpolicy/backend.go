package graphpolicy

import (
	"fmt"

	gs "github.com/mschulkind-oss/tillr/graphstore"
)

// Rows 16 to 18 (docs/design/tillr-graph-is-the-path.md, Section 5.3, "How rows 16 to 18
// find the backend and its reopening", D-GP30). A backend is the one the claim of a node
// recorded (Claim.Chosen.Backend); a reopening time is Facts.BackendReopens[backend].
// None of these rows counts a move.

// reopenedBrief is what a resume says when its backend closed and has reopened with the
// session still on it (row 16).
const reopenedBrief = "the backend that closed has reopened; continue the interrupted work from where the run stopped"

// origin follows the resumes edges of a backend move back to the node it continues. A
// move counts as the kind it continues (Section 5.3), and graphstore.EndingCauses reads
// the same edge, so the two agree. A node that is not a move is its own origin.
func origin(g gs.Graph, n gs.Node) gs.Node {
	seen := map[gs.NodeID]bool{n.ID: true}
	cur := n
	for cur.Kind == gs.KindBackendMove {
		src, ok := resumedSource(g, cur)
		if !ok || seen[src.ID] {
			break
		}
		seen[src.ID] = true
		cur = src
	}
	return cur
}

// kindOf is the kind a node reads as in the rule table: its origin's kind for a move.
func kindOf(g gs.Graph, n gs.Node) gs.Kind {
	return origin(g, n).Kind
}

// ruleOf is the rule that added a node, read as the origin's rule for a row-16 move: a
// move of row 16 reads as the node it moves, and every other node reads as itself.
func ruleOf(g gs.Graph, n gs.Node) string {
	if n.Kind == gs.KindBackendMove && n.Rule == "row-16" {
		return origin(g, n).Rule
	}
	return n.Rule
}

// resumedSource is the node whose session the resumes edge into n names.
func resumedSource(g gs.Graph, n gs.Node) (gs.Node, bool) {
	for _, e := range g.Edges {
		if e.To == n.ID && e.Type == gs.EdgeResumes {
			src, ok := g.Nodes[e.From]
			return src, ok
		}
	}
	return gs.Node{}, false
}

// reopenMover is the mover of a backend wait: the reopening of the named backend, with
// its stated time when there is one. With no backend recorded at the claim it names the
// seat and says so.
func reopenMover(f Facts, seat, backend string) string {
	if backend == "" {
		return fmt.Sprintf("the reopening of the backends of seat %s; the backend was not recorded at the claim", seat)
	}
	if at := f.BackendReopens[backend]; at != "" {
		return fmt.Sprintf("the reopening of backend %s at %s", backend, at)
	}
	return fmt.Sprintf("the reopening of backend %s; no time was given", backend)
}

// backendClosedRow is row 16: a node ended backend-closed. With an open backend for its
// seat, the node itself is moved, or a resume is added when the open backend is the one
// that closed (it has reopened with the session still on it). With none open, a wait
// names the backend the claim recorded and its reopening.
func backendClosedRow(g gs.Graph, n gs.Node, f Facts) ([]gs.Node, []gs.Edge, []Wait) {
	closed := ""
	if n.Claim != nil {
		closed = n.Claim.Chosen.Backend
	}
	next := f.NextBackend[n.Seat]
	if next == "" {
		return nil, nil, []Wait{{Reason: WaitBackend, Mover: reopenMover(f, n.Seat, closed), Node: n.ID, Detail: n.Ending.Evidence}}
	}
	if closed != "" && next == closed {
		add, edges := resume(g, n, "row-16", reopenedBrief)
		return add, edges, nil
	}
	id := gs.NodeID("move-of-" + string(n.ID))
	move := gs.Node{
		ID: id, Kind: gs.KindBackendMove, Seat: n.Seat, Write: n.Write, Brief: n.Brief,
		Rule: "row-16", Premises: premiseOf(n.ID),
	}
	return []gs.Node{move}, []gs.Edge{
		{Type: gs.EdgeAfter, From: n.ID, To: id},
		{Type: gs.EdgeResumes, From: n.ID, To: id},
	}, nil
}

// resumeRows applies rows 18 and 17 to the fog resumes of the graph as the ending rules
// leave it (t). Row 18 comes first: a resume whose session is unavailable is replaced by
// a backend move that keeps its seat, write access, brief, premises, rule and edges.
// Row 17 waits on a ready resume whose session is on a closed backend. It returns the
// resumes that wait, which the take-in scheduling leaves alone, and the waits. It changes
// t in place and records the rule and fact names it used.
func resumeRows(g gs.Graph, f Facts, t *Transformation, rules, facts map[string]bool) (map[gs.NodeID]bool, []Wait) {
	waiting := map[gs.NodeID]bool{}
	var waits []Wait
	for _, id := range resumeIDs(g, *t) {
		// Each resume is handled on the graph as the previous ones left it.
		cur := applied(g, *t)
		r, ok := cur.Nodes[id]
		if !ok || r.Kind != gs.KindResume || r.CurrentState() != gs.StateFog {
			continue
		}
		src, hasSrc := resumedSource(cur, r)
		if _, unavailable := f.SessionUnavailable[src.ID]; hasSrc && unavailable {
			moveOfResume(g, cur, t, r)
			rules["row-18"], facts["session"] = true, true
			continue
		}
		if !hasSrc || !ready(cur, r) {
			continue
		}
		backend := ""
		if src.Claim != nil {
			backend = src.Claim.Chosen.Backend
		}
		if backend == "" {
			continue // the claim recorded no backend, so the resume is not known to be on a closed one
		}
		if _, closed := f.BackendReopens[backend]; !closed {
			continue
		}
		waiting[r.ID] = true
		waits = append(waits, Wait{
			Reason: WaitBackend, Mover: reopenMover(f, "", backend), Node: r.ID,
			Detail: "the session of " + string(src.ID) + " lives on this backend",
		})
		rules["row-17"], facts["backend"] = true, true
	}
	return waiting, waits
}

// resumeIDs lists the fog resumes of g and of the transformation's additions, in order.
func resumeIDs(g gs.Graph, t Transformation) []gs.NodeID {
	after := applied(g, t)
	var out []gs.NodeID
	for _, id := range after.NodeIDs() {
		if n := after.Nodes[id]; n.Kind == gs.KindResume && n.CurrentState() == gs.StateFog {
			out = append(out, id)
		}
	}
	return out
}

func applied(g gs.Graph, t Transformation) gs.Graph {
	return gs.ApplyTransform(g, gs.TransformRequest{Add: t.Add, AddEdges: t.AddEdges, Remove: t.Remove, RemoveEdges: t.RemoveEdges})
}

// ready reports that every node the resume is after is done, so it is ready to claim.
func ready(g gs.Graph, r gs.Node) bool {
	for _, e := range g.Edges {
		if e.To == r.ID && e.Type == gs.EdgeAfter && g.Nodes[e.From].CurrentState() != gs.StateDone {
			return false
		}
	}
	return true
}

// moveOfResume replaces the fog resume r with the backend move move-of-<r>. A resume
// stored in the graph is removed (the store drops its edges with it); one added in this
// call is taken out of the additions, because the store refuses to remove a node it does
// not hold. Every edge that touched r is re-pointed at the move.
func moveOfResume(g, cur gs.Graph, t *Transformation, r gs.Node) {
	mid := gs.NodeID("move-of-" + string(r.ID))
	move := gs.Node{
		ID: mid, Kind: gs.KindBackendMove, Seat: r.Seat, Write: r.Write, Brief: r.Brief,
		Rule: r.Rule, Premises: append([]gs.Premise(nil), r.Premises...),
	}
	var edges []gs.Edge
	for _, e := range cur.Edges {
		if e.From != r.ID && e.To != r.ID {
			continue
		}
		if e.From == r.ID {
			e.From = mid
		}
		if e.To == r.ID {
			e.To = mid
		}
		edges = append(edges, e)
	}
	keepEdges := t.AddEdges[:0]
	for _, e := range t.AddEdges {
		if e.From != r.ID && e.To != r.ID {
			keepEdges = append(keepEdges, e)
		}
	}
	t.AddEdges = keepEdges
	if _, stored := g.Nodes[r.ID]; stored {
		t.Remove = append(t.Remove, r.ID)
	} else {
		keepNodes := t.Add[:0]
		for _, a := range t.Add {
			if a.ID != r.ID {
				keepNodes = append(keepNodes, a)
			}
		}
		t.Add = keepNodes
	}
	t.Add = append(t.Add, move)
	t.AddEdges = append(t.AddEdges, edges...)
}
