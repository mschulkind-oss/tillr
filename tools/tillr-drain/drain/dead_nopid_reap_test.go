package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A classify run owned by the current live loop that never recorded runner_pid
// (spawn_worker_process exited before the boundary was written) and has no
// goroutine or OS process must be reaped once its spawn grace has elapsed, so its
// lane lease does not hold a berth until leased_until expiry.
func TestDeadNoPIDRunOwnedByLiveLoopReapedAndFreesAgentLimit(t *testing.T) {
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
	startedAt := l.cfg.Now().Add(-10 * time.Minute).UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at)
			 VALUES(?, ?, ?, 'codex', 'running', ?, 0)`,
			runID, p.decision.ItemID, laneID, startedAt,
		)
		return err
	})

	reaped, err := l.reapDeadAndExpired(context.Background(), l.cfg.Now(), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if !reaped {
		t.Fatalf("expected reapDeadAndExpired to reap dead no-PID run %s", runID)
	}
	if holder := laneHolder(t, f, laneID); holder != "" {
		t.Fatalf("lane %s still leased to %s after dead no-PID reap", laneID, holder)
	}
	if !orphanedRuns(t, f)[runID] {
		t.Fatalf("dead no-PID run %s was not marked drain.orphaned", runID)
	}
	var runState string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, runID).Scan(&runState)
	})
	if runState != run.StateTimedOut {
		t.Fatalf("dead no-PID runs row state = %q, want %q", runState, run.StateTimedOut)
	}

	afterPlans := mustPlan(t, l)
	var dispatched bool
	for _, ap := range afterPlans {
		if ap.decision.Action == ActionDispatch {
			dispatched = true
			break
		}
	}
	if !dispatched {
		t.Fatalf("expected dispatch after reaping dead no-PID run, got %+v", afterPlans)
	}
}

// A no-PID run owned by the current live loop inside its spawn grace is still
// starting, so periodic reap must never evict it.
func TestFreshNoPIDRunOwnedByLiveLoopIsNeverEvicted(t *testing.T) {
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
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at)
			 VALUES(?, ?, ?, 'codex', 'running', ?, 0)`,
			runID, p.decision.ItemID, laneID, l.cfg.Now().UnixMilli(),
		)
		return err
	})

	reaped, err := l.reapDeadAndExpired(context.Background(), l.cfg.Now(), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if reaped {
		t.Fatalf("reapDeadAndExpired unexpectedly evicted freshly spawning no-PID run %s", runID)
	}
	if holder := laneHolder(t, f, laneID); holder != runID {
		t.Fatalf("lane %s holder = %q, want %q", laneID, holder, runID)
	}
}
