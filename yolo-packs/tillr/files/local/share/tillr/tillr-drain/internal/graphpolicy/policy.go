package graphpolicy

import (
	"fmt"
	"sort"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// Facts is the closed set of facts a rule may read (Section 5.2). A field not here is
// not a fact: the clock, content hashes, the trunk tip as a trigger, run counts and the
// policy file's contents have no field, so no rule can consume them.
type Facts struct {
	// BackendReopens maps a closed backend to its stated reopening ("" when unstated).
	// A backend absent from the map is open.
	BackendReopens map[string]string
	// NextBackend maps a seat to the next open backend for it; absent means none is open.
	NextBackend map[string]string
	// SessionUnavailable maps a node to the reason its session cannot be resumed.
	SessionUnavailable map[graphstore.NodeID]string
	// ItemsLanded lists items whose deliverable is on the trunk.
	ItemsLanded []string
	// QuestionsAnswered lists answered question ids.
	QuestionsAnswered []string
	// RedChecks maps a red trunk check to the mover that will clear it (revert or mechanic).
	RedChecks map[string]string
	// QueueEdges lists the items this item's fog waits on.
	QueueEdges []string
	// IntakeFinding is the block's prose finding, "" when there is none.
	IntakeFinding string
	// NoDocumentDeclares reports that no document in the repository declares the item (row 3).
	NoDocumentDeclares bool
	// JudgeRequested reports that the item asks for a read-only judge before the gate (row 4).
	JudgeRequested bool
	// OwnerRelease names the red check the owner released this item to land despite.
	OwnerRelease string
	// TrunkMoved reports that the trunk moved since the item branch last took it in. It
	// is read when a node is about to claim, never as a trigger (R8, R2): a stored
	// graph with no ready node produces nothing from it.
	TrunkMoved bool
	// ChangedDocumentPaths maps a design answer node to the document_paths it changed
	// when it ended `answered` (row 27).
	ChangedDocumentPaths map[graphstore.NodeID][]string
	// RevertedLandings maps a landed land-attempt node to the revert check detail (row 22).
	RevertedLandings map[graphstore.NodeID]string
	// ConflictWriters maps a take-in or land attempt that ended `conflict` to the done
	// nodes that changed a conflicting path (row 11). The caller that records the conflict
	// computes it; the policy reads only this list.
	ConflictWriters map[graphstore.NodeID][]graphstore.NodeID
}

// FactKinds is the closed list of fact kinds, as recorded on the nodes a rule adds.
var FactKinds = []string{
	"backend", "session", "question", "item-landed", "trunk-check",
	"queue-edge", "intake-finding", "judge-requested", "owner-release", "trunk-moved", "document-paths",
	"conflict-writers",
}

// ForbiddenFacts are inputs no rule may name (Section 5.2).
var ForbiddenFacts = []string{"clock", "content-hash", "trunk-tip", "run-count", "policy-file"}

// CheckFactNames refuses a fact name outside the permitted list.
func CheckFactNames(names []string) error {
	ok := map[string]bool{}
	for _, k := range FactKinds {
		ok[k] = true
	}
	for _, n := range names {
		if !ok[n] {
			return fmt.Errorf("graphpolicy: %q is not a permitted fact", n)
		}
	}
	return nil
}

// Wait reasons: the closed list of Section 5.4.
const (
	WaitBackend = "backend"
	WaitItem    = "item"
	WaitCheck   = "red-check"
	WaitOwner   = "owner"
	WaitIntake  = "intake"
	WaitTooling = "tooling"
)

// Wait is what a hold becomes: derived each time, never stored. Every wait names the
// mover that ends it.
type Wait struct {
	Reason string
	Mover  string
	Node   graphstore.NodeID
	Detail string
}

// Transformation is what the loop hands the store's writer: nodes and edges to add in
// fog, with the rule and facts that are their premises.
type Transformation struct {
	Rule        string
	Facts       []string
	Add         []graphstore.Node
	AddEdges    []graphstore.Edge
	Remove      []graphstore.NodeID
	RemoveEdges []graphstore.Edge
}

// Empty reports that nothing is to be applied.
func (t Transformation) Empty() bool {
	return len(t.Add) == 0 && len(t.AddEdges) == 0 && len(t.Remove) == 0 && len(t.RemoveEdges) == 0
}

// Evaluate is the policy function. It is pure, total and idempotent: it reads only g
// and f, never changes them, answers every done node's ending with a node, a wait or
// finality, and returns an empty transformation once its result has been applied,
// because each node it adds records the ending it answers as a premise.
func Evaluate(g graphstore.Graph, f Facts) (Transformation, []Wait) {
	var t Transformation
	var waits []Wait
	rules := map[string]bool{}
	facts := map[string]bool{}
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.CurrentState() != graphstore.StateDone || n.Ending == nil || answered(g, id) {
			continue
		}
		add, edges, w, rule, fact := route(g, n, f)
		if rule != "" {
			rules[rule] = true
		}
		if fact != "" {
			facts[fact] = true
		}
		t.Add = append(t.Add, add...)
		t.AddEdges = append(t.AddEdges, edges...)
		waits = append(waits, w...)
		if n.Ending.Cause == "submitted" && isWriterKind(kindOf(g, n)) && !repairsCut(g, n) {
			if rem := cancelFogCuts(g); len(rem) > 0 {
				rules["row-26"] = true
				t.Remove = append(t.Remove, rem...)
			}
		}
	}
	if len(f.ChangedDocumentPaths) > 0 {
		add, edges := scheduleDesignCuts(g, t, f.ChangedDocumentPaths)
		if len(add) > 0 {
			rules["row-27"], facts["document-paths"] = true, true
			t.Add = append(t.Add, add...)
			t.AddEdges = append(t.AddEdges, edges...)
		}
	}
	// Rows 18 and 17 read the fog resumes as the rules above leave them, so a resume added
	// in this call is covered. A resume waiting under row 17 gets no take-in.
	waiting, backendWaits := resumeRows(g, f, &t, rules, facts)
	waits = append(waits, backendWaits...)
	serializeFogCuts(g, &t)
	if f.TrunkMoved {
		// Take-ins are scheduled on the graph as it will be once this transformation
		// is applied, so a node the rules just added is covered in the same call and
		// the next evaluation of the applied graph adds nothing.
		after := graphstore.ApplyTransform(g, graphstore.TransformRequest{Add: t.Add, AddEdges: t.AddEdges, Remove: t.Remove, RemoveEdges: t.RemoveEdges})
		add, edges := scheduleTakeIns(after, waiting)
		if len(add) > 0 {
			rules["R8"], facts["trunk-moved"] = true, true
			t.Add = append(t.Add, add...)
			t.AddEdges = append(t.AddEdges, edges...)
		}
	}
	// A question the rules just added is ready in the graph as it will be, so the item
	// enters "Needs you" in the same call.
	waits = append(waits, ownerQuestionWaits(graphstore.ApplyTransform(g, graphstore.TransformRequest{Add: t.Add, AddEdges: t.AddEdges, Remove: t.Remove, RemoveEdges: t.RemoveEdges}))...)
	t.Rule = joinKeys(rules)
	t.Facts = keys(facts)
	return t, waits
}

// RewriteNodeID is the node row 2 adds ahead of an item's template.
const RewriteNodeID graphstore.NodeID = "rewrite"

// RewriteSeat is the cheap seat the prose rewrite runs on.
const RewriteSeat = "rewrite"

// TriageNodeID is the node row 3 adds ahead of an item's template when no document declares it.
const TriageNodeID graphstore.NodeID = "triage"

// TriageSeat is the design seat the item triage runs on.
const TriageSeat = "design"

// JudgeSeat is the seat the read-only judge runs on.
const JudgeSeat = "review"

// Template is the item's own nodes and the edges among them, before any policy rule.
type Template struct {
	Nodes []graphstore.Node
	Edges []graphstore.Edge
}

// Seed implements policy rule rows 1, 2, and 3 (Section 5.3): when the graph has no
// nodes, it adds a triage node ahead of the template if no document declares the item
// (row 3), a rewrite node ahead of the template if intake reports a prose finding
// (row 2), or the template as it stands (row 1). A graph that already holds nodes gets
// nothing, which makes the call idempotent and keeps a finding that arrives later from
// reordering a started item.
func Seed(g graphstore.Graph, f Facts, t Template) Transformation {
	if len(g.Nodes) > 0 || len(t.Nodes) == 0 {
		return Transformation{}
	}
	out := Transformation{Rule: "row-1", Add: append([]graphstore.Node(nil), t.Nodes...), AddEdges: append([]graphstore.Edge(nil), t.Edges...)}
	if f.NoDocumentDeclares {
		out.Rule = "row-3"
		out.Facts = []string{"intake-finding"}
		triage := graphstore.Node{
			ID: TriageNodeID, Kind: graphstore.KindTriage, Seat: TriageSeat, Write: true,
			Rule: "row-3",
		}
		return prependSeedNode(out, triage, t)
	}
	if f.IntakeFinding == "" {
		return out
	}
	out.Rule = "row-2"
	out.Facts = []string{"intake-finding"}
	rewrite := graphstore.Node{
		ID: RewriteNodeID, Kind: graphstore.KindRewrite, Seat: RewriteSeat, Write: true,
		Brief: f.IntakeFinding, Rule: "row-2",
	}
	return prependSeedNode(out, rewrite, t)
}

func prependSeedNode(out Transformation, head graphstore.Node, t Template) Transformation {
	hasPred := map[graphstore.NodeID]bool{}
	for _, e := range t.Edges {
		if e.Type == graphstore.EdgeAfter {
			hasPred[e.To] = true
		}
	}
	out.Add = append([]graphstore.Node{head}, out.Add...)
	for _, n := range t.Nodes {
		if !hasPred[n.ID] {
			out.AddEdges = append(out.AddEdges, graphstore.Edge{Type: graphstore.EdgeAfter, From: head.ID, To: n.ID})
		}
	}
	return out
}

// needsTakeIn are the kinds that start on the latest trunk (Section 3.7, R8). A cut is
// made on the tip and takes nothing in.
func needsTakeIn(k graphstore.Kind) bool {
	switch k {
	case graphstore.KindWork, graphstore.KindRewrite, graphstore.KindTriage, graphstore.KindResume,
		graphstore.KindDesignAnswer, graphstore.KindJudge, graphstore.KindGateRun:
		return true
	}
	return false
}

// scheduleTakeIns adds a take-in node in fog before each fog node that is ready to
// claim (it has predecessors and all of them are done) when none of its predecessors is
// already a take-in. A node with no predecessor starts the item on the last proved
// commit and takes nothing in. Once added, the take-in is the node's unfinished
// predecessor, so the node is not ready and the next evaluation adds nothing; once the
// take-in is done it is a take-in predecessor and the node is left alone.
func scheduleTakeIns(g graphstore.Graph, skip map[graphstore.NodeID]bool) ([]graphstore.Node, []graphstore.Edge) {
	var add []graphstore.Node
	var edges []graphstore.Edge
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.CurrentState() != graphstore.StateFog || skip[id] || !needsTakeIn(kindOf(g, n)) {
			continue
		}
		var preds []graphstore.NodeID
		ready, taken := true, false
		for _, e := range g.Edges {
			if e.To != id || e.Type != graphstore.EdgeAfter {
				continue
			}
			p := g.Nodes[e.From]
			if p.Kind == graphstore.KindTakeIn || (n.Kind == graphstore.KindGateRun && p.Kind == graphstore.KindCut) {
				taken = true // a cut is made on the tip, so its gate run takes nothing in
			}
			if p.CurrentState() != graphstore.StateDone {
				ready = false
			}
			preds = append(preds, e.From)
		}
		if !ready || taken || len(preds) == 0 {
			continue
		}
		tid := graphstore.NodeID("take-in-before-" + string(id))
		node := graphstore.Node{ID: tid, Kind: graphstore.KindTakeIn, Command: "take-in", Rule: "R8"}
		for _, p := range preds {
			node.Premises = append(node.Premises, graphstore.Premise{Node: p})
			edges = append(edges, graphstore.Edge{Type: graphstore.EdgeAfter, From: p, To: tid})
		}
		add = append(add, node)
		edges = append(edges, graphstore.Edge{Type: graphstore.EdgeAfter, From: tid, To: id})
	}
	return add, edges
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func joinKeys(m map[string]bool) string {
	s := ""
	for i, k := range keys(m) {
		if i > 0 {
			s += ","
		}
		s += k
	}
	return s
}

// answered: a node answers an ending when it records that node as a premise, or a
// successor is wired after it (the template already says what comes next).
func answered(g graphstore.Graph, id graphstore.NodeID) bool {
	// A take-in that ended conflict is answered only by the resume row 11 adds: the node
	// wired after it was waiting for the take-in, which says nothing about the conflict.
	conflicted := g.Nodes[id].Kind == graphstore.KindTakeIn && g.Nodes[id].Ending != nil && g.Nodes[id].Ending.Cause == "conflict"
	isCut := g.Nodes[id].Kind == graphstore.KindCut || g.Nodes[id].Kind == graphstore.KindGateRun || g.Nodes[id].Kind == graphstore.KindLandAttempt
	for _, e := range g.Edges {
		if conflicted && e.Type == graphstore.EdgeAfter {
			continue
		}
		if isCut && e.Type == graphstore.EdgeAfter {
			if target, ok := g.Nodes[e.To]; ok && target.Kind == graphstore.KindCut && !hasPremise(target, id) {
				continue // serialization edge to a later cut does not answer this node
			}
		}
		if e.From == id && (e.Type == graphstore.EdgeAfter || e.Type == graphstore.EdgeResumes || e.Type == graphstore.EdgeForks) {
			return true
		}
	}
	for _, other := range g.Nodes {
		for _, p := range other.Premises {
			if p.Node == id && p.Output == "" {
				return true
			}
		}
	}
	return false
}

func hasPremise(n graphstore.Node, id graphstore.NodeID) bool {
	for _, p := range n.Premises {
		if p.Node == id {
			return true
		}
	}
	return false
}

func isWriterKind(k graphstore.Kind) bool {
	switch k {
	case graphstore.KindWork, graphstore.KindRewrite, graphstore.KindTriage, graphstore.KindResume:
		return true
	}
	return false
}

func isAgent(k graphstore.Kind) bool {
	switch k {
	case graphstore.KindWork, graphstore.KindRewrite, graphstore.KindTriage, graphstore.KindResume,
		graphstore.KindDesignAnswer, graphstore.KindJudge, graphstore.KindFork, graphstore.KindBackendMove:
		return true
	}
	return false
}

// producer is the node whose session last wrote: the node itself for a writer, else the
// node it continues. For a cut chain, a design answer is also a producer (the session
// that wrote the documents).
func producer(g graphstore.Graph, n graphstore.Node) graphstore.Node {
	_, isCut := cutOf(g, n)
	allowDesign := n.Kind == graphstore.KindCut || isCut
	seen := map[graphstore.NodeID]bool{}
	for !writesFor(g, n, allowDesign) {
		var next graphstore.Node
		found := false
		for _, e := range g.Edges {
			if e.To == n.ID && (e.Type == graphstore.EdgeResumes || e.Type == graphstore.EdgeAfter) && !seen[e.From] {
				next, found = g.Nodes[e.From], true
				break
			}
		}
		seen[n.ID] = true
		if !found {
			return n
		}
		n = next
	}
	return n
}

// writesFor is a node whose session can be the producer: a writer (read as the kind it
// continues) with a seat, or, for a cut chain, a design answer.
func writesFor(g graphstore.Graph, n graphstore.Node, allowDesign bool) bool {
	k := kindOf(g, n)
	return (isWriterKind(k) || (allowDesign && k == graphstore.KindDesignAnswer)) && n.Seat != ""
}

func premiseOf(id graphstore.NodeID) []graphstore.Premise {
	return []graphstore.Premise{{Node: id}}
}

// revertedCheckBrief returns the row-22 revert or mechanic-remedy detail when n is (or
// continues) a row-22 resume or mechanic-remedy work node without an intervening landed
// land-attempt, so the next gate run includes K.
func revertedCheckBrief(g graphstore.Graph, n graphstore.Node) string {
	seen := map[graphstore.NodeID]bool{n.ID: true}
	queue := []graphstore.NodeID{n.ID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		cur, ok := g.Nodes[id]
		if !ok {
			continue
		}
		if kindOf(g, cur) == graphstore.KindResume && ruleOf(g, cur) == "row-22" && cur.Brief != "" {
			return cur.Brief
		}
		if kindOf(g, cur) == graphstore.KindWork && ruleOf(g, cur) == "mechanic-remedy" && cur.Brief != "" {
			return cur.Brief
		}
		if cur.Kind == graphstore.KindLandAttempt && cur.Ending != nil && cur.Ending.Cause == "landed" && cur.Brief != EarlyLanding {
			continue
		}
		for _, e := range g.Edges {
			if e.To == cur.ID && (e.Type == graphstore.EdgeAfter || e.Type == graphstore.EdgeResumes) && !seen[e.From] {
				seen[e.From] = true
				queue = append(queue, e.From)
			}
		}
	}
	return ""
}

func resume(g graphstore.Graph, n graphstore.Node, rule, brief string) ([]graphstore.Node, []graphstore.Edge) {
	return resumeFrom(n, producer(g, n), rule, brief)
}

// resumeFrom adds the resume of session p (the node that last wrote) after n.
func resumeFrom(n, p graphstore.Node, rule, brief string) ([]graphstore.Node, []graphstore.Edge) {
	id := graphstore.NodeID("resume-of-" + string(n.ID))
	node := graphstore.Node{
		ID: id, Kind: graphstore.KindResume, Seat: p.Seat, Write: p.Write,
		Brief: brief, Rule: rule, Premises: premiseOf(n.ID),
	}
	return []graphstore.Node{node}, []graphstore.Edge{
		{Type: graphstore.EdgeAfter, From: n.ID, To: id},
		{Type: graphstore.EdgeResumes, From: p.ID, To: id},
	}
}

// judgeOrGate is what row 4 adds after a session's ending that leaves its work ready for
// review: a read-only judge when the item asks for one, otherwise a gate run. It returns
// the fact that decided the choice, "" for the gate run.
func judgeOrGate(g graphstore.Graph, n graphstore.Node, f Facts) ([]graphstore.Node, []graphstore.Edge, string) {
	if f.JudgeRequested {
		id := graphstore.NodeID("judge-after-" + string(n.ID))
		node := graphstore.Node{
			ID: id, Kind: graphstore.KindJudge, Seat: JudgeSeat, Write: false,
			Rule: "row-4", Premises: premiseOf(n.ID),
		}
		return []graphstore.Node{node}, []graphstore.Edge{{Type: graphstore.EdgeAfter, From: n.ID, To: id}}, "judge-requested"
	}
	add, edges := command(n, "gate-after-", graphstore.KindGateRun, "gate", "row-4")
	if brief := revertedCheckBrief(g, n); brief != "" {
		add[0].Brief = brief
	}
	return add, edges, ""
}

// continuesRow11 reports that n is a row-11 resume or continues one: a resume wired after
// or resuming another resume, back to a row-11 resume.
func continuesRow11(g graphstore.Graph, n graphstore.Node) bool {
	seen := map[graphstore.NodeID]bool{n.ID: true}
	cur := n
	for {
		if kindOf(g, cur) == graphstore.KindResume && ruleOf(g, cur) == "row-11" {
			return true
		}
		prev, ok := priorResume(g, cur, seen)
		if !ok {
			return false
		}
		cur = prev
	}
}

// priorResume is the resume node that n is wired after or that resumes, if any.
func priorResume(g graphstore.Graph, n graphstore.Node, seen map[graphstore.NodeID]bool) (graphstore.Node, bool) {
	for _, e := range g.Edges {
		if e.To != n.ID || (e.Type != graphstore.EdgeAfter && e.Type != graphstore.EdgeResumes) || seen[e.From] {
			continue
		}
		if p, ok := g.Nodes[e.From]; ok && kindOf(g, p) == graphstore.KindResume {
			seen[p.ID] = true
			return p, true
		}
	}
	return graphstore.Node{}, false
}

// conflictWriterKind is a node that can write the conflicting paths (Section 5.3, row 11).
func conflictWriterKind(k graphstore.Kind) bool {
	switch k {
	case graphstore.KindWork, graphstore.KindRewrite, graphstore.KindTriage, graphstore.KindResume,
		graphstore.KindBackendMove, graphstore.KindDesignAnswer:
		return true
	}
	return false
}

// conflictResume adds row 11's resume of a take-in or land attempt that ended `conflict`.
// The session is the listed writer with the highest claim revision (ties broken by the
// lower node id); a listed node that is missing, not done, unclaimed, not a writer or
// not Write is ignored. With no usable writer, it is the nearest earlier writer and the
// brief says the writer was not recorded. A cut's conflict keeps the producer walk.
// The fact is "conflict-writers" when the list decided the session.
func conflictResume(g graphstore.Graph, n graphstore.Node, f Facts) ([]graphstore.Node, []graphstore.Edge, string) {
	if _, inCut := cutOf(g, n); !inCut {
		if w, ok := usableConflictWriter(g, f.ConflictWriters[n.ID]); ok {
			add, edges := resumeFrom(n, w, "row-11", n.Ending.Evidence)
			return add, edges, "conflict-writers"
		}
	}
	brief := n.Ending.Evidence
	if _, inCut := cutOf(g, n); !inCut {
		brief += "\nthe writer of these paths was not recorded"
	}
	add, edges := resume(g, n, "row-11", brief)
	return add, edges, ""
}

func usableConflictWriter(g graphstore.Graph, listed []graphstore.NodeID) (graphstore.Node, bool) {
	var best graphstore.Node
	found := false
	for _, id := range listed {
		w, ok := g.Nodes[id]
		if !ok || w.CurrentState() != graphstore.StateDone || w.Claim == nil || !w.Write || w.Seat == "" || !conflictWriterKind(w.Kind) {
			continue
		}
		if !found || w.Claim.Revision > best.Claim.Revision || (w.Claim.Revision == best.Claim.Revision && w.ID < best.ID) {
			best, found = w, true
		}
	}
	return best, found
}

func command(n graphstore.Node, prefix string, kind graphstore.Kind, cmd, rule string) ([]graphstore.Node, []graphstore.Edge) {
	id := graphstore.NodeID(prefix + string(n.ID))
	node := graphstore.Node{ID: id, Kind: kind, Command: cmd, Rule: rule, Premises: premiseOf(n.ID)}
	return []graphstore.Node{node}, []graphstore.Edge{{Type: graphstore.EdgeAfter, From: n.ID, To: id}}
}

func noRule(n graphstore.Node) []Wait {
	return []Wait{{
		Reason: WaitTooling, Mover: "the table's owner: a defect in the rule table",
		Node: n.ID, Detail: fmt.Sprintf("no rule for %s ending %q", n.Kind, n.Ending.Cause),
	}}
}

// route is the rule table: the drain's current routing (Section 5.3 rows 4 to 11, 12 to
// 16 where they need no node kind this slice lacks). Each case adds nodes or waits.
func route(g graphstore.Graph, n graphstore.Node, f Facts) (add []graphstore.Node, edges []graphstore.Edge, waits []Wait, rule, fact string) {
	cause := n.Ending.Cause
	k := kindOf(g, n)
	if repeatCause(n, k) && identicalRepeat(g, n) { // row 19: a diagnosis, in place of the resume
		add, edges = diagnosis(g, n)
		return add, edges, nil, "row-19", ""
	}
	switch {
	case cause == "answered" && isDiagnosis(g, n): // row 19: the diagnosis answered
		if identicalRepeat(g, n) {
			// An instruction equal to an earlier one is missing-output: the diagnosing
			// session is told which one it repeats.
			add, edges = resumeFrom(n, n, "row-19", repeatedInstructionBrief)
			return add, edges, nil, "row-19", ""
		}
		add, edges = resumeFrom(n, diagnosedProducer(g, n), "row-19", n.Ending.Evidence)
		return add, edges, nil, "row-19", ""
	case cause == "refused-by-check": // row 5
		add, edges = resume(g, n, "row-5", n.Ending.Evidence)
		return add, edges, nil, "row-5", ""
	case cause == "missing-output" && isAgent(k): // row 6
		add, edges = resume(g, n, "row-6", "missing output: "+n.Ending.Evidence)
		return add, edges, nil, "row-6", ""
	case (cause == "submitted" && isWriterKind(k) && repairsCut(g, n)) || (cause == "answered" && k == graphstore.KindResume && repairsCut(g, n)): // row 24: a repaired cut is cut again
		add, edges = command(n, "cut-after-", graphstore.KindCut, "cut", "row-24")
		return add, edges, nil, "row-24", ""
	case cause == "submitted" && isWriterKind(k): // row 4
		add, edges, fact := judgeOrGate(g, n, f)
		return add, edges, nil, "row-4", fact
	case cause == "answered" && k == graphstore.KindResume && continuesRow11(g, n): // row 4 for a row-11 resume
		add, edges, fact := judgeOrGate(g, n, f)
		return add, edges, nil, "row-4", fact
	case k == graphstore.KindJudge && cause == "fail": // row 7
		add, edges = resume(g, n, "row-7", n.Ending.Evidence)
		return add, edges, nil, "row-7", ""
	case k == graphstore.KindJudge && cause == "pass": // row 7
		add, edges = command(n, "gate-after-", graphstore.KindGateRun, "gate", "row-7")
		if brief := revertedCheckBrief(g, n); brief != "" {
			add[0].Brief = brief
		}
		return add, edges, nil, "row-7", ""
	case k == graphstore.KindGateRun && cause == "pass": // row 8
		if mover, red := redCheck(f); red {
			return nil, nil, []Wait{{Reason: WaitCheck, Mover: mover, Node: n.ID, Detail: "trunk check red"}}, "row-8", "trunk-check"
		}
		add, edges = command(n, "land-after-", graphstore.KindLandAttempt, "land", "row-8")
		if _, early := cutOf(g, n); early {
			add[0].Brief = EarlyLanding
		}
		return add, edges, nil, "row-8", "trunk-check"
	case k == graphstore.KindGateRun && cause == "refused": // row 9
		add, edges = resume(g, n, "row-9", n.Ending.Evidence)
		return add, edges, nil, "row-9", ""
	case k == graphstore.KindLandAttempt && cause == "landed": // rows 10, 22, and 25
		if detail, reverted := f.RevertedLandings[n.ID]; reverted {
			add, edges = resume(g, n, "row-22", detail)
			return add, edges, nil, "row-22", "trunk-check"
		}
		if _, early := cutOf(g, n); early {
			if add, edges, ok := ownerQuestion(g, n, "row-25"); ok {
				return add, edges, nil, "row-25", ""
			}
		}
		return nil, nil, nil, "", ""
	case k == graphstore.KindCut && cause == "cut": // row 23: gate the cut, no take-in, no judge
		add, edges = command(n, "gate-after-", graphstore.KindGateRun, "gate", "row-23")
		return add, edges, nil, "row-23", ""
	case k == graphstore.KindCut && cause == "empty": // row 25: nothing to land
		if add, edges, ok := ownerQuestion(g, n, "row-25"); ok {
			return add, edges, nil, "row-25", ""
		}
		return nil, nil, nil, "", ""
	case k == graphstore.KindCut && cause == "conflict": // row 24: as row 11, then a new cut
		add, edges = resume(g, n, "row-24", n.Ending.Evidence)
		return add, edges, nil, "row-24", ""
	case k == graphstore.KindOwnerQuestion && cause == "answered": // row 13, the way back
		if add, edges, ok := answeredOwnerQuestion(g, n); ok {
			return add, edges, nil, "row-13", ""
		}
		return nil, nil, nil, "", ""
	case cause == "conflict" && (k == graphstore.KindTakeIn || k == graphstore.KindLandAttempt): // row 11
		var fact string
		add, edges, fact = conflictResume(g, n, f)
		if k == graphstore.KindTakeIn {
			// The node the take-in preceded still waits: it follows the producer's
			// resolution of the conflict, not the take-in that failed.
			rid := graphstore.NodeID("resume-of-" + string(n.ID))
			for _, e := range g.Edges {
				if e.From == n.ID && e.Type == graphstore.EdgeAfter {
					edges = append(edges, graphstore.Edge{Type: graphstore.EdgeAfter, From: rid, To: e.To})
				}
			}
		}
		return add, edges, nil, "row-11", fact
	case cause == "backend-closed": // row 16
		add, edges, w := backendClosedRow(g, n, f)
		return add, edges, w, "row-16", "backend"
	case cause == "objection": // rows 12 to 15
		return objection(g, n, f)
	case k == graphstore.KindDesignAnswer && cause == "answered": // row 12 (+ row 27 when changed document_paths)
		add, edges, ok := answeredObjection(g, n)
		rule, fact := "", ""
		if ok {
			rule = "row-12"
		}
		if paths := f.ChangedDocumentPaths[n.ID]; len(paths) > 0 {
			cnode, cedge := designCutNode(n, paths)
			add = append(add, cnode)
			edges = append(edges, cedge)
			fact = "document-paths"
			if rule == "" {
				rule = "row-27"
			} else {
				rule = "row-12,row-27"
			}
		}
		return add, edges, nil, rule, fact
	case cause == "answered" || cause == "pass" || cause == "joined" || cause == "clean" || cause == "cut" || cause == "empty":
		if k == graphstore.KindCommand || k == graphstore.KindJoin || k == graphstore.KindTakeIn || k == graphstore.KindCut || k == graphstore.KindDesignAnswer || k == graphstore.KindOwnerQuestion {
			// The graph holds no successor for it: the template's last node is final.
			return nil, nil, nil, "", ""
		}
	}
	return nil, nil, noRule(n), "", ""
}

// redCheck returns the mover of the first red check the owner has not released past
// (f.OwnerRelease names one check; the others stay in force).
func redCheck(f Facts) (string, bool) {
	names := make([]string, 0, len(f.RedChecks))
	for c := range f.RedChecks {
		names = append(names, c)
	}
	sort.Strings(names)
	for _, c := range names {
		if c == f.OwnerRelease {
			continue
		}
		return f.RedChecks[c], true
	}
	return "", false
}

func objection(g graphstore.Graph, n graphstore.Node, f Facts) (add []graphstore.Node, edges []graphstore.Edge, waits []Wait, rule, fact string) {
	switch n.Ending.NextActor {
	case "design":
		id := graphstore.NodeID("design-of-" + string(n.ID))
		node := graphstore.Node{ID: id, Kind: graphstore.KindDesignAnswer, Seat: "design", Write: true, Brief: n.Ending.Evidence, Rule: "row-12", Premises: premiseOf(n.ID)}
		edges := []graphstore.Edge{{Type: graphstore.EdgeAfter, From: n.ID, To: id}}
		if d, ok := lastDesigner(g); ok {
			// The document's last designer session is forked, not restarted.
			edges = append(edges, graphstore.Edge{Type: graphstore.EdgeForks, From: d, To: id})
		}
		return []graphstore.Node{node}, edges, nil, "row-12", ""
	case "owner":
		// Row 13: the owner is asked after the question's documents are cut and landed.
		// The item is not in "Needs you" until its owner question node is ready.
		add, edges := command(n, "cut-of-", graphstore.KindCut, "cut", "row-13")
		return add, edges, nil, "row-13", "question"
	case "tooling":
		return nil, nil, []Wait{{Reason: WaitTooling, Mover: "the defect item for " + n.Ending.Evidence, Node: n.ID, Detail: n.Ending.Evidence}}, "row-15", ""
	default:
		return nil, nil, []Wait{{Reason: WaitItem, Mover: "the landing of item " + n.Ending.NextActor, Node: n.ID, Detail: n.Ending.Evidence}}, "row-14", "item-landed"
	}
}

// lastDesigner is the design answer node whose session last answered on this branch: the
// done design answer with the highest claim revision (ties by id), or none.
func lastDesigner(g graphstore.Graph) (graphstore.NodeID, bool) {
	var best graphstore.NodeID
	var rev int64
	found := false
	for id, n := range g.Nodes {
		if n.Kind != graphstore.KindDesignAnswer || n.CurrentState() != graphstore.StateDone || n.Claim == nil {
			continue
		}
		if !found || n.Claim.Revision > rev || (n.Claim.Revision == rev && id > best) {
			best, rev, found = id, n.Claim.Revision, true
		}
	}
	return best, found
}

// answeredObjection is row 12's way back: a design answer ended `answered`, so the
// objector that raised it resumes in its own warm session. The design answer committed
// on the item branch, so the resume starts from that commit with no reset and no new
// worker. It does not wait for row 27's cut.
func answeredObjection(g graphstore.Graph, d graphstore.Node) ([]graphstore.Node, []graphstore.Edge, bool) {
	// A backend move of the design answer answers for it: its objector is the design
	// answer's, not the move's.
	src := origin(g, d)
	if src.Rule != "row-12" || len(src.Premises) == 0 {
		return nil, nil, false
	}
	o, ok := g.Nodes[src.Premises[0].Node]
	if !ok || !isAgent(o.Kind) {
		return nil, nil, false
	}
	id := graphstore.NodeID("resume-of-" + string(d.ID))
	node := graphstore.Node{
		ID: id, Kind: graphstore.KindResume, Seat: o.Seat, Write: o.Write,
		Brief: d.Ending.Evidence, Rule: "row-12", Premises: premiseOf(d.ID),
	}
	return []graphstore.Node{node}, []graphstore.Edge{
		{Type: graphstore.EdgeAfter, From: d.ID, To: id},
		{Type: graphstore.EdgeResumes, From: o.ID, To: id},
	}, true
}
