package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func TestBisectProof(t *testing.T) {
	ctx := context.Background()

	t.Run("attributed", func(t *testing.T) {
		f, l := passFixture(t)
		w := graphwire.Writer{Path: f.storePath}
		fullOut, err := l.runQueueFullProof(ctx, "c3", []string{"chk-k"}, func(ctx context.Context, sha, checkID string) (ProofCheckResult, error) {
			return ProofCheckResult{CheckID: checkID, Passed: false, OutputHash: "red-h"}, nil
		})
		if err != nil || fullOut.Status != "red" {
			t.Fatalf("runQueueFullProof = (%+v, %v), want red", fullOut, err)
		}
		commits := []BisectCommit{
			{CommitSHA: "c1", LandingID: "L1", ItemID: "item-1"},
			{CommitSHA: "c2", LandingID: "L2", ItemID: "item-2"},
			{CommitSHA: "c3", LandingID: "L3", ItemID: "item-3"},
		}
		bOut, err := l.runQueueBisectProof(ctx, "chk-k", "c0", "c3", fullOut.NodeID, commits, func(ctx context.Context, sha, checkID string) (ProofCheckResult, error) {
			return ProofCheckResult{CheckID: checkID, Passed: sha == "c0" || sha == "c1"}, nil
		})
		if err != nil {
			t.Fatalf("runQueueBisectProof: %v", err)
		}
		if bOut.Attribution != graphstore.AttributionAttributed || bOut.AttributedLandingID != "L2" || bOut.AttributedItemID != "item-2" {
			t.Fatalf("bOut = %+v, want attributed L2/item-2", bOut)
		}
		q, err := w.ReadQueue(ctx)
		if err != nil {
			t.Fatalf("ReadQueue: %v", err)
		}
		reds, _ := graphstore.TrunkRedFacts(q.Facts)
		if len(reds) != 1 || reds[0].Attribution != graphstore.AttributionAttributed || reds[0].AttributedLandingID != "L2" {
			t.Fatalf("trunk-red = %+v, want attributed L2", reds)
		}
	})

	t.Run("wrong-judge", func(t *testing.T) {
		f, l := passFixture(t)
		w := graphwire.Writer{Path: f.storePath}
		fullOut, err := l.runQueueFullProof(ctx, "c2", []string{"chk-k"}, func(ctx context.Context, sha, checkID string) (ProofCheckResult, error) {
			return ProofCheckResult{CheckID: checkID, Passed: false}, nil
		})
		if err != nil || fullOut.Status != "red" {
			t.Fatalf("runQueueFullProof = (%+v, %v), want red", fullOut, err)
		}
		commits := []BisectCommit{
			{CommitSHA: "c1", LandingID: "L1", ItemID: "item-1"},
			{CommitSHA: "c2", LandingID: "L2", ItemID: "item-2"},
		}
		bOut, err := l.runQueueBisectProof(ctx, "chk-k", "c0", "c2", fullOut.NodeID, commits, func(ctx context.Context, sha, checkID string) (ProofCheckResult, error) {
			return ProofCheckResult{CheckID: checkID, Passed: false}, nil
		})
		if err != nil {
			t.Fatalf("runQueueBisectProof: %v", err)
		}
		if bOut.Attribution != graphstore.AttributionWrongJudge {
			t.Fatalf("bOut.Attribution = %q, want wrong-judge", bOut.Attribution)
		}
		q, err := w.ReadQueue(ctx)
		if err != nil {
			t.Fatalf("ReadQueue: %v", err)
		}
		reds, _ := graphstore.TrunkRedFacts(q.Facts)
		if len(reds) != 1 || reds[0].Attribution != graphstore.AttributionWrongJudge {
			t.Fatalf("trunk-red = %+v, want wrong-judge", reds)
		}
	})

	t.Run("contradicted-flaky", func(t *testing.T) {
		f, l := passFixture(t)
		w := graphwire.Writer{Path: f.storePath}
		fullOut, err := l.runQueueFullProof(ctx, "c2", []string{"chk-k"}, func(ctx context.Context, sha, checkID string) (ProofCheckResult, error) {
			return ProofCheckResult{CheckID: checkID, Passed: false}, nil
		})
		if err != nil || fullOut.Status != "red" {
			t.Fatalf("runQueueFullProof = (%+v, %v), want red", fullOut, err)
		}
		commits := []BisectCommit{
			{CommitSHA: "c1", LandingID: "L1", ItemID: "item-1"},
			{CommitSHA: "c2", LandingID: "L2", ItemID: "item-2"},
		}
		bOut, err := l.runQueueBisectProof(ctx, "chk-k", "c0", "c2", fullOut.NodeID, commits, func(ctx context.Context, sha, checkID string) (ProofCheckResult, error) {
			return ProofCheckResult{CheckID: checkID, Passed: true}, nil
		})
		if err != nil {
			t.Fatalf("runQueueBisectProof: %v", err)
		}
		if !bOut.Disabled || bOut.DefectItemID == "" {
			t.Fatalf("bOut = %+v, want Disabled=true and DefectItemID", bOut)
		}
		q, err := w.ReadQueue(ctx)
		if err != nil {
			t.Fatalf("ReadQueue: %v", err)
		}
		disabled, _ := graphstore.TrunkCheckDisabledFacts(q.Facts)
		if !disabled["chk-k"].Disabled || disabled["chk-k"].DefectItemID != bOut.DefectItemID {
			t.Fatalf("trunk-check-disabled = %+v", disabled["chk-k"])
		}
		reds, _ := graphstore.TrunkRedFacts(q.Facts)
		if len(reds) != 1 || reds[0].Status != graphstore.TrunkRedStatusCleared {
			t.Fatalf("trunk-red = %+v, want cleared", reds)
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
	})
}
