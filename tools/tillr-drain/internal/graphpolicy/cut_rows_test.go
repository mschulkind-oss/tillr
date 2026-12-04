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

func TestCutNodesPassTheStoreChecks(t *testing.T) {
	p := gs.NewPolicy([]string{"build"}, []string{"cut", "gate", "land", "take-in", "owner-question"}, FactKinds)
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
