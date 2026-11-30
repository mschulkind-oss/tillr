package drain

import (
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCandidateCarriedRebindsAGatedCandidateForExamination(t *testing.T) {
	f, l := passFixture(t, "item-a")
	now := l.cfg.Now().UTC()
	old := Candidate{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1", BaseSHA: "b0", HeadSHA: "h0", WorkerHeadSHA: "w0", ObservedTrunk: "t0"}
	carried := Candidate{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1", BaseSHA: "b1", HeadSHA: "h1", WorkerHeadSHA: "w1", ObservedTrunk: "t1"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		work := pendingWork{
			Decision: Decision{Action: ActionDispatch, ItemID: "item-a", LaneID: "lane-1",
				RunRequest: &run.Request{RunID: old.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}},
			BaseSHA: "b0",
		}
		for _, step := range []struct {
			kind string
			v    any
		}{{dispatchStartedKind, work}, {candidateGatedKind, old}, {examinationClaimedKind, LoopOwner{}}} {
			if err := appendEffect(tx, step.kind, old.RunID, step.v, now); err != nil {
				return err
			}
		}
		return nil
	})
	check := func(t *testing.T, want Candidate, gated, examining bool) {
		t.Helper()
		var w *pendingWork
		fixtureWrite(t, f, func(tx *store.Tx) error {
			works, err := readPending(tx.Reader())
			w = works["item-a"]
			return err
		})
		if w == nil || w.Candidate == nil {
			t.Fatalf("no pending candidate: %+v", w)
		}
		c := w.Candidate
		if c.BaseSHA != want.BaseSHA || c.HeadSHA != want.HeadSHA || c.WorkerHeadSHA != want.WorkerHeadSHA || c.ObservedTrunk != want.ObservedTrunk || w.BaseSHA != want.BaseSHA {
			t.Errorf("bindings = %+v (work base %s), want %+v", c, w.BaseSHA, want)
		}
		if w.Gated != gated || w.Examining != examining || (!examining && w.Examiner != nil) {
			t.Errorf("gated=%v examining=%v, want %v %v", w.Gated, w.Examining, gated, examining)
		}
	}
	check(t, old, true, true)
	// Hold the pre-carry cache entry: folding the carry must not mutate it in place.
	var before *pendingHistoryState
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		before, err = readPendingHistoryStateCached(tx.Reader())
		return err
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, candidateCarriedKind, old.RunID, carried, now)
	})
	check(t, carried, false, false)
	if got := before.byRun[old.RunID]; got.Candidate.HeadSHA != "h0" || !got.Gated || !got.Examining {
		t.Errorf("the earlier cached snapshot was mutated: %+v", got.Candidate)
	}
}
