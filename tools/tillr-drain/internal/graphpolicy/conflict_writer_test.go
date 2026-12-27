package graphpolicy

import (
	"strings"
	"testing"

	gs "github.com/mschulkind-oss/tillr/graphstore"
)

// claimed marks a node as claimed at revision rev, the record row 11 orders writers by.
func claimed(n gs.Node, rev int64) gs.Node {
	n.Claim = &gs.ClaimRecord{By: "test", Revision: rev}
	return n
}

// conflictFixture is w1 -> w2 -> t: the take-in t ended conflict, and its nearest graph
// edge leads to w2, the later writer.
func conflictFixture() gs.Graph {
	return graphOf(
		claimed(ended("w1", gs.KindWork, gs.Ending{Cause: "submitted"}), 2),
		claimed(ended("w2", gs.KindWork, gs.Ending{Cause: "submitted"}), 5),
		ended("t", gs.KindTakeIn, gs.Ending{Cause: "conflict", Evidence: "a.go"}),
	)
}

// resumeSource is the node the resume of t resumes: the Resumes edge into it.
func resumeSource(g gs.Graph, to gs.NodeID) (gs.NodeID, bool) {
	for _, e := range g.Edges {
		if e.Type == gs.EdgeResumes && e.To == to {
			return e.From, true
		}
	}
	return "", false
}

func TestRowElevenResumesListedWriterNotNearestEdge(t *testing.T) {
	// w2 is nearest to t but did not touch the conflicting paths; w1 did.
	f := Facts{ConflictWriters: map[gs.NodeID][]gs.NodeID{"t": {"w1"}}}
	tr, waits := Evaluate(conflictFixture(), f)
	if len(waits) != 0 || tr.Rule != "row-11" || len(tr.Add) != 1 {
		t.Fatalf("tr = %+v waits = %+v", tr, waits)
	}
	r := tr.Add[0]
	if r.ID != "resume-of-t" || r.Kind != gs.KindResume || r.Brief != "a.go" {
		t.Fatalf("resume = %+v", r)
	}
	if !contains(tr.Facts, "conflict-writers") {
		t.Fatalf("facts = %v, want conflict-writers named", tr.Facts)
	}
	g := apply(conflictFixture(), tr)
	if src, ok := resumeSource(g, r.ID); !ok || src != "w1" {
		t.Fatalf("resume resumes %q (ok=%v), want w1", src, ok)
	}
}

func TestRowElevenPicksHighestClaimRevisionAmongListed(t *testing.T) {
	// Both listed; w2 has the higher claim revision, so it is the session resumed.
	f := Facts{ConflictWriters: map[gs.NodeID][]gs.NodeID{"t": {"w1", "w2"}}}
	tr, _ := Evaluate(conflictFixture(), f)
	g := apply(conflictFixture(), tr)
	if src, ok := resumeSource(g, "resume-of-t"); !ok || src != "w2" {
		t.Fatalf("resume resumes %q (ok=%v), want w2", src, ok)
	}
}

func TestRowElevenIgnoresUnusableListedNodes(t *testing.T) {
	// Each listed id is unusable in one way; with none usable the nearest earlier writer
	// (w2, via the take-in's edge) is resumed and the brief says the writer was not recorded.
	g := conflictFixture()
	unclaimed := g.Nodes["w1"]
	unclaimed.Claim = nil
	g.Nodes["w1"] = unclaimed
	readOnly := g.Nodes["w2"]
	readOnly.Write = false
	g.Nodes["w2"] = readOnly
	for _, tc := range []struct {
		name   string
		listed []gs.NodeID
	}{
		{"empty", nil},
		{"missing", []gs.NodeID{"gone"}},
		{"unclaimed", []gs.NodeID{"w1"}},
		{"not-write", []gs.NodeID{"w2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Facts{ConflictWriters: map[gs.NodeID][]gs.NodeID{"t": tc.listed}}
			tr, waits := Evaluate(g, f)
			if len(waits) != 0 || len(tr.Add) != 1 {
				t.Fatalf("tr = %+v waits = %+v", tr, waits)
			}
			r := tr.Add[0]
			if !strings.HasSuffix(r.Brief, "the writer of these paths was not recorded") {
				t.Fatalf("brief = %q, want the not-recorded line", r.Brief)
			}
			if contains(tr.Facts, "conflict-writers") {
				t.Fatalf("facts = %v name conflict-writers without a usable writer", tr.Facts)
			}
			applied := apply(g, tr)
			if src, ok := resumeSource(applied, r.ID); !ok || src != "w2" {
				t.Fatalf("resume resumes %q (ok=%v), want the nearest earlier writer w2", src, ok)
			}
		})
	}
}

func TestRowElevenDesignAnswerWriterThenGateAfterAnsweredResume(t *testing.T) {
	d := claimed(ended("d", gs.KindDesignAnswer, gs.Ending{Cause: "answered"}), 7)
	d.Seat, d.Write = "design", true
	g := graphOf(
		claimed(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), 1),
		d,
		ended("t", gs.KindTakeIn, gs.Ending{Cause: "conflict", Evidence: "docs/x.md"}),
	)
	f := Facts{ConflictWriters: map[gs.NodeID][]gs.NodeID{"t": {"d"}}}
	tr, waits := Evaluate(g, f)
	if len(waits) != 0 || tr.Rule != "row-11" || len(tr.Add) != 1 {
		t.Fatalf("tr = %+v waits = %+v", tr, waits)
	}
	g = apply(g, tr)
	if src, ok := resumeSource(g, "resume-of-t"); !ok || src != "d" {
		t.Fatalf("resume resumes %q (ok=%v), want the design answer d", src, ok)
	}
	if got := g.Nodes["resume-of-t"]; got.Seat != "design" || !got.Write {
		t.Fatalf("resume is not the design seat: %+v", got)
	}
	// The resume ends answered with nothing wired after it: row 4 adds a gate run.
	rn := g.Nodes["resume-of-t"]
	rn.State, rn.Ending = gs.StateDone, &gs.Ending{Cause: "answered", Evidence: "changed"}
	g.Nodes[rn.ID] = rn
	tr, waits = Evaluate(g, Facts{})
	if len(waits) != 0 || tr.Rule != "row-4" || len(tr.Add) != 1 || tr.Add[0].Kind != gs.KindGateRun {
		t.Fatalf("answered resume -> %+v waits %+v, want row-4 gate run", tr, waits)
	}
	if !hasEdge(apply(g, tr), gs.EdgeAfter, "resume-of-t", "gate-after-resume-of-t") {
		t.Fatalf("gate run not wired after the resume")
	}
	if again, _ := Evaluate(apply(g, tr), Facts{}); !again.Empty() {
		t.Fatalf("not idempotent: %+v", again)
	}
}

func TestRowElevenAnsweredResumeContinuingRowElevenJudges(t *testing.T) {
	// A resume that continues a row-11 resume, when the item asks for a judge, gets the
	// judge row 4 adds for a submitted writer.
	g := graphOf(
		claimed(ended("w", gs.KindWork, gs.Ending{Cause: "submitted"}), 1),
		ended("t", gs.KindTakeIn, gs.Ending{Cause: "conflict", Evidence: "a.go"}),
	)
	tr, _ := Evaluate(g, Facts{})
	g = apply(g, tr)
	rn := g.Nodes["resume-of-t"]
	rn.State, rn.Ending = gs.StateDone, &gs.Ending{Cause: "answered"}
	g.Nodes[rn.ID] = rn
	// A second resume wired after the first, ending answered, continues it.
	g.Nodes["cont"] = gs.Node{ID: "cont", Kind: gs.KindResume, Seat: "build", Write: true, Rule: "row-11", State: gs.StateDone, Ending: &gs.Ending{Cause: "answered"}}
	g.Edges = append(g.Edges, gs.Edge{Type: gs.EdgeAfter, From: "resume-of-t", To: "cont"})
	tr, _ = Evaluate(g, Facts{JudgeRequested: true})
	if tr.Rule != "row-4" || len(tr.Add) != 1 || tr.Add[0].Kind != gs.KindJudge || tr.Add[0].ID != "judge-after-cont" {
		t.Fatalf("answered continuation -> %+v, want a judge after cont", tr)
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
