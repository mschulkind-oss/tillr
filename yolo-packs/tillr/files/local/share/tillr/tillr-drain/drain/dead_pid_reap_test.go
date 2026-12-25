package drain

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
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

	// Before reaping, the dead-PID run holds no ordinary pool berth, so item-b is
	// not held on agent-limit; it waits only for the still-leased lane (no-lane).
	beforePlans, _, err := l.passPlansModeWithHousekeeping(context.Background(), l.cfg.Now(), nil, false, nil, false)
	if err != nil {
		t.Fatalf("passPlansModeWithHousekeeping before reap: %v", err)
	}
	var heldBefore bool
	for _, bp := range beforePlans {
		if bp.decision.ItemID == "item-b" && bp.decision.Action == ActionHold && bp.decision.Reason == ReasonNoLane {
			heldBefore = true
		}
		if bp.decision.ItemID == "item-b" && bp.decision.Reason == ReasonAgentLimit {
			t.Fatalf("dead-PID stale run consumed the ordinary pool cap before reap: %+v", bp.decision)
		}
	}
	if !heldBefore {
		t.Fatalf("expected item-b to be held on %s before reaping dead-PID run, got %+v", ReasonNoLane, beforePlans)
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

// Regression test for TILLR-116: a run already in terminal machine_state "succeeded"
// (with a dead PID and stale lane lease on startup after a container/jail relaunch)
// must be skipped cleanly by dead-run reap without attempting the undeclared
// "succeeded" -> "interrupted" transition, leaving the run in "succeeded" while
// releasing its stale lane lease.
func TestStartupDeadRunReapSkipsTerminalSucceededRunWithDeadPIDAndStaleLease(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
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

	// Record a terminal succeeded run first, then leave a stale running/dead-PID row
	// + stale lane lease (the exact shape that previously crashed startup dead-run
	// reap with `undeclared run transition "succeeded" -> "interrupted"`).
	exitZero := 0
	rec := run.Record{
		RunID:        runID,
		ItemID:       p.decision.ItemID,
		LaneID:       laneID,
		Backend:      "codex",
		State:        run.StateExited,
		ExitCode:     &exitZero,
		EndCause:     run.EndNormalExit,
		StartedAt:    l.cfg.Now().UTC().Format(time.RFC3339),
		FinishedAt:   l.cfg.Now().UTC().Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{},
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal run.Record: %v", err)
	}
	selfPID := os.Getpid()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          run.RecordKind,
			ID:            "run-record-" + runID,
			Producer:      record.Producer{System: record.System, Utility: "test", Version: "1"},
			CreatedAt:     l.cfg.Now().UTC(),
			Subject:       &record.Subject{Kind: "run", ID: runID},
			Payload:       body,
		}); err != nil {
			return err
		}
		// Simulate a stale lane lease and a dead-PID running marker on the already-succeeded run.
		if _, err := tx.Exec(
			`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, run.LaneRetentionLeased, runID, laneID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(
			`UPDATE runs SET state = ?, runner_pid = ?, runner_start = ? WHERE run_id = ?`,
			run.StateRunning, selfPID, "999999999-recycled", runID,
		)
		return err
	})

	// Startup dead-run reap must succeed cleanly without attempting succeeded -> interrupted.
	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
		t.Fatalf("reapDeadAndExpired failed on succeeded run: %v", err)
	}

	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("stale lane %s still leased to %q after reap, want free", laneID, holder)
	}
	var machineState string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT machine_state FROM runs WHERE run_id = ?`, runID).Scan(&machineState)
	})
	if machineState != run.RunMachineSucceeded {
		t.Fatalf("runs.machine_state = %q, want %q", machineState, run.RunMachineSucceeded)
	}
	if orphanedRuns(t, f)[runID] {
		t.Fatalf("terminal succeeded run %s must not be marked drain.orphaned", runID)
	}

	// A second reap pass must also succeed cleanly.
	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
		t.Fatalf("second reapDeadAndExpired failed: %v", err)
	}
}

// Regression test for TILLR-116: a run already in terminal machine_state "succeeded"
// whose dispatch owner died and which has a dangling run.resume event + stale lane
// lease must release the lane cleanly without attempting "succeeded" -> "interrupted".
func TestStartupDeadRunReapSkipsTerminalSucceededRunWithActiveResumeAndDeadOwner(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

	plans := mustPlan(t, l)
	if len(plans) == 0 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan = %+v, want dispatch for item-a", plans)
	}
	p := plans[0]
	runID := p.decision.RunRequest.RunID
	laneID := p.decision.LaneID

	deadOwnerClaim(t, f, l, p)
	runStreams(t, f, runID)

	exitZero := 0
	rec := run.Record{
		RunID:        runID,
		ItemID:       p.decision.ItemID,
		LaneID:       laneID,
		Backend:      "codex",
		State:        run.StateExited,
		ExitCode:     &exitZero,
		EndCause:     run.EndNormalExit,
		StartedAt:    l.cfg.Now().UTC().Format(time.RFC3339),
		FinishedAt:   l.cfg.Now().UTC().Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{},
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal run.Record: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          run.RecordKind,
			ID:            "run-record-" + runID,
			Producer:      record.Producer{System: record.System, Utility: "test", Version: "1"},
			CreatedAt:     l.cfg.Now().UTC(),
			Subject:       &record.Subject{Kind: "run", ID: runID},
			Payload:       body,
		}); err != nil {
			return err
		}
		// Simulate a dangling run.resume event after run.finish and a stale lane lease.
		if _, err := tx.Append(event.Event{
			Kind:       run.ResumeKind,
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    []byte(`{"run_id":"` + runID + `"}`),
			At:         l.cfg.Now().UTC().Add(time.Second),
		}); err != nil {
			return err
		}
		_, err := tx.Exec(
			`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, run.LaneRetentionLeased, runID, laneID,
		)
		return err
	})

	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now().Add(2*time.Second), nil); err != nil {
		t.Fatalf("reapDeadAndExpired failed on succeeded resumed run: %v", err)
	}

	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("stale lane %s still leased to %q after reap, want free", laneID, holder)
	}
	var machineState string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT machine_state FROM runs WHERE run_id = ?`, runID).Scan(&machineState)
	})
	if machineState != run.RunMachineSucceeded {
		t.Fatalf("runs.machine_state = %q, want %q", machineState, run.RunMachineSucceeded)
	}
}

// Regression test for TILLR-193: a judge node whose worker PID is dead, whose
// runs row reached machine_state "succeeded" (artifacts/verdict=pass written before
// the owning loop exited), and which still holds a lane lease must be settled by
// startup reap. It must leave runs.state out of "running" and free the lane, and
// must not stay in run-live across restarts.
func TestStartupDeadRunReapSettlesFinishedJudgeRunWithDeadPIDAndStaleLease(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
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

	exitZero := 0
	rec := run.Record{
		RunID:        runID,
		ItemID:       p.decision.ItemID,
		LaneID:       laneID,
		Backend:      "codex",
		Workflow:     "work-then-judge@v1",
		Node:         "judge",
		State:        run.StateExited,
		ExitCode:     &exitZero,
		EndCause:     run.EndNormalExit,
		StartedAt:    l.cfg.Now().UTC().Format(time.RFC3339),
		FinishedAt:   l.cfg.Now().UTC().Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{},
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal run.Record: %v", err)
	}
	selfPID := os.Getpid()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          run.RecordKind,
			ID:            "run-record-" + runID,
			Producer:      record.Producer{System: record.System, Utility: "test", Version: "1"},
			CreatedAt:     l.cfg.Now().UTC(),
			Subject:       &record.Subject{Kind: "run", ID: runID},
			Payload:       body,
		}); err != nil {
			return err
		}
		// The judge run finished with machine_state succeeded, but its row still reads
		// running with a dead worker PID and the lane is still leased to it.
		if _, err := tx.Exec(
			`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`,
			run.LaneStateLeased, run.LaneRetentionLeased, runID, laneID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(
			`UPDATE runs SET state = ?, runner_pid = ?, runner_start = ? WHERE run_id = ?`,
			run.StateRunning, selfPID, "999999999-recycled", runID,
		)
		return err
	})

	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
		t.Fatalf("reapDeadAndExpired failed on finished judge run: %v", err)
	}

	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("stale lane %s still leased to %q after reap, want free", laneID, holder)
	}
	var state, machineState string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state, machine_state FROM runs WHERE run_id = ?`, runID).Scan(&state, &machineState)
	})
	if state == run.StateRunning {
		t.Fatalf("runs.state = %q after reap with terminal machine_state %q, want settled", state, machineState)
	}
	if machineState != run.RunMachineSucceeded {
		t.Fatalf("runs.machine_state = %q, want %q", machineState, run.RunMachineSucceeded)
	}
	if orphanedRuns(t, f)[runID] {
		t.Fatalf("finished judge run %s must not be marked drain.orphaned", runID)
	}

	if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
		t.Fatalf("second reapDeadAndExpired failed: %v", err)
	}
}
