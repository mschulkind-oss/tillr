package graphstore_test

import (
	"os"
	"testing"

	. "github.com/mschulkind-oss/tillr/graphstore"
)

// Every test in this file calls the pure checks on graphs built in memory. None opens
// a store; TestPureChecksCreateNothingOnDisk holds that to account.

var policy = NewPolicy([]string{"build", "design"}, []string{"gate", "land"}, []string{"k"})

func wn(id string) Node { return Node{ID: NodeID(id), Kind: KindWork, Seat: "build", Write: true} }

func claimed(n Node, by string) Node {
	n.State = StateFixed
	n.Claim = &ClaimRecord{By: by}
	return n
}

func done(n Node, cause string) Node {
	n = claimed(n, "w")
	n.State = StateDone
	n.Ending = &Ending{Cause: cause}
	return n
}

func graph(rev int64, nodes ...Node) Graph {
	g := NewGraph("it")
	g.Revision = rev
	for _, n := range nodes {
		g.Nodes[n.ID] = n
	}
	return g
}

func after(from, to string) Edge { return Edge{Type: EdgeAfter, From: NodeID(from), To: NodeID(to)} }

func want(t *testing.T, r *Refusal, rule int, reason Reason) {
	t.Helper()
	if r == nil {
		t.Fatalf("not refused; want rule %d %s", rule, reason)
	}
	if r.Rule != rule || r.Reason != reason {
		t.Fatalf("refusal = rule %d %s (%s); want rule %d %s", r.Rule, r.Reason, r.Detail, rule, reason)
	}
}

// A table of refused transformations, one case per row of Section 4.3, each asserting
// the refusal and that the graph handed in is unchanged.
func TestTheTenRefusals(t *testing.T) {
	cases := []struct {
		name   string
		g      Graph
		change TransformRequest
		rule   int
		reason Reason
	}{
		{"1 fixed field of a running node", graph(1, claimed(wn("a"), "w")),
			TransformRequest{Base: 1, Replace: []Node{{ID: "a", Kind: KindWork, Seat: "design", Write: true}}}, 1, ReasonFixedField},
		{"1 fixed field of a done node", graph(1, done(wn("a"), "submitted")),
			TransformRequest{Base: 1, Replace: []Node{{ID: "a", Kind: KindWork, Seat: "build", Write: true, Brief: "new"}}}, 1, ReasonFixedField},
		{"1 removing a fixed node", graph(1, claimed(wn("a"), "w")),
			TransformRequest{Base: 1, Remove: []NodeID{"a"}}, 1, ReasonFixedField},
		{"2 a new edge into a running node", graph(1, wn("a"), claimed(wn("b"), "w")),
			TransformRequest{Base: 1, AddEdges: []Edge{after("a", "b")}}, 2, ReasonEdgeTargetFixed},
		{"2 removing an edge into a done node", func() Graph {
			g := graph(1, done(wn("a"), "submitted"), done(wn("b"), "submitted"))
			g.Edges = []Edge{after("a", "b")}
			return g
		}(), TransformRequest{Base: 1, RemoveEdges: []Edge{after("a", "b")}}, 2, ReasonEdgeTargetFixed},
		{"3 removing a node a fixed node holds as a premise", func() Graph {
			holder := claimed(wn("b"), "w")
			holder.Premises = []Premise{{Node: "a"}}
			return graph(1, wn("a"), holder)
		}(), TransformRequest{Base: 1, Remove: []NodeID{"a"}}, 3, ReasonPremiseHeld},
		{"3 a fog node stops promising an output a fixed node read", func() Graph {
			p := wn("a")
			p.Outputs = []string{"out"}
			holder := claimed(wn("b"), "w")
			holder.Claim.Premises = []Premise{{Node: "a", Output: "out"}}
			return graph(1, p, holder)
		}(), TransformRequest{Base: 1, Replace: []Node{wn("a")}}, 3, ReasonPremiseHeld},
		{"4 a cycle", func() Graph {
			g := graph(1, wn("a"), wn("b"))
			g.Edges = []Edge{after("a", "b")}
			return g
		}(), TransformRequest{Base: 1, AddEdges: []Edge{after("b", "a")}}, 4, ReasonCycle},
		{"5 an older revision", graph(4, wn("a")),
			TransformRequest{Base: 3, Add: []Node{wn("b")}}, 5, ReasonStale},
		{"6 an input no node produces", graph(1, wn("a")),
			TransformRequest{Base: 1, Add: []Node{{ID: "b", Kind: KindWork, Seat: "build", Inputs: []Input{{Producer: "a", Output: "nope"}}}}}, 6, ReasonDanglingInput},
		{"6 an input whose producer is gone", graph(1, wn("a")),
			TransformRequest{Base: 1, Add: []Node{{ID: "b", Kind: KindWork, Seat: "build", Inputs: []Input{{Producer: "ghost", Output: "x"}}}}}, 6, ReasonDanglingInput},
		{"9 a writer under a read-only parent", graph(1, claimed(Node{ID: "p", Kind: KindWork, Seat: "build"}, "w")),
			TransformRequest{Base: 1, Add: []Node{{ID: "c", Kind: KindHoistedChild, Seat: "build", Write: true}}, AddEdges: []Edge{{Type: EdgeWithin, From: "p", To: "c"}}}, 9, ReasonReadOnlyParent},
		{"10 a seat the policy does not declare", graph(1),
			TransformRequest{Base: 1, Add: []Node{{ID: "a", Kind: KindWork, Seat: "mystery"}}}, 10, ReasonUndeclared},
		{"10 a command that is not tracked", graph(1),
			TransformRequest{Base: 1, Add: []Node{{ID: "a", Kind: KindGateRun, Command: "rm-rf"}}}, 10, ReasonUndeclared},
		{"10 a command node naming no command", graph(1),
			TransformRequest{Base: 1, Add: []Node{{ID: "a", Kind: KindGateRun}}}, 10, ReasonUndeclared},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := c.g.Clone()
			want(t, CheckTransform(c.g, c.change, policy), c.rule, c.reason)
			if !equalGraphs(before, c.g) {
				t.Fatal("the check changed the graph it was given")
			}
		})
	}
}

func equalGraphs(a, b Graph) bool {
	if a.Revision != b.Revision || len(a.Nodes) != len(b.Nodes) || len(a.Edges) != len(b.Edges) {
		return false
	}
	for id, n := range a.Nodes {
		m, ok := b.Nodes[id]
		if !ok || n.State != m.State || n.Seat != m.Seat || n.Brief != m.Brief || len(n.Premises) != len(m.Premises) {
			return false
		}
	}
	return true
}

func TestAcceptedTransformations(t *testing.T) {
	g := graph(2, done(wn("a"), "submitted"))
	ok := func(name string, c TransformRequest) {
		t.Helper()
		c.Base = 2
		if r := CheckTransform(g, c, policy); r != nil {
			t.Fatalf("%s refused: %+v", name, r)
		}
	}
	ok("a node after a graph whose every node is done", TransformRequest{Add: []Node{wn("b")}, AddEdges: []Edge{after("a", "b")}})
	prod := wn("p")
	prod.Outputs = []string{"out"}
	ok("a reader of an output", TransformRequest{Add: []Node{prod, {ID: "r", Kind: KindWork, Seat: "build", Inputs: []Input{{Producer: "p", Output: "out"}}}}})
	ok("a gate run with a tracked command", TransformRequest{Add: []Node{{ID: "g", Kind: KindGateRun, Command: "gate"}}})
	ok("an owner question needs no seat", TransformRequest{Add: []Node{{ID: "q", Kind: KindOwnerQuestion}}})
	ok("an identical replacement of a done node", TransformRequest{Replace: []Node{wn("a")}})
	ok("a read-only child of a read-only parent", TransformRequest{})
}

func TestAFoggyNodeMayBeReplacedAndRemoved(t *testing.T) {
	g := graph(1, wn("a"), wn("b"))
	g.Edges = []Edge{after("a", "b")}
	rep := Node{ID: "b", Kind: KindWork, Seat: "design"}
	if r := CheckTransform(g, TransformRequest{Base: 1, Replace: []Node{rep}}, policy); r != nil {
		t.Fatalf("replace in fog refused: %+v", r)
	}
	if r := CheckTransform(g, TransformRequest{Base: 1, Remove: []NodeID{"b"}}, policy); r != nil {
		t.Fatalf("remove in fog refused: %+v", r)
	}
	out := ApplyTransform(g, TransformRequest{Base: 1, Remove: []NodeID{"b"}})
	if _, ok := out.Nodes["b"]; ok || len(out.Edges) != 0 {
		t.Fatalf("removal left %+v", out)
	}
	if _, ok := g.Nodes["b"]; !ok {
		t.Fatal("applying a transformation changed its input")
	}
}

func TestMalformedChangesAreRefusedAsMalformed(t *testing.T) {
	g := graph(1, claimed(wn("a"), "w"), wn("b"))
	for name, c := range map[string]TransformRequest{
		"duplicate id":    {Base: 1, Add: []Node{wn("b")}},
		"unknown kind":    {Base: 1, Add: []Node{{ID: "z", Kind: "proof"}}},
		"edge to nowhere": {Base: 1, AddEdges: []Edge{after("b", "ghost")}},
		"remove missing":  {Base: 1, Remove: []NodeID{"ghost"}},
		"born running":    {Base: 1, Add: []Node{claimed(wn("z"), "w")}},
		"within alone":    {Base: 1, AddEdges: []Edge{{Type: EdgeWithin, From: "a", To: "b"}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := CheckTransform(g, c, policy)
			if r == nil || r.Reason != ReasonMalformed {
				t.Fatalf("refusal = %+v", r)
			}
		})
	}
}

func TestStalenessComparison(t *testing.T) {
	g := graph(5)
	if CheckStale(g, 5) != nil {
		t.Fatal("the stored revision is not stale")
	}
	for _, base := range []int64{0, 4, 6} {
		want(t, CheckStale(g, base), 5, ReasonStale)
	}
}

func TestClaimRefusals(t *testing.T) {
	g := graph(3, done(wn("a"), "submitted"), wn("b"), wn("c"), claimed(wn("r"), "owner-of-r"))
	g.Edges = []Edge{after("a", "b"), after("b", "c")}
	claim := func(node string, base int64) ClaimRequest {
		return ClaimRequest{ItemID: "it", NodeID: NodeID(node), Base: base, By: "w2"}
	}
	if r := CheckClaim(g, claim("b", 3), nil); r != nil {
		t.Fatalf("b is ready: %+v", r)
	}
	want(t, CheckClaim(g, claim("c", 3), nil), 7, ReasonClaim) // its source b is not done
	want(t, CheckClaim(g, claim("b", 2), nil), 5, ReasonStale)
	want(t, CheckClaim(g, claim("ghost", 3), nil), 7, ReasonClaim)
	r := CheckClaim(g, claim("r", 3), nil) // already claimed: the loser is told who holds it
	want(t, r, 7, ReasonClaim)
	if r.Holder == nil || r.Holder.By != "owner-of-r" {
		t.Fatalf("holder = %+v", r.Holder)
	}
	want(t, CheckClaim(g, claim("a", 3), nil), 7, ReasonClaim) // done
	lane := claim("b", 3)
	lane.Lane = "L"
	want(t, CheckClaim(g, lane, map[string]NodeRef{"L": {ItemID: "x", NodeID: "y"}}), 0, ReasonLaneInUse)
	if r := CheckClaim(g, lane, map[string]NodeRef{"M": {}}); r != nil {
		t.Fatalf("another lane is in use: %+v", r)
	}
	noOne := claim("b", 3)
	noOne.By = ""
	want(t, CheckClaim(g, noOne, nil), 0, ReasonMalformed)
}

// R-GP1: whether writing nodes run in parallel is up to the item's plan. Unordered
// writers may both be claimed; an `after` edge between them orders them.
func TestParallelWritingNodesFollowThePlan(t *testing.T) {
	g := graph(1, wn("a"), wn("b"))
	if r := CheckClaim(g, ClaimRequest{NodeID: "a", Base: 1, By: "w1"}, nil); r != nil {
		t.Fatalf("a: %+v", r)
	}
	g = ApplyClaim(g, ClaimRequest{NodeID: "a", Base: 1, By: "w1"})
	g.Revision = 2
	if r := CheckClaim(g, ClaimRequest{NodeID: "b", Base: 2, By: "w2"}, nil); r != nil {
		t.Fatalf("an unordered writer may start beside a running writer: %+v", r)
	}
	// A claimer that read before the sibling's claim re-reads, as for any stale write.
	want(t, CheckClaim(g, ClaimRequest{NodeID: "b", Base: 1, By: "w2"}, nil), 5, ReasonStale)
	// An ordered writer waits for its source.
	g.Edges = []Edge{after("a", "b")}
	want(t, CheckClaim(g, ClaimRequest{NodeID: "b", Base: 2, By: "w2"}, nil), 7, ReasonClaim)
}

func TestForkAndWithinSources(t *testing.T) {
	g := graph(1, claimed(wn("p"), "w"), wn("f"), Node{ID: "c", Kind: KindHoistedChild, Seat: "build"})
	g.Edges = []Edge{{Type: EdgeForks, From: "p", To: "f"}, {Type: EdgeWithin, From: "p", To: "c"}}
	if r := CheckClaim(g, ClaimRequest{NodeID: "f", Base: 1, By: "w"}, nil); r != nil {
		t.Fatalf("an observed fork may start while its source runs: %+v", r)
	}
	if r := CheckClaim(g, ClaimRequest{NodeID: "c", Base: 1, By: "w"}, nil); r != nil {
		t.Fatalf("a child starts while its parent runs: %+v", r)
	}
	g.Edges = []Edge{{Type: EdgeResumes, From: "p", To: "f"}}
	want(t, CheckClaim(g, ClaimRequest{NodeID: "f", Base: 1, By: "w"}, nil), 7, ReasonClaim)
}

func TestEndingRefusals(t *testing.T) {
	g := graph(1, claimed(wn("w"), "x"), claimed(Node{ID: "j", Kind: KindJudge, Seat: "build"}, "x"),
		claimed(Node{ID: "c", Kind: KindCommand, Command: "gate"}, "x"), done(wn("d"), "submitted"), wn("fog"),
		claimed(Node{ID: "res", Kind: KindResume, Seat: "build"}, "x"),
		claimed(Node{ID: "kid", Kind: KindHoistedChild, Seat: "build"}, "x"),
		claimed(Node{ID: "dk", Kind: KindHoistedChild, Seat: "build", Dispatched: true}, "x"))
	g.Edges = []Edge{{Type: EdgeResumes, From: "j", To: "res"}}
	end := func(node, cause string) *Refusal {
		return CheckEnd(g, EndRequest{ItemID: "it", NodeID: NodeID(node), Ending: Ending{Cause: cause}})
	}
	for node, cause := range map[string]string{"w": "submitted", "j": "pass", "c": "fail", "kid": "returned", "dk": "submitted", "res": "fail"} {
		if r := end(node, cause); r != nil {
			t.Errorf("%s may end %s: %+v", node, cause, r)
		}
	}
	want(t, end("w", "pass"), 8, ReasonEnding)
	want(t, end("c", "submitted"), 8, ReasonEnding)
	want(t, end("kid", "submitted"), 8, ReasonEnding)
	want(t, end("res", "submitted"), 8, ReasonEnding) // a resume of a judge ends as a judge
	want(t, end("d", "submitted"), 8, ReasonEnding)   // a second ending
	want(t, end("ghost", "submitted"), 8, ReasonEnding)
	want(t, end("fog", "submitted"), 0, ReasonNotRunning)
	want(t, end("w", ""), 8, ReasonEnding)

	// Objection requires next_actor and evidence.
	want(t, CheckEnd(g, EndRequest{ItemID: "it", NodeID: "w", Ending: Ending{Cause: "objection"}}), 8, ReasonEnding)
	want(t, CheckEnd(g, EndRequest{ItemID: "it", NodeID: "w", Ending: Ending{Cause: "objection", NextActor: "owner"}}), 8, ReasonEnding)
	want(t, CheckEnd(g, EndRequest{ItemID: "it", NodeID: "w", Ending: Ending{Cause: "objection", Evidence: "#OQ-1"}}), 8, ReasonEnding)
	if r := CheckEnd(g, EndRequest{ItemID: "it", NodeID: "w", Ending: Ending{Cause: "objection", NextActor: "owner", Evidence: "#OQ-1"}}); r != nil {
		t.Errorf("valid objection refused: %+v", r)
	}
	for _, cause := range []string{"submitted", "backend-closed", "missing-output", "refused-by-check"} {
		if r := end("w", cause); r != nil {
			t.Errorf("work may end %s: %+v", cause, r)
		}
	}
}

func TestNoteRefusals(t *testing.T) {
	g := graph(1, claimed(wn("run"), "w"), wn("fog"), done(wn("d"), "submitted"))
	note := func(node string, n NoteRecord) *Refusal {
		return CheckNote(g, NoteRequest{NodeID: NodeID(node), Note: n})
	}
	if r := note("run", NoteRecord{Kind: NoteException, Text: "killed"}); r != nil {
		t.Fatalf("%+v", r)
	}
	want(t, note("fog", NoteRecord{Kind: NoteProgress}), 0, ReasonNotRunning)
	want(t, note("d", NoteRecord{Kind: NoteProgress}), 0, ReasonNotRunning)
	want(t, note("ghost", NoteRecord{Kind: NoteProgress}), 0, ReasonNotRunning)
	want(t, note("run", NoteRecord{Kind: "mood"}), 0, ReasonMalformed)
	want(t, note("run", NoteRecord{Kind: NoteChild}), 0, ReasonMalformed)
	out := ApplyNote(g, NoteRequest{NodeID: "run", Note: NoteRecord{Kind: NoteChild, Child: "k"}})
	if out.Revision != g.Revision || len(out.Nodes["run"].Children) != 1 || len(g.Nodes["run"].Children) != 0 {
		t.Fatalf("note application: %+v", out.Nodes["run"])
	}
}

func TestReadyNodesAndQueueChecks(t *testing.T) {
	a := graph(1, wn("a1"), wn("a2"))
	a.ItemID = "a"
	a.Edges = []Edge{after("a1", "a2")}
	b := graph(1, wn("b1"))
	b.ItemID = "b"
	graphs := map[string]Graph{"a": a, "b": b}
	q := Queue{Items: []QueueItem{{"a", 5}, {"b", 1}}}
	got := ReadyNodes(q, graphs, 0)
	if len(got) != 2 || got[0].ItemID != "b" || got[1].NodeID != "a1" {
		t.Fatalf("ready = %+v", got)
	}
	if len(ReadyNodes(q, graphs, 1)) != 1 {
		t.Fatal("limit")
	}
	q.Edges = []QueueEdge{{From: "a", To: "b"}}
	if got := ReadyNodes(q, graphs, 0); len(got) != 1 || got[0].ItemID != "a" {
		t.Fatalf("an edge holds b: %+v", got)
	}

	q.Revision = 2
	chg := func(base int64, c QueueChange) *Refusal {
		return CheckQueueChange(q, graphs, ChangeQueueRequest{Base: base, Change: c})
	}
	want(t, chg(1, QueueChange{SetRank: &RankChange{ItemID: "a"}}), 5, ReasonStale)
	want(t, chg(2, QueueChange{}), 0, ReasonMalformed)
	want(t, chg(2, QueueChange{SetRank: &RankChange{ItemID: "z"}}), 0, ReasonNoSuchItem)
	want(t, chg(2, QueueChange{AddEdge: &QueueEdge{From: "b", To: "a"}}), 4, ReasonCycle)
	running := graph(1, claimed(wn("x"), "w"))
	running.ItemID = "b"
	graphs["b"] = running
	want(t, chg(2, QueueChange{AddEdge: &QueueEdge{From: "z", To: "b"}}), 0, ReasonNoSuchItem)
	q.Edges = nil
	want(t, chg(2, QueueChange{AddEdge: &QueueEdge{From: "a", To: "b"}}), 0, ReasonEdgeConstrains)
	if r := chg(2, QueueChange{AddEdge: &QueueEdge{From: "b", To: "a"}}); r != nil {
		t.Fatalf("an edge into an idle item: %+v", r)
	}
	if got := ApplyQueueChange(q, QueueChange{SetRank: &RankChange{ItemID: "a", Rank: -1}}); got.Revision != 3 || got.Items[0].Rank != -1 || q.Items[0].Rank != 5 {
		t.Fatalf("apply = %+v", got)
	}
	want(t, CheckFactKind(policy, "nope"), 0, ReasonFactKind)
	if CheckFactKind(policy, "k") != nil {
		t.Fatal("declared kind refused")
	}
}

// The checks are pure: they open no database and create no file or directory.
func TestPureChecksCreateNothingOnDisk(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("TMPDIR", dir)
	g := graph(1, wn("a"))
	_ = CheckTransform(g, TransformRequest{Base: 0}, policy)
	_ = CheckTransform(g, TransformRequest{Base: 1, Add: []Node{wn("b")}}, policy)
	_ = CheckClaim(g, ClaimRequest{NodeID: "a", Base: 1, By: "w"}, nil)
	_ = CheckEnd(g, EndRequest{NodeID: "a"})
	_ = CheckNote(g, NoteRequest{NodeID: "a"})
	_ = ReadyNodes(Queue{Items: []QueueItem{{"it", 0}}}, map[string]Graph{"it": g}, 0)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("directory holds %v, %v", entries, err)
	}
}
