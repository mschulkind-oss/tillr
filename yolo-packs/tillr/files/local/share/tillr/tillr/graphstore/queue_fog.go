package graphstore

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// CheckTransformQueue decides whether req may be applied to qg under p.
// It enforces the same Section 4.3 fog-of-war invariants as item graphs.
func CheckTransformQueue(qg QueueGraph, req TransformQueueRequest, p Policy) *Refusal {
	if req.Base != qg.Revision {
		return refuse(ReasonStale, "queue computed against revision %d, stored revision is %d", req.Base, qg.Revision)
	}
	if r := validateTransformQueue(qg, req); r != nil {
		return r
	}
	if r := checkQueuePremisesHeld(qg, req); r != nil {
		return r
	}
	if r := checkQueueFixedFields(qg, req); r != nil {
		return r
	}
	if r := checkQueueEdgeTargets(qg, req); r != nil {
		return r
	}
	after := ApplyTransformQueue(qg, req)
	if r := checkQueueCycle(after); r != nil {
		return r
	}
	return checkQueueDeclared(after, changedQueueNodes(req), p)
}

func changedQueueNodes(req TransformQueueRequest) []NodeID {
	var ids []NodeID
	for _, n := range req.Add {
		ids = append(ids, n.ID)
	}
	for _, n := range req.Replace {
		ids = append(ids, n.ID)
	}
	return ids
}

func validateQueueNodeSpec(n QueueNode) *Refusal {
	switch n.Kind {
	case KindProof:
		if n.Proof == nil {
			return refuse(ReasonMalformed, "proof node %q requires proof spec", n.ID)
		}
		if n.Revert != nil {
			return refuse(ReasonMalformed, "proof node %q cannot carry revert spec", n.ID)
		}
		switch n.Proof.Mode {
		case "full", "bisect":
		default:
			return refuse(ReasonMalformed, "proof node %q has invalid mode %q", n.ID, n.Proof.Mode)
		}
		if strings.TrimSpace(n.Proof.CommitSHA) == "" {
			return refuse(ReasonMalformed, "proof node %q requires commit_sha", n.ID)
		}
		if len(n.Proof.Checks) == 0 {
			return refuse(ReasonMalformed, "proof node %q requires at least one check", n.ID)
		}
		if n.Proof.Mode == "bisect" {
			if strings.TrimSpace(n.Proof.BisectCheck) == "" {
				return refuse(ReasonMalformed, "bisect proof node %q requires bisect_check", n.ID)
			}
			if !contains(n.Proof.Checks, n.Proof.BisectCheck) {
				return refuse(ReasonMalformed, "bisect proof node %q checks must include bisect_check %q", n.ID, n.Proof.BisectCheck)
			}
		}
	case KindLandAttempt:
		if n.Revert == nil {
			return refuse(ReasonMalformed, "queue land-attempt node %q requires revert spec", n.ID)
		}
		if n.Proof != nil {
			return refuse(ReasonMalformed, "queue land-attempt node %q cannot carry proof spec", n.ID)
		}
		if n.Revert.Target != "revert" {
			return refuse(ReasonMalformed, "queue land-attempt node %q must have target \"revert\", got %q", n.ID, n.Revert.Target)
		}
		if strings.TrimSpace(n.Revert.CheckID) == "" || strings.TrimSpace(n.Revert.AttributedLandingID) == "" {
			return refuse(ReasonMalformed, "queue land-attempt node %q requires check_id and attributed_landing_id", n.ID)
		}
	case KindQueuePlan:
		if n.Proof != nil || n.Revert != nil {
			return refuse(ReasonMalformed, "queue-plan node %q cannot carry proof or revert spec", n.ID)
		}
	}
	return nil
}

func validateTransformQueue(qg QueueGraph, req TransformQueueRequest) *Refusal {
	touched := map[NodeID]bool{}
	for _, n := range req.Add {
		switch {
		case n.ID == "":
			return refuse(ReasonMalformed, "a queue node to add has no id")
		case !KnownQueueKind(n.Kind):
			return refuse(ReasonMalformed, "queue node %q has unknown queue kind %q", n.ID, n.Kind)
		case n.CurrentState() != StateFog || n.Claim != nil || n.Ending != nil:
			return refuse(ReasonMalformed, "queue node %q is added with an execution record; a node is born in fog", n.ID)
		}
		if r := validateQueueNodeSpec(n); r != nil {
			return r
		}
		if _, ok := qg.Nodes[n.ID]; ok {
			return refuse(ReasonMalformed, "queue node %q already exists", n.ID)
		}
		if touched[n.ID] {
			return refuse(ReasonMalformed, "queue node %q is named twice", n.ID)
		}
		touched[n.ID] = true
	}
	for _, n := range req.Replace {
		if _, ok := qg.Nodes[n.ID]; !ok {
			return refuse(ReasonMalformed, "queue node %q to replace does not exist", n.ID)
		}
		if !KnownQueueKind(n.Kind) {
			return refuse(ReasonMalformed, "queue node %q has unknown queue kind %q", n.ID, n.Kind)
		}
		if n.CurrentState() != StateFog || n.Claim != nil || n.Ending != nil {
			return refuse(ReasonMalformed, "replacement of queue node %q carries an execution record", n.ID)
		}
		if r := validateQueueNodeSpec(n); r != nil {
			return r
		}
		if touched[n.ID] {
			return refuse(ReasonMalformed, "queue node %q is named twice", n.ID)
		}
		touched[n.ID] = true
	}
	for _, id := range req.Remove {
		if _, ok := qg.Nodes[id]; !ok {
			return refuse(ReasonMalformed, "queue node %q to remove does not exist", id)
		}
		if touched[id] {
			return refuse(ReasonMalformed, "queue node %q is named twice", id)
		}
		touched[id] = true
	}
	removed := map[NodeID]bool{}
	for _, id := range req.Remove {
		removed[id] = true
	}
	exists := func(id NodeID) bool {
		if removed[id] {
			return false
		}
		if _, ok := qg.Nodes[id]; ok {
			return true
		}
		for _, n := range req.Add {
			if n.ID == id {
				return true
			}
		}
		return false
	}
	for _, e := range req.AddEdges {
		if !validEdgeType(e.Type) {
			return refuse(ReasonMalformed, "queue edge %s->%s has unknown type %q", e.From, e.To, e.Type)
		}
		if !exists(e.From) || !exists(e.To) {
			return refuse(ReasonMalformed, "queue edge %s->%s names a node that does not exist", e.From, e.To)
		}
		if e.From == e.To {
			return refuse(ReasonMalformed, "queue edge %s->%s is a self edge", e.From, e.To)
		}
		if hasEdge(qg.Edges, e) {
			return refuse(ReasonMalformed, "queue edge %s %s->%s already exists", e.Type, e.From, e.To)
		}
	}
	for _, e := range req.RemoveEdges {
		if !hasEdge(qg.Edges, e) {
			return refuse(ReasonMalformed, "queue edge %s %s->%s does not exist", e.Type, e.From, e.To)
		}
	}
	return nil
}

func queuePremiseHolders(qg QueueGraph, target NodeID) []QueueNode {
	var out []QueueNode
	for _, id := range qg.NodeIDs() {
		n := qg.Nodes[id]
		if id == target || n.CurrentState() == StateFog {
			continue
		}
		match := func(node NodeID) bool { return node == target }
		held := false
		for _, p := range n.Premises {
			if match(p.Node) {
				held = true
				break
			}
		}
		if !held && n.Claim != nil {
			for _, p := range n.Claim.Premises {
				if match(p.Node) {
					held = true
					break
				}
			}
		}
		if held {
			out = append(out, n)
		}
	}
	return out
}

func queueHolderNames(ns []QueueNode) string {
	names := make([]string, len(ns))
	for i, n := range ns {
		names[i] = string(n.ID)
	}
	return strings.Join(names, ", ")
}

func queueDefinitionDiff(old, new QueueNode) []string {
	var diff []string
	chk := func(name string, a, b any) {
		if !reflect.DeepEqual(a, b) {
			diff = append(diff, name)
		}
	}
	normStr := func(xs []string) []string {
		if len(xs) == 0 {
			return nil
		}
		return xs
	}
	normPrem := func(xs []Premise) []Premise {
		if len(xs) == 0 {
			return nil
		}
		return xs
	}
	chk("kind", old.Kind, new.Kind)
	chk("seat", old.Seat, new.Seat)
	chk("command", old.Command, new.Command)
	chk("rule", old.Rule, new.Rule)
	chk("facts", normStr(old.Facts), normStr(new.Facts))
	chk("premises", normPrem(old.Premises), normPrem(new.Premises))
	chk("proof", old.Proof, new.Proof)
	chk("revert", old.Revert, new.Revert)
	return diff
}

func checkQueuePremisesHeld(qg QueueGraph, req TransformQueueRequest) *Refusal {
	for _, id := range req.Remove {
		if hs := queuePremiseHolders(qg, id); len(hs) > 0 {
			return refuse(ReasonPremiseHeld, "queue node %q is a premise of %s", id, queueHolderNames(hs))
		}
	}
	for _, rep := range req.Replace {
		old := qg.Nodes[rep.ID]
		hs := queuePremiseHolders(qg, rep.ID)
		if len(hs) == 0 {
			continue
		}
		if old.CurrentState() != StateFog && len(queueDefinitionDiff(old, rep)) > 0 {
			return refuse(ReasonPremiseHeld, "queue node %q is a premise of %s and cannot change", rep.ID, queueHolderNames(hs))
		}
	}
	return nil
}

func checkQueueFixedFields(qg QueueGraph, req TransformQueueRequest) *Refusal {
	for _, rep := range req.Replace {
		old := qg.Nodes[rep.ID]
		if old.CurrentState() == StateFog {
			continue
		}
		if d := queueDefinitionDiff(old, rep); len(d) > 0 {
			return refuse(ReasonFixedField, "queue node %q is %s; fixed fields %s cannot change", rep.ID, old.CurrentState(), strings.Join(d, ", "))
		}
	}
	for _, id := range req.Remove {
		if st := qg.Nodes[id].CurrentState(); st != StateFog {
			return refuse(ReasonFixedField, "queue node %q is %s and cannot be removed", id, st)
		}
	}
	return nil
}

func checkQueueEdgeTargets(qg QueueGraph, req TransformQueueRequest) *Refusal {
	for _, e := range req.AddEdges {
		if n, ok := qg.Nodes[e.To]; ok && n.CurrentState() != StateFog {
			return refuse(ReasonEdgeTargetFixed, "queue edge %s->%s targets %q, which is %s", e.From, e.To, e.To, n.CurrentState())
		}
	}
	for _, e := range req.RemoveEdges {
		if n, ok := qg.Nodes[e.To]; ok && n.CurrentState() != StateFog {
			return refuse(ReasonEdgeTargetFixed, "queue edge %s->%s targets %q, which is %s", e.From, e.To, e.To, n.CurrentState())
		}
	}
	return nil
}

func checkQueueCycle(qg QueueGraph) *Refusal {
	next := map[NodeID][]NodeID{}
	for _, e := range qg.Edges {
		next[e.From] = append(next[e.From], e.To)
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
	for _, id := range qg.NodeIDs() {
		if color[id] == white {
			if c := visit(id); c != "" {
				return refuse(ReasonCycle, "the queue change closes a cycle through %q", c)
			}
		}
	}
	return nil
}

func checkQueueDeclared(after QueueGraph, changed []NodeID, p Policy) *Refusal {
	for _, id := range changed {
		n := after.Nodes[id]
		if n.Kind == KindQueuePlan && !p.Seats[n.Seat] {
			return refuse(ReasonUndeclared, "queue node %q names seat %q, which the backend policy does not declare", id, n.Seat)
		}
		if n.Command != "" && !p.Tracked[n.Command] {
			return refuse(ReasonUndeclared, "queue node %q names %q, which is not a tracked template or command", id, n.Command)
		}
	}
	return nil
}

// ApplyTransformQueue returns the queue graph with req applied at the same revision.
func ApplyTransformQueue(qg QueueGraph, req TransformQueueRequest) QueueGraph {
	out := qg.Clone()
	premise := func(n QueueNode) QueueNode {
		if n.Rule == "" {
			n.Rule = req.Rule
		}
		if len(n.Facts) == 0 {
			n.Facts = append([]string(nil), req.Facts...)
		}
		return n
	}
	for _, n := range req.Add {
		out.Nodes[n.ID] = premise(n.Clone())
	}
	for _, rep := range req.Replace {
		old := out.Nodes[rep.ID]
		if old.CurrentState() != StateFog {
			continue
		}
		out.Nodes[rep.ID] = premise(rep.Clone())
	}
	removed := map[NodeID]bool{}
	for _, id := range req.Remove {
		delete(out.Nodes, id)
		removed[id] = true
	}
	edges := out.Edges[:0:0]
	for _, e := range out.Edges {
		if removed[e.From] || removed[e.To] || hasEdge(req.RemoveEdges, e) {
			continue
		}
		edges = append(edges, e)
	}
	edges = append(edges, req.AddEdges...)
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

func queueSourcesDone(qg QueueGraph, id NodeID) *Refusal {
	for _, e := range qg.Edges {
		if e.To != id {
			continue
		}
		src, ok := qg.Nodes[e.From]
		if !ok {
			return refuse(ReasonClaim, "queue source %q of %q does not exist", e.From, id)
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
	return nil
}

// CheckClaimQueueNode is refusal 7 for queue-graph nodes.
func CheckClaimQueueNode(qg QueueGraph, req ClaimQueueNodeRequest, lanesInUse map[string]NodeRef) *Refusal {
	n, ok := qg.Nodes[req.NodeID]
	if !ok {
		return refuse(ReasonClaim, "queue node %q is not in the queue graph", req.NodeID)
	}
	if req.By == "" {
		return refuse(ReasonMalformed, "a claim names who runs the queue node")
	}
	if st := n.CurrentState(); st != StateFog {
		r := refuse(ReasonClaim, "queue node %q is %s, not in fog", req.NodeID, st)
		if n.Claim != nil {
			r.Holder = &NodeRef{NodeID: n.ID, By: n.Claim.By}
			r.Detail += fmt.Sprintf("; claimed by %s", n.Claim.By)
		}
		return r
	}
	if req.Base != qg.Revision {
		return refuse(ReasonStale, "queue computed against revision %d, stored revision is %d", req.Base, qg.Revision)
	}
	if r := queueSourcesDone(qg, req.NodeID); r != nil {
		return r
	}
	if req.Lane != "" {
		if h, used := lanesInUse[req.Lane]; used {
			r := refuse(ReasonLaneInUse, "lane %q is in use by %s/%s", req.Lane, h.ItemID, h.NodeID)
			r.Holder = &h
			return r
		}
	}
	return nil
}

// ApplyClaimQueueNode fixes the queue node.
func ApplyClaimQueueNode(qg QueueGraph, req ClaimQueueNodeRequest) QueueGraph {
	out := qg.Clone()
	n := out.Nodes[req.NodeID]
	n.State = StateFixed
	n.Claim = &ClaimRecord{
		By: req.By, Lane: req.Lane, Premises: append([]Premise(nil), req.Premises...),
		Chosen: req.Chosen, Revision: qg.Revision,
	}
	out.Nodes[req.NodeID] = n
	return out
}

// CheckEndQueueNode is refusal 8 for queue-graph nodes.
func CheckEndQueueNode(qg QueueGraph, req EndQueueNodeRequest) *Refusal {
	n, ok := qg.Nodes[req.NodeID]
	if !ok {
		return refuse(ReasonEnding, "queue node %q is not in the queue graph", req.NodeID)
	}
	switch n.CurrentState() {
	case StateDone:
		return refuse(ReasonEnding, "queue node %q already has ending %q", req.NodeID, n.Ending.Cause)
	case StateFog:
		return refuse(ReasonNotRunning, "queue node %q has not started", req.NodeID)
	}
	causes := QueueEndingCauses(n.Kind)
	if !contains(causes, req.Ending.Cause) {
		return refuse(ReasonEnding, "cause %q is not in the list for queue kind %s: %s", req.Ending.Cause, n.Kind, strings.Join(causes, ", "))
	}
	if n.Kind == KindProof {
		if req.Ending.Proof == nil {
			return refuse(ReasonEnding, "proof node %q ending %q requires structured proof output", req.NodeID, req.Ending.Cause)
		}
		if strings.TrimSpace(req.Ending.Proof.CommitSHA) == "" {
			return refuse(ReasonEnding, "proof node %q ending requires commit_sha", req.NodeID)
		}
		if req.Ending.Cause == "green" && len(req.Ending.Proof.FailingChecks) > 0 {
			return refuse(ReasonEnding, "proof node %q cannot end green with failing checks", req.NodeID)
		}
		if req.Ending.Cause == "red" && len(req.Ending.Proof.FailingChecks) == 0 {
			return refuse(ReasonEnding, "proof node %q ending red requires at least one failing check", req.NodeID)
		}
	}
	if n.Kind == KindQueuePlan && req.Ending.Cause == "objection" {
		if strings.TrimSpace(req.Ending.NextActor) == "" {
			return refuse(ReasonEnding, "objection on queue node %q requires next_actor", req.NodeID)
		}
		if strings.TrimSpace(req.Ending.Evidence) == "" {
			return refuse(ReasonEnding, "objection on queue node %q requires evidence", req.NodeID)
		}
	}
	return nil
}

// ApplyEndQueueNode makes the queue node done.
func ApplyEndQueueNode(qg QueueGraph, req EndQueueNodeRequest) QueueGraph {
	out := qg.Clone()
	n := out.Nodes[req.NodeID]
	n.State = StateDone
	end := req.Ending
	n.Ending = &end
	out.Nodes[req.NodeID] = n
	return out
}

// CheckNoteQueueNode refuses bookkeeping against a queue node that is not running.
func CheckNoteQueueNode(qg QueueGraph, req NoteQueueNodeRequest) *Refusal {
	n, ok := qg.Nodes[req.NodeID]
	if !ok {
		return refuse(ReasonNotRunning, "queue node %q is not in the queue graph", req.NodeID)
	}
	if n.CurrentState() != StateFixed {
		return refuse(ReasonNotRunning, "queue node %q is %s, not running", req.NodeID, n.CurrentState())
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

// ApplyNoteQueueNode records bookkeeping against a running queue node.
func ApplyNoteQueueNode(qg QueueGraph, req NoteQueueNodeRequest) QueueGraph {
	out := qg.Clone()
	n := out.Nodes[req.NodeID]
	n.Notes = append(n.Notes, req.Note)
	out.Nodes[req.NodeID] = n
	return out
}

// QueueLanesInUse adds lanes held by running queue nodes into lanes.
func QueueLanesInUse(qg QueueGraph, lanes map[string]NodeRef) map[string]NodeRef {
	if lanes == nil {
		lanes = map[string]NodeRef{}
	}
	for id, n := range qg.Nodes {
		if n.CurrentState() == StateFixed && n.Claim != nil && n.Claim.Lane != "" {
			lanes[n.Claim.Lane] = NodeRef{NodeID: id, By: n.Claim.By}
		}
	}
	return lanes
}
