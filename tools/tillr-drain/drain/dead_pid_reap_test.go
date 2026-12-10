package drain

import (
	"context"
	"os"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A worker run owned by the current live loop whose OS process died abruptly (leaving
// runs.state='running' with a dead/recycled runner_pid/runner_start and an unbounded
// lane lease) must be reconciled on the next reap pass so it frees its lane and does
// not starve --lanes N dispatch on agent-limit.
func TestDeadPIDRunningRowUnderCurrentLiveLoopReapedAndFreesAgentLimit(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID

	// Claim the lane under this live loop's own owner and session, and seed a running
	// row with a recycled/dead (runner_pid, runner_start) whose output streams are not
	// open for writing.
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runStreams(t, f, runID)
	selfPID := os.Getpid()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start)
			 VALUES(?, ?, ?, 'codex', 'running', ?, 0, ?, ?)`,
			runID, p.decision.ItemID, laneID, l.cfg.Now().UnixMilli(), selfPID, "999999999-recycled",
		)
		return err
	})

	// Before reaping, item-b is starved on agent-limit (1/1).
	beforePlans, _, err := l.passPlansModeWithHousekeeping(context.Background(), l.cfg.Now(), nil, false)
	if err != nil {
		t.Fatalf("passPlansModeWithHousekeeping before reap: %v", err)
	}
	var heldBefore bool
	for _, bp := range beforePlans {
		if bp.decision.ItemID == "item-b" && bp.decision.Action == ActionHold && bp.decision.Reason == ReasonAgentLimit {
			heldBefore = true
		}
	}
	if !heldBefore {
		t.Fatalf("expected item-b to be held on %s before reaping dead-PID run, got %+v", ReasonAgentLimit, beforePlans)
	}

	// Reap reconciles the dead-PID run even though the loop owner itself is still alive.
	reaped, err := l.reapDeadAndExpired(context.Background(), l.cfg.Now(), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if !reaped {
		t.Fatalf("expected reapDeadAndExpired to reconcile dead-PID run %s", runID)
	}

	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("lane %s still leased to %s after dead-PID reap", laneID, holder)
	}
	if !orphanedRuns(t, f)[runID] {
		t.Fatalf("dead-PID run %s was not marked drain.orphaned", runID)
	}
	var runState, endCause string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT state, COALESCE(end_cause, '') FROM runs WHERE run_id = ?`, runID).Scan(&runState, &endCause)
	})
	if runState != run.StateTimedOut || endCause != run.EndLeaseReclaimed {
		t.Fatalf("runs row = (%q, %q), want (%q, %q)", runState, endCause, run.StateTimedOut, run.EndLeaseReclaimed)
	}

	// After reaping, capacity is free and an item dispatches instead of starving on agent-limit.
	afterPlans := mustPlan(t, l)
	var dispatched bool
	for _, ap := range afterPlans {
		if ap.decision.Action == ActionDispatch {
			dispatched = true
			break
		}
	}
	if !dispatched {
		t.Fatalf("expected dispatch after reaping dead-PID run, got %+v", afterPlans)
	}
}

// A genuinely live worker in the current live domain (matching runner_pid and
// runner_start) must never be evicted by dead-PID reconciliation.
func TestLivePIDRunningRowUnderCurrentLiveLoopIsNeverEvicted(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	p := mustPlan(t, l)[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runStreams(t, f, runID)
	selfPID := os.Getpid()
	selfStart, err := run.ProcessStart(selfPID)
	if err != nil || selfStart == "" {
		t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start)
			 VALUES(?, ?, ?, 'codex', 'running', ?, 0, ?, ?)`,
			runID, p.decision.ItemID, laneID, l.cfg.Now().UnixMilli(), selfPID, selfStart,
		)
		return err
	})

	reaped, err := l.reapDeadAndExpired(context.Background(), l.cfg.Now(), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if reaped {
		t.Fatalf("reapDeadAndExpired unexpectedly evicted genuinely live-PID run %s", runID)
	}
	if holder := laneHolder(t, f, laneID); holder != runID {
		t.Fatalf("lane %s holder = %q, want %q", laneID, holder, runID)
	}
	var runState string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, runID).Scan(&runState)
	})
	if runState != run.StateRunning {
		t.Fatalf("live-PID runs row state = %q, want %q", runState, run.StateRunning)
	}
}

// Reaping a dead single-worker run whose lane worktree is absent (so headOf returns
// empty) must settle and mark the run examined instead of looping on settle-failed
// ("cannot pin lane ...: head SHA is empty").
func TestReapDeadSingleRunWithEmptyHeadSettlesWithoutSettleFailed(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.ItemWorktrees = true
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	runStreams(t, f, runID)
	// Remove the lane worktree so headOf(ctx, laneID) returns "".
	if err := os.RemoveAll(l.laneTarget(laneID)); err != nil {
		t.Fatalf("RemoveAll lane worktree: %v", err)
	}
	if head := l.headOf(ctx, laneID); head != "" {
		t.Fatalf("headOf(%s) = %q, want empty", laneID, head)
	}

	selfPID := os.Getpid()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start)
			 VALUES(?, ?, ?, 'codex', 'running', ?, 0, ?, ?)`,
			runID, p.decision.ItemID, laneID, l.cfg.Now().UnixMilli(), selfPID, "999999999-recycled",
		)
		return err
	})

	reaped, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if !reaped {
		t.Fatalf("expected reapDeadAndExpired to reconcile dead-PID run %s", runID)
	}

	// Must not record a settle-failed fault, and must mark the run examined so
	// subsequent passes do not repeat settlement.
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults[p.decision.ItemID]; held {
			t.Fatalf("unexpected fault for %s after reap: %+v", p.decision.ItemID, fault)
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		if w := works[p.decision.ItemID]; w != nil && !w.Done {
			t.Fatalf("pending work for %s still not done after reap: %+v", p.decision.ItemID, w)
		}
		return nil
	})

	// A second reap pass must be a no-op with no fault recorded.
	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
		t.Fatalf("second reapDeadAndExpired: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults[p.decision.ItemID]; held {
			t.Fatalf("unexpected fault on second reap for %s: %+v", p.decision.ItemID, fault)
		}
		return nil
	})

	// Item is immediately eligible for dispatch again rather than wedged on settle-failed.
	afterPlans := mustPlan(t, l)
	if len(afterPlans) == 0 || afterPlans[0].decision.Action != ActionDispatch || afterPlans[0].decision.ItemID != "item-a" {
		t.Fatalf("plan after reap = %+v, want ActionDispatch for item-a", afterPlans)
	}
}
