package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// TestOwnerQuestionNodeLifecycle runs objection(owner) -> cut -> gate -> land -> owner
// question -> take-in -> resume through the store: the item needs the owner only once
// the question node is ready, and the answer text reaches the objector's resume.
func TestOwnerQuestionNodeLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const item = "item-oq"
	l, w := objectionGraph(t, item)
	l.recordEarlyCutGraph(ctx, item, "run-1", "cut", "abc")
	l.recordEarlyCutGraph(ctx, item, "run-1", "landed", "")
	land := graphstore.NodeID("land-after-gate-after-cut-of-a1/one")
	q := graphstore.NodeID("owner-question-of-" + land)
	waits, err := w.Apply(ctx, item, graphpolicy.Facts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(waits) != 1 || waits[0].Reason != graphpolicy.WaitOwner || waits[0].Node != q {
		t.Fatalf("waits = %+v, want the ready owner question", waits)
	}
	l.recordOwnerAnswerGraph(ctx, item, "Use SQLite.", true, nil)
	if n := state(t, w, item, q); n.CurrentState() != graphstore.StateDone || n.Ending.Evidence != "Use SQLite." {
		t.Fatalf("question = %+v", n)
	}
	ti := state(t, w, item, "take-in-of-"+q)
	if ti.Kind != graphstore.KindTakeIn || ti.CurrentState() != graphstore.StateDone || ti.Ending.Cause != "clean" {
		t.Fatalf("take-in = %+v", ti)
	}
	re := state(t, w, item, "resume-of-"+q)
	if re.Kind != graphstore.KindResume || re.Brief != "Use SQLite." || re.Seat != "build" || re.CurrentState() != graphstore.StateFog {
		t.Fatalf("resume = %+v", re)
	}
	g, _ := w.ReadGraph(ctx, item)
	resumed := false
	for _, e := range g.Edges {
		if e.Type == graphstore.EdgeResumes && e.From == "a1/one" && e.To == re.ID {
			resumed = true
		}
	}
	if !resumed {
		t.Fatalf("the resume does not continue the objector: %+v", g.Edges)
	}
	if waits, _ = w.Apply(ctx, item, graphpolicy.Facts{}); len(waits) != 0 {
		t.Fatalf("an answered question still needs the owner: %+v", waits)
	}
}

// TestOwnerQuestionNodeDirectlyOnEmptyCut: an empty cut makes the question ready with no
// gate or land.
func TestOwnerQuestionNodeDirectlyOnEmptyCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const item = "item-oqe"
	l, w := objectionGraph(t, item)
	l.recordEarlyCutGraph(ctx, item, "run-1", "empty", "")
	q := graphstore.NodeID("owner-question-of-cut-of-a1/one")
	if n := state(t, w, item, q); n.Kind != graphstore.KindOwnerQuestion {
		t.Fatalf("question = %+v", n)
	}
	if waits, _ := w.Apply(ctx, item, graphpolicy.Facts{}); len(waits) != 1 {
		t.Fatalf("waits = %+v", waits)
	}
	g, _ := w.ReadGraph(ctx, item)
	for id, n := range g.Nodes {
		if n.Kind == graphstore.KindGateRun || n.Kind == graphstore.KindLandAttempt {
			t.Fatalf("empty cut has no %s", id)
		}
	}
}
