package drain

import (
	"context"
	"errors"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func TestProofNode(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-unstarted-1")
	w := graphwire.Writer{Path: f.storePath}

	tip, err := l.revParse(ctx, f.root, "main")
	if err != nil {
		t.Fatalf("revParse main: %v", err)
	}

	// Schedule a "full" KindProof node on the unproven trunk tip.
	node, active, err := l.scheduleQueueProof(ctx, tip, []string{"chk-a", "chk-b"})
	if err != nil || !active {
		t.Fatalf("scheduleQueueProof = (%+v, %v, %v), want active", node, active, err)
	}

	// Verify queue scheduling puts the "full" KindProof node ahead of unstarted items' first nodes.
	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	ordered := scheduleQueueWork(q, "main", tip, []ScheduledUnit{
		{Kind: "item", ItemID: "item-unstarted-1", Unstarted: true},
	})
	if len(ordered) != 2 || ordered[0].Kind != "proof" || ordered[1].ItemID != "item-unstarted-1" {
		t.Fatalf("scheduleQueueWork = %+v, want proof ahead of item-unstarted-1", ordered)
	}

	// Verify Loop's planner holds unstarted item-unstarted-1 while full proof is pending.
	pending, err := hasActiveQueueFullProof(ctx, f.storePath, "main", tip)
	if err != nil || !pending {
		t.Fatalf("hasActiveQueueFullProof = (%v, %v), want (true, nil)", pending, err)
	}
	plans := mustPlan(t, l)
	if len(plans) != 1 || plans[0].decision.Action != ActionHold || plans[0].decision.Reason != "trunk-proof-pending" {
		t.Fatalf("mustPlan decisions while full proof pending = %+v, want hold/trunk-proof-pending", plans)
	}

	// Run full proof: chk-a passes, chk-b stalls (no-verdict -> NoteException, never red).
	var executed []string
	out, err := l.runQueueFullProof(ctx, tip, []string{"chk-a", "chk-b"}, func(ctx context.Context, commitSHA, checkID string) (ProofCheckResult, error) {
		executed = append(executed, checkID)
		if checkID == "chk-a" {
			return ProofCheckResult{CheckID: "chk-a", Passed: true, OutputHash: "hash-a"}, nil
		}
		return ProofCheckResult{}, errors.New("stalled: chk-b timed out")
	})
	if err == nil || out.Status != "interrupted" {
		t.Fatalf("first runQueueFullProof = (%+v, %v), want interrupted", out, err)
	}

	// Verify node stays fixed with NoteException, and trunk is not red.
	q, err = w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue after stall: %v", err)
	}
	var proofNode graphstore.QueueNode
	for _, n := range q.Nodes {
		if n.ID == node.ID {
			proofNode = n
		}
	}
	if proofNode.CurrentState() != graphstore.StateFixed || proofNode.Ending != nil {
		t.Fatalf("stalled proof node = state:%s ending:%+v, want fixed/nil", proofNode.CurrentState(), proofNode.Ending)
	}
	if reds, _ := graphstore.TrunkRedFacts(q.Facts); len(reds) != 0 {
		t.Fatalf("trunk-red facts on stall = %+v, want none", reds)
	}

	// Resume: chk-a is remembered from NoteProgress and skipped; chk-b passes -> green, trunk-green advances.
	executed = nil
	out, err = l.runQueueFullProof(ctx, tip, []string{"chk-a", "chk-b"}, func(ctx context.Context, commitSHA, checkID string) (ProofCheckResult, error) {
		executed = append(executed, checkID)
		return ProofCheckResult{CheckID: checkID, Passed: true, OutputHash: "hash-b"}, nil
	})
	if err != nil || out.Status != "green" {
		t.Fatalf("resumed runQueueFullProof = (%+v, %v), want green", out, err)
	}
	if len(executed) != 1 || executed[0] != "chk-b" {
		t.Fatalf("resumed executed = %v, want [chk-b]", executed)
	}
	q, err = w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue after green: %v", err)
	}
	greens, err := graphstore.TrunkGreenFacts(q.Facts)
	if err != nil {
		t.Fatalf("TrunkGreenFacts: %v", err)
	}
	if greens["main"].CommitSHA != tip {
		t.Fatalf("trunk-green = %+v, want %s", greens["main"], tip)
	}
	if pending, _ := hasActiveQueueFullProof(ctx, f.storePath, "main", tip); pending {
		t.Fatal("hasActiveQueueFullProof still true after green")
	}
}
