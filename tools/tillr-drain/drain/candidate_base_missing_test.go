package drain

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// A candidate whose recorded base is not a commit in its own checkout holds that one item.
// On 2026-11-20 fork item item-request-ab90e5da8f was settled with this repository's trunk
// commit as its base inside the pi fork checkout; `git diff` there failed with "Invalid
// revision range" and the error ended the loop as a fault on every restart.
func TestACandidateWhoseBaseIsNotInItsCheckoutHoldsTheItem(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	c.BaseSHA = "a89b3767732c5642733b81e1b872dd4e6a2ed9c8"
	var result LoopResult
	if _, _, err := l.Verify(context.Background(), c, &result, nil); !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("Verify = %v, want the item held", err)
	}
	fault, ok := faultOf(t, f, c.ItemID)
	if !ok || fault.Reason != ReasonCandidateMismatch || !strings.Contains(fault.Detail, c.BaseSHA) || !strings.Contains(fault.Detail, c.Worktree) {
		t.Fatalf("fault = %+v (%v), want a candidate mismatch naming the base and the checkout", fault, ok)
	}
}

func TestMissingPreservedRefWithLiveCandidateStillFaults(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	ref := preservedPrefix + c.RunID
	if err := appendJudgment(context.Background(), f.storePath, workPreservedKind, "run", c.RunID, PreservedWork{
		RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Ref: ref, Repository: f.root,
	}, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("record missing-ref retention: %v", err)
	}

	err := l.preserveWorkFromBase(context.Background(), c.LaneID, c.RunID, c.BaseSHA, "retry stale preservation")
	if err == nil || !strings.Contains(err.Error(), ref) {
		t.Fatalf("preserveWorkFromBase = %v, want missing-ref failure naming %s", err, ref)
	}
	if stop := l.retainUnpreserved(context.Background(), c.LaneID, c.RunID, c.HeadSHA, err); stop != stopLaneRetained {
		t.Fatalf("retainUnpreserved = %q, want %q", stop, stopLaneRetained)
	}
	fault, ok := faultOf(t, f, c.ItemID)
	if !ok || fault.Reason != ReasonPreserveFailed {
		t.Fatalf("fault = %+v/%v, want preserve-failed for live candidate", fault, ok)
	}
}

func TestMissingPreservedRefWithLiveRetirementCandidateStillFaults(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	ref := preservedPrefix + c.RunID
	if err := appendJudgment(context.Background(), f.storePath, workPreservedKind, "run", c.RunID, PreservedWork{
		RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Ref: ref, Repository: f.root,
	}, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("record missing-ref retention: %v", err)
	}
	if err := appendJudgment(context.Background(), f.storePath, candidateRetirementKind, "run", c.RunID, struct{}{}, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("record candidate retirement: %v", err)
	}
	// Make the candidate commit part of trunk, so only candidate lifecycle determines liveness.
	runGit(t, f.root, "merge", "--ff-only", c.HeadSHA)

	err := l.preserveWorkFromBase(context.Background(), c.LaneID, c.RunID, c.BaseSHA, "retry stale preservation")
	if err == nil || !strings.Contains(err.Error(), ref) {
		t.Fatalf("preserveWorkFromBase = %v, want missing-ref failure naming %s", err, ref)
	}
	if stop := l.retainUnpreserved(context.Background(), c.LaneID, c.RunID, c.HeadSHA, err); stop != stopLaneRetained {
		t.Fatalf("retainUnpreserved = %q, want %q", stop, stopLaneRetained)
	}
	fault, ok := faultOf(t, f, c.ItemID)
	if !ok || fault.Reason != ReasonPreserveFailed {
		t.Fatalf("fault = %+v/%v, want preserve-failed for live retirement candidate", fault, ok)
	}
}

func TestMissingPreservedRefStillFaultsForNonCandidateDirtyWorktree(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	recordMissingPreservedRefForTest(t, f, l, c)
	if err := appendJudgment(context.Background(), f.storePath, examinationDoneKind, "run", c.RunID, struct{}{}, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("record examination: %v", err)
	}
	writeForkFile(t, filepath.Join(l.laneTarget(c.LaneID), "dirty.txt"), "uncommitted\n")
	assertMissingPreservedRefFaultsForTest(t, f, l, c, preservedPrefix+c.RunID)
}

func TestMissingPreservedRefStillFaultsForNonCandidateUnlandedCommit(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	recordMissingPreservedRefForTest(t, f, l, c)
	if err := appendJudgment(context.Background(), f.storePath, examinationDoneKind, "run", c.RunID, struct{}{}, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("record examination: %v", err)
	}
	assertMissingPreservedRefFaultsForTest(t, f, l, c, preservedPrefix+c.RunID)
}

func recordMissingPreservedRefForTest(t *testing.T, f refusalLoopFixture, l *Loop, c Candidate) {
	t.Helper()
	ref := preservedPrefix + c.RunID
	if err := appendJudgment(context.Background(), f.storePath, workPreservedKind, "run", c.RunID, PreservedWork{
		RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Ref: ref, Repository: f.root,
	}, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("record missing-ref retention: %v", err)
	}
}

func assertMissingPreservedRefFaultsForTest(t *testing.T, f refusalLoopFixture, l *Loop, c Candidate, ref string) {
	t.Helper()
	err := l.preserveWorkFromBase(context.Background(), c.LaneID, c.RunID, c.BaseSHA, "retry stale preservation")
	if err == nil || !strings.Contains(err.Error(), ref) {
		t.Fatalf("preserveWorkFromBase = %v, want missing-ref failure naming %s", err, ref)
	}
	if stop := l.retainUnpreserved(context.Background(), c.LaneID, c.RunID, c.HeadSHA, err); stop != stopLaneRetained {
		t.Fatalf("retainUnpreserved = %q, want %q", stop, stopLaneRetained)
	}
	fault, ok := faultOf(t, f, c.ItemID)
	if !ok || fault.Reason != ReasonPreserveFailed {
		t.Fatalf("fault = %+v/%v, want preserve-failed for non-candidate work", fault, ok)
	}
}

// A recorded base that the checkout does not hold returns git's error and holds preserve-failed.
func TestPreservingWorkFromABaseTheCheckoutLacksHoldsPreserveFailed(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	missingBase := "a89b3767732c5642733b81e1b872dd4e6a2ed9c8"
	err := l.preserveWorkFromBase(context.Background(), c.LaneID, c.RunID, missingBase, "orphaned workflow released")
	if err == nil || !strings.Contains(err.Error(), missingBase) {
		t.Fatalf("preserveWorkFromBase = %v, want git error naming %s", err, missingBase)
	}
	if stop := l.retainUnpreserved(context.Background(), c.LaneID, c.RunID, c.HeadSHA, err); stop != stopLaneRetained {
		t.Fatalf("retainUnpreserved = %q, want %q", stop, stopLaneRetained)
	}
	fault, ok := faultOf(t, f, c.ItemID)
	if !ok || fault.Reason != ReasonPreserveFailed || !strings.Contains(fault.Detail, missingBase) {
		t.Fatalf("fault = %+v (%v), want preserve-failed naming %s", fault, ok, missingBase)
	}
}
