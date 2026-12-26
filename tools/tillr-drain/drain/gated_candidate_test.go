package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestClearedCandidateMismatchDoesNotReDeriveForSameRun(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	l.cfg.Steps = steps
	c := historyCandidate(t, f, l, runGit(t, f.root, "rev-parse", "HEAD"))
	if err := appendJudgment(context.Background(), f.storePath, candidateGatedKind, "run", c.RunID, c, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	runGit(t, c.Worktree, "commit", "--allow-empty", "-qm", "unexpected head movement")
	var result LoopResult
	historyPass(t, l, &result)
	fault, ok := faultOf(t, f, c.ItemID)
	if !ok || fault.Reason != ReasonCandidateMismatch {
		t.Fatalf("first pass fault = %+v (%v), want candidate-record-mismatch", fault, ok)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := ClearItemFaultHold(tx, c.ItemID, fault.Seq, l.cfg.Now())
		return err
	})

	historyPass(t, l, &result)
	if fault, ok := faultOf(t, f, c.ItemID); ok {
		t.Fatalf("same candidate re-derived cleared fault: %+v", fault)
	}
}

func TestGatedCandidateRetryStillChecksRecordedHead(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	l.cfg.Steps = steps
	c := historyCandidate(t, f, l, runGit(t, f.root, "rev-parse", "HEAD"))
	if err := appendJudgment(context.Background(), f.storePath, candidateGatedKind, "run", c.RunID, c, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	runGit(t, c.Worktree, "commit", "--allow-empty", "-qm", "unexpected head movement")
	var result LoopResult
	historyPass(t, l, &result)
	if steps.lands != 0 || steps.gates != 0 {
		t.Fatalf("changed gated candidate was used: %+v", steps)
	}
	// The faulted item is looked up by id: admission also plans the investigation item it filed.
	if d := planDecisionFor(t, l, c.ItemID); d.Reason != ReasonCandidateMismatch {
		t.Fatalf("changed candidate has no fault: %+v", d)
	}
}
