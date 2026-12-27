package graphpolicy

import (
	"strings"
	"testing"

	gs "github.com/mschulkind-oss/tillr/graphstore"
)

// claimedOn is n with a claim that recorded backend (the scheduler's choice, Section 3.2).
func claimedOn(n gs.Node, backend string) gs.Node {
	n.Claim = &gs.ClaimRecord{By: "drain", Chosen: gs.Chosen{Seat: n.Seat, Backend: backend}, Revision: 1}
	return n
}

// fogResume is a fog resume of resumed, wired after after.
func fogResume(g gs.Graph, id, after, resumed gs.NodeID) gs.Graph {
	g.Nodes[id] = gs.Node{ID: id, Kind: gs.KindResume, Seat: "build", Write: true, Brief: "carry on", Rule: "row-9", Premises: premiseOf(after)}
	g.Edges = append(g.Edges,
		gs.Edge{Type: gs.EdgeAfter, From: after, To: id},
		gs.Edge{Type: gs.EdgeResumes, From: resumed, To: id},
	)
	return g
}

// policyFor declares the seats and facts the policy's own transformations name.
func policyFor() gs.Policy {
	return gs.NewPolicy([]string{"build", "design", "review"}, []string{"gate", "land", "take-in", "cut"}, FactKinds)
}

func TestRowSixteenMovesTheEndedNodeOnAnotherBackend(t *testing.T) {
	w := claimedOn(ended("w", gs.KindWork, gs.Ending{Cause: "backend-closed", Evidence: "quota"}), "b1")
	w.Brief = "write the parser"
	g := graphOf(w)
	tr, waits := Evaluate(g, Facts{NextBackend: map[string]string{"build": "b2"}})
	if len(waits) != 0 {
		t.Fatalf("waits = %+v, want none", waits)
	}
	move := lastNode(apply(g, tr), "move-of-w")
	if move.Kind != gs.KindBackendMove || move.Brief != "write the parser" || move.Seat != "build" || !move.Write {
		t.Fatalf("move = %+v, want the ended node's seat, write access and brief", move)
	}
	if move.Rule != "row-16" || tr.Rule != "row-16" {
		t.Fatalf("rule = %q / %q", move.Rule, tr.Rule)
	}
	if !hasEdge(apply(g, tr), gs.EdgeResumes, "w", "move-of-w") {
		t.Fatal("move does not continue the ended node's session")
	}
	// The move reads as the kind it continues, so its endings are a work node's.
	after := apply(g, tr)
	if got := gs.EndingCauses(after, move); len(got) != len(gs.EndingCauses(g, g.Nodes["w"])) {
		t.Fatalf("move endings = %v", got)
	}
}

func TestRowSixteenResumesWhenTheClosedBackendHasReopened(t *testing.T) {
	g := graphOf(claimedOn(ended("w", gs.KindWork, gs.Ending{Cause: "backend-closed"}), "b1"))
	tr, waits := Evaluate(g, Facts{NextBackend: map[string]string{"build": "b1"}})
	if len(waits) != 0 {
		t.Fatalf("waits = %+v", waits)
	}
	if !hasAddedNode(tr, "resume-of-w") {
		t.Fatalf("no resume added: %+v", tr.Add)
	}
	if n := lastNode(apply(g, tr), "resume-of-w"); n.Kind != gs.KindResume {
		t.Fatalf("resume kind = %s", n.Kind)
	}
}

func TestRowSixteenWaitNamesTheBackendAndItsReopening(t *testing.T) {
	g := graphOf(claimedOn(ended("w", gs.KindWork, gs.Ending{Cause: "backend-closed"}), "b1"))
	for _, c := range []struct {
		name, reopen, want string
	}{
		{"stated", "2026-12-28T09:00:00Z", "the reopening of backend b1 at 2026-12-28T09:00:00Z"},
		{"unstated", "", "the reopening of backend b1; no time was given"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tr, waits := Evaluate(g, Facts{BackendReopens: map[string]string{"b1": c.reopen}})
			if !tr.Empty() {
				t.Fatalf("added %+v, want only a wait", tr.Add)
			}
			if len(waits) != 1 || waits[0].Reason != WaitBackend || waits[0].Mover != c.want {
				t.Fatalf("waits = %+v, want mover %q", waits, c.want)
			}
		})
	}
}

func TestRowSixteenWithNoRecordedBackendNamesTheSeat(t *testing.T) {
	// An imported run has no claim, so the backend that closed is not known.
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "backend-closed"}))
	_, waits := Evaluate(g, Facts{BackendReopens: map[string]string{"b1": "x"}})
	if len(waits) != 1 || waits[0].Reason != WaitBackend {
		t.Fatalf("waits = %+v", waits)
	}
	if !strings.Contains(waits[0].Mover, "seat build") || !strings.Contains(waits[0].Mover, "not recorded") {
		t.Fatalf("mover = %q, want the seat named and the backend said to be unrecorded", waits[0].Mover)
	}
}

func TestRowSeventeenWaitsOnAReadyResumeOnAClosedBackend(t *testing.T) {
	g := graphOf(claimedOn(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), "b1"))
	g = fogResume(g, "r", "w", "w")
	f := Facts{BackendReopens: map[string]string{"b1": "2026-12-28T09:00:00Z"}}
	_, waits := Evaluate(g, f)
	if len(waits) != 1 || waits[0].Reason != WaitBackend || waits[0].Node != "r" {
		t.Fatalf("waits = %+v, want one backend wait on r", waits)
	}
	if !strings.Contains(waits[0].Mover, "backend b1 at 2026-12-28T09:00:00Z") {
		t.Fatalf("mover = %q", waits[0].Mover)
	}
	// The waiting resume gets no take-in, even with the trunk moved.
	f.TrunkMoved = true
	tr, _ := Evaluate(g, f)
	if hasAddedNode(tr, "take-in-before-r") {
		t.Fatalf("a take-in was added for the resume that waits: %+v", tr.Add)
	}
}

func TestRowSeventeenCoversAResumeAddedInTheSameCall(t *testing.T) {
	// A gate refusal adds row 9's resume of the producer, whose claim names a closed backend.
	g := graphOf(claimedOn(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), "b1"), ended("g", gs.KindGateRun, gs.Ending{Cause: "refused", Evidence: "out"}))
	tr, waits := Evaluate(g, Facts{BackendReopens: map[string]string{"b1": ""}})
	if !hasAddedNode(tr, "resume-of-g") {
		t.Fatalf("no resume added: %+v", tr.Add)
	}
	if len(waits) != 1 || waits[0].Node != "resume-of-g" || waits[0].Reason != WaitBackend {
		t.Fatalf("waits = %+v, want the same-call resume to wait", waits)
	}
	if !strings.Contains(tr.Rule, "row-17") || !strings.Contains(tr.Rule, "row-9") {
		t.Fatalf("rule = %q", tr.Rule)
	}
	if ref := gs.CheckTransform(g, gs.TransformRequest{ItemID: "item-x", Base: g.Revision, Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges}, policyFor()); ref != nil {
		t.Fatalf("store refuses the transformation: %v", ref)
	}
}

func TestRowSeventeenDoesNotApplyWithoutARecordedBackendOrWhenOpen(t *testing.T) {
	// No claim on the session's node: the backend is not known, so no wait.
	g := fogResume(graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"})), "r", "w", "w")
	if _, waits := Evaluate(g, Facts{BackendReopens: map[string]string{"b1": ""}}); len(waits) != 0 {
		t.Fatalf("waits = %+v with no recorded backend", waits)
	}
	// A recorded backend that is open is no wait.
	g = fogResume(graphOf(claimedOn(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), "b1")), "r", "w", "w")
	if _, waits := Evaluate(g, Facts{}); len(waits) != 0 {
		t.Fatalf("waits = %+v with the backend open", waits)
	}
	// A resume not yet ready (its predecessor is still in fog) is not waited on.
	g = graphOf(claimedOn(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), "b1"))
	g.Nodes["x"] = gs.Node{ID: "x", Kind: gs.KindWork, Seat: "build"}
	g.Edges = append(g.Edges, gs.Edge{Type: gs.EdgeAfter, From: "x", To: "r"})
	g = fogResume(g, "r", "w", "w")
	if _, waits := Evaluate(g, Facts{BackendReopens: map[string]string{"b1": ""}}); len(waits) != 0 {
		t.Fatalf("waits = %+v for a resume that is not ready", waits)
	}
}

func TestRowEighteenReplacesAnUnavailableResumeWithAMove(t *testing.T) {
	g := graphOf(claimedOn(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), "b1"))
	g = fogResume(g, "r", "w", "w")
	f := Facts{SessionUnavailable: map[gs.NodeID]string{"w": "transcript gone"}, BackendReopens: map[string]string{"b1": ""}}
	tr, waits := Evaluate(g, f)
	if len(waits) != 0 {
		t.Fatalf("waits = %+v; row 18 takes precedence over row 17", waits)
	}
	after := apply(g, tr)
	if _, ok := after.Nodes["r"]; ok {
		t.Fatal("the unavailable resume is still in the graph")
	}
	move, ok := after.Nodes["move-of-r"]
	if !ok || move.Kind != gs.KindBackendMove || move.Brief != "carry on" || move.Seat != "build" || !move.Write {
		t.Fatalf("move = %+v, want the resume's brief, seat and write access", move)
	}
	if !hasEdge(after, gs.EdgeAfter, "w", "move-of-r") || !hasEdge(after, gs.EdgeResumes, "w", "move-of-r") {
		t.Fatalf("move edges = %+v, want the resume's edges", after.Edges)
	}
	if ref := gs.CheckTransform(g, gs.TransformRequest{ItemID: "item-x", Base: g.Revision, Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges, Remove: tr.Remove, RemoveEdges: tr.RemoveEdges}, policyFor()); ref != nil {
		t.Fatalf("store refuses the replacement: %v", ref)
	}
	if again, _ := Evaluate(after, f); !again.Empty() {
		t.Fatalf("not idempotent: %+v", again.Add)
	}
}

func TestRowEighteenCoversAResumeAddedInTheSameCall(t *testing.T) {
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), ended("g", gs.KindGateRun, gs.Ending{Cause: "refused", Evidence: "out"}))
	f := Facts{SessionUnavailable: map[gs.NodeID]string{"w": "transcript gone"}}
	tr, _ := Evaluate(g, f)
	if hasAddedNode(tr, "resume-of-g") {
		t.Fatalf("the same-call resume was added rather than replaced: %+v", tr.Add)
	}
	if !hasAddedNode(tr, "move-of-resume-of-g") {
		t.Fatalf("no move in its place: %+v", tr.Add)
	}
	if len(tr.Remove) != 0 {
		t.Fatalf("removes %v, but the resume was never stored", tr.Remove)
	}
	after := apply(g, tr)
	if !hasEdge(after, gs.EdgeAfter, "g", "move-of-resume-of-g") || !hasEdge(after, gs.EdgeResumes, "w", "move-of-resume-of-g") {
		t.Fatalf("edges = %+v", after.Edges)
	}
	if ref := gs.CheckTransform(g, gs.TransformRequest{ItemID: "item-x", Base: g.Revision, Rule: tr.Rule, Facts: tr.Facts, Add: tr.Add, AddEdges: tr.AddEdges}, policyFor()); ref != nil {
		t.Fatalf("store refuses the transformation: %v", ref)
	}
}

func TestBackendMoveTakesTheKindItContinues(t *testing.T) {
	// A judge whose backend closed is moved as a judge: its passing ending wires a gate run.
	j := claimedOn(ended("j", gs.KindJudge, gs.Ending{Cause: "backend-closed"}), "b1")
	g := graphOf(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), j)
	tr, _ := Evaluate(g, Facts{NextBackend: map[string]string{"build": "b2"}})
	if !hasAddedNode(tr, "move-of-j") {
		t.Fatalf("no move of the judge: %+v", tr.Add)
	}
	g2 := apply(g, tr)
	g2.Nodes["move-of-j"] = withEnding(g2.Nodes["move-of-j"], gs.Ending{Cause: "pass"})
	tr2, _ := Evaluate(g2, Facts{})
	if !hasAddedNode(tr2, "gate-after-move-of-j") {
		t.Fatalf("a passing judge move did not wire a gate run: %+v", tr2.Add)
	}
}

// TestBackendMoveEndingsAreAnswered covers the endings of a backend move: each one the
// move of a node may end with is answered by a node or a wait that names its mover, and
// never by the tooling wait of a missing rule.
func TestBackendMoveEndingsAreAnswered(t *testing.T) {
	origins := []gs.Kind{gs.KindWork, gs.KindRewrite, gs.KindTriage, gs.KindDesignAnswer, gs.KindJudge}
	for _, k := range origins {
		origin := claimedOn(ended("o", k, gs.Ending{Cause: "backend-closed"}), "b1")
		origin.Seat = "build"
		g := graphOf(origin)
		g.Nodes["m"] = gs.Node{ID: "m", Kind: gs.KindBackendMove, Seat: "build", Write: origin.Write, Rule: "row-16", State: gs.StateDone}
		g.Edges = append(g.Edges, gs.Edge{Type: gs.EdgeAfter, From: "o", To: "m"}, gs.Edge{Type: gs.EdgeResumes, From: "o", To: "m"})
		for _, cause := range gs.EndingCauses(g, g.Nodes["m"]) {
			if cause == "backend-closed" {
				continue // a move that closes again is answered as its origin is, by row 16
			}
			m := withEnding(g.Nodes["m"], gs.Ending{Cause: cause, Evidence: "e", NextActor: "owner"})
			gg := g.Clone()
			gg.Nodes["m"] = m
			tr, waits := Evaluate(gg, Facts{})
			for _, w := range waits {
				if w.Reason == WaitTooling {
					t.Errorf("%s moved, ending %s: tooling wait %+v", k, cause, w)
				}
			}
			if !tr.Empty() {
				if again, _ := Evaluate(apply(gg, tr), Facts{}); !again.Empty() {
					t.Errorf("%s moved, ending %s: not idempotent: %+v", k, cause, again.Add)
				}
			}
		}
	}
}

func hasAddedNode(tr Transformation, id gs.NodeID) bool {
	for _, a := range tr.Add {
		if a.ID == id {
			return true
		}
	}
	return false
}

func withEnding(n gs.Node, e gs.Ending) gs.Node {
	n.Ending = &e
	n.State = gs.StateDone
	return n
}
