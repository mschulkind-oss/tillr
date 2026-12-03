package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestExceptionRecordSeparatesExceptionsFromEndingsAndResumesSameNode(t *testing.T) {
	f, l, _ := restartGraphFixture(t)
	ctx := context.Background()

	// Claim the first node ('plan').
	p := decisionFor(t, l, "item-a")
	ok, work, err := l.applyPlan(ctx, p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan: %v/%v", ok, err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	nodeID := work.Decision.Workflow.Stages[work.Decision.NodeIndex].ID
	firstRunID := work.Decision.RunRequest.RunID

	// 1. Signal interruption records an exception without writing an ending or retry count,
	//    and resumes the same node under the same (item_id, attempt, node_id).
	sigCode := 143
	sigRec := run.Record{
		RunID:    firstRunID,
		ItemID:   "item-a",
		LaneID:   work.Decision.LaneID,
		Backend:  "fixture",
		State:    run.StateExited,
		EndCause: run.EndSignal,
		Signal:   "SIGTERM",
		ExitCode: &sigCode,
	}
	if err := l.restartInterruptedNode(ctx, work.Decision, base, sigRec); err != nil {
		t.Fatalf("restartInterruptedNode: %v", err)
	}

	var endings, retries, exceptions int
	var exKind, outcome string
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM node_endings WHERE item_id='item-a' AND attempt=1 AND node_id=?`, nodeID).Scan(&endings); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM retries WHERE item_id='item-a'`).Scan(&retries); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM node_exceptions WHERE item_id='item-a' AND attempt=1 AND node_id=?`, nodeID).Scan(&exceptions); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT kind FROM node_exceptions WHERE item_id='item-a' AND attempt=1 AND node_id=? ORDER BY id DESC LIMIT 1`, nodeID).Scan(&exKind); err != nil {
			return err
		}
		return r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND attempt=1 AND node_id=?`, nodeID).Scan(&outcome)
	})
	if endings != 0 {
		t.Fatalf("node_endings = %d after interruption, want 0", endings)
	}
	if retries != 0 {
		t.Fatalf("retries = %d after interruption, want 0", retries)
	}
	if exceptions != 1 || exKind != "stopped" {
		t.Fatalf("node_exceptions = (%d, %q), want (1, stopped)", exceptions, exKind)
	}
	if outcome != "running" {
		t.Fatalf("node_runs.outcome = %q, want running (same node resumed)", outcome)
	}

	// Verify crash recovery resumes the same node under the same node identity.
	w := pendingForTest(t, f, "item-a")
	if w.Done || !w.Ready || w.Decision.Attempt != 1 || w.Decision.Workflow.Stages[w.Decision.NodeIndex].ID != nodeID {
		t.Fatalf("resumed pending work = %+v, want same attempt=1 node=%q ready", w, nodeID)
	}

	// 2. Stalled process records an exception without writing an ending or retry count.
	stallRec := run.Record{
		RunID:    w.Decision.RunRequest.RunID,
		ItemID:   "item-a",
		LaneID:   work.Decision.LaneID,
		Backend:  "fixture",
		State:    run.StateTimedOut,
		EndCause: run.EndTimeLimit,
	}
	_ = l.settle(ctx, w.Decision, stallRec, "", base, "tick-stall", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM node_endings WHERE item_id='item-a' AND attempt=1 AND node_id=?`, nodeID).Scan(&endings); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM retries WHERE item_id='item-a'`).Scan(&retries); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM node_exceptions WHERE item_id='item-a' AND attempt=1 AND node_id=?`, nodeID).Scan(&exceptions); err != nil {
			return err
		}
		return r.QueryRow(`SELECT kind FROM node_exceptions WHERE item_id='item-a' AND attempt=1 AND node_id=? ORDER BY id DESC LIMIT 1`, nodeID).Scan(&exKind)
	})
	if endings != 0 || retries != 0 {
		t.Fatalf("after stall: endings=%d retries=%d, want 0/0", endings, retries)
	}
	if exceptions != 2 || exKind != "stalled" {
		t.Fatalf("after stall: node_exceptions = (%d, %q), want (2, stalled)", exceptions, exKind)
	}
}
