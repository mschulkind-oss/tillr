package graphpolicy

import (
	"fmt"
	"testing"

	gs "github.com/mschulkind-oss/tillr/graphstore"
)

// TestRefusalReturnsAreUncountedAcrossCycles: rows 5, 6 and 9 add a resume of the producer
// with the output on every cycle; no cycle count changes the answer. Each cycle's output
// differs, so none is an identical repeat (row 19, tested in repeat_test.go).
func TestRefusalReturnsAreUncountedAcrossCycles(t *testing.T) {
	endings := []struct {
		kind gs.Kind
		end  gs.Ending
		rule string
	}{
		{gs.KindGateRun, gs.Ending{Cause: "refused", Evidence: "gate out"}, "row-9"},
		{gs.KindWork, gs.Ending{Cause: "refused-by-check", Evidence: "check out"}, "row-5"},
		{gs.KindWork, gs.Ending{Cause: "missing-output", Evidence: "report"}, "row-6"},
	}
	for _, e := range endings {
		g := graphOf(ended("w0", gs.KindWork, gs.Ending{Cause: "submitted"}))
		last := gs.NodeID("w0")
		for cycle := 0; cycle < 12; cycle++ {
			id := fmt.Sprintf("n%d", cycle)
			end := e.end
			end.Evidence = fmt.Sprintf("%s (cycle %d)", e.end.Evidence, cycle)
			n := ended(id, e.kind, end)
			n.State = gs.StateDone
			g.Nodes[n.ID] = n
			g.Edges = append(g.Edges, gs.Edge{Type: gs.EdgeAfter, From: last, To: n.ID})
			tr, waits := Evaluate(g, Facts{})
			want := gs.NodeID("resume-of-" + id)
			if len(waits) != 0 || tr.Rule != e.rule {
				t.Fatalf("%s cycle %d: rule %q waits %v", e.rule, cycle, tr.Rule, waits)
			}
			var got gs.Node
			for _, a := range tr.Add {
				if a.ID == want {
					got = a
				}
			}
			if got.Kind != gs.KindResume || got.Brief == "" {
				t.Fatalf("%s cycle %d: no resume carrying the output: %+v", e.rule, cycle, tr.Add)
			}
			g = apply(g, tr)
			r := g.Nodes[want]
			r.State = gs.StateDone
			r.Ending = &gs.Ending{Cause: "submitted"}
			g.Nodes[want] = r
			last = want
		}
	}
}

// TestGateRefusalWithTrunkMovedSplicesTakeInAheadOfResume is the D-GP18 graph state.
func TestGateRefusalWithTrunkMovedSplicesTakeInAheadOfResume(t *testing.T) {
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), ended("g", gs.KindGateRun, gs.Ending{Cause: "refused", Evidence: "out"}))
	tr, _ := Evaluate(g, Facts{TrunkMoved: true})
	g = apply(g, tr)
	take, ok := g.Nodes["take-in-before-resume-of-g"]
	if !ok || take.Kind != gs.KindTakeIn {
		t.Fatalf("no take-in: %v", g.NodeIDs())
	}
	found := false
	for _, e := range g.Edges {
		if e.Type == gs.EdgeAfter && e.From == take.ID && e.To == "resume-of-g" {
			found = true
		}
	}
	if !found {
		t.Fatalf("take-in is not ahead of the resume: %+v", g.Edges)
	}
	if again, _ := Evaluate(g, Facts{TrunkMoved: true}); !again.Empty() {
		t.Fatalf("not idempotent: %+v", again.Add)
	}
}
