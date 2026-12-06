package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func strandSameOwnerClaim(t *testing.T, f refusalLoopFixture, l *Loop, c Candidate, leaseRun string, owner *LoopOwner) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, examinationClaimedKind, c.RunID, owner, l.cfg.Now()); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state=?, retention_state='leased', run_id=?, leased_until=NULL WHERE lane_id=?`, run.LaneStateLeased, leaseRun, c.LaneID)
		return err
	})
}

func strandedWork(t *testing.T, f refusalLoopFixture, l *Loop, c Candidate) *pendingWork {
	t.Helper()
	s := openFixture(t, f.storePath)
	defer s.Close()
	var w *pendingWork
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, err := readPending(r)
		w = works[c.ItemID]
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestAStrandedSameOwnerClaimAndItsUnboundedLeaseAreReclaimedByThePass(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	here, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	strandSameOwnerClaim(t, f, l, c, c.RunID, here)
	if w := strandedWork(t, f, l, c); w == nil || !w.Examining {
		t.Fatalf("fixture: no examination claim: %+v", w)
	}
	if err := l.reclaimDetachedGateExaminations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := strandedWork(t, f, l, c); w == nil || w.Examining || w.Examiner != nil {
		t.Fatalf("the stranded claim survived the pass: %+v", w)
	}
	if state, runID, _ := laneRow(t, f, c.LaneID); state != run.LaneStateIdle || runID != "" {
		t.Fatalf("the stranded lease is %s/%s, want idle", state, runID)
	}
	if got := laneReleases(t, f, c.RunID); len(got) != 1 || got[0] != "reap" {
		t.Fatalf("lane releases %v, want one reap", got)
	}
}

func TestAnUnboundedLeaseOfAnEarlierEndedRunOfTheSameItemIsReclaimed(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	earlier := "run-earlier-node"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
		if err := applyTerminal(tx, run.Record{RunID: earlier, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit}); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state=?, retention_state='leased', run_id=?, leased_until=NULL WHERE lane_id=?`, run.LaneStateLeased, earlier, c.LaneID)
		return err
	})
	if err := l.reclaimDetachedGateExaminations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state, runID, _ := laneRow(t, f, c.LaneID); state != run.LaneStateIdle || runID != "" {
		t.Fatalf("the earlier run's lease is %s/%s, want idle", state, runID)
	}
}

func TestAnActiveOrForeignExaminationClaimIsNotReclaimed(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	foreign, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	foreign.PID = 2147483647
	strandSameOwnerClaim(t, f, l, c, c.RunID, foreign)
	if err := l.reclaimDetachedGateExaminations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state, runID, _ := laneRow(t, f, c.LaneID); state != run.LaneStateLeased || runID != c.RunID {
		t.Fatalf("a foreign owner's lease is %s/%s, want kept", state, runID)
	}
	here, _ := currentLoopOwner()
	strandSameOwnerClaim(t, f, l, c, c.RunID, here)
	l.mu.Lock()
	l.examiningRuns[c.RunID] = true
	l.mu.Unlock()
	if err := l.reclaimDetachedGateExaminations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := strandedWork(t, f, l, c); w == nil || !w.Examining {
		t.Fatalf("an active in-memory examination was released: %+v", w)
	}
	if state, _, _ := laneRow(t, f, c.LaneID); state != run.LaneStateLeased {
		t.Fatalf("an active examination's lane is %s, want leased", state)
	}
}

func TestAStrandedClaimWithALiveRunFaceIsKept(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	here, _ := currentLoopOwner()
	strandSameOwnerClaim(t, f, l, c, c.RunID, here)
	fakeRunFace(t, l, c.RunID)
	if err := l.reclaimDetachedGateExaminations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := strandedWork(t, f, l, c); w == nil || !w.Examining {
		t.Fatalf("a claim with a live run face was released: %+v", w)
	}
	if state, _, _ := laneRow(t, f, c.LaneID); state != run.LaneStateLeased {
		t.Fatalf("lane is %s, want leased", state)
	}
}
