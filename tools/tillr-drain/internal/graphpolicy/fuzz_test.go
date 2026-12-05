package graphpolicy

import (
	"reflect"
	"testing"

	gs "github.com/mschulkind-oss/tillr/graphstore"
)

// The fuzzer below drives pure in-memory sequences of stated node endings through
// Evaluate and the graphstore fog checks. It opens no store, reads no file and runs
// no command, so the saved corpus under testdata/fuzz runs in milliseconds under an
// ordinary go test.

const fuzzMaxSteps = 48

var fuzzWaitReasons = map[string]bool{
	WaitBackend: true, WaitItem: true, WaitCheck: true, WaitOwner: true, WaitIntake: true, WaitTooling: true,
}

// fuzzFacts reads a byte as a set of facts.
func fuzzFacts(b byte) Facts {
	f := Facts{}
	if b&1 != 0 {
		f.RedChecks = map[string]string{"go-test": "mechanic"}
	}
	if b&2 != 0 {
		f.NextBackend = map[string]string{"build": "other", "design": "other", "rewrite": "other"}
	}
	if b&4 != 0 {
		f.OwnerRelease = "go-test"
	}
	if b&8 != 0 {
		f.QuestionsAnswered = []string{"e"}
	}
	f.TrunkMoved = b&16 != 0
	return f
}

// fuzzTemplate picks the item's template from a byte.
func fuzzTemplate(b byte) Template {
	w := gs.Node{ID: "w", Kind: gs.KindWork, Seat: "build", Write: true}
	switch b % 3 {
	case 1:
		return Template{
			Nodes: []gs.Node{w, {ID: "j", Kind: gs.KindJudge, Seat: "build"}},
			Edges: []gs.Edge{{Type: gs.EdgeAfter, From: "w", To: "j"}},
		}
	case 2:
		return Template{
			Nodes: []gs.Node{w, {ID: "c", Kind: gs.KindCommand, Command: "gate"}},
			Edges: []gs.Edge{{Type: gs.EdgeAfter, From: "w", To: "c"}},
		}
	}
	return Template{Nodes: []gs.Node{w}}
}

var fuzzActors = []string{"design", "owner", "tooling", "item-b"}

// fuzzApply checks tr against the graphstore refusals and applies it.
func fuzzApply(t *testing.T, g gs.Graph, tr Transformation, p gs.Policy) gs.Graph {
	t.Helper()
	req := gs.TransformRequest{ItemID: g.ItemID, Base: g.Revision, Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges, Remove: tr.Remove, RemoveEdges: tr.RemoveEdges}
	if ref := gs.CheckTransform(g, req, p); ref != nil {
		t.Fatalf("graphstore refused the policy's transformation %+v: %v", tr, ref)
	}
	return gs.ApplyTransform(g, req)
}

// fuzzFog fails when a node that was started or done changed.
func fuzzFog(t *testing.T, before, after gs.Graph) {
	t.Helper()
	for id, n := range before.Nodes {
		if n.CurrentState() == gs.StateFog {
			continue
		}
		if got, ok := after.Nodes[id]; !ok || !reflect.DeepEqual(n, got) {
			t.Fatalf("node %s was %s and changed: before %+v after %+v", id, n.CurrentState(), n, got)
		}
	}
}

// fuzzCheck asserts idempotence and non-terminal progress on g.
func fuzzCheck(t *testing.T, g gs.Graph, f Facts) {
	t.Helper()
	before := g.Clone()
	tr, waits := Evaluate(g, f)
	if !reflect.DeepEqual(g, before) {
		t.Fatal("Evaluate changed its graph")
	}
	if !tr.Empty() {
		t.Fatalf("not idempotent: post-apply graph still gets %+v", tr)
	}
	for _, w := range waits {
		if !fuzzWaitReasons[w.Reason] || w.Mover == "" {
			t.Fatalf("wait %+v names no executable mover", w)
		}
	}
	if !gs.Finished(g) && len(gs.Ready(g)) == 0 && len(waits) == 0 {
		t.Fatalf("non-terminal graph has no ready node and no wait: %+v", g.Nodes)
	}
}

func FuzzFogOfWar(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0})
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, script []byte) {
		if len(script) == 0 {
			return
		}
		p := gs.NewPolicy([]string{"build", "design", RewriteSeat}, []string{"gate", "land", "take-in"}, FactKinds)
		facts := fuzzFacts(0)
		if len(script) > 1 {
			facts = fuzzFacts(script[1])
		}
		g := gs.NewGraph("item-x")
		var finding string
		if script[0]&0x80 != 0 {
			finding = "prose"
		}
		seed := Seed(g, Facts{IntakeFinding: finding}, fuzzTemplate(script[0]))
		g = fuzzApply(t, g, seed, p)
		fuzzCheck(t, g, facts)

		for i := 2; i+2 < len(script) && i < 3*fuzzMaxSteps; i += 3 {
			ready := gs.Ready(g)
			if len(ready) == 0 {
				break
			}
			id := ready[int(script[i])%len(ready)]
			node := g.Nodes[id]
			causes := gs.EndingCauses(g, node)
			if len(causes) == 0 {
				t.Fatalf("node %s of kind %s has no ending causes", id, node.Kind)
			}
			b := script[i+1]
			end := gs.Ending{Cause: causes[int(b)%len(causes)], Evidence: "e"}
			if end.Cause == "objection" {
				end.NextActor = fuzzActors[int(b>>4)%len(fuzzActors)]
			}
			facts = fuzzFacts(script[i+2])

			claim := gs.ClaimRequest{ItemID: g.ItemID, NodeID: id, Base: g.Revision, By: "w"}
			if ref := gs.CheckClaim(g, claim, nil); ref != nil {
				t.Fatalf("claim of ready node %s refused: %v", id, ref)
			}
			g = gs.ApplyClaim(g, claim)
			er := gs.EndRequest{ItemID: g.ItemID, NodeID: id, Ending: end}
			if ref := gs.CheckEnd(g, er); ref != nil {
				t.Fatalf("ending %+v of %s refused: %v", end, id, ref)
			}
			g = gs.ApplyEnd(g, er)

			tr, _ := Evaluate(g, facts)
			before := g.Clone()
			g = fuzzApply(t, g, tr, p)
			fuzzFog(t, before, g)
			fuzzCheck(t, g, facts)
			if t.Failed() {
				return
			}
		}
	})
}
