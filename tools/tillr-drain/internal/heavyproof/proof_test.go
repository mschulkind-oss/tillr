package heavyproof

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func TestScheduleQueueWorkPlacesProofAheadOfUnstarted(t *testing.T) {
	q := graphstore.Queue{}
	items := []ScheduledUnit{
		{Kind: "item", ItemID: "item-unstarted-1", Unstarted: true},
		{Kind: "item", ItemID: "item-started-1", Unstarted: false},
		{Kind: "item", ItemID: "item-unstarted-2", Unstarted: true},
	}
	ordered := ScheduleQueueWork(q, "main", "tip-1", items)
	if len(ordered) != 4 {
		t.Fatalf("len(ordered) = %d, want 4", len(ordered))
	}
	if ordered[0].Kind != "proof" || ordered[0].NodeID != FullProofNodeID("tip-1") {
		t.Fatalf("ordered[0] = %+v, want proof for tip-1", ordered[0])
	}
	if ordered[1].ItemID != "item-started-1" || ordered[2].ItemID != "item-unstarted-1" || ordered[3].ItemID != "item-unstarted-2" {
		t.Fatalf("unexpected item order: %+v", ordered)
	}
}

func TestRunFullProofResumeAndAdvanceGreen(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}

	var ran []string
	// First run: chk-a passes, chk-b stalls.
	out, err := RunFullProof(ctx, w, "main", "commit-1", []string{"chk-a", "chk-b"}, func(ctx context.Context, commitSHA, checkID string) (CheckResult, error) {
		ran = append(ran, checkID)
		if checkID == "chk-a" {
			return CheckResult{CheckID: "chk-a", Passed: true, OutputHash: "h1"}, nil
		}
		return CheckResult{}, errors.New("stalled: timeout waiting on chk-b")
	}, nil)
	if err == nil || out.Status != "interrupted" || out.RepeatedStall {
		t.Fatalf("first RunFullProof = (%+v, %v), want interrupted non-repeated", out, err)
	}

	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	n, _ := findQueueNode(q.Nodes, FullProofNodeID("commit-1"))
	if n.CurrentState() != graphstore.StateFixed || n.Ending != nil {
		t.Fatalf("interrupted node state=%s ending=%+v, want fixed with nil ending", n.CurrentState(), n.Ending)
	}
	reds, err := graphstore.TrunkRedFacts(q.Facts)
	if err != nil || len(reds) != 0 {
		t.Fatalf("trunk-red facts after interrupt = %+v (%v), want empty", reds, err)
	}

	// Second run: resumes same node, skips chk-a, runs chk-b -> green.
	ran = nil
	out, err = RunFullProof(ctx, w, "main", "commit-1", []string{"chk-a", "chk-b"}, func(ctx context.Context, commitSHA, checkID string) (CheckResult, error) {
		ran = append(ran, checkID)
		return CheckResult{CheckID: checkID, Passed: true, OutputHash: "h2"}, nil
	}, nil)
	if err != nil || out.Status != "green" {
		t.Fatalf("resumed RunFullProof = (%+v, %v), want green", out, err)
	}
	if len(ran) != 1 || ran[0] != "chk-b" {
		t.Fatalf("resumed ran = %v, want [chk-b] (chk-a remembered)", ran)
	}

	q, err = w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue after green: %v", err)
	}
	greens, err := graphstore.TrunkGreenFacts(q.Facts)
	if err != nil {
		t.Fatalf("TrunkGreenFacts: %v", err)
	}
	if g := greens["main"]; g.CommitSHA != "commit-1" || g.ProofNodeID != n.ID {
		t.Fatalf("trunk-green = %+v, want commit-1 / %s", g, n.ID)
	}
}

func TestRunFullProofRepeatedIdenticalStallFilesDefect(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}

	stallExec := func(ctx context.Context, commitSHA, checkID string) (CheckResult, error) {
		return CheckResult{}, errors.New("stalled: identical hang")
	}
	if _, err := RunFullProof(ctx, w, "main", "commit-2", []string{"chk-a"}, stallExec, nil); err == nil {
		t.Fatal("expected stall error on first run")
	}
	out, err := RunFullProof(ctx, w, "main", "commit-2", []string{"chk-a"}, stallExec, nil)
	if err == nil || !out.RepeatedStall || out.DefectItemID == "" {
		t.Fatalf("second stall RunFullProof = (%+v, %v), want RepeatedStall with DefectItemID", out, err)
	}

	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	if reds, _ := graphstore.TrunkRedFacts(q.Facts); len(reds) != 0 {
		t.Fatalf("repeated stall must not mark trunk red: %+v", reds)
	}
	found := false
	for _, it := range q.Items {
		if it.ItemID == out.DefectItemID {
			found = true
		}
	}
	if !found {
		t.Fatalf("defect item %q not found in queue items %+v", out.DefectItemID, q.Items)
	}
}
