package drain

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestStaleStageFailedClaimReleasedByGC reproduces a claim recorded before holdStageFailed
// retracted it: the stage-failed fault names a run that never launched, yet the lane is still
// leased to it with a dispatch row. The planner must not count that claim against the ordinary
// pool cap, and the GC step must retract it, so the lane is free for queued work.
func TestStaleStageFailedClaimReleasedByGC(t *testing.T) {
	const itemID = "item-a"
	const lane = "lane-1"
	const runID = "run-item-a-stale"
	f := newRefusalLoopFixture(t, itemID)
	l := f.loop(t, &recordingSteps{}, &unchangedFailingStager{err: errors.New("persistent staging fault")})
	l.cfg.Report = &strings.Builder{}
	ensureLaneDir(t, f, lane)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.LeaseLane(tx, lane, runID, nil, time.Now().UTC())
		return err
	})
	d := Decision{ItemID: itemID, LaneID: lane, Action: ActionDispatch, Attempt: 1,
		RunRequest: &run.Request{ItemID: itemID, LaneID: lane, RunID: runID, Backend: "fixture", WorkingDir: WorktreeDir}}
	if err := appendJudgment(context.Background(), f.storePath, dispatchStartedKind, "run", runID, pendingWork{Decision: d}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// The fault is recorded without the claim retraction (a pre-fix hold).
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: itemID, RunID: runID, LaneID: lane}, ReasonStageFailed, "persistent staging fault"); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		ordinary, expressPool, err := collectActiveAgentPools(r, time.Now().UTC(), works, nil, map[string]bool{itemID: false})
		if err != nil {
			return err
		}
		if len(ordinary) != 0 || len(expressPool) != 0 {
			t.Fatalf("stale stage-failed claim counts toward pool caps: ordinary %v express %v", ordinary, expressPool)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := l.releaseStaleStageFailedClaims(context.Background()); err != nil {
		t.Fatalf("releaseStaleStageFailedClaims: %v", err)
	}
	if state, leasedRun, _ := laneRow(t, f, lane); state == run.LaneStateLeased || leasedRun == runID {
		t.Fatalf("lane %s = (%s, %s), want released from %s", lane, state, leasedRun, runID)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var dispatchRows int
		if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE run_id=?`, runID).Scan(&dispatchRows); err != nil {
			return err
		}
		if dispatchRows != 0 {
			t.Fatalf("dispatch rows for %s = %d, want none after GC retraction", runID, dispatchRows)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A second pass finds nothing left to retract.
	if err := l.releaseStaleStageFailedClaims(context.Background()); err != nil {
		t.Fatalf("second releaseStaleStageFailedClaims: %v", err)
	}
}
