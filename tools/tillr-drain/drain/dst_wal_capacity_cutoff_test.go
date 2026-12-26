package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// A reader pinned across the owner checkpoint must not turn a planner read into a
// fatal BUSY failure, and the same eligible item must not be admitted twice.
func TestDSTBugClass_WALReaderPinDuringOwnerCheckpointAndPlanner(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 2, "item-a")
	steps := &recordingSteps{}
	l := f.loop(t, steps, &itemContentStager{})
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	if err := l.refreshSession(context.Background(), now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }

	release := holdReadSnapshot(t, f.storePath)
	plans, _, err := l.passPlans(context.Background(), now)
	if err != nil {
		release()
		t.Fatalf("planner failed with a pinned read-only WAL reader: %v", err)
	}
	if len(plans) == 0 {
		release()
		t.Fatal("planner returned no decisions while the WAL reader was pinned")
	}

	now = now.Add(CheckpointInterval)
	if err := l.checkpointIfDue(context.Background()); err != nil {
		release()
		t.Fatalf("owner checkpoint with pinned reader: %v", err)
	}
	release()
	now = now.Add(CheckpointInterval)
	if err := l.checkpointIfDue(context.Background()); err != nil {
		t.Fatalf("owner checkpoint after reader release: %v", err)
	}
	if len(cycles) == 0 || cycles[len(cycles)-1].FenceTimedOut {
		t.Fatalf("checkpoint after releasing reader did not complete cleanly: %+v", cycles)
	}

	onePassNoStop(t, l)
	if got := steps.ran("item-a"); !got {
		t.Fatal("item-a was never dispatched after the reader released")
	}
	if got := steps.items(); len(got) != 1 || got[0] != "item-a" {
		t.Fatalf("dispatches = %v, want exactly [item-a]", got)
	}
}

// A pass uses one cutoff membership snapshot; an edit made after that pass changes
// admission on the following pass, not midway through the first one.
func TestDSTBugClass_CutoffPassSnapshotConsistency(t *testing.T) {
	f, l, _ := milestoneCutoffFixture(t)
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	first := mustPlan(t, l)
	firstByID := map[string]plannedApplication{}
	for _, p := range first {
		firstByID[p.decision.ItemID] = p
	}
	if p, ok := firstByID["item-post"]; !ok || p.decision.Action == ActionDispatch || p.decision.Action == ActionRetry {
		t.Fatalf("first pass did not consistently hold item-post behind the cutoff: %+v (present=%v)", p, ok)
	}
	if p, ok := firstByID["item-m2"]; !ok || (p.decision.Action != ActionDispatch && p.decision.Action != ActionRetry) {
		t.Fatalf("first pass failed to release the in-cutoff berth for item-m2: %+v (present=%v)", p, ok)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET roadmap_milestone='v0.9: Reliable local storage' WHERE item_id='item-post'`)
		return err
	})
	second := mustPlan(t, l)
	for _, p := range second {
		if p.decision.ItemID == "item-post" {
			if p.decision.Action != ActionDispatch && p.decision.Action != ActionRetry {
				t.Fatalf("next pass did not apply new cutoff membership: %+v", p.decision)
			}
			return
		}
	}
	t.Fatal("next pass omitted item-post after its cutoff membership changed")
}
