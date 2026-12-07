package heavyproof

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func findRedFact(reds []graphstore.TrunkRedFact, checkID string) graphstore.TrunkRedFact {
	for _, r := range reds {
		if r.CheckID == checkID {
			return r
		}
	}
	return graphstore.TrunkRedFact{}
}

func TestRunBisectProofAttributed(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}

	// First record a red full proof on c3.
	fullOut, err := RunFullProof(ctx, w, "main", "c3", []string{"chk-k"}, func(ctx context.Context, sha, checkID string) (CheckResult, error) {
		return CheckResult{CheckID: checkID, Passed: false, OutputHash: "h-red", Reads: []string{"pkg/"}}, nil
	}, nil)
	if err != nil || fullOut.Status != "red" {
		t.Fatalf("RunFullProof = (%+v, %v), want red", fullOut, err)
	}

	commits := []BisectCommit{
		{CommitSHA: "c1", LandingID: "L1", ItemID: "item-1"},
		{CommitSHA: "c2", LandingID: "L2", ItemID: "item-2"},
		{CommitSHA: "c3", LandingID: "L3", ItemID: "item-3"},
	}
	bOut, err := RunBisectProof(ctx, w, "chk-k", "c0", "c3", fullOut.NodeID, commits, func(ctx context.Context, sha, checkID string) (CheckResult, error) {
		passed := sha == "c0" || sha == "c1"
		return CheckResult{CheckID: checkID, Passed: passed}, nil
	}, nil)
	if err != nil {
		t.Fatalf("RunBisectProof: %v", err)
	}
	if bOut.Attribution != graphstore.AttributionAttributed || bOut.AttributedLandingID != "L2" || bOut.AttributedItemID != "item-2" || bOut.AttributedCommitSHA != "c2" {
		t.Fatalf("bOut = %+v, want attributed L2/item-2/c2", bOut)
	}

	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	reds, err := graphstore.TrunkRedFacts(q.Facts)
	if err != nil {
		t.Fatalf("TrunkRedFacts: %v", err)
	}
	r := findRedFact(reds, "chk-k")
	if r.Attribution != graphstore.AttributionAttributed || r.AttributedLandingID != "L2" || r.AttributedItemID != "item-2" {
		t.Fatalf("trunk-red = %+v, want attributed L2/item-2", r)
	}
}

func TestRunBisectProofWrongJudge(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}

	fullOut, err := RunFullProof(ctx, w, "main", "c2", []string{"chk-k"}, func(ctx context.Context, sha, checkID string) (CheckResult, error) {
		return CheckResult{CheckID: checkID, Passed: false}, nil
	}, nil)
	if err != nil || fullOut.Status != "red" {
		t.Fatalf("RunFullProof = (%+v, %v), want red", fullOut, err)
	}

	commits := []BisectCommit{
		{CommitSHA: "c1", LandingID: "L1", ItemID: "item-1"},
		{CommitSHA: "c2", LandingID: "L2", ItemID: "item-2"},
	}
	bOut, err := RunBisectProof(ctx, w, "chk-k", "c0", "c2", fullOut.NodeID, commits, func(ctx context.Context, sha, checkID string) (CheckResult, error) {
		// Red at green pointer c0 too -> wrong-judge!
		return CheckResult{CheckID: checkID, Passed: false}, nil
	}, nil)
	if err != nil {
		t.Fatalf("RunBisectProof: %v", err)
	}
	if bOut.Attribution != graphstore.AttributionWrongJudge {
		t.Fatalf("bOut.Attribution = %q, want wrong-judge", bOut.Attribution)
	}

	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	reds, _ := graphstore.TrunkRedFacts(q.Facts)
	if r := findRedFact(reds, "chk-k"); r.Attribution != graphstore.AttributionWrongJudge {
		t.Fatalf("trunk-red = %+v, want wrong-judge", r)
	}
}

func TestRunBisectProofContradictedFlaky(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}

	fullOut, err := RunFullProof(ctx, w, "main", "c2", []string{"chk-k"}, func(ctx context.Context, sha, checkID string) (CheckResult, error) {
		return CheckResult{CheckID: checkID, Passed: false}, nil
	}, nil)
	if err != nil || fullOut.Status != "red" {
		t.Fatalf("RunFullProof = (%+v, %v), want red", fullOut, err)
	}

	commits := []BisectCommit{
		{CommitSHA: "c1", LandingID: "L1", ItemID: "item-1"},
		{CommitSHA: "c2", LandingID: "L2", ItemID: "item-2"},
	}
	bOut, err := RunBisectProof(ctx, w, "chk-k", "c0", "c2", fullOut.NodeID, commits, func(ctx context.Context, sha, checkID string) (CheckResult, error) {
		// Passes on c2 when replayed -> contradicted flaky!
		return CheckResult{CheckID: checkID, Passed: true}, nil
	}, nil)
	if err != nil {
		t.Fatalf("RunBisectProof: %v", err)
	}
	if !bOut.Disabled || bOut.DefectItemID == "" {
		t.Fatalf("bOut = %+v, want Disabled=true and DefectItemID set", bOut)
	}

	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	disabled, err := graphstore.TrunkCheckDisabledFacts(q.Facts)
	if err != nil {
		t.Fatalf("TrunkCheckDisabledFacts: %v", err)
	}
	if !disabled["chk-k"].Disabled || disabled["chk-k"].DefectItemID != bOut.DefectItemID {
		t.Fatalf("trunk-check-disabled = %+v", disabled["chk-k"])
	}
	reds, _ := graphstore.TrunkRedFacts(q.Facts)
	if r := findRedFact(reds, "chk-k"); r.Status != graphstore.TrunkRedStatusCleared {
		t.Fatalf("trunk-red status = %q, want cleared", r.Status)
	}
	defectCount := 0
	for _, it := range q.Items {
		if it.ItemID == bOut.DefectItemID {
			defectCount++
		}
	}
	if defectCount != 1 {
		t.Fatalf("defectCount = %d, want 1", defectCount)
	}
}
