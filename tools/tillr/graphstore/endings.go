package graphstore

var workEndings = []string{"submitted", "objection", "backend-closed", "missing-output", "refused-by-check"}

// endingCauses is the closed cause list of each kind (Section 3.1). A kind that
// continues another (resume, fork, backend move) takes the list of the kind it
// continues; see EndingCauses.
var endingCauses = map[Kind][]string{
	KindWork:          workEndings,
	KindRewrite:       workEndings,
	KindTriage:        workEndings,
	KindDesignAnswer:  {"answered", "objection", "backend-closed", "missing-output", "refused-by-check"},
	KindJudge:         {"pass", "fail", "backend-closed", "missing-output", "refused-by-check"},
	KindCommand:       {"pass", "fail"},
	KindJoin:          {"joined", "conflict"},
	KindTakeIn:        {"clean", "conflict"},
	KindCut:           {"cut", "empty", "conflict"},
	KindGateRun:       {"pass", "refused"},
	KindLandAttempt:   {"landed", "conflict"},
	KindOwnerQuestion: {"answered"},
}

// agentKinds are the kinds whose execution is a harness invocation and so need a seat.
var agentKinds = map[Kind]bool{
	KindWork: true, KindRewrite: true, KindTriage: true, KindDesignAnswer: true,
	KindJudge: true, KindResume: true, KindFork: true, KindBackendMove: true, KindHoistedChild: true,
}

// commandKinds are the kinds whose execution is a tracked program with no model.
var commandKinds = map[Kind]bool{
	KindCommand: true, KindJoin: true, KindTakeIn: true, KindCut: true,
	KindGateRun: true, KindLandAttempt: true,
}

// KnownKind reports whether k is an item-graph kind.
func KnownKind(k Kind) bool {
	if _, ok := endingCauses[k]; ok {
		return true
	}
	return agentKinds[k]
}

var queueEndingCauses = map[Kind][]string{
	KindProof:       {"green", "red"},
	KindQueuePlan:   {"proposed", "objection", "backend-closed", "missing-output", "refused-by-check"},
	KindLandAttempt: {"landed", "conflict", "refused"},
}

// KnownQueueKind reports whether k is a queue-graph kind (Section 3.1, D-GP21).
func KnownQueueKind(k Kind) bool {
	_, ok := queueEndingCauses[k]
	return ok
}

// QueueEndingCauses is the closed list of causes queue node n may end with.
func QueueEndingCauses(k Kind) []string {
	return queueEndingCauses[k]
}

// EndingCauses is the closed list of causes node n may end with in g.
func EndingCauses(g Graph, n Node) []string {
	seen := map[NodeID]bool{}
	for {
		if c, ok := endingCauses[n.Kind]; ok {
			return c
		}
		switch n.Kind {
		case KindHoistedChild:
			if n.Dispatched {
				return append([]string{"returned"}, workEndings...)
			}
			return []string{"returned"}
		case KindResume, KindFork, KindBackendMove:
			next, ok := continuedNode(g, n)
			if !ok || seen[next.ID] {
				return workEndings
			}
			seen[n.ID] = true
			n = next
		default:
			return nil
		}
	}
}

func continuedNode(g Graph, n Node) (Node, bool) {
	for _, e := range g.Edges {
		if e.To == n.ID && (e.Type == EdgeResumes || e.Type == EdgeForks) {
			src, ok := g.Nodes[e.From]
			return src, ok
		}
	}
	return Node{}, false
}
