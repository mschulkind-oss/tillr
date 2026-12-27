package graphwire

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// TestBackendRecordedAtClaimIsNamedByBackendMove records a work node on backend b1 that
// closes, applies the policy against the real store (graphstore checks included), and
// checks the move: the claim kept b1, the move names no backend, and the store accepted
// it. Then the move runs on b2 and its claim records that backend.
func TestBackendRecordedAtClaimIsNamedByBackendMove(t *testing.T) {
	ctx := context.Background()
	w := Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	stage := Stage{
		ItemID: "item-backend", Attempt: 1, StageID: "work", RunID: "run-1",
		Kind: graphstore.KindWork, Seat: "build", Write: true, Backend: "b1", Brief: "write the parser",
	}
	if err := w.Record(ctx, stage, graphstore.Ending{Cause: "backend-closed", Evidence: "quota"}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := w.Apply(ctx, "item-backend", graphpolicy.Facts{NextBackend: map[string]string{"build": "b2"}}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	g, err := w.ReadGraph(ctx, "item-backend")
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	work := g.Nodes[NodeID(1, "work")]
	if work.Claim == nil || work.Claim.Chosen.Backend != "b1" {
		t.Fatalf("claim = %+v, want the backend b1 recorded", work.Claim)
	}
	move, ok := g.Nodes["move-of-"+NodeID(1, "work")]
	if !ok || move.Kind != graphstore.KindBackendMove || move.Brief != "write the parser" {
		t.Fatalf("move = %+v, want a backend move carrying the brief", move)
	}

	// The move runs on the open backend, and its claim records that one.
	if err := w.Execute(ctx, "item-backend", move.ID, Execution{Run: "run-2", Command: "claude", Result: "done", Backend: "b2"},
		graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	g, err = w.ReadGraph(ctx, "item-backend")
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	if got := g.Nodes[move.ID]; got.Claim == nil || got.Claim.Chosen.Backend != "b2" || got.CurrentState() != graphstore.StateDone {
		t.Fatalf("move after its run = %+v, want done on b2", got)
	}
}

// TestStageWithoutRecordedBackendLeavesClaimEmpty: an imported run records no backend, so
// its claim names none and a backend move of it waits on the seat's backends instead.
func TestStageWithoutRecordedBackendLeavesClaimEmpty(t *testing.T) {
	ctx := context.Background()
	w := Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	stage := Stage{ItemID: "item-imported", Attempt: 1, StageID: "work", RunID: "run-1", Kind: graphstore.KindWork, Seat: "build", Write: true}
	if err := w.Record(ctx, stage, graphstore.Ending{Cause: "backend-closed", Evidence: "quota"}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	waits, err := w.Apply(ctx, "item-imported", graphpolicy.Facts{BackendReopens: map[string]string{"b1": ""}})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(waits) != 1 || waits[0].Reason != graphpolicy.WaitBackend {
		t.Fatalf("waits = %+v, want one backend wait", waits)
	}
	g, err := w.ReadGraph(ctx, "item-imported")
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	if work := g.Nodes[NodeID(1, "work")]; work.Claim == nil || work.Claim.Chosen.Backend != "" {
		t.Fatalf("claim = %+v, want no backend recorded", work.Claim)
	}
}
