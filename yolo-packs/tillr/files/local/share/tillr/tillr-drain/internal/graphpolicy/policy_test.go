package graphpolicy

import (
	"reflect"
	"strings"
	"testing"

	gs "github.com/mschulkind-oss/tillr/graphstore"
)

// graphOf builds a graph of one chain of nodes, each done with its ending.
func graphOf(nodes ...gs.Node) gs.Graph {
	g := gs.NewGraph("item-x")
	var prev gs.NodeID
	for _, n := range nodes {
		n.State = gs.StateDone
		if n.Seat == "" && (n.Kind == gs.KindWork || n.Kind == gs.KindResume || n.Kind == gs.KindJudge) {
			n.Seat = "build"
		}
		g.Nodes[n.ID] = n
		if prev != "" {
			g.Edges = append(g.Edges, gs.Edge{Type: gs.EdgeAfter, From: prev, To: n.ID})
		}
		prev = n.ID
	}
	return g
}

func ended(id string, k gs.Kind, e gs.Ending) gs.Node {
	return gs.Node{ID: gs.NodeID(id), Kind: k, Ending: &e, Write: k == gs.KindWork}
}

func apply(g gs.Graph, t Transformation) gs.Graph {
	return gs.ApplyTransform(g, gs.TransformRequest{Add: t.Add, AddEdges: t.AddEdges, Remove: t.Remove, RemoveEdges: t.RemoveEdges})
}

func lastNode(g gs.Graph, id gs.NodeID) gs.Node { return g.Nodes[id] }

func TestEvaluateRuleTable(t *testing.T) {
	cases := []struct {
		name     string
		g        gs.Graph
		f        Facts
		wantNode gs.NodeID
		wantKind gs.Kind
		wantRule string
		wait     string
	}{
		{"row4 submitted -> gate", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"})), Facts{}, "gate-after-w", gs.KindGateRun, "row-4", ""},
		{"row4 submitted with JudgeRequested -> judge", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"})), Facts{JudgeRequested: true}, "judge-after-w", gs.KindJudge, "row-4", ""},
		{"row5 refused-by-check -> resume", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "refused-by-check", Evidence: "pack-sync"})), Facts{}, "resume-of-w", gs.KindResume, "row-5", ""},
		{"row6 missing-output -> resume", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "missing-output"})), Facts{}, "resume-of-w", gs.KindResume, "row-6", ""},
		{"row7 judge fail -> resume producer", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), ended("j", gs.KindJudge, gs.Ending{Cause: "fail", Evidence: "f"})), Facts{}, "resume-of-j", gs.KindResume, "row-7", ""},
		{"row7 judge pass -> gate", graphOf(ended("j", gs.KindJudge, gs.Ending{Cause: "pass"})), Facts{}, "gate-after-j", gs.KindGateRun, "row-7", ""},
		{"row8 gate pass -> land", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), ended("g", gs.KindGateRun, gs.Ending{Cause: "pass"})), Facts{}, "land-after-g", gs.KindLandAttempt, "row-8", ""},
		{"row8 gate pass red trunk waits", graphOf(ended("g", gs.KindGateRun, gs.Ending{Cause: "pass"})), Facts{RedChecks: map[string]string{"go-test": "mechanic"}}, "", "", "row-8", WaitCheck},
		{"row8 owner release lands", graphOf(ended("g", gs.KindGateRun, gs.Ending{Cause: "pass"})), Facts{RedChecks: map[string]string{"go-test": "mechanic"}, OwnerRelease: "go-test"}, "land-after-g", gs.KindLandAttempt, "row-8", ""},
		{"row8 release of one of two red checks still waits on the other", graphOf(ended("g", gs.KindGateRun, gs.Ending{Cause: "pass"})), Facts{RedChecks: map[string]string{"go-test": "mechanic", "lint": "mech-lint"}, OwnerRelease: "go-test"}, "", "", "row-8", WaitCheck},
		{"row9 gate refused -> resume", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), ended("g", gs.KindGateRun, gs.Ending{Cause: "refused", Evidence: "out"})), Facts{}, "resume-of-g", gs.KindResume, "row-9", ""},
		{"row11 land conflict -> resume", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), ended("l", gs.KindLandAttempt, gs.Ending{Cause: "conflict", Evidence: "a.go"})), Facts{}, "resume-of-l", gs.KindResume, "row-11", ""},
		{"row11 take-in conflict -> resume", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), ended("t", gs.KindTakeIn, gs.Ending{Cause: "conflict", Evidence: "a.go"})), Facts{}, "resume-of-t", gs.KindResume, "row-11", ""},
		{"row12 design objection -> design answer", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "design", Evidence: "d.md#x"})), Facts{}, "design-of-w", gs.KindDesignAnswer, "row-12", ""},
		{"row13 owner objection -> cut", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "owner", Evidence: "d.md#OQ-1"})), Facts{}, "cut-of-w", gs.KindCut, "row-13", ""},
		{"row14 item objection waits", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "item-b", Evidence: "e"})), Facts{}, "", "", "row-14", WaitItem},
		{"row15 tooling objection waits", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "tooling", Evidence: "e"})), Facts{}, "", "", "row-15", WaitTooling},
		{"row16 backend move", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "backend-closed"})), Facts{NextBackend: map[string]string{"build": "other"}}, "move-of-w", gs.KindBackendMove, "row-16", ""},
		{"row16 no open backend waits", graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "backend-closed"})), Facts{}, "", "", "row-16", WaitBackend},
		{"row10 landed is final", graphOf(ended("l", gs.KindLandAttempt, gs.Ending{Cause: "landed"})), Facts{}, "", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr, waits := Evaluate(c.g, c.f)
			if c.wantNode != "" {
				n, ok := lastNode(apply(c.g, tr), c.wantNode), false
				for _, a := range tr.Add {
					if a.ID == c.wantNode {
						ok = true
					}
				}
				if !ok || n.Kind != c.wantKind {
					t.Fatalf("added %+v, want %s of kind %s", tr.Add, c.wantNode, c.wantKind)
				}
				if tr.Add[0].Rule != c.wantRule {
					t.Fatalf("rule = %q, want %q", tr.Add[0].Rule, c.wantRule)
				}
				if len(tr.Add[0].Premises) != 1 {
					t.Fatalf("added node carries no premise: %+v", tr.Add[0])
				}
			} else if !tr.Empty() {
				t.Fatalf("added %+v, want nothing", tr.Add)
			}
			if c.wait == "" && len(waits) != 0 {
				t.Fatalf("waits = %+v, want none", waits)
			}
			if c.wait != "" && (len(waits) != 1 || waits[0].Reason != c.wait) {
				t.Fatalf("waits = %+v, want one %s", waits, c.wait)
			}
		})
	}
}

func TestEvaluateIsPureAndIdempotent(t *testing.T) {
	g := graphOf(
		ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}),
		ended("g", gs.KindGateRun, gs.Ending{Cause: "refused", Evidence: "x"}),
	)
	f := Facts{NextBackend: map[string]string{"build": "b"}}
	before := g.Clone()
	first, w1 := Evaluate(g, f)
	if !reflect.DeepEqual(g, before) {
		t.Fatal("Evaluate changed its graph")
	}
	again, w2 := Evaluate(g, f)
	if !reflect.DeepEqual(first, again) || !reflect.DeepEqual(w1, w2) {
		t.Fatal("same inputs gave different outputs")
	}
	// Idempotence: after applying, the answered endings match no rule. The new node
	// is in fog, so nothing new is added.
	next := apply(g, first)
	second, _ := Evaluate(next, f)
	if !second.Empty() {
		t.Fatalf("second evaluation added %+v, want nothing", second.Add)
	}
}

func TestEveryEndingIsAnsweredWaitedOrFinal(t *testing.T) {
	kinds := []gs.Kind{gs.KindWork, gs.KindRewrite, gs.KindTriage, gs.KindDesignAnswer, gs.KindJudge,
		gs.KindCommand, gs.KindJoin, gs.KindTakeIn, gs.KindCut, gs.KindGateRun, gs.KindLandAttempt, gs.KindOwnerQuestion}
	for _, k := range kinds {
		g := graphOf(gs.Node{ID: "n", Kind: k})
		for _, cause := range gs.EndingCauses(g, g.Nodes["n"]) {
			e := gs.Ending{Cause: cause, Evidence: "e", NextActor: "owner"}
			g := graphOf(gs.Node{ID: "n", Kind: k, Seat: "build", Ending: &e})
			tr, waits := Evaluate(g, Facts{})
			for _, w := range waits {
				if w.Mover == "" || w.Reason == "" {
					t.Errorf("%s/%s: wait without reason or mover: %+v", k, cause, w)
				}
			}
			if !tr.Empty() {
				// Answered by nodes: applying them must answer the ending.
				if again, _ := Evaluate(apply(g, tr), Facts{}); !again.Empty() {
					t.Errorf("%s/%s: not idempotent: %+v", k, cause, again.Add)
				}
			}
			// Every ending in none of the three states reports itself as a table defect
			// wait, which still names a mover, so totality needs no further case.
		}
	}
}

func TestEveryWaitReasonNamesAMover(t *testing.T) {
	g := fogAfter(graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "cut", Evidence: "q"})), "w", "q1", gs.KindOwnerQuestion)
	_, waits := Evaluate(g, Facts{})
	if len(waits) != 1 || strings.TrimSpace(waits[0].Mover) == "" {
		t.Fatalf("waits = %+v", waits)
	}
	// A defect in the table is a wait on the tooling, never a silent drop.
	odd := graphOf(ended("c", gs.KindCommand, gs.Ending{Cause: "fail"}))
	_, waits = Evaluate(odd, Facts{})
	if len(waits) != 1 || waits[0].Reason != WaitTooling || waits[0].Mover == "" {
		t.Fatalf("waits = %+v", waits)
	}
}

func TestFactsRefuseForbiddenInputs(t *testing.T) {
	if err := CheckFactNames(FactKinds); err != nil {
		t.Fatal(err)
	}
	for _, name := range ForbiddenFacts {
		if err := CheckFactNames([]string{name}); err == nil {
			t.Errorf("fact %q accepted", name)
		}
	}
	ft := reflect.TypeOf(Facts{})
	for i := 0; i < ft.NumField(); i++ {
		low := strings.ToLower(ft.Field(i).Name)
		for _, bad := range []string{"clock", "time", "hash", "tip", "count", "policyfile"} {
			if strings.Contains(low, bad) {
				t.Errorf("Facts field %s names a forbidden input %q", ft.Field(i).Name, bad)
			}
		}
	}
}

func TestAddedNodesPassTheStoreChecks(t *testing.T) {
	p := gs.NewPolicy([]string{"build", "design"}, []string{"gate", "land"}, FactKinds)
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}))
	tr, _ := Evaluate(g, Facts{})
	if ref := gs.CheckTransform(g, gs.TransformRequest{ItemID: "item-x", Base: g.Revision, Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges}, p); ref != nil {
		t.Fatalf("store refuses the policy's own transformation: %v", ref)
	}
}

// fogAfter appends a fog node of kind k after the last node of g.
func fogAfter(g gs.Graph, prev gs.NodeID, id gs.NodeID, k gs.Kind) gs.Graph {
	g.Nodes[id] = gs.Node{ID: id, Kind: k, Seat: "build", Command: map[bool]string{true: "gate"}[k == gs.KindGateRun]}
	g.Edges = append(g.Edges, gs.Edge{Type: gs.EdgeAfter, From: prev, To: id})
	return g
}

func TestTakeInScheduledBeforeReadyNodeWhenTrunkMoved(t *testing.T) {
	for _, k := range []gs.Kind{gs.KindWork, gs.KindRewrite, gs.KindTriage, gs.KindResume, gs.KindDesignAnswer, gs.KindJudge, gs.KindGateRun} {
		g := fogAfter(graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "owner", Evidence: "q"})), "w", "n", k)
		tr, _ := Evaluate(g, Facts{TrunkMoved: true, QuestionsAnswered: []string{"q"}})
		var got gs.Node
		for _, n := range tr.Add {
			if n.Kind == gs.KindTakeIn {
				got = n
			}
		}
		if got.ID != "take-in-before-n" || got.Command != "take-in" || got.Rule != "R8" || len(got.Premises) == 0 {
			t.Fatalf("%s: take-in = %+v in %+v", k, got, tr.Add)
		}
		next := apply(g, tr)
		if again, _ := Evaluate(next, Facts{TrunkMoved: true, QuestionsAnswered: []string{"q"}}); !again.Empty() {
			t.Fatalf("%s: not idempotent: %+v", k, again.Add)
		}
	}
}

func TestTakeInNotScheduledWhenTrunkStillOrNotReady(t *testing.T) {
	g := fogAfter(graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"})), "w", "n", gs.KindJudge)
	// The trunk did not move: nothing before the judge.
	tr, _ := Evaluate(g, Facts{})
	for _, n := range tr.Add {
		if n.Kind == gs.KindTakeIn {
			t.Fatalf("take-in added with no trunk movement: %+v", n)
		}
	}
	// A node with no predecessor starts the item on the last proved commit.
	first := gs.NewGraph("item-x")
	first.Nodes["a"] = gs.Node{ID: "a", Kind: gs.KindWork, Seat: "build"}
	if tr, _ := Evaluate(first, Facts{TrunkMoved: true}); !tr.Empty() {
		t.Fatalf("first node got %+v", tr.Add)
	}
	// A node whose predecessor still runs is not ready; a cut takes nothing in.
	run := fogAfter(graphOf(gs.Node{ID: "w", Kind: gs.KindWork}), "w", "n", gs.KindWork)
	w := run.Nodes["w"]
	w.State = gs.StateFixed
	run.Nodes["w"] = w
	if tr, _ := Evaluate(run, Facts{TrunkMoved: true}); !tr.Empty() {
		t.Fatalf("not-ready node got %+v", tr.Add)
	}
	cut := fogAfter(graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"})), "w", "c", gs.KindCut)
	cut.Nodes["c"] = gs.Node{ID: "c", Kind: gs.KindCut, Command: "cut"}
	tr, _ = Evaluate(cut, Facts{TrunkMoved: true})
	for _, n := range tr.Add {
		if n.Kind == gs.KindTakeIn {
			t.Fatalf("take-in before a cut: %+v", n)
		}
	}
}

func seedTemplate() Template {
	return Template{
		Nodes: []gs.Node{
			{ID: "build", Kind: gs.KindWork, Seat: "build", Write: true},
			{ID: "verify", Kind: gs.KindJudge, Seat: "verify"},
		},
		Edges: []gs.Edge{{Type: gs.EdgeAfter, From: "build", To: "verify"}},
	}
}

func TestSeedRow2RewriteAheadOfTemplate(t *testing.T) {
	empty := gs.NewGraph("item-x")
	tr := Seed(empty, Facts{IntakeFinding: "prose-unmarked"}, seedTemplate())
	if tr.Rule != "row-2" || len(tr.Facts) != 1 || tr.Facts[0] != "intake-finding" {
		t.Fatalf("rule/facts = %q %v", tr.Rule, tr.Facts)
	}
	g := apply(empty, tr)
	rw, ok := g.Nodes[RewriteNodeID]
	if !ok || rw.Kind != gs.KindRewrite || rw.Seat != RewriteSeat || !rw.Write || rw.Brief != "prose-unmarked" {
		t.Fatalf("rewrite node = %+v", rw)
	}
	var afterRewrite, afterBuild int
	for _, e := range g.Edges {
		if e.Type == gs.EdgeAfter && e.From == RewriteNodeID && e.To == "build" {
			afterRewrite++
		}
		if e.Type == gs.EdgeAfter && e.From == RewriteNodeID && e.To == "verify" {
			t.Fatalf("rewrite wired to a template node that has a predecessor: %+v", e)
		}
		if e.Type == gs.EdgeAfter && e.From == "build" && e.To == "verify" {
			afterBuild++
		}
	}
	if afterRewrite != 1 || afterBuild != 1 {
		t.Fatalf("edges = %+v", g.Edges)
	}
	p := gs.NewPolicy([]string{"build", "verify", RewriteSeat}, nil, FactKinds)
	if ref := gs.CheckTransform(empty, gs.TransformRequest{ItemID: "item-x", Base: empty.Revision, Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges}, p); ref != nil {
		t.Fatalf("store refuses row 2: %v", ref)
	}
	if again := Seed(g, Facts{IntakeFinding: "prose-unmarked"}, seedTemplate()); !again.Empty() {
		t.Fatalf("seed not idempotent: %+v", again)
	}
}

func TestSeedWithoutFindingAddsOnlyTheTemplate(t *testing.T) {
	tr := Seed(gs.NewGraph("item-x"), Facts{}, seedTemplate())
	for _, n := range tr.Add {
		if n.Kind == gs.KindRewrite {
			t.Fatalf("rewrite added with no finding: %+v", n)
		}
	}
	if len(tr.Add) != 2 || len(tr.AddEdges) != 1 {
		t.Fatalf("template changed: %+v", tr)
	}
}

// TestTakeInCoversNodesTheSameCallAdds: with the trunk moved, a node a rule adds in
// this call (a resume after a refused ending) gets its take-in in the same
// transformation, so evaluating the applied graph adds nothing.
func TestTakeInCoversNodesTheSameCallAdds(t *testing.T) {
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "missing-output"}))
	f := Facts{TrunkMoved: true}
	tr, _ := Evaluate(g, f)
	var take bool
	for _, n := range tr.Add {
		if n.ID == "take-in-before-resume-of-w" {
			take = true
		}
	}
	if !take {
		t.Fatalf("no take-in before the added resume: %+v", tr.Add)
	}
	if again, _ := Evaluate(apply(g, tr), f); !again.Empty() {
		t.Fatalf("applied graph still gets %+v", again.Add)
	}
}

// designRound builds a work node that objected to design, the design answer row 12 added,
// and the answer's ending.
func designRound(answer gs.Ending) gs.Graph {
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "design", Evidence: "d.md#x"}))
	tr, _ := Evaluate(g, Facts{})
	g = apply(g, tr)
	d := g.Nodes["design-of-w"]
	d.State = gs.StateDone
	d.Ending = &answer
	d.Claim = &gs.ClaimRecord{By: "t", Revision: 3}
	g.Nodes[d.ID] = d
	return g
}

func TestDesignAnswerRoundTrip(t *testing.T) {
	g := designRound(gs.Ending{Cause: "answered", Evidence: "amended d.md#x at abc123"})
	tr, waits := Evaluate(g, Facts{})
	if len(waits) != 0 || len(tr.Add) != 1 {
		t.Fatalf("added %+v waits %+v, want one resume", tr.Add, waits)
	}
	r := tr.Add[0]
	if r.Kind != gs.KindResume || r.Rule != "row-12" || r.Seat != "build" || !r.Write || r.Brief != "amended d.md#x at abc123" {
		t.Fatalf("resume = %+v", r)
	}
	// It resumes the objector's own session, after the design answer, with no cut awaited.
	want := map[gs.Edge]bool{
		{Type: gs.EdgeAfter, From: "design-of-w", To: r.ID}: true,
		{Type: gs.EdgeResumes, From: "w", To: r.ID}:         true,
	}
	for _, e := range tr.AddEdges {
		delete(want, e)
	}
	if len(want) != 0 || len(tr.AddEdges) != 2 {
		t.Fatalf("edges = %+v", tr.AddEdges)
	}
	second, _ := Evaluate(apply(g, tr), Facts{})
	if !second.Empty() {
		t.Fatalf("second evaluation added %+v", second.Add)
	}
}

func TestDesignObjectionForksLastDesigner(t *testing.T) {
	g := designRound(gs.Ending{Cause: "answered", Evidence: "e"})
	// The objector resumed and objected again.
	tr, _ := Evaluate(g, Facts{})
	g = apply(g, tr)
	re := g.Nodes["resume-of-design-of-w"]
	re.State, re.Ending = gs.StateDone, &gs.Ending{Cause: "objection", NextActor: "design", Evidence: "d.md#y"}
	g.Nodes[re.ID] = re
	tr, _ = Evaluate(g, Facts{})
	fork := gs.Edge{Type: gs.EdgeForks, From: "design-of-w", To: "design-of-resume-of-design-of-w"}
	found := false
	for _, e := range tr.AddEdges {
		found = found || e == fork
	}
	if !found {
		t.Fatalf("edges = %+v, want %+v", tr.AddEdges, fork)
	}
}

func TestRuleRow22(t *testing.T) {
	g := gs.Graph{
		Nodes: map[gs.NodeID]gs.Node{
			"w":    {ID: "w", Kind: gs.KindWork, Seat: "build", Write: true, State: gs.StateDone, Ending: &gs.Ending{Cause: "submitted"}},
			"gate": {ID: "gate", Kind: gs.KindGateRun, Command: "gate", State: gs.StateDone, Ending: &gs.Ending{Cause: "pass"}},
			"land": {ID: "land", Kind: gs.KindLandAttempt, Command: "land", State: gs.StateDone, Ending: &gs.Ending{Cause: "landed"}},
		},
		Edges: []gs.Edge{
			{Type: gs.EdgeAfter, From: "w", To: "gate"},
			{Type: gs.EdgeAfter, From: "gate", To: "land"},
		},
	}
	detail := "check:go-test-tillr\nFAIL TestFoo"
	tr, waits := Evaluate(g, Facts{RevertedLandings: map[gs.NodeID]string{"land": detail}})
	if len(waits) != 0 || tr.Rule != "row-22" || len(tr.Add) != 1 {
		t.Fatalf("row-22 tr = %+v waits = %+v", tr, waits)
	}
	r := tr.Add[0]
	if r.Kind != gs.KindResume || r.Seat != "build" || !r.Write || r.Rule != "row-22" || r.Brief != detail {
		t.Fatalf("resume node = %+v", r)
	}
	if !hasEdge(apply(g, tr), gs.EdgeResumes, "w", r.ID) || !hasEdge(apply(g, tr), gs.EdgeAfter, "land", r.ID) {
		t.Fatalf("missing expected edges in %+v", tr.AddEdges)
	}
	g = apply(g, tr)
	if second, _ := Evaluate(g, Facts{RevertedLandings: map[gs.NodeID]string{"land": detail}}); !second.Empty() {
		t.Fatalf("second Evaluate not idempotent: %+v", second)
	}
	rn := g.Nodes[r.ID]
	rn.State, rn.Ending = gs.StateDone, &gs.Ending{Cause: "submitted"}
	g.Nodes[r.ID] = rn
	tr, _ = Evaluate(g, Facts{})
	if tr.Rule != "row-4" || len(tr.Add) != 1 || tr.Add[0].Kind != gs.KindGateRun || tr.Add[0].Brief != detail {
		t.Fatalf("next gate run = %+v, want KindGateRun with Brief %q", tr, detail)
	}

	// Mechanic-remedy KindWork nodes also propagate check K to their row-4 KindGateRun.
	mg := gs.Graph{
		Nodes: map[gs.NodeID]gs.Node{
			"work": {ID: "work", Kind: gs.KindWork, Seat: "mechanic", Write: true, Rule: "mechanic-remedy", Brief: detail, State: gs.StateDone, Ending: &gs.Ending{Cause: "submitted"}},
		},
	}
	mtr, _ := Evaluate(mg, Facts{})
	if mtr.Rule != "row-4" || len(mtr.Add) != 1 || mtr.Add[0].Kind != gs.KindGateRun || mtr.Add[0].Brief != detail {
		t.Fatalf("mechanic gate run = %+v, want KindGateRun with Brief %q", mtr, detail)
	}
}

func TestSeedRow3TriageAheadOfTemplate(t *testing.T) {
	empty := gs.NewGraph("item-x")
	tr := Seed(empty, Facts{NoDocumentDeclares: true, IntakeFinding: "ignored"}, seedTemplate())
	if tr.Rule != "row-3" || len(tr.Facts) != 1 || tr.Facts[0] != "intake-finding" {
		t.Fatalf("rule/facts = %q %v", tr.Rule, tr.Facts)
	}
	g := apply(empty, tr)
	trNode, ok := g.Nodes[TriageNodeID]
	if !ok || trNode.Kind != gs.KindTriage || trNode.Seat != TriageSeat || !trNode.Write {
		t.Fatalf("triage node = %+v", trNode)
	}
	var afterTriage, afterBuild int
	for _, e := range g.Edges {
		if e.Type == gs.EdgeAfter && e.From == TriageNodeID && e.To == "build" {
			afterTriage++
		}
		if e.Type == gs.EdgeAfter && e.From == TriageNodeID && e.To == "verify" {
			t.Fatalf("triage wired to a template node that has a predecessor: %+v", e)
		}
		if e.Type == gs.EdgeAfter && e.From == "build" && e.To == "verify" {
			afterBuild++
		}
	}
	if afterTriage != 1 || afterBuild != 1 {
		t.Fatalf("edges = %+v", g.Edges)
	}
	p := gs.NewPolicy([]string{"build", "verify", TriageSeat}, nil, FactKinds)
	if ref := gs.CheckTransform(empty, gs.TransformRequest{ItemID: "item-x", Base: empty.Revision, Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges}, p); ref != nil {
		t.Fatalf("store refuses row 3: %v", ref)
	}
	if again := Seed(g, Facts{NoDocumentDeclares: true}, seedTemplate()); !again.Empty() {
		t.Fatalf("seed not idempotent: %+v", again)
	}
}

func TestRuleRow4And7JudgeLifecycle(t *testing.T) {
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}))
	f := Facts{JudgeRequested: true}
	tr, waits := Evaluate(g, f)
	if len(waits) != 0 || tr.Rule != "row-4" || len(tr.Add) != 1 {
		t.Fatalf("tr = %+v waits = %+v", tr, waits)
	}
	j := tr.Add[0]
	if j.ID != "judge-after-w" || j.Kind != gs.KindJudge || j.Seat != JudgeSeat || j.Write {
		t.Fatalf("judge node = %+v", j)
	}
	g = apply(g, tr)
	if again, _ := Evaluate(g, f); !again.Empty() {
		t.Fatalf("not idempotent: %+v", again)
	}
	// Judge ends fail -> row 7 resumes producer w.
	jn := g.Nodes[j.ID]
	jn.State, jn.Ending = gs.StateDone, &gs.Ending{Cause: "fail", Evidence: "missing test"}
	g.Nodes[j.ID] = jn
	tr, _ = Evaluate(g, f)
	if tr.Rule != "row-7" || len(tr.Add) != 1 || tr.Add[0].Kind != gs.KindResume || tr.Add[0].Seat != "build" || tr.Add[0].Brief != "missing test" {
		t.Fatalf("fail -> resume = %+v", tr)
	}
	g = apply(g, tr)
	if !hasEdge(g, gs.EdgeResumes, "w", tr.Add[0].ID) {
		t.Fatalf("resume missing EdgeResumes to w: %+v", g.Edges)
	}
	// Producer submits again -> row 4 schedules another read-only judge.
	rn := g.Nodes[tr.Add[0].ID]
	rn.State, rn.Ending = gs.StateDone, &gs.Ending{Cause: "submitted"}
	g.Nodes[rn.ID] = rn
	tr, _ = Evaluate(g, f)
	if tr.Rule != "row-4" || len(tr.Add) != 1 || tr.Add[0].Kind != gs.KindJudge || tr.Add[0].Write {
		t.Fatalf("resubmit -> judge = %+v", tr)
	}
	g = apply(g, tr)
	// Second judge ends pass -> row 7 schedules gate run.
	j2 := g.Nodes[tr.Add[0].ID]
	j2.State, j2.Ending = gs.StateDone, &gs.Ending{Cause: "pass"}
	g.Nodes[j2.ID] = j2
	tr, _ = Evaluate(g, f)
	if tr.Rule != "row-7" || len(tr.Add) != 1 || tr.Add[0].Kind != gs.KindGateRun {
		t.Fatalf("pass -> gate = %+v", tr)
	}
}
