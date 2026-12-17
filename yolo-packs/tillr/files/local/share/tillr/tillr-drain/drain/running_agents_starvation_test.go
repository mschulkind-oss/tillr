package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestHeldOrLostWorkflowWorksDoNotStarveDispatch reproduces the live 0/12
// dispatch starvation deadlock where AIMD reduced ordinary lanes to 2 while
// four non-running workflow works (fault-held ready nodes, a run-lost orphan,
// an owner-blocked ready node, and a dependency-blocked ready node) remained
// counted as active ordinary agents and blocked all ordinary dispatches with
// ReasonAgentLimit.
func TestHeldOrLostWorkflowWorksDoNotStarveDispatch(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t,
		"item-stage-fault",
		"item-run-lost",
		"item-owner-wait",
		"item-dep-blocked",
		"item-blocker",
		"item-queued",
	)
	at := l.cfg.Now().UTC()

	w := &Workflow{
		Name:    "planned-build",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{{From: "plan", To: "work"}},
	}

	reqStageFault := &run.Request{RunID: "run-item-stage-fault-a6-n2", ItemID: "item-stage-fault", LaneID: "item-stage-fault", Backend: "fixture", Seat: "build", NodeID: "work"}
	decStageFault := Decision{ItemID: "item-stage-fault", LaneID: "item-stage-fault", Action: ActionDispatch, Attempt: 6, Workflow: w, NodeIndex: 1, Seat: "build", RunRequest: reqStageFault}

	reqRunLost := &run.Request{RunID: "run-item-run-lost-a1-n1", ItemID: "item-run-lost", LaneID: "item-run-lost", Backend: "fixture", Seat: "plan", NodeID: "plan"}
	decRunLost := Decision{ItemID: "item-run-lost", LaneID: "item-run-lost", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 0, Seat: "plan", RunRequest: reqRunLost}

	reqOwnerWait := &run.Request{RunID: "run-item-owner-wait-a10-n2", ItemID: "item-owner-wait", LaneID: "item-owner-wait", Backend: "fixture", Seat: "build", NodeID: "work"}
	decOwnerWait := Decision{ItemID: "item-owner-wait", LaneID: "item-owner-wait", Action: ActionDispatch, Attempt: 10, Workflow: w, NodeIndex: 1, Seat: "build", RunRequest: reqOwnerWait}

	reqDepBlocked := &run.Request{RunID: "run-item-dep-blocked-a2-n2", ItemID: "item-dep-blocked", LaneID: "item-dep-blocked", Backend: "fixture", Seat: "build", NodeID: "work"}
	decDepBlocked := Decision{ItemID: "item-dep-blocked", LaneID: "item-dep-blocked", Action: ActionDispatch, Attempt: 2, Workflow: w, NodeIndex: 1, Seat: "build", RunRequest: reqDepBlocked}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		// 1. item-stage-fault: ready node advanced, never created a runs row, held on stage-failed.
		if err := appendEffect(tx, dispatchStartedKind, reqStageFault.RunID, &pendingWork{Decision: decStageFault, Ready: true}, at); err != nil {
			return err
		}
		// 2. item-run-lost: timed-out/lease-reclaimed run marked run-lost, lane idle.
		if err := appendEffect(tx, dispatchStartedKind, reqRunLost.RunID, &pendingWork{Decision: decRunLost}, at); err != nil {
			return err
		}
		atStr := at.Format("2006-01-02T15:04:05Z07:00")
		if err := applyTerminal(tx, run.Record{
			RunID: reqRunLost.RunID, ItemID: "item-run-lost", LaneID: "item-run-lost", Backend: "fixture",
			State: run.StateTimedOut, StartedAt: atStr, FinishedAt: atStr,
			ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndLeaseReclaimed,
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, "drain.orphaned", reqRunLost.RunID, map[string]any{"run_lost": "log: the run's log is missing or empty"}, at); err != nil {
			return err
		}
		// 3. item-owner-wait: ready node advanced, item blocked waiting on owner.
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked', waiting_on = ? WHERE item_id = 'item-owner-wait'`,
			`{"waiter":"owner","reason":"owner decision required","source":"state"}`); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, reqOwnerWait.RunID, &pendingWork{Decision: decOwnerWait, Ready: true}, at); err != nil {
			return err
		}
		// 4. item-dep-blocked: ready node advanced, blocked by unfinished item-blocker.
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES ('item-dep-blocked', 'item-blocker', 'blocked_by')`); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, reqDepBlocked.RunID, &pendingWork{Decision: decDepBlocked, Ready: true}, at); err != nil {
			return err
		}
		return nil
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-stage-fault", RunID: reqStageFault.RunID, LaneID: "item-stage-fault"}, ReasonStageFailed, "staging failed"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveOrdinaryAgents(r, at, works, byRun, nil)
		if err != nil {
			return err
		}
		if len(active) != 0 {
			t.Fatalf("collectActiveOrdinaryAgents = %v, want empty (held/lost/blocked workflow works must not consume ordinary slots)", active)
		}
		return nil
	})

	// With AIMD-reduced ordinary limit of 2, item-queued must dispatch rather than
	// starve behind the 4 non-running workflow works.
	lanes := []string{"lane-1", "lane-2"}
	pass := Pass{Now: at.Format("2006-01-02T15:04:05Z07:00"), AvailableLanes: &lanes, ItemWorktrees: true, Build: l.plannerBuild()}
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-queued"].Action != ActionDispatch {
		t.Fatalf("item-queued = %+v, want ActionDispatch (must not be held on agent-limit by dead/held works)", got["item-queued"])
	}
}

func TestHeldOrLostExpressWorksAndFaultLeasesDoNotConsumeExpressSlots(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t,
		"item-exp-preserve-fault",
		"item-exp-stage-fault",
		"item-exp-run-lost",
		"item-exp-owner-wait",
	)
	at := l.cfg.Now().UTC()
	expressByID := map[string]bool{}
	for _, id := range []string{"item-exp-preserve-fault", "item-exp-stage-fault", "item-exp-run-lost", "item-exp-owner-wait"} {
		setItemExpress(t, f, id, true)
		expressByID[id] = true
	}

	w := &Workflow{
		Name:    "planned-build",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{{From: "plan", To: "work"}},
	}

	reqPreserve := &run.Request{RunID: "run-exp-preserve-a1-n1", ItemID: "item-exp-preserve-fault", LaneID: "item-exp-preserve-fault", Backend: "fixture", Seat: "build"}
	decPreserve := Decision{ItemID: "item-exp-preserve-fault", LaneID: "item-exp-preserve-fault", Action: ActionDispatch, Attempt: 1, RunRequest: reqPreserve}

	reqStageFault := &run.Request{RunID: "run-exp-stage-fault-a2-n2", ItemID: "item-exp-stage-fault", LaneID: "item-exp-stage-fault", Backend: "fixture", Seat: "build", NodeID: "work"}
	decStageFault := Decision{ItemID: "item-exp-stage-fault", LaneID: "item-exp-stage-fault", Action: ActionDispatch, Attempt: 2, Workflow: w, NodeIndex: 1, Seat: "build", RunRequest: reqStageFault}

	reqRunLost := &run.Request{RunID: "run-exp-run-lost-a1-n1", ItemID: "item-exp-run-lost", LaneID: "item-exp-run-lost", Backend: "fixture", Seat: "plan", NodeID: "plan"}
	decRunLost := Decision{ItemID: "item-exp-run-lost", LaneID: "item-exp-run-lost", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 0, Seat: "plan", RunRequest: reqRunLost}

	reqOwnerWait := &run.Request{RunID: "run-exp-owner-wait-a3-n2", ItemID: "item-exp-owner-wait", LaneID: "item-exp-owner-wait", Backend: "fixture", Seat: "build", NodeID: "work"}
	decOwnerWait := Decision{ItemID: "item-exp-owner-wait", LaneID: "item-exp-owner-wait", Action: ActionDispatch, Attempt: 3, Workflow: w, NodeIndex: 1, Seat: "build", RunRequest: reqOwnerWait}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		atStr := at.Format("2006-01-02T15:04:05Z07:00")
		// 1. item-exp-preserve-fault: exited run, unbounded leased lane, preserve-failed fault.
		if _, err := run.ClaimLease(ctx, tx, *reqPreserve, "item-exp-preserve-fault", at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, reqPreserve.RunID, &pendingWork{Decision: decPreserve}, at); err != nil {
			return err
		}
		if err := applyTerminal(tx, run.Record{
			RunID: reqPreserve.RunID, ItemID: "item-exp-preserve-fault", LaneID: "item-exp-preserve-fault", Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0), StartedAt: atStr, FinishedAt: atStr,
			ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE lanes SET state = ?, retention_state = 'leased', run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, reqPreserve.RunID, "item-exp-preserve-fault"); err != nil {
			return err
		}
		// 2. item-exp-stage-fault: ready node, lane idle, stage-failed fault.
		if err := appendEffect(tx, dispatchStartedKind, reqStageFault.RunID, &pendingWork{Decision: decStageFault, Ready: true}, at); err != nil {
			return err
		}
		// 3. item-exp-run-lost: timed-out run marked run-lost, lane idle.
		if err := appendEffect(tx, dispatchStartedKind, reqRunLost.RunID, &pendingWork{Decision: decRunLost}, at); err != nil {
			return err
		}
		if err := applyTerminal(tx, run.Record{
			RunID: reqRunLost.RunID, ItemID: "item-exp-run-lost", LaneID: "item-exp-run-lost", Backend: "fixture",
			State: run.StateTimedOut, StartedAt: atStr, FinishedAt: atStr,
			ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndLeaseReclaimed,
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, "drain.orphaned", reqRunLost.RunID, map[string]any{"run_lost": "log: missing"}, at); err != nil {
			return err
		}
		// 4. item-exp-owner-wait: ready node, item blocked waiting on owner.
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked', waiting_on = ? WHERE item_id = 'item-exp-owner-wait'`,
			`{"waiter":"owner","reason":"owner decision required","source":"state"}`); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, reqOwnerWait.RunID, &pendingWork{Decision: decOwnerWait, Ready: true}, at)
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-exp-preserve-fault", RunID: reqPreserve.RunID, LaneID: "item-exp-preserve-fault"}, ReasonPreserveFailed, "worktree missing"); err != nil {
		t.Fatalf("holdItemFault preserve: %v", err)
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-exp-stage-fault", RunID: reqStageFault.RunID, LaneID: "item-exp-stage-fault"}, ReasonStageFailed, "staging failed"); err != nil {
		t.Fatalf("holdItemFault stage: %v", err)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveExpressAgents(r, at, works, byRun, expressByID)
		if err != nil {
			return err
		}
		if len(active) != 0 {
			t.Fatalf("collectActiveExpressAgents = %v, want empty", active)
		}
		return nil
	})
}

func TestSyntheticWorkflowRestartRunsDoNotStarveDispatch(t *testing.T) {
	f, l := passFixture(t, "item-restart-ready", "item-restart-ended", "item-queued")
	at := l.cfg.Now().UTC()

	w := &Workflow{
		Name:    "planned-build",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{{From: "plan", To: "work"}},
	}

	reqReady := &run.Request{RunID: "run-item-restart-ready-a1-n1-restart", ItemID: "item-restart-ready", LaneID: "item-restart-ready", Backend: "fixture", Seat: "plan", NodeID: "plan"}
	decReady := Decision{
		ItemID:          "item-restart-ready",
		LaneID:          "item-restart-ready",
		Action:          ActionDispatch,
		Reason:          "workflow-next-node",
		Attempt:         1,
		Workflow:        w,
		NodeIndex:       0,
		Seat:            "plan",
		WorkflowRestart: true,
		RunRequest:      reqReady,
	}

	reqEnded := &run.Request{RunID: "run-item-restart-ended-a1-n1-restart", ItemID: "item-restart-ended", LaneID: "item-restart-ended", Backend: "fixture", Seat: "plan", NodeID: "plan"}
	decEnded := Decision{
		ItemID:          "item-restart-ended",
		LaneID:          "item-restart-ended",
		Action:          ActionDispatch,
		Reason:          "workflow-next-node",
		Attempt:         1,
		Workflow:        w,
		NodeIndex:       0,
		Seat:            "plan",
		WorkflowRestart: true,
		RunRequest:      reqEnded,
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		// 1. Synthetic -restart record in work.Ready (workflow-next-node) without a running OS worker process.
		if err := appendEffect(tx, nodeAdvancedKind, reqReady.RunID, &pendingWork{Decision: decReady, Ready: true}, at); err != nil {
			return err
		}
		// 2. Synthetic -restart record whose runs row already ended (timed_out / lease-reclaimed) on an unleased lane.
		if err := appendEffect(tx, dispatchStartedKind, reqEnded.RunID, &pendingWork{Decision: decEnded}, at); err != nil {
			return err
		}
		atStr := at.Format("2006-01-02T15:04:05Z07:00")
		return applyTerminal(tx, run.Record{
			RunID: reqEnded.RunID, ItemID: "item-restart-ended", LaneID: "item-restart-ended", Backend: "fixture",
			State: run.StateTimedOut, StartedAt: atStr, FinishedAt: atStr,
			ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndLeaseReclaimed,
		})
	})

	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveOrdinaryAgents(r, at, works, byRun, nil)
		if err != nil {
			return err
		}
		if len(active) != 0 {
			t.Fatalf("collectActiveOrdinaryAgents = %v, want empty (non-running synthetic -restart records must not consume ordinary slots)", active)
		}
		return nil
	})

	lanes := []string{"lane-1", "lane-2"}
	pass := Pass{Now: at.Format("2006-01-02T15:04:05Z07:00"), AvailableLanes: &lanes, ItemWorktrees: true, Build: l.plannerBuild()}
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-queued"].Action != ActionDispatch {
		t.Fatalf("item-queued = %+v, want ActionDispatch (must not be held on agent-limit by non-running synthetic -restart records)", got["item-queued"])
	}
}
