package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// TestRedProofFilesMechanic: a full proof on the trunk tip that ends red files one mechanic
// per failing check, ranked ahead of the ordinary item, whose gate run includes the check, and
// links it on the check's trunk-red fact. No revert or bisect node is added.
func TestRedProofFilesMechanic(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-unstarted-1")
	w := graphwire.Writer{Path: f.storePath}

	tip, err := l.revParse(ctx, f.root, "main")
	if err != nil {
		t.Fatalf("revParse main: %v", err)
	}

	out, err := l.runQueueFullProof(ctx, tip, []string{"chk-a", "chk-b"}, func(ctx context.Context, commitSHA, checkID string) (ProofCheckResult, error) {
		if checkID == "chk-a" {
			return ProofCheckResult{CheckID: "chk-a", Passed: false, OutputHash: "hash-a", OutputExcerpt: "chk-a: assertion failed"}, nil
		}
		return ProofCheckResult{CheckID: checkID, Passed: true, OutputHash: "hash-b"}, nil
	})
	if err != nil || out.Status != "red" {
		t.Fatalf("runQueueFullProof = (%+v, %v), want red", out, err)
	}

	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	reds, err := graphstore.TrunkRedFacts(q.Facts)
	if err != nil || len(reds) != 1 {
		t.Fatalf("trunk-red facts = %+v (%v), want one for chk-a", reds, err)
	}
	red := reds[0]
	if red.CheckID != "chk-a" || red.RemedyKind != graphstore.RemedyMechanic || red.RemedyItemID == "" {
		t.Fatalf("trunk-red = %+v, want chk-a linked to a mechanic item", red)
	}
	if red.AttributedLandingID != "" || red.Attribution != graphstore.AttributionPending {
		t.Fatalf("trunk-red = %+v, want no landing attributed and pending attribution", red)
	}

	var mechRank *int64
	for _, it := range q.Items {
		if it.ItemID == red.RemedyItemID {
			rank := it.Rank
			mechRank = &rank
		}
	}
	if mechRank == nil {
		t.Fatalf("mechanic %q not in queue items %+v", red.RemedyItemID, q.Items)
	}
	for _, it := range q.Items {
		if it.ItemID != red.RemedyItemID && it.Rank <= *mechRank {
			t.Fatalf("item %s rank %d is not behind mechanic rank %d", it.ItemID, it.Rank, *mechRank)
		}
	}

	gs, err := graphstore.OpenSQLite(ctx, f.storePath, graphwire.Policy())
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer gs.Close()
	v, err := gs.ReadItem(ctx, red.RemedyItemID, 0)
	if err != nil {
		t.Fatalf("ReadItem(%s): %v", red.RemedyItemID, err)
	}
	var brief string
	for _, n := range v.Graph.Nodes {
		if n.Seat == "mechanic" {
			brief = n.Brief
		}
	}
	if !strings.Contains(brief, "check:chk-a\n") || !strings.Contains(brief, "tip:"+tip) {
		t.Fatalf("mechanic brief = %q, want check:chk-a and tip:%s", brief, tip)
	}

	for _, n := range q.Nodes {
		if n.Kind != graphstore.KindProof {
			t.Fatalf("queue node %s has kind %s, want only proof nodes (no revert or bisect)", n.ID, n.Kind)
		}
	}
}
