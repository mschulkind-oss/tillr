package graphstore

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Everything in this file is a pure function of a graph in memory and a change: it
// opens no store, reads no file, and runs no command. The same code is the check in
// every implementation of Store, and tests call it with no database or directory.

// CheckStale is refusal 5: a change computed against an older revision of the item's
// graph than the one stored. The caller recomputes.
func CheckStale(g Graph, base int64) *Refusal {
	if base != g.Revision {
		return refuse(ReasonStale, "computed against revision %d, stored revision is %d", base, g.Revision)
	}
	return nil
}

// CheckTransform decides whether t may be applied to g under p. It returns the first
// refusal, in the order of Section 4.3 after structural validation, or nil.
func CheckTransform(g Graph, t TransformRequest, p Policy) *Refusal {
	if r := CheckStale(g, t.Base); r != nil {
		return r
	}
	if r := validateTransform(g, t); r != nil {
		return r
	}
	if r := CheckPremisesHeld(g, t); r != nil {
		return r
	}
	if r := CheckFixedFields(g, t); r != nil {
		return r
	}
	if r := CheckEdgeTargets(g, t); r != nil {
		return r
	}
	after := ApplyTransform(g, t)
	if r := CheckDanglingInputs(after); r != nil {
		return r
	}
	if r := CheckCycle(after); r != nil {
		return r
	}
	changed := changedNodes(t)
	if r := CheckReadOnlyParents(after, changed, t.AddEdges); r != nil {
		return r
	}
	return CheckDeclared(after, changed, p)
}

func changedNodes(t TransformRequest) []NodeID {
	var ids []NodeID
	for _, n := range t.Add {
		ids = append(ids, n.ID)
	}
	for _, n := range t.Replace {
		ids = append(ids, n.ID)
	}
	return ids
}

// validateTransform refuses a change that does not describe a graph at all: unknown
// or duplicate nodes, unknown kinds, edges to nothing.
func validateTransform(g Graph, t TransformRequest) *Refusal {
	touched := map[NodeID]bool{}
	for _, n := range t.Add {
		switch {
		case n.ID == "":
			return refuse(ReasonMalformed, "a node to add has no id")
		case !KnownKind(n.Kind):
			return refuse(ReasonMalformed, "node %q has unknown kind %q", n.ID, n.Kind)
		case n.CurrentState() != StateFog || n.Claim != nil || n.Ending != nil:
			return refuse(ReasonMalformed, "node %q is added with an execution record; a node is born in fog", n.ID)
		}
		if _, ok := g.Nodes[n.ID]; ok {
			return refuse(ReasonMalformed, "node %q already exists", n.ID)
		}
		if touched[n.ID] {
			return refuse(ReasonMalformed, "node %q is named twice", n.ID)
		}
		touched[n.ID] = true
	}
	for _, n := range t.Replace {
		if _, ok := g.Nodes[n.ID]; !ok {
			return refuse(ReasonMalformed, "node %q to replace does not exist", n.ID)
		}
		if !KnownKind(n.Kind) {
			return refuse(ReasonMalformed, "node %q has unknown kind %q", n.ID, n.Kind)
		}
		if n.CurrentState() != StateFog || n.Claim != nil || n.Ending != nil {
			return refuse(ReasonMalformed, "replacement of %q carries an execution record", n.ID)
		}
		if touched[n.ID] {
			return refuse(ReasonMalformed, "node %q is named twice", n.ID)
		}
		touched[n.ID] = true
	}
	for _, id := range t.Remove {
		if _, ok := g.Nodes[id]; !ok {
			return refuse(ReasonMalformed, "node %q to remove does not exist", id)
		}
		if touched[id] {
			return refuse(ReasonMalformed, "node %q is named twice", id)
		}
		touched[id] = true
	}
	removed := map[NodeID]bool{}
	for _, id := range t.Remove {
		removed[id] = true
	}
	exists := func(id NodeID) bool {
		if removed[id] {
			return false
		}
		if _, ok := g.Nodes[id]; ok {
			return true
		}
		for _, n := range t.Add {
			if n.ID == id {
				return true
			}
		}
		return false
	}
	added := map[NodeID]bool{}
	for _, n := range t.Add {
		added[n.ID] = true
	}
	for _, e := range t.AddEdges {
		if !validEdgeType(e.Type) {
			return refuse(ReasonMalformed, "edge %s->%s has unknown type %q", e.From, e.To, e.Type)
		}
		if !exists(e.From) || !exists(e.To) {
			return refuse(ReasonMalformed, "edge %s->%s names a node that does not exist", e.From, e.To)
		}
		if e.From == e.To {
			return refuse(ReasonMalformed, "edge %s->%s is a self edge", e.From, e.To)
		}
		if hasEdge(g.Edges, e) {
			return refuse(ReasonMalformed, "edge %s %s->%s already exists", e.Type, e.From, e.To)
		}
		if e.Type == EdgeWithin {
			if !added[e.To] {
				return refuse(ReasonMalformed, "within edge %s->%s is added only with its child", e.From, e.To)
			}
			if src, ok := g.Nodes[e.From]; !ok || src.CurrentState() != StateFixed {
				return refuse(ReasonMalformed, "within edge source %q is not running", e.From)
			}
		}
	}
	for _, e := range t.RemoveEdges {
		if !hasEdge(g.Edges, e) {
			return refuse(ReasonMalformed, "edge %s %s->%s does not exist", e.Type, e.From, e.To)
		}
	}
	return nil
}

func validEdgeType(t EdgeType) bool {
	switch t {
	case EdgeAfter, EdgeInput, EdgeResumes, EdgeForks, EdgeWithin:
		return true
	}
	return false
}

func hasEdge(edges []Edge, e Edge) bool {
	for _, x := range edges {
		if x == e {
			return true
		}
	}
	return false
}

// premiseHolders lists the nodes that are fixed or done and hold target as a premise.
func premiseHolders(g Graph, target NodeID) []Node {
	var out []Node
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if id == target || n.CurrentState() == StateFog {
			continue
		}
		if holds(n, target, "") {
			out = append(out, n)
		}
	}
	return out
}

// holds reports whether n names target (and, when output is set, that output) as a
// premise: as an input, a premise of its birth, or a premise recorded at its claim.
func holds(n Node, target NodeID, output string) bool {
	match := func(node NodeID, out string) bool {
		return node == target && (output == "" || out == output)
	}
	for _, in := range n.Inputs {
		if match(in.Producer, in.Output) {
			return true
		}
	}
	for _, p := range n.Premises {
		if match(p.Node, p.Output) {
			return true
		}
	}
	if n.Claim != nil {
		for _, p := range n.Claim.Premises {
			if match(p.Node, p.Output) {
				return true
			}
		}
	}
	return false
}

// CheckPremisesHeld is refusal 3: removing or changing anything a fixed node holds as
// a premise. A node a fixed node names cannot be removed; a node whose output a fixed
// node names cannot stop promising it; a fixed node a fixed node names cannot change.
func CheckPremisesHeld(g Graph, t TransformRequest) *Refusal {
	for _, id := range t.Remove {
		if hs := premiseHolders(g, id); len(hs) > 0 {
			return refuse(ReasonPremiseHeld, "node %q is a premise of %s", id, holderNames(hs))
		}
	}
	for _, rep := range t.Replace {
		old := g.Nodes[rep.ID]
		hs := premiseHolders(g, rep.ID)
		if len(hs) == 0 {
			continue
		}
		if old.CurrentState() != StateFog && len(definitionDiff(old, rep)) > 0 {
			return refuse(ReasonPremiseHeld, "node %q is a premise of %s and cannot change", rep.ID, holderNames(hs))
		}
		for _, h := range hs {
			for _, out := range heldOutputs(h, rep.ID) {
				if !contains(rep.Outputs, out) {
					return refuse(ReasonPremiseHeld, "output %q of %q is a premise of %q and is no longer promised", out, rep.ID, h.ID)
				}
			}
		}
	}
	return nil
}

func heldOutputs(h Node, target NodeID) []string {
	var outs []string
	add := func(node NodeID, out string) {
		if node == target && out != "" {
			outs = append(outs, out)
		}
	}
	for _, in := range h.Inputs {
		add(in.Producer, in.Output)
	}
	for _, p := range h.Premises {
		add(p.Node, p.Output)
	}
	if h.Claim != nil {
		for _, p := range h.Claim.Premises {
			add(p.Node, p.Output)
		}
	}
	return outs
}

func holderNames(ns []Node) string {
	names := make([]string, len(ns))
	for i, n := range ns {
		names[i] = string(n.ID)
	}
	return strings.Join(names, ", ")
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// definitionDiff names the fixed definition fields that differ between old and new.
func definitionDiff(old, new Node) []string {
	var diff []string
	chk := func(name string, a, b any) {
		if !reflect.DeepEqual(a, b) {
			diff = append(diff, name)
		}
	}
	norm := func(xs []string) []string {
		if len(xs) == 0 {
			return nil
		}
		return xs
	}
	chk("kind", old.Kind, new.Kind)
	chk("seat", old.Seat, new.Seat)
	chk("command", old.Command, new.Command)
	chk("write", old.Write, new.Write)
	chk("dispatched", old.Dispatched, new.Dispatched)
	chk("brief", old.Brief, new.Brief)
	chk("rule", old.Rule, new.Rule)
	chk("facts", norm(old.Facts), norm(new.Facts))
	chk("outputs", norm(old.Outputs), norm(new.Outputs))
	chk("assets", norm(old.Assets), norm(new.Assets))
	oi, ni := old.Inputs, new.Inputs
	if len(oi) == 0 {
		oi = nil
	}
	if len(ni) == 0 {
		ni = nil
	}
	chk("inputs", oi, ni)
	return diff
}

// CheckFixedFields is refusal 1: any change to a field Section 3.2 lists as fixed, on a
// fixed or done node. Removing such a node changes all of them.
func CheckFixedFields(g Graph, t TransformRequest) *Refusal {
	for _, rep := range t.Replace {
		old := g.Nodes[rep.ID]
		if old.CurrentState() == StateFog {
			continue
		}
		if d := definitionDiff(old, rep); len(d) > 0 {
			return refuse(ReasonFixedField, "node %q is %s; fixed fields %s cannot change", rep.ID, old.CurrentState(), strings.Join(d, ", "))
		}
	}
	for _, id := range t.Remove {
		if st := g.Nodes[id].CurrentState(); st != StateFog {
			return refuse(ReasonFixedField, "node %q is %s and cannot be removed", id, st)
		}
	}
	return nil
}

// CheckEdgeTargets is refusal 2: an edge whose target is fixed or done, added or
// removed, would give something already launched a new dependency or take one away.
func CheckEdgeTargets(g Graph, t TransformRequest) *Refusal {
	for _, e := range t.AddEdges {
		if n, ok := g.Nodes[e.To]; ok && n.CurrentState() != StateFog {
			return refuse(ReasonEdgeTargetFixed, "edge %s->%s targets %q, which is %s", e.From, e.To, e.To, n.CurrentState())
		}
	}
	for _, e := range t.RemoveEdges {
		if n, ok := g.Nodes[e.To]; ok && n.CurrentState() != StateFog {
			return refuse(ReasonEdgeTargetFixed, "edge %s->%s targets %q, which is %s", e.From, e.To, e.To, n.CurrentState())
		}
	}
	return nil
}

// CheckDanglingInputs is refusal 6: a node in fog whose input names an output no node
// produces.
func CheckDanglingInputs(g Graph) *Refusal {
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.CurrentState() != StateFog {
			continue
		}
		for _, in := range n.Inputs {
			p, ok := g.Nodes[in.Producer]
			if !ok || !contains(p.Outputs, in.Output) {
				return refuse(ReasonDanglingInput, "node %q reads output %q of %q, which nothing produces", id, in.Output, in.Producer)
			}
		}
	}
	return nil
}

// CheckCycle is refusal 4. Edges and input producers both order nodes.
func CheckCycle(g Graph) *Refusal {
	next := map[NodeID][]NodeID{}
	for _, e := range g.Edges {
		next[e.From] = append(next[e.From], e.To)
	}
	for id, n := range g.Nodes {
		for _, in := range n.Inputs {
			next[in.Producer] = append(next[in.Producer], id)
		}
	}
	const (
		white = iota
		grey
		black
	)
	color := map[NodeID]int{}
	var visit func(NodeID) NodeID
	visit = func(id NodeID) NodeID {
		color[id] = grey
		succ := next[id]
		sort.Slice(succ, func(i, j int) bool { return succ[i] < succ[j] })
		for _, s := range succ {
			switch color[s] {
			case grey:
				return s
			case white:
				if c := visit(s); c != "" {
					return c
				}
			}
		}
		color[id] = black
		return ""
	}
	for _, id := range g.NodeIDs() {
		if color[id] == white {
			if c := visit(id); c != "" {
				return refuse(ReasonCycle, "the change closes a cycle through %q", c)
			}
		}
	}
	return nil
}

// CheckReadOnlyParents is refusal 9: write access for a child of a read-only node. It
// reads the nodes changed and the edges added, in the graph as it would be.
func CheckReadOnlyParents(after Graph, changed []NodeID, added []Edge) *Refusal {
	isChanged := map[NodeID]bool{}
	for _, id := range changed {
		isChanged[id] = true
	}
	for _, e := range after.Edges {
		if e.Type != EdgeWithin {
			continue
		}
		child, parent := after.Nodes[e.To], after.Nodes[e.From]
		if child.Write && !parent.Write && (isChanged[e.To] || hasEdge(added, e)) {
			return refuse(ReasonReadOnlyParent, "node %q writes but its parent %q is read-only", e.To, e.From)
		}
	}
	return nil
}

// CheckDeclared is refusal 10: a node whose seat the backend policy does not declare,
// or a template or command that is not tracked.
func CheckDeclared(after Graph, changed []NodeID, p Policy) *Refusal {
	for _, id := range changed {
		n := after.Nodes[id]
		if agentKinds[n.Kind] && !p.Seats[n.Seat] {
			return refuse(ReasonUndeclared, "node %q names seat %q, which the backend policy does not declare", id, n.Seat)
		}
		if commandKinds[n.Kind] && n.Command == "" {
			return refuse(ReasonUndeclared, "node %q names no command", id)
		}
		if n.Command != "" && !p.Tracked[n.Command] {
			return refuse(ReasonUndeclared, "node %q names %q, which is not a tracked template or command", id, n.Command)
		}
	}
	return nil
}

// ApplyTransform returns the graph with t applied, at the same revision. It assumes
// t passed CheckTransform.
func ApplyTransform(g Graph, t TransformRequest) Graph {
	out := g.Clone()
	premise := func(n Node) Node {
		if n.Rule == "" {
			n.Rule = t.Rule
		}
		if len(n.Facts) == 0 {
			n.Facts = append([]string(nil), t.Facts...)
		}
		return n
	}
	for _, n := range t.Add {
		out.Nodes[n.ID] = premise(n.Clone())
	}
	for _, rep := range t.Replace {
		old := out.Nodes[rep.ID]
		if old.CurrentState() != StateFog {
			continue // unchanged by the check; kept so the check's own graph is complete
		}
		out.Nodes[rep.ID] = premise(rep.Clone())
	}
	removed := map[NodeID]bool{}
	for _, id := range t.Remove {
		delete(out.Nodes, id)
		removed[id] = true
	}
	edges := out.Edges[:0:0]
	for _, e := range out.Edges {
		if removed[e.From] || removed[e.To] || hasEdge(t.RemoveEdges, e) {
			continue
		}
		edges = append(edges, e)
	}
	edges = append(edges, t.AddEdges...)
	sort.Slice(edges, func(i, j int) bool {
		a, b := edges[i], edges[j]
		if a.To != b.To {
			return a.To < b.To
		}
		if a.From != b.From {
			return a.From < b.From
		}
		return a.Type < b.Type
	})
	out.Edges = edges
	return out
}

// sourcesDone says whether every source a node waits on is in the state its edge
// needs: done for after, input, resumes; done or running for an observed fork;
// running for within. It names the first source that is not.
func sourcesDone(g Graph, id NodeID) *Refusal {
	n := g.Nodes[id]
	for _, e := range g.Edges {
		if e.To != id {
			continue
		}
		src, ok := g.Nodes[e.From]
		if !ok {
			return refuse(ReasonClaim, "source %q of %q does not exist", e.From, id)
		}
		st := src.CurrentState()
		okState := st == StateDone
		switch e.Type {
		case EdgeForks:
			okState = st == StateDone || st == StateFixed
		case EdgeWithin:
			okState = st == StateFixed
		}
		if !okState {
			return refuse(ReasonClaim, "%s source %q of %q is %s", e.Type, e.From, id, st)
		}
	}
	for _, in := range n.Inputs {
		if src, ok := g.Nodes[in.Producer]; !ok || src.CurrentState() != StateDone {
			return refuse(ReasonClaim, "input producer %q of %q is not done", in.Producer, id)
		}
	}
	return nil
}

// CheckClaim is refusal 7 and the claim refusals of Section 6: the node is not in
// fog (so a claim happens exactly once, and the loser is told who holds it), the
// revision is stale, a source is not done, or the lane is in use by another node.
//
// Parallel nodes (R-GP1): nothing here serializes writing nodes of one item. Two
// writing nodes with no edge between them may both be claimed; the item's plan
// orders them by adding `after` edges, and an `after` source that is not done is
// what refuses the later claim. Each claim changes the revision, so a claimer that
// read before a sibling's claim re-reads and claims again.
func CheckClaim(g Graph, c ClaimRequest, lanesInUse map[string]NodeRef) *Refusal {
	n, ok := g.Nodes[c.NodeID]
	if !ok {
		return refuse(ReasonClaim, "node %q is not in the graph", c.NodeID)
	}
	if c.By == "" {
		return refuse(ReasonMalformed, "a claim names who runs the node")
	}
	if st := n.CurrentState(); st != StateFog {
		r := refuse(ReasonClaim, "node %q is %s, not in fog", c.NodeID, st)
		if n.Claim != nil {
			r.Holder = &NodeRef{ItemID: g.ItemID, NodeID: n.ID, By: n.Claim.By}
			r.Detail += fmt.Sprintf("; claimed by %s", n.Claim.By)
		}
		return r
	}
	if r := CheckStale(g, c.Base); r != nil {
		return r
	}
	if r := sourcesDone(g, c.NodeID); r != nil {
		return r
	}
	if c.Lane != "" {
		if h, used := lanesInUse[c.Lane]; used {
			r := refuse(ReasonLaneInUse, "lane %q is in use by %s/%s", c.Lane, h.ItemID, h.NodeID)
			r.Holder = &h
			return r
		}
	}
	return nil
}

// ApplyClaim fixes the node. It assumes the claim passed CheckClaim, and does not
// change the revision.
func ApplyClaim(g Graph, c ClaimRequest) Graph {
	out := g.Clone()
	n := out.Nodes[c.NodeID]
	n.State = StateFixed
	n.Claim = &ClaimRecord{
		By: c.By, Lane: c.Lane, Premises: append([]Premise(nil), c.Premises...),
		Chosen: c.Chosen, Revision: g.Revision,
	}
	out.Nodes[c.NodeID] = n
	return out
}

// CheckEnd is refusal 8: a second ending for a node, or an ending whose cause is not
// in its kind's list. A node that never started has nothing to end.
func CheckEnd(g Graph, e EndRequest) *Refusal {
	n, ok := g.Nodes[e.NodeID]
	if !ok {
		return refuse(ReasonEnding, "node %q is not in the graph", e.NodeID)
	}
	switch n.CurrentState() {
	case StateDone:
		return refuse(ReasonEnding, "node %q already has ending %q", e.NodeID, n.Ending.Cause)
	case StateFog:
		return refuse(ReasonNotRunning, "node %q has not started", e.NodeID)
	}
	causes := EndingCauses(g, n)
	if !contains(causes, e.Ending.Cause) {
		return refuse(ReasonEnding, "cause %q is not in the list for kind %s: %s", e.Ending.Cause, n.Kind, strings.Join(causes, ", "))
	}
	if e.Ending.Cause == "objection" {
		if strings.TrimSpace(e.Ending.NextActor) == "" {
			return refuse(ReasonEnding, "objection on node %q requires next_actor", e.NodeID)
		}
		if strings.TrimSpace(e.Ending.Evidence) == "" {
			return refuse(ReasonEnding, "objection on node %q requires evidence (anchor, item id, or defect evidence)", e.NodeID)
		}
	}
	return nil
}

// ApplyEnd makes the node done. It does not change the revision.
func ApplyEnd(g Graph, e EndRequest) Graph {
	out := g.Clone()
	n := out.Nodes[e.NodeID]
	n.State = StateDone
	end := e.Ending
	n.Ending = &end
	out.Nodes[e.NodeID] = n
	return out
}

// CheckNote refuses bookkeeping against a node that is not running.
func CheckNote(g Graph, req NoteRequest) *Refusal {
	n, ok := g.Nodes[req.NodeID]
	if !ok {
		return refuse(ReasonNotRunning, "node %q is not in the graph", req.NodeID)
	}
	if n.CurrentState() != StateFixed {
		return refuse(ReasonNotRunning, "node %q is %s, not running", req.NodeID, n.CurrentState())
	}
	switch req.Note.Kind {
	case NoteSegment, NoteException, NoteProgress:
	case NoteChild:
		if req.Note.Child == "" {
			return refuse(ReasonMalformed, "a child note names the child")
		}
	default:
		return refuse(ReasonMalformed, "unknown note kind %q", req.Note.Kind)
	}
	return nil
}

// ApplyNote records the bookkeeping. It never changes the revision.
func ApplyNote(g Graph, req NoteRequest) Graph {
	out := g.Clone()
	n := out.Nodes[req.NodeID]
	n.Notes = append(n.Notes, req.Note)
	if req.Note.Kind == NoteChild {
		n.Children = append(n.Children, req.Note.Child)
	}
	out.Nodes[req.NodeID] = n
	return out
}
