package graphwire

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func redFor(check string, reads []string, mover string, seq int64) graphstore.TrunkRedFact {
	return graphstore.TrunkRedFact{
		CheckID: check, Status: graphstore.TrunkRedStatusRed, RedCommitSHA: "red-sha", Reads: reads,
		Attribution: graphstore.AttributionPending, RemedyKind: graphstore.RemedyMechanic, RemedyItemID: mover, OpenedSeq: seq,
	}
}

// TestRedCheckWaitIsDerivedAndAppliedThroughRowEight: a candidate's Facts.RedChecks come from
// the active trunk-red facts its paths touch, and row 8 waits on the linked mechanic while one
// of them is left. Releasing the check the candidate touches lets it land.
func TestRedCheckWaitIsDerivedAndAppliedThroughRowEight(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "store.db")
	w := Writer{Path: path}
	if _, err := w.RecordTrunkRed(ctx, "red-go", redFor("go-test-tillr", []string{"tools/tillr/"}, "item-mech-1", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RecordTrunkRed(ctx, "red-docs", redFor("docs-check", []string{"docs/"}, "item-mech-2", 1)); err != nil {
		t.Fatal(err)
	}
	const item = "item-1"
	paths := []string{"tools/tillr/main.go"}
	red, err := w.RedChecksForCandidate(ctx, item, "main", paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(red) != 1 || red["go-test-tillr"] != "item-mech-1" {
		t.Fatalf("RedChecksForCandidate = %v, want only go-test-tillr moved by item-mech-1", red)
	}
	gate := Stage{ItemID: item, Attempt: 1, StageID: "gate", RunID: "run-1", Kind: graphstore.KindGateRun}
	if err := w.Record(ctx, gate, graphstore.Ending{Cause: "pass"}); err != nil {
		t.Fatal(err)
	}
	waits, err := w.Apply(ctx, item, graphpolicy.Facts{RedChecks: red})
	if err != nil {
		t.Fatal(err)
	}
	var waited bool
	for _, wt := range waits {
		if wt.Reason == graphpolicy.WaitCheck && wt.Mover == "item-mech-1" {
			waited = true
		}
	}
	if !waited {
		t.Fatalf("row 8 waits = %+v, want a check wait moved by item-mech-1", waits)
	}

	// The owner's release of go-test-tillr for this item: the candidate no longer holds on it.
	gs, err := graphstore.OpenSQLite(ctx, path, Policy())
	if err != nil {
		t.Fatal(err)
	}
	rel, err := graphstore.NewOwnerReleaseFactRequest("rel-go", graphstore.OwnerReleaseFact{ItemID: item, CheckID: "go-test-tillr", Reason: "owner", CommitSHA: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gs.RecordFact(ctx, rel); err != nil {
		t.Fatal(err)
	}
	if err := gs.Close(); err != nil {
		t.Fatal(err)
	}
	red, err = w.RedChecksForCandidate(ctx, item, "main", paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(red) != 0 {
		t.Fatalf("after release RedChecksForCandidate = %v, want none", red)
	}
	waits, err = w.Apply(ctx, item, graphpolicy.Facts{RedChecks: red, OwnerRelease: "go-test-tillr"})
	if err != nil {
		t.Fatal(err)
	}
	for _, wt := range waits {
		if wt.Reason == graphpolicy.WaitCheck {
			t.Fatalf("released candidate still waits: %+v", waits)
		}
	}
}
