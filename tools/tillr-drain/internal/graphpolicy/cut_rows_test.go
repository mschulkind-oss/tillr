package graphpolicy

import (
	"testing"

	gs "github.com/mschulkind-oss/tillr/graphstore"
)

// step ends the fog node id with e and evaluates the graph once, applying the result.
func step(t *testing.T, g gs.Graph, id gs.NodeID, e gs.Ending, f Facts) (gs.Graph, Transformation, []Wait) {
	t.Helper()
	n, ok := g.Nodes[id]
	if !ok {
		t.Fatalf("no node %s in %v", id, g.NodeIDs())
	}
	n.State, n.Ending = gs.StateDone, &e
	g.Nodes[id] = n
	tr, waits := Evaluate(g, f)
	return apply(g, tr), tr, waits
}

func hasEdge(g gs.Graph, typ gs.EdgeType, from, to gs.NodeID) bool {
	for _, e := range g.Edges {
		if e.Type == typ && e.From == from && e.To == to {
			return true
		}
	}
	return false
}

func TestOwnerObjectionLifecycle(t *testing.T) {
	f := Facts{TrunkMoved: true}
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "owner", Evidence: "d.md#OQ-1"}))
	g, tr, waits := step(t, g, "w", *g.Nodes["w"].Ending, f)
	if len(tr.Add) != 1 || tr.Add[0].Kind != gs.KindCut || len(waits) != 0 {
		t.Fatalf("row 13: added %+v waits %+v, want one cut and no wait (not in Needs you yet)", tr.Add, waits)
	}
	g, tr, _ = step(t, g, "cut-of-w", gs.Ending{Cause: "cut"}, f)
	if g.Nodes["gate-after-cut-of-w"].Kind != gs.KindGateRun || tr.Rule != "row-23" {
		t.Fatalf("row 23: %+v rule %q", tr.Add, tr.Rule)
	}
	if g.Nodes["take-in-before-gate-after-cut-of-w"].ID != "" {
		t.Fatal("a cut's gate run takes nothing in")
	}
	for _, n := range g.Nodes {
		if n.Kind == gs.KindJudge {
			t.Fatal("a cut's gate run has no judge")
		}
	}
	g, tr, _ = step(t, g, "gate-after-cut-of-w", gs.Ending{Cause: "pass"}, f)
	land := g.Nodes["land-after-gate-after-cut-of-w"]
	if land.Kind != gs.KindLandAttempt || land.Brief != EarlyLanding {
		t.Fatalf("row 8: land = %+v", land)
	}
	g, tr, waits = step(t, g, land.ID, gs.Ending{Cause: "landed"}, f)
	q := g.Nodes["owner-question-of-"+land.ID]
	if q.Kind != gs.KindOwnerQuestion || q.Brief != "d.md#OQ-1" || tr.Rule != "row-25" {
		t.Fatalf("row 25: %+v", tr.Add)
	}
	if len(waits) != 1 || waits[0].Reason != WaitOwner || waits[0].Node != q.ID {
		t.Fatalf("a ready owner question is the item's Needs-you wait: %+v", waits)
	}
	g, tr, waits = step(t, g, q.ID, gs.Ending{Cause: "answered", Evidence: "Use SQLite."}, f)
	ti, rs := g.Nodes["take-in-of-"+q.ID], g.Nodes["resume-of-"+q.ID]
	if ti.Kind != gs.KindTakeIn || rs.Kind != gs.KindResume || rs.Brief != "Use SQLite." || rs.Seat != "build" || len(waits) != 0 {
		t.Fatalf("answer: %+v waits %+v", tr.Add, waits)
	}
	if !hasEdge(g, gs.EdgeAfter, ti.ID, rs.ID) || !hasEdge(g, gs.EdgeResumes, "w", rs.ID) {
		t.Fatalf("resume must follow the take-in and continue the objector: %+v", g.Edges)
	}
	if again, _ := Evaluate(g, f); !again.Empty() {
		t.Fatalf("not idempotent: %+v", again.Add)
	}
}

func TestOwnerQuestionDirectlyOnEmptyCut(t *testing.T) {
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "owner", Evidence: "q"}))
	g, _, _ = step(t, g, "w", *g.Nodes["w"].Ending, Facts{})
	g, tr, waits := step(t, g, "cut-of-w", gs.Ending{Cause: "empty"}, Facts{})
	if tr.Rule != "row-25" || g.Nodes["owner-question-of-cut-of-w"].Kind != gs.KindOwnerQuestion || len(waits) != 1 {
		t.Fatalf("empty cut: %+v waits %+v", tr.Add, waits)
	}
}

func TestCutRefusalAndConflictReturnToProducerThenCutAgain(t *testing.T) {
	for _, tc := range []struct {
		name, rule string
		end        func(g gs.Graph) (gs.Graph, gs.NodeID)
	}{
		{"conflict", "row-24", func(g gs.Graph) (gs.Graph, gs.NodeID) { return g, "cut-of-w" }},
		{"gate refused", "row-9", func(g gs.Graph) (gs.Graph, gs.NodeID) { return g, "gate-after-cut-of-w" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "owner", Evidence: "q"}))
			g, _, _ = step(t, g, "w", *g.Nodes["w"].Ending, Facts{})
			var tr Transformation
			if tc.name == "conflict" {
				g, tr, _ = step(t, g, "cut-of-w", gs.Ending{Cause: "conflict", Evidence: "d.md"}, Facts{})
			} else {
				g, _, _ = step(t, g, "cut-of-w", gs.Ending{Cause: "cut"}, Facts{})
				g, tr, _ = step(t, g, "gate-after-cut-of-w", gs.Ending{Cause: "refused", Evidence: "doc check"}, Facts{})
			}
			var resume gs.Node
			for _, n := range tr.Add {
				if n.Kind == gs.KindResume {
					resume = n
				}
			}
			if resume.ID == "" || resume.Rule != tc.rule || !hasEdge(g, gs.EdgeResumes, "w", resume.ID) {
				t.Fatalf("want a %s resume of the producer, got %+v", tc.rule, tr.Add)
			}
			g, tr, _ = step(t, g, resume.ID, gs.Ending{Cause: "submitted"}, Facts{})
			again := g.Nodes["cut-after-"+resume.ID]
			if again.Kind != gs.KindCut || tr.Rule != "row-24" {
				t.Fatalf("a repaired cut is cut again, not gated: %+v", tr.Add)
			}
		})
	}
}

func TestAnswerResumeSubmissionIsGatedNotCut(t *testing.T) {
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "owner", Evidence: "q"}))
	g, _, _ = step(t, g, "w", *g.Nodes["w"].Ending, Facts{})
	g, _, _ = step(t, g, "cut-of-w", gs.Ending{Cause: "empty"}, Facts{})
	g, _, _ = step(t, g, "owner-question-of-cut-of-w", gs.Ending{Cause: "answered", Evidence: "a"}, Facts{})
	_, tr, _ := step(t, g, "resume-of-owner-question-of-cut-of-w", gs.Ending{Cause: "submitted"}, Facts{})
	if len(tr.Add) != 1 || tr.Add[0].Kind != gs.KindGateRun {
		t.Fatalf("answer resume submission: %+v", tr.Add)
	}
}

// cutFlowPolicy declares the graphwire.commandNames subset used by the
// owner-objection flow. graphwire imports graphpolicy, not the reverse.
func cutFlowPolicy(seats ...string) gs.Policy {
	return gs.NewPolicy(seats, []string{"cut", "gate", "land", "take-in", "owner-question"}, FactKinds)
}

func TestOwnerObjectionRequiresTrackedCut(t *testing.T) {
	p := cutFlowPolicy("build")
	delete(p.Tracked, "cut")
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "owner", Evidence: "q"}))
	tr, _ := Evaluate(g, Facts{})
	req := gs.TransformRequest{ItemID: g.ItemID, Base: g.Revision, Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges}
	if ref := gs.CheckTransform(g, req, p); ref == nil || ref.Reason != gs.ReasonUndeclared {
		t.Fatalf("owner objection without tracked cut: got %v, want undeclared", ref)
	}
}

func TestCutNodesPassTheStoreChecks(t *testing.T) {
	p := cutFlowPolicy("build")
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "objection", NextActor: "owner", Evidence: "q"}))
	for i := 0; i < 8; i++ {
		tr, _ := Evaluate(g, Facts{})
		if tr.Empty() {
			break
		}
		if ref := gs.CheckTransform(g, gs.TransformRequest{ItemID: "item-x", Base: g.Revision, Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges}, p); ref != nil {
			t.Fatalf("store refuses %+v: %v", tr.Add, ref)
		}
		g = apply(g, tr)
		for _, id := range g.NodeIDs() {
			n := g.Nodes[id]
			if n.CurrentState() == gs.StateFog {
				cause := gs.EndingCauses(g, n)[0]
				n.State, n.Ending = gs.StateDone, &gs.Ending{Cause: cause, Evidence: "x"}
				g.Nodes[id] = n
				break
			}
		}
	}
}

func isReady(g gs.Graph, id gs.NodeID) bool {
	for _, r := range gs.Ready(g) {
		if r == id {
			return true
		}
	}
	return false
}

func TestDesignAnswerEarlyCutAndParallelObjectorResume(t *testing.T) {
	g := designRound(gs.Ending{Cause: "answered", Evidence: "amended d.md#x at abc123"})
	f := Facts{ChangedDocumentPaths: map[gs.NodeID][]string{"design-of-w": {"docs/design/x.md"}}}
	tr, waits := Evaluate(g, f)
	if len(waits) != 0 {
		t.Fatalf("unexpected waits: %+v", waits)
	}
	g = apply(g, tr)
	re := g.Nodes["resume-of-design-of-w"]
	cut := g.Nodes["cut-of-design-of-w"]
	if re.Kind != gs.KindResume || re.Rule != "row-12" || !isReady(g, re.ID) {
		t.Fatalf("objector resume must be immediately ready in parallel: %+v ready=%v", re, gs.Ready(g))
	}
	if cut.Kind != gs.KindCut || cut.Rule != "row-27" || !isReady(g, cut.ID) {
		t.Fatalf("design cut must be ready in parallel: %+v ready=%v", cut, gs.Ready(g))
	}
	if len(cut.Assets) != 1 || cut.Assets[0] != "docs/design/x.md" {
		t.Fatalf("cut assets = %v, want [docs/design/x.md]", cut.Assets)
	}
	g, tr, _ = step(t, g, cut.ID, gs.Ending{Cause: "cut"}, f)
	gate := g.Nodes["gate-after-"+cut.ID]
	if gate.Kind != gs.KindGateRun || tr.Rule != "row-23" {
		t.Fatalf("row 23 gate = %+v rule=%q", gate, tr.Rule)
	}
	g, _, _ = step(t, g, gate.ID, gs.Ending{Cause: "pass"}, f)
	land := g.Nodes["land-after-"+gate.ID]
	if land.Kind != gs.KindLandAttempt || land.Brief != EarlyLanding {
		t.Fatalf("row 8 early land = %+v", land)
	}
	g, tr, waits = step(t, g, land.ID, gs.Ending{Cause: "landed"}, f)
	if !tr.Empty() || len(waits) != 0 {
		t.Fatalf("landed design cut should be final for the cut chain, got tr=%+v waits=%+v", tr, waits)
	}
	if again, _ := Evaluate(g, f); !again.Empty() {
		t.Fatalf("not idempotent: %+v", again)
	}
}

func TestSequentialCutSerialization(t *testing.T) {
	g := designRound(gs.Ending{Cause: "answered", Evidence: "d1"})
	f := Facts{ChangedDocumentPaths: map[gs.NodeID][]string{
		"design-of-w":                     {"docs/design/a.md"},
		"design-of-resume-of-design-of-w": {"docs/design/b.md"},
	}}
	tr, _ := Evaluate(g, f)
	g = apply(g, tr)
	// First cut starts running; objector's resume raises a second design objection.
	cut1 := g.Nodes["cut-of-design-of-w"]
	cut1.State = gs.StateFixed
	g.Nodes[cut1.ID] = cut1
	g, _, _ = step(t, g, "resume-of-design-of-w", gs.Ending{Cause: "objection", NextActor: "design", Evidence: "d.md#y"}, f)
	g, _, _ = step(t, g, "design-of-resume-of-design-of-w", gs.Ending{Cause: "answered", Evidence: "d2"}, f)

	cut2ID := gs.NodeID("cut-of-design-of-resume-of-design-of-w")
	if _, ok := g.Nodes[cut2ID]; !ok {
		t.Fatalf("second design cut not scheduled: %v", g.NodeIDs())
	}
	if isReady(g, cut2ID) {
		t.Fatalf("cut2 must wait while cut1 is running; ready=%v", gs.Ready(g))
	}
	// cut1 ends `cut` -> gate1 in fog; cut2 must still not be ready.
	g, _, _ = step(t, g, cut1.ID, gs.Ending{Cause: "cut"}, f)
	if isReady(g, cut2ID) {
		t.Fatalf("cut2 must wait while gate1 is in fog; ready=%v", gs.Ready(g))
	}
	// gate1 passes -> land1 in fog; cut2 must still not be ready.
	g, _, _ = step(t, g, "gate-after-"+cut1.ID, gs.Ending{Cause: "pass"}, f)
	if isReady(g, cut2ID) {
		t.Fatalf("cut2 must wait while land1 is in fog; ready=%v", gs.Ready(g))
	}
	// land1 lands -> now cut2 becomes ready.
	g, _, _ = step(t, g, "land-after-gate-after-"+cut1.ID, gs.Ending{Cause: "landed"}, f)
	if !isReady(g, cut2ID) {
		t.Fatalf("cut2 must become ready once cut1's landing finishes; ready=%v", gs.Ready(g))
	}
}

func TestRow26CancelsUnstartedCutsOnDeliverableSubmit(t *testing.T) {
	g := designRound(gs.Ending{Cause: "answered", Evidence: "d1"})
	f := Facts{ChangedDocumentPaths: map[gs.NodeID][]string{"design-of-w": {"docs/design/a.md"}}}
	tr, _ := Evaluate(g, f)
	g = apply(g, tr)
	if _, ok := g.Nodes["cut-of-design-of-w"]; !ok {
		t.Fatal("expected cut-of-design-of-w in fog")
	}
	g, tr, _ = step(t, g, "resume-of-design-of-w", gs.Ending{Cause: "submitted"}, f)
	if _, still := g.Nodes["cut-of-design-of-w"]; still {
		t.Fatal("row 26 must remove unstarted cut when deliverable submits")
	}
	if _, hasGate := g.Nodes["gate-after-resume-of-design-of-w"]; !hasGate {
		t.Fatal("row 4 must still add gate-after-resume-of-design-of-w")
	}
	if len(tr.Remove) != 1 || tr.Remove[0] != "cut-of-design-of-w" {
		t.Fatalf("tr.Remove = %v, want [cut-of-design-of-w]", tr.Remove)
	}
	if again, _ := Evaluate(g, f); !again.Empty() {
		t.Fatalf("not idempotent after row 26: %+v", again)
	}
}

func TestDesignCutFailuresAndRevertRouteToDesigner(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, g gs.Graph, f Facts) (gs.Graph, gs.Node)
	}{
		{
			name: "conflict",
			run: func(t *testing.T, g gs.Graph, f Facts) (gs.Graph, gs.Node) {
				g, tr, _ := step(t, g, "cut-of-design-of-w", gs.Ending{Cause: "conflict", Evidence: "docs/design/a.md"}, f)
				return g, tr.Add[0]
			},
		},
		{
			name: "gate refused",
			run: func(t *testing.T, g gs.Graph, f Facts) (gs.Graph, gs.Node) {
				g, _, _ = step(t, g, "cut-of-design-of-w", gs.Ending{Cause: "cut"}, f)
				g, tr, _ := step(t, g, "gate-after-cut-of-design-of-w", gs.Ending{Cause: "refused", Evidence: "docs check"}, f)
				return g, tr.Add[0]
			},
		},
		{
			name: "row 22 revert",
			run: func(t *testing.T, g gs.Graph, f Facts) (gs.Graph, gs.Node) {
				g, _, _ = step(t, g, "cut-of-design-of-w", gs.Ending{Cause: "cut"}, f)
				g, _, _ = step(t, g, "gate-after-cut-of-design-of-w", gs.Ending{Cause: "pass"}, f)
				landID := gs.NodeID("land-after-gate-after-cut-of-design-of-w")
				g, _, _ = step(t, g, landID, gs.Ending{Cause: "landed"}, f)
				fRev := Facts{RevertedLandings: map[gs.NodeID]string{landID: "tillr-docs failed"}}
				tr, _ := Evaluate(g, fRev)
				g = apply(g, tr)
				if tr.Rule != "row-22" || len(tr.Add) != 1 {
					t.Fatalf("row 22 tr = %+v", tr)
				}
				return g, tr.Add[0]
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := designRound(gs.Ending{Cause: "answered", Evidence: "d1"})
			f := Facts{ChangedDocumentPaths: map[gs.NodeID][]string{"design-of-w": {"docs/design/a.md"}}}
			tr, _ := Evaluate(g, f)
			g = apply(g, tr)
			g, re := tc.run(t, g, f)
			if re.Kind != gs.KindResume || re.Seat != "design" || !re.Write {
				t.Fatalf("repair resume must route to designer session: %+v", re)
			}
			if !hasEdge(g, gs.EdgeResumes, "design-of-w", re.ID) {
				t.Fatalf("repair resume must resume design-of-w: %+v", g.Edges)
			}
			g, tr, _ = step(t, g, re.ID, gs.Ending{Cause: "answered", Evidence: "fixed"}, f)
			if len(tr.Add) != 1 || tr.Add[0].Kind != gs.KindCut || tr.Rule != "row-24" {
				t.Fatalf("repaired cut submission must cut again (row 24): %+v", tr)
			}
		})
	}
}

func TestDesignCutRowsPassStoreChecks(t *testing.T) {
	p := gs.NewPolicy([]string{"build", "design"}, []string{"cut", "gate", "land", "take-in"}, FactKinds)
	g := designRound(gs.Ending{Cause: "answered", Evidence: "d1"})
	f := Facts{ChangedDocumentPaths: map[gs.NodeID][]string{"design-of-w": {"docs/design/a.md"}}}
	for _, fn := range []func(gs.Graph) (Transformation, gs.Graph){
		func(g gs.Graph) (Transformation, gs.Graph) {
			tr, _ := Evaluate(g, f)
			return tr, apply(g, tr)
		},
		func(g gs.Graph) (Transformation, gs.Graph) {
			n := g.Nodes["cut-of-design-of-w"]
			n.State, n.Ending = gs.StateDone, &gs.Ending{Cause: "cut"}
			g.Nodes[n.ID] = n
			tr, _ := Evaluate(g, f)
			return tr, apply(g, tr)
		},
		func(g gs.Graph) (Transformation, gs.Graph) {
			n := g.Nodes["gate-after-cut-of-design-of-w"]
			n.State, n.Ending = gs.StateDone, &gs.Ending{Cause: "pass"}
			g.Nodes[n.ID] = n
			tr, _ := Evaluate(g, f)
			return tr, apply(g, tr)
		},
		func(g gs.Graph) (Transformation, gs.Graph) {
			n := g.Nodes["land-after-gate-after-cut-of-design-of-w"]
			n.State, n.Ending = gs.StateDone, &gs.Ending{Cause: "landed"}
			g.Nodes[n.ID] = n
			tr, _ := Evaluate(g, Facts{RevertedLandings: map[gs.NodeID]string{n.ID: "check failed"}})
			return tr, apply(g, tr)
		},
	} {
		tr, next := fn(g)
		if ref := gs.CheckTransform(g, gs.TransformRequest{
			ItemID: "item-x", Base: g.Revision, Rule: tr.Rule, Facts: tr.Facts,
			Add: tr.Add, AddEdges: tr.AddEdges, Remove: tr.Remove, RemoveEdges: tr.RemoveEdges,
		}, p); ref != nil {
			t.Fatalf("store refused %+v: %v", tr, ref)
		}
		g = next
	}
}
