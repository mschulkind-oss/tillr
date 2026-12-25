package drain

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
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

func TestWhyAndPlanDoNotReserveIntakePausedWorkflowContinuation(t *testing.T) {
	f, l := passFixture(t, "holder", "next")
	at := l.cfg.Now()
	d := Decision{
		ItemID: "holder", LaneID: "holder", Action: ActionDispatch, Reason: ReasonReady,
		Attempt: 1, Seat: "review", NodeIndex: 1,
		Workflow: &Workflow{
			Name:   "two-stage",
			Stages: []WorkflowStage{{ID: "build", Seat: "build", Kind: "agent"}, {ID: "judge", Seat: "review", Kind: "agent"}},
			Exit:   &WorkflowExit{EvaluatorSlot: "judge"},
		},
		RunRequest: &run.Request{ItemID: "holder", RunID: "holder-judge", LaneID: "holder", Seat: "review", Backend: "fixture"},
	}
	identifyDecision(&d)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET intake_source=CASE WHEN item_id='holder' THEN 'request' ELSE 'generated' END`); err != nil {
			return err
		}
		return appendEffect(tx, "drain.node-advanced", d.RunRequest.RunID, pendingWork{Decision: d, Ready: true}, at)
	})
	// Scope holds are reported by planning, not necessarily written to dispatches.
	if _, err := runtimeconfig.Set(context.Background(), f.storePath, runtimeconfig.DispatchIntakeSources, []string{"generated"}, "whale", at, false); err != nil {
		t.Fatal(err)
	}
	lanes := []string{"lane-1"}
	pass := Pass{
		Now: at.Format(time.RFC3339Nano), ItemWorktrees: true, AvailableLanes: &lanes,
		WorktreeSnapshot: &worktreebudget.Snapshot{Items: map[string]worktreebudget.ItemUsage{"holder": {LaneID: "holder", HasWorktree: true}}},
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		answer, err := Why(r, pass, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		var holder WhyRow
		for _, row := range answer.Rows {
			if row.ItemID == "holder" {
				holder = row
			}
		}
		if holder.State != "in-queue" || holder.Position != "held" || holder.Reason != "intake-source-paused: request" || holder.Where != "queue / node judge" || holder.Decision.NodeIndex != 1 || holder.LaneStatus != "kept" {
			t.Fatalf("why holder = %+v, want paused judge with its lane kept", holder)
		}
		if s := answer.Summary; s.LanesWorkers != 0 || s.LanesReserved != 0 || len(s.ReservedHolders) != 0 {
			t.Errorf("why summary = %+v, want no workers or reservations", s)
		}
		envs, err := Plan(r, pass, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			if d.ItemID == "next" {
				if d.Action != ActionDispatch {
					t.Errorf("next = %+v, want dispatch into the freed ordinary slot", d)
				}
				return nil
			}
		}
		t.Fatal("no planner decision for next")
		return nil
	})

	// A worker that started before the pause still consumes the same ordinary slot.
	pid := os.Getpid()
	start, err := run.ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		req := *d.RunRequest
		req.TimeoutMS = 60_000
		if _, err := run.ClaimLease(context.Background(), tx, req, d.LaneID, at); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE runs SET state='running', runner_pid=?, runner_start=? WHERE run_id=?`, pid, start, req.RunID)
		return err
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		answer, err := Why(r, pass, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		if s := answer.Summary; s.LanesWorkers != 1 || s.LanesReserved != 0 || len(s.ReservedHolders) != 0 {
			t.Errorf("why summary = %+v, want one worker and no reservations", s)
		}
		for _, row := range answer.Rows {
			if row.ItemID == "next" {
				if row.Decision.Action == ActionDispatch {
					t.Errorf("next dispatched while the ordinary slot has a live worker: %+v", row)
				}
				return nil
			}
		}
		t.Fatal("why omitted next")
		return nil
	})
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
