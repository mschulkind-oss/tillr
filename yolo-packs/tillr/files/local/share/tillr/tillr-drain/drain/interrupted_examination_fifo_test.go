package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestInterruptedExaminationReapedAndReDispatchedFIFO verifies that when a loop
// restarts after SIGTERM:
//  1. A candidate holding an interrupted examination lease from a dead loop
//     owner (even with a stale-SHA gate.done.json from an earlier attempt) is
//     reaped at startup rather than left stranded.
//  2. Both the interrupted older candidate (item-z) and a newer candidate
//     (item-a) become gateable, and FIFO ordering (ReadySeq / Place) keeps
//     item-z ahead of item-a in both findGateableCandidates and GateSemaphore.
func TestInterruptedExaminationReapedAndReDispatchedFIFO(t *testing.T) {
	t.Parallel()
	f, l, ws := workflowLoopFixture(t, "")
	ctx := context.Background()

	runZ := "run-item-z-1"
	runA := "run-item-a-1"
	laneZ := "lane-z"
	laneA := "lane-a"
	wtZ := filepath.Join(f.laneRoot, laneZ, WorktreeDir)
	wtA := filepath.Join(f.laneRoot, laneA, WorktreeDir)
	if err := os.MkdirAll(wtZ, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtA, 0o755); err != nil {
		t.Fatal(err)
	}

	now := l.cfg.Now()
	candZ := Candidate{
		ItemID:   "item-z",
		LaneID:   laneZ,
		RunID:    runZ,
		Worktree: wtZ,
		BaseSHA:  ws.firstHead,
		HeadSHA:  "head-sha-z-current",
	}
	candA := Candidate{
		ItemID:   "item-a",
		LaneID:   laneA,
		RunID:    runA,
		Worktree: wtA,
		BaseSHA:  ws.firstHead,
		HeadSHA:  "head-sha-a-current",
	}
	dead := deadOwner(t)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO items(item_id, title, rank, state, updated_at) VALUES('item-z', 'item-z', 'B', 'in-queue', ?)`,
			now.UnixMilli(),
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE items SET rank = 'B', state = 'in-queue', updated_at = ? WHERE item_id = 'item-a'`,
			now.UnixMilli(),
		); err != nil {
			return err
		}
		for _, lane := range []struct {
			id, runID string
		}{
			{laneZ, runZ},
			{laneA, runA},
		} {
			if _, err := tx.Exec(
				`INSERT INTO lanes(lane_id, state, retention_state, run_id, leased_until) VALUES(?, ?, ?, ?, NULL)`,
				lane.id, run.LaneStateLeased, run.LaneRetentionLeased, lane.runID,
			); err != nil {
				return err
			}
		}
		// Dispatch + finish records so item-z and item-a are settled 2-node candidates.
		for _, c := range []Candidate{candZ, candA} {
			cCopy := c
			if err := appendEffect(tx, dispatchStartedKind, c.RunID, pendingWork{
				Done:      false,
				Candidate: &cCopy,
				Decision: Decision{
					Action: ActionDispatch,
					ItemID: c.ItemID,
					LaneID: c.LaneID,
					RunRequest: &run.Request{
						RunID:   c.RunID,
						ItemID:  c.ItemID,
						LaneID:  c.LaneID,
						NodeID:  "review",
						Backend: "fixture",
					},
				},
				BaseSHA: c.BaseSHA,
				Owner:   &dead,
			}, now.Add(-5*time.Minute)); err != nil {
				return err
			}
			if err := appendEffect(tx, run.FinishKind, c.RunID, map[string]any{
				"run_id":    c.RunID,
				"item_id":   c.ItemID,
				"lane_id":   c.LaneID,
				"node_id":   "review",
				"outcome":   "pass",
				"end_cause": "exit",
				"head_sha":  c.HeadSHA,
			}, now.Add(-4*time.Minute)); err != nil {
				return err
			}
		}
		// item-z became ready BEFORE item-a, then acquired an examination lease on the dead loop.
		if err := appendEffect(tx, candidateReadyKind, runZ, candZ, now.Add(-3*time.Minute)); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationClaimedKind, runZ, dead, now.Add(-2*time.Minute)); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationOwnerKind, runZ, dead, now.Add(-2*time.Minute)); err != nil {
			return err
		}
		// item-a finished review later (higher ReadySeq, alphabetically earlier ItemID).
		return appendEffect(tx, candidateReadyKind, runA, candA, now.Add(-1*time.Minute))
	})

	// Write a stale-SHA gate.done.json for runZ (from an earlier SHA before rebase/amend).
	gateDirZ := detachedGateDir(l.cfg.Root, l.cfg.Store, wtZ, runZ)
	if err := os.MkdirAll(gateDirZ, 0o755); err != nil {
		t.Fatal(err)
	}
	staleDone, err := json.Marshal(detachedGateDone{
		RunID:       runZ,
		BaseSHA:     ws.firstHead,
		HeadSHA:     "stale-earlier-sha",
		Interrupted: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gateDirZ, "gate.done.json"), staleDone, 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate loop restart: reapDeadAndExpired must reap the dead owner's examination
	// claim and unbounded lane lease despite the stale-SHA gate.done.json.
	restarted := replaceGraphLoop(t, f, l, l.cfg.Steps)
	reaped, err := restarted.reapDeadAndExpired(ctx, restarted.cfg.Now(), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if !reaped {
		t.Fatal("reapDeadAndExpired = false, want true for dead examination lease")
	}
	if holder := laneHolder(t, f, laneZ); holder != "" {
		t.Fatalf("lane %s still leased after startup reap: %q", laneZ, holder)
	}

	// findGateableCandidates must include both item-z and item-a, with item-z first (FIFO).
	candidates, err := restarted.findGateableCandidates(ctx)
	if err != nil {
		t.Fatalf("findGateableCandidates: %v", err)
	}
	if len(candidates) != 2 {
		t.Fatalf("findGateableCandidates = %+v, want 2 candidates", candidates)
	}
	if candidates[0].ItemID != "item-z" || candidates[1].ItemID != "item-a" {
		t.Fatalf("findGateableCandidates order = [%s, %s], want FIFO [item-z, item-a]", candidates[0].ItemID, candidates[1].ItemID)
	}
	if candidates[0].ReadySeq <= 0 || candidates[0].ReadySeq >= candidates[1].ReadySeq {
		t.Fatalf("ReadySeqs = [%d, %d], want 0 < ReadySeq(item-z) < ReadySeq(item-a)", candidates[0].ReadySeq, candidates[1].ReadySeq)
	}

	// GateSemaphore must also preserve FIFO ordering via GatePriority.Place even if item-a
	// arrives slightly earlier than item-z while the gate slot is busy.
	priZ := restarted.gatePriority(ctx, candZ, false, false)
	priA := restarted.gatePriority(ctx, candA, false, false)
	if priZ.Place <= 0 || priA.Place <= 0 || priZ.Place >= priA.Place {
		t.Fatalf("gatePriority Place = (z:%d, a:%d), want 0 < z < a", priZ.Place, priA.Place)
	}

	sem := NewGateSemaphoreWithPools(1, 0, 1)
	holder, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: 1, LastLLMTurnAt: now})
	if err != nil {
		t.Fatalf("initial Acquire: %v", err)
	}

	order := make(chan string, 2)
	doneA := make(chan error, 1)
	doneZ := make(chan error, 1)
	go func() {
		rel, err := sem.Acquire(ctx, priA)
		if err == nil {
			order <- "item-a"
			rel.Release()
		}
		doneA <- err
	}()
	// Wait until item-a is queued, then queue item-z.
	waitForQueued(t, sem, 1)
	go func() {
		rel, err := sem.Acquire(ctx, priZ)
		if err == nil {
			order <- "item-z"
			rel.Release()
		}
		doneZ <- err
	}()
	waitForQueued(t, sem, 2)

	holder.Release()
	if err := <-doneZ; err != nil {
		t.Fatalf("Acquire item-z: %v", err)
	}
	if err := <-doneA; err != nil {
		t.Fatalf("Acquire item-a: %v", err)
	}
	first, second := <-order, <-order
	if first != "item-z" || second != "item-a" {
		t.Fatalf("GateSemaphore dequeue order = [%s, %s], want [item-z, item-a]", first, second)
	}
}
