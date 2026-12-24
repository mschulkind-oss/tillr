package drain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestWhyNamesItemsHoldingReservedCapacity pins the operator view: when a lane is
// reserved by unfinished work with no lease, why names that item in the summary and
// in the human summary line, so the reservation is traceable without why --json.
func TestWhyNamesItemsHoldingReservedCapacity(t *testing.T) {
	f, l := passFixture(t, "holder")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		d := Decision{ItemID: "holder", LaneID: "holder", Action: ActionDispatch, Reason: ReasonReady, Attempt: 1, From: "queued", To: "running", RunRequest: &run.Request{}}
		d.RunRequest.ItemID, d.RunRequest.RunID, d.RunRequest.LaneID = "holder", "holder-run", "holder"
		identifyDecision(&d)
		raw, err := json.Marshal(pendingWork{Decision: d})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (0,?,'run','holder-run',?)`, dispatchStartedKind, string(raw))
		return err
	})
	s := openFixture(t, f.storePath)
	defer s.Close()
	snap := &worktreebudget.Snapshot{Items: map[string]worktreebudget.ItemUsage{"holder": {LaneID: "holder", HasWorktree: true}}}
	var summary WhySummary
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		answer, err := Why(r, Pass{ItemWorktrees: true, WorktreeSnapshot: snap}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		summary = answer.Summary
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if summary.LanesReserved != 1 {
		t.Fatalf("LanesReserved = %d, want 1", summary.LanesReserved)
	}
	if got := strings.Join(summary.ReservedHolders, ","); got != "holder" {
		t.Fatalf("ReservedHolders = %q, want holder", got)
	}
	if line := summary.String(); !strings.Contains(line, "reserved 1 (held by holder)") {
		t.Fatalf("summary line %q does not name the reservation holder", line)
	}
}

// TestWhyDoesNotReserveLaneForBlockedOrFaultHeldItemWithoutWorker pins the leaked-reservation
// fix: an owner-blocked item, or one held candidate-record-mismatch or settle-failed, with no
// live worker and no examination, holds no lane, while a plain unfinished item still does.
func TestWhyDoesNotReserveLaneForBlockedOrFaultHeldItemWithoutWorker(t *testing.T) {
	cases := []struct {
		name         string
		itemState    string
		faultReason  string
		holdReason   string
		wantReserved int
	}{
		{name: "owner-blocked", itemState: "blocked"},
		{name: "candidate-record-mismatch", faultReason: "candidate-record-mismatch"},
		{name: "settle-failed", faultReason: "settle-failed"},
		{name: "backend-window", holdReason: "backend-window"},
		{name: "intake-source-paused", holdReason: "intake-source-paused: generated"},
		{name: "condition-wait", holdReason: "condition-wait: dependency ready"},
		{name: "conflict-design", holdReason: "conflict-design"},
		{name: "split-call-design", holdReason: "split-call-design"},
		{name: "plain unfinished work still reserves", wantReserved: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "holder")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				d := Decision{ItemID: "holder", LaneID: "holder", Action: ActionDispatch, Reason: ReasonReady, Attempt: 1, From: "queued", To: "running", RunRequest: &run.Request{}}
				d.RunRequest.ItemID, d.RunRequest.RunID, d.RunRequest.LaneID = "holder", "holder-run", "holder"
				identifyDecision(&d)
				raw, err := json.Marshal(pendingWork{Decision: d})
				if err != nil {
					return err
				}
				if _, err = tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (0,?,'run','holder-run',?)`, dispatchStartedKind, string(raw)); err != nil {
					return err
				}
				if tc.itemState != "" {
					if _, err = tx.Exec(`UPDATE items SET state=? WHERE item_id='holder'`, tc.itemState); err != nil {
						return err
					}
				}
				if tc.faultReason != "" {
					fault, err := json.Marshal(map[string]any{"item_id": "holder", "run_id": "holder-run", "reason": tc.faultReason, "detail": "test"})
					if err != nil {
						return err
					}
					_, err = tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (1,'drain.item-fault','item','holder',?)`, string(fault))
					return err
				}
				if tc.holdReason != "" {
					_, err = tx.Exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at) VALUES('hold-holder','holder','hold',?,1)`, tc.holdReason)
					return err
				}
				return nil
			})
			s := openFixture(t, f.storePath)
			defer s.Close()
			snap := &worktreebudget.Snapshot{Items: map[string]worktreebudget.ItemUsage{"holder": {LaneID: "holder", HasWorktree: true}}}
			var summary WhySummary
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				answer, err := Why(r, Pass{ItemWorktrees: true, WorktreeSnapshot: snap}, l.cfg.Policy, nil)
				summary = answer.Summary
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if summary.LanesReserved != tc.wantReserved {
				t.Fatalf("LanesReserved = %d (holders %v), want %d", summary.LanesReserved, summary.ReservedHolders, tc.wantReserved)
			}
		})
	}
}
