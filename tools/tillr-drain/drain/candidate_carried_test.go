package drain

import (
	"context"
	"errors"
	"path/filepath"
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
	if got := before.ByRun[old.RunID]; got.Candidate.HeadSHA != "h0" || !got.Gated || !got.Examining {
		t.Errorf("the earlier cached snapshot was mutated: %+v", got.Candidate)
	}
}

// A conflict repair rebases a gated candidate and records a prepared one (with worker_head_sha
// and retirement_tree_sha); the replacement loop's fold must not carry the pre-rebase gate onto
// it, or the settle judge would land the ungated rebased candidate and fault it as a
// candidate-record-mismatch.
func TestPreparedCandidateAfterGateClearsStaleGateOnRestart(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{candidatePreparedKind, candidateRetirementKind, candidateReadyKind} {
		t.Run(kind, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			now := l.cfg.Now().UTC()
			lane := l.laneTarget("lane-1")
			base := runGit(t, lane, "rev-parse", "HEAD")
			writeForkFile(t, filepath.Join(lane, "work.txt"), "rebased worker\n")
			runGit(t, lane, "add", "work.txt")
			runGit(t, lane, "commit", "-m", "worker")
			worker := runGit(t, lane, "rev-parse", "HEAD")
			writeForkFile(t, filepath.Join(lane, "work.txt"), "prepared mirror\n")
			runGit(t, lane, "add", "work.txt")
			runGit(t, lane, "commit", "-m", "prepared")
			preparedSHA := runGit(t, lane, "rev-parse", "HEAD")
			preparedTree := runGit(t, lane, "rev-parse", "HEAD^{tree}")

			gated := Candidate{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1", Worktree: lane, BaseSHA: "b0", HeadSHA: "h0", WorkerHeadSHA: "w0"}
			prepared := Candidate{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1", Worktree: lane, BaseSHA: base, HeadSHA: worker, WorkerHeadSHA: worker, RetirementTreeSHA: preparedTree}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				work := pendingWork{
					Decision: Decision{Action: ActionDispatch, ItemID: "item-a", LaneID: "lane-1",
						RunRequest: &run.Request{RunID: gated.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}},
					BaseSHA: base,
				}
				for _, step := range []struct {
					kind string
					v    any
				}{{dispatchStartedKind, work}, {candidateGatedKind, gated}, {kind, prepared}} {
					if err := appendEffect(tx, step.kind, gated.RunID, step.v, now); err != nil {
						return err
					}
				}
				return nil
			})

			// Replacement loop after restart folds the store history and examines the candidate.
			_, l2 := passFixtureForExisting(t, f)
			var w *pendingWork
			fixtureWrite(t, f, func(tx *store.Tx) error {
				works, err := readPending(tx.Reader())
				w = works["item-a"]
				return err
			})
			if w == nil || w.Candidate == nil || w.Candidate.HeadSHA != worker {
				t.Fatalf("no prepared candidate: %+v", w)
			}
			if w.Gated || w.JudgeLanded {
				t.Fatalf("stale gate survived the fold: gated=%v judgeLanded=%v", w.Gated, w.JudgeLanded)
			}

			cut := errors.New("stop at gate")
			var gatedHeads []string
			l2.cfg.Steps = packMirrorGate{Steps: l2.cfg.Steps, gate: func(c Candidate) (GateOutcome, error) {
				gatedHeads = append(gatedHeads, c.HeadSHA)
				return GateOutcome{}, cut
			}}
			outcome := l2.runCandidateExamination(ctx, w, &LoopResult{}, &PassTiming{})
			if !errors.Is(outcome.err, cut) {
				t.Fatalf("runCandidateExamination err = %v, want %v (stop=%q)", outcome.err, cut, outcome.stop)
			}
			if len(gatedHeads) != 1 || gatedHeads[0] != preparedSHA {
				t.Fatalf("gate saw %v, want [%s]", gatedHeads, preparedSHA)
			}
			if fault, ok := faultOf(t, f, "item-a"); ok {
				t.Fatalf("unexpected item fault after restart: %+v", fault)
			}

			// Also verify judgeLandedKind before a newer candidate record is cleared on fold.
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := appendEffect(tx, judgeLandedKind, gated.RunID, gated, now); err != nil {
					return err
				}
				return appendEffect(tx, kind, gated.RunID, prepared, now)
			})
			fixtureWrite(t, f, func(tx *store.Tx) error {
				works, err := readPending(tx.Reader())
				w = works["item-a"]
				return err
			})
			if w.Gated || w.JudgeLanded {
				t.Fatalf("stale judgeLanded survived the fold: gated=%v judgeLanded=%v", w.Gated, w.JudgeLanded)
			}
		})
	}
}
