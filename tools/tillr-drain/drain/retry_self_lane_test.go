package drain

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRetriedWorkflowItemReusesOwnReservedLane(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	now := l.cfg.Now().UTC()
	stamp := now.Format(time.RFC3339)

	writerRunID := "run-item-a-a2-n3"
	readerRunID := "run-item-a-a2-n4"
	wf := &Workflow{
		Name:   "audible-deliver",
		Stages: []WorkflowStage{{ID: "build", Seat: "build", Kind: "agent"}},
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`); err != nil {
			return err
		}
		if err := applyTerminal(tx, run.Record{
			RunID:        writerRunID,
			ItemID:       "item-a",
			LaneID:       "lane-1",
			Seat:         "build",
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    stamp,
			FinishedAt:   stamp,
			ArtifactRefs: []run.ArtifactRef{},
			EndCause:     run.EndNormalExit,
		}); err != nil {
			return err
		}
		if err := applyTerminal(tx, run.Record{
			RunID:        readerRunID,
			ItemID:       "item-a",
			LaneID:       "lane-1",
			Seat:         "review",
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    now.Add(time.Minute).Format(time.RFC3339),
			FinishedAt:   now.Add(time.Minute).Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
			EndCause:     run.EndNormalExit,
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, judgeRequestKind, readerRunID, map[string]any{
			"item_id":          "item-a",
			"writer_run_id":    writerRunID,
			"seat":             "review",
			"post_gate_reader": "compliance",
		}, now.Add(time.Minute)); err != nil {
			return err
		}
		// Record run.finish on readerRunID so AbandonedPendingWork returns false and
		// pending work keeps lane-1 reserved without an active lease.
		if err := appendEffect(tx, "run.finish", readerRunID, map[string]any{
			"run_id":  readerRunID,
			"item_id": "item-a",
			"state":   "exited",
		}, now.Add(time.Minute)); err != nil {
			return err
		}
		d := Decision{
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Action:     ActionDispatch,
			Reason:     ReasonReady,
			Attempt:    2,
			Seat:       "build",
			Workflow:   wf,
			NodeIndex:  0,
			From:       "queued",
			To:         "running",
			RunRequest: &run.Request{ItemID: "item-a", RunID: readerRunID, LaneID: "lane-1", Seat: "build", Backend: "fixture"},
		}
		identifyDecision(&d)
		if err := appendEffect(tx, nodeAdvancedKind, readerRunID, pendingWork{Decision: d, Ready: true, ParentRunID: writerRunID}, now.Add(time.Minute)); err != nil {
			return err
		}
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID: "item-a",
			RunID:  readerRunID,
			By:     "operator",
			Why:    "retry workflow item",
			At:     now.Add(2 * time.Minute),
		})
		return err
	})

	lanes := []string{"lane-1"}
	pass := Pass{
		Root:           f.root,
		StorePath:      f.storePath,
		Now:            now.Add(3 * time.Minute).Format(time.RFC3339),
		AvailableLanes: &lanes,
	}
	var got Decision
	var found bool
	fixtureRead(t, f, func(r *store.Reader) error {
		envs, err := Plan(r, pass, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			if d.ItemID == "item-a" {
				got = d
				found = true
				break
			}
		}
		return nil
	})
	if !found {
		t.Fatal("expected decision for item-a")
	}
	if got.Action != ActionRetry || got.LaneID != "lane-1" {
		t.Fatalf("decision = (action=%s, lane=%s, reason=%s), want (retry, lane-1)", got.Action, got.LaneID, got.Reason)
	}
}
