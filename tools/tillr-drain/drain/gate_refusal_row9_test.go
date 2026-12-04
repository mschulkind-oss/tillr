package drain

import (
	"context"
	"strconv"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func submitProducer(t *testing.T, w graphwire.Writer, item string) {
	t.Helper()
	ctx := context.Background()
	s := graphwire.Stage{ItemID: item, Attempt: 1, StageID: "one", RunID: "run-1", Kind: graphstore.KindWork, Seat: "build", Write: true}
	if err := w.Record(ctx, s, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, item, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
}

// TestGateRefusalPolicyRow9 returns a live gate refusal to the producer through the graph,
// uncounted, over several cycles: each refusal ends a gate run `refused` and row 9 adds a
// fog resume of the producer with the gate's output; the resume's submission starts the
// next cycle, and no cycle is capped.
func TestGateRefusalPolicyRow9(t *testing.T) {
	f, l, _ := restartGraphFixture(t)
	ctx := context.Background()
	w := graphwire.Writer{Path: f.storePath}
	const item = "item-row9"
	submitProducer(t, w, item)

	for cycle := 1; cycle <= 4; cycle++ {
		out := "gate output " + strconv.Itoa(cycle)
		cand := Candidate{ItemID: item, RunID: "run-gate-" + strconv.Itoa(cycle), RefusalDetail: out}
		if err := l.refuse(ctx, cand, &LoopResult{}, RefusalGate); err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
		g, err := w.ReadGraph(ctx, item)
		if err != nil {
			t.Fatal(err)
		}
		var gate, resume graphstore.Node
		for _, id := range g.NodeIDs() {
			n := g.Nodes[id]
			if n.Kind == graphstore.KindGateRun && n.CurrentState() == graphstore.StateDone && n.Ending.Evidence == out {
				gate = n
			}
			if n.Kind == graphstore.KindResume && n.CurrentState() == graphstore.StateFog {
				resume = n
			}
		}
		if gate.ID == "" || gate.Ending.Cause != "refused" {
			t.Fatalf("cycle %d: no done refused gate run in %v", cycle, g.NodeIDs())
		}
		if resume.ID == "" || resume.Rule != "row-9" || resume.Brief != out {
			t.Fatalf("cycle %d: resume = %+v, want row-9 carrying %q", cycle, resume, out)
		}
		if err := w.Execute(ctx, item, resume.ID, graphwire.Execution{Run: "run-resume-" + strconv.Itoa(cycle), Command: "resume"}, graphstore.Ending{Cause: "submitted"}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Apply(ctx, item, graphpolicy.Facts{}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestGateRefusalPolicyRow9UndeclaredAtTip: the D-GP18 path carries TrunkMoved, so R8 puts
// a take-in ahead of the row-9 resume.
func TestGateRefusalPolicyRow9UndeclaredAtTip(t *testing.T) {
	f, _, _ := restartGraphFixture(t)
	ctx := context.Background()
	w := graphwire.Writer{Path: f.storePath}
	submitProducer(t, w, "item-tip")
	if err := w.RecordGateRefusal(ctx, "item-tip", "run-g", "Check `x` is no longer declared", true); err != nil {
		t.Fatal(err)
	}
	g, _ := w.ReadGraph(ctx, "item-tip")
	resume := g.Nodes["resume-of-gate-after-a1/one"]
	take, ok := g.Nodes["take-in-before-resume-of-gate-after-a1/one"]
	if resume.Rule != "row-9" || !ok || take.Kind != graphstore.KindTakeIn || take.CurrentState() != graphstore.StateFog {
		t.Fatalf("resume=%+v take=%+v nodes=%v", resume, take, g.NodeIDs())
	}
	after := false
	for _, e := range g.Edges {
		if e.Type == graphstore.EdgeAfter && e.From == take.ID && e.To == resume.ID {
			after = true
		}
	}
	if !after {
		t.Fatalf("take-in is not ahead of the resume: %+v", g.Edges)
	}
}
