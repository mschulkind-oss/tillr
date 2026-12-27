package graphpolicy

import (
	"strings"
	"testing"

	gs "github.com/mschulkind-oss/tillr/graphstore"
)

// alternating builds the chain of a producer that fails twice on the gate: the submitted
// work W, then gate refusals each answered by a resume of W, with the refusal outputs in
// order. Every refusal but the last is answered, so the last is the ending under test.
func alternating(outputs ...string) gs.Graph {
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}))
	prev := gs.NodeID("w")
	for i, out := range outputs {
		gID := gs.NodeID("g" + string(rune('0'+i)))
		gn := ended(string(gID), gs.KindGateRun, gs.Ending{Cause: "refused", Evidence: out})
		gn.State = gs.StateDone
		g.Nodes[gID] = gn
		g.Edges = append(g.Edges, gs.Edge{Type: gs.EdgeAfter, From: prev, To: gID})
		if i == len(outputs)-1 {
			break
		}
		rID := gs.NodeID("r" + string(rune('0'+i)))
		r := gs.Node{ID: rID, Kind: gs.KindResume, Seat: "build", Write: true, Rule: "row-9", State: gs.StateDone, Ending: &gs.Ending{Cause: "submitted"}}
		g.Nodes[rID] = r
		g.Edges = append(g.Edges,
			gs.Edge{Type: gs.EdgeAfter, From: gID, To: rID},
			gs.Edge{Type: gs.EdgeResumes, From: "w", To: rID},
		)
		prev = rID
	}
	return g
}

func TestIdenticalRepeatOfAnEarlierEndingRoutesToDiagnosis(t *testing.T) {
	// The gate refuses with output A, then B, then A again: the third is the repeat.
	g := alternating("out A", "out B", "out A")
	tr, waits := Evaluate(g, Facts{})
	if len(waits) != 0 {
		t.Fatalf("waits = %+v", waits)
	}
	if !hasAddedNode(tr, "diagnose-of-g2") || hasAddedNode(tr, "resume-of-g2") {
		t.Fatalf("added %+v, want a diagnosis in place of the resume", tr.Add)
	}
	d := lastNode(apply(g, tr), "diagnose-of-g2")
	if d.Kind != gs.KindDesignAnswer || d.Seat != "design" || d.Rule != "row-19" {
		t.Fatalf("diagnosis = %+v", d)
	}
	if tr.Rule != "row-19" {
		t.Fatalf("rule = %q", tr.Rule)
	}
}

func TestChangedOutputIsNotARepeatAndResumes(t *testing.T) {
	g := alternating("out A", "out B", "out C")
	tr, _ := Evaluate(g, Facts{})
	if !hasAddedNode(tr, "resume-of-g2") || hasAddedNode(tr, "diagnose-of-g2") {
		t.Fatalf("added %+v, want the ordinary row-9 resume", tr.Add)
	}
}

func TestBackendClosedNeverRepeats(t *testing.T) {
	// Two backend closings in a row carry no key: each moves the node, uncounted.
	w := claimedOn(ended("w", gs.KindWork, gs.Ending{Cause: "backend-closed", Evidence: "quota"}), "b1")
	g := graphOf(w)
	f := Facts{NextBackend: map[string]string{"build": "b2"}}
	tr, _ := Evaluate(g, f)
	g = apply(g, tr)
	m := g.Nodes["move-of-w"]
	m.State = gs.StateDone
	m.Ending = &gs.Ending{Cause: "backend-closed", Evidence: "quota"}
	g.Nodes["move-of-w"] = m
	tr, _ = Evaluate(g, f)
	if tr.Rule == "row-19" || !hasAddedNode(tr, "move-of-move-of-w") {
		t.Fatalf("second closing: rule %q added %+v, want a further move", tr.Rule, tr.Add)
	}
}

func TestIdenticalJoinConflictRoutesToDiagnosis(t *testing.T) {
	// A join conflicts on the same paths twice across a resume of the writer.
	conflict := "CONFLICT (content): Merge conflict in a.go"
	g := graphOf(
		ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}),
		ended("j1", gs.KindJoin, gs.Ending{Cause: "conflict", Evidence: conflict}),
		gs.Node{ID: "r", Kind: gs.KindResume, Seat: "build", Write: true, Rule: "row-11", State: gs.StateDone, Ending: &gs.Ending{Cause: "submitted"}},
		ended("j2", gs.KindJoin, gs.Ending{Cause: "conflict", Evidence: conflict}),
	)
	g.Edges = append(g.Edges, gs.Edge{Type: gs.EdgeResumes, From: "w", To: "r"})
	tr, waits := Evaluate(g, Facts{})
	if len(waits) != 0 || !hasAddedNode(tr, "diagnose-of-j2") {
		t.Fatalf("added %+v waits %+v, want a diagnosis of the join", tr.Add, waits)
	}
}

func TestDiagnosisRepeatingAnEarlierInstructionIsMissingOutput(t *testing.T) {
	g := alternating("out A", "out B", "out A")
	tr, _ := Evaluate(g, Facts{})
	g = apply(g, tr)
	// The diagnosing design answer ends answered with instruction X.
	d := g.Nodes["diagnose-of-g2"]
	d.State, d.Ending = gs.StateDone, &gs.Ending{Cause: "answered", Evidence: "retry with the new plan"}
	g.Nodes["diagnose-of-g2"] = d
	tr, _ = Evaluate(g, Facts{})
	if !hasAddedNode(tr, "resume-of-diagnose-of-g2") {
		t.Fatalf("a distinct instruction did not resume the producer: %+v", tr.Add)
	}
	// The instruction goes to the session that last wrote: the resume r1, not the work w.
	if !hasEdge(apply(g, tr), gs.EdgeResumes, "r1", "resume-of-diagnose-of-g2") {
		t.Fatalf("the instruction went to the wrong session: %+v", apply(g, tr).Edges)
	}

	// A second diagnosis answered with the same instruction is missing-output: the
	// diagnosing session is told which instruction it repeats. The second diagnosis is
	// wired after the first, so the first is in its chain.
	g2 := apply(g, tr)
	dup := gs.Node{ID: "dup", Kind: gs.KindDesignAnswer, Seat: "design", Write: true, Rule: "row-19", State: gs.StateDone,
		Ending: &gs.Ending{Cause: "answered", Evidence: "retry with the new plan"}, Premises: premiseOf("diagnose-of-g2")}
	g3 := g2.Clone()
	g3.Nodes["dup"] = dup
	g3.Edges = append(g3.Edges, gs.Edge{Type: gs.EdgeAfter, From: "diagnose-of-g2", To: "dup"})
	tr3, _ := Evaluate(g3, Facts{})
	if !hasAddedNode(tr3, "resume-of-dup") {
		t.Fatalf("a repeated instruction did not return to the diagnosing session: %+v", tr3.Add)
	}
	if got := lastNode(apply(g3, tr3), "resume-of-dup"); !strings.Contains(got.Brief, "repeats an earlier one") || got.Seat != "design" {
		t.Fatalf("missing-output resume = %+v", got)
	}
}

func TestEndingKeyIgnoresRunAndTimeNoise(t *testing.T) {
	a := gs.Node{Ending: &gs.Ending{Cause: "refused", Evidence: "2026-12-27T10:00:00Z go test failed in 3s\n  abc"}}
	b := gs.Node{Ending: &gs.Ending{Cause: "refused", Evidence: "2026-12-28T11:30:00Z go test failed in 9s\n  abc"}}
	if endingKey(a) == "" || endingKey(a) != endingKey(b) {
		t.Fatalf("keys differ across timestamps and durations: %q vs %q", endingKey(a), endingKey(b))
	}
	c := gs.Node{Ending: &gs.Ending{Cause: "refused", Evidence: "go vet failed"}}
	if endingKey(a) == endingKey(c) {
		t.Fatal("different failures share a key")
	}
	if endingKey(gs.Node{Ending: &gs.Ending{Cause: "backend-closed", Evidence: "quota"}}) != "" {
		t.Fatal("backend-closed has an evidence key")
	}
}
