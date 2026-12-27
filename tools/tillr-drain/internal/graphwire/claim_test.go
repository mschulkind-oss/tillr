package graphwire

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// TestClaimBeforeRun: a claim made before a run records the seat, backend, model, effort,
// run and start head; finishing the node adds its end head; both heads read back; and a
// note without heads reads as not recorded.
func TestClaimBeforeRun(t *testing.T) {
	ctx := context.Background()
	w := Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	gate := graphstore.Node{ID: "gate-of-w", Kind: graphstore.KindGateRun, Command: "gate", Seat: "gate"}
	if err := w.Seed(ctx, "item-claim", graphpolicy.Facts{}, graphpolicy.Template{Nodes: []graphstore.Node{gate}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	if err := w.Claim(ctx, "item-claim", gate.ID, Choice{
		Run: "run-7", Seat: "build", Backend: "b1", Model: "m1", Effort: "high", StartHead: "start-sha",
	}); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	g, err := w.ReadGraph(ctx, "item-claim")
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	n := g.Nodes[gate.ID]
	if n.CurrentState() != graphstore.StateFixed || n.Claim == nil {
		t.Fatalf("after Claim: state %q claim %+v, want fixed and claimed", n.CurrentState(), n.Claim)
	}
	want := graphstore.Chosen{Seat: "build", Backend: "b1", Model: "m1", Effort: "high"}
	if n.Claim.Chosen != want {
		t.Fatalf("claim chosen = %+v, want %+v", n.Claim.Chosen, want)
	}
	if n.Claim.By != "run-7" {
		t.Fatalf("claim by = %q, want run-7", n.Claim.By)
	}
	start, end, recorded := ReadHeads(n)
	if !recorded || start != "start-sha" || end != "" {
		t.Fatalf("heads before finishing = (%q, %q, %v), want (start-sha, \"\", true)", start, end, recorded)
	}

	if err := w.Execute(ctx, "item-claim", gate.ID, Execution{
		Run: "run-7", Command: "gate", Result: "pass", EndHead: "end-sha",
	}, graphstore.Ending{Cause: "pass"}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	g, err = w.ReadGraph(ctx, "item-claim")
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	n = g.Nodes[gate.ID]
	if n.CurrentState() != graphstore.StateDone {
		t.Fatalf("after Execute: state %q, want done", n.CurrentState())
	}
	start, end, recorded = ReadHeads(n)
	if !recorded || start != "start-sha" || end != "end-sha" {
		t.Fatalf("heads after finishing = (%q, %q, %v), want (start-sha, end-sha, true)", start, end, recorded)
	}

	// A note without heads reads as not recorded, not as an error.
	bare := graphstore.Node{Notes: []graphstore.NoteRecord{{Kind: graphstore.NoteSegment, Text: "run old; gate; pass"}}}
	if s, e, ok := ReadHeads(bare); ok || s != "" || e != "" {
		t.Fatalf("ReadHeads without heads = (%q, %q, %v), want not recorded", s, e, ok)
	}
}
