package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// D-ISD1 (R-ISD1): a dropped item pin on a collected lane creates the worktree at the spec's
// base instead of returning with no worktree on disk. No pin replay applies.
func TestRestoreCollectedWorktreeDroppedPinCreatesBaseWorktree(t *testing.T) {
	ctx := context.Background()
	f, _, _, base := staleDonorFixture(t)
	s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Now: nil}
	laneDir := filepath.Join(f.laneRoot, "solo-a")
	primary := filepath.Join(laneDir, WorktreeDir)
	if err := os.RemoveAll(primary); err != nil {
		t.Fatal(err)
	}
	spec := StageSpec{ItemID: "item-a", LaneID: "solo-a", RunID: "run-x", BaseSHA: base, Continue: true, PinVerdict: PinVerdict{Kind: PinVerdictDropped}}

	if err := s.restoreCollectedWorktree(ctx, spec, laneDir, primary); err != nil {
		t.Fatalf("restoreCollectedWorktree with a dropped pin: %v", err)
	}
	if _, err := os.Stat(filepath.Join(primary, ".git")); err != nil {
		t.Fatalf("dropped pin left no worktree on disk: %v", err)
	}
	if got := runGit(t, primary, "rev-parse", "HEAD"); got != base {
		t.Fatalf("dropped-pin worktree HEAD = %s, want base %s", got, base)
	}
}

// D-ISD1: a kept head takes precedence over the base when the dropped pin worktree is created.
func TestRestoreCollectedWorktreeDroppedPinPrefersKeptHead(t *testing.T) {
	ctx := context.Background()
	f, _, _, base := staleDonorFixture(t)
	head := offTrunkCommit(t, f.root, base, "kept-head.txt", "kept\n")
	s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
	laneDir := filepath.Join(f.laneRoot, "solo-a")
	primary := filepath.Join(laneDir, WorktreeDir)
	if err := os.RemoveAll(primary); err != nil {
		t.Fatal(err)
	}
	spec := StageSpec{ItemID: "item-a", LaneID: "solo-a", RunID: "run-x", BaseSHA: base, KeptHeadSHA: head, KeptItemBaseSHA: base, Continue: true, PinVerdict: PinVerdict{Kind: PinVerdictDropped}}

	if err := s.restoreCollectedWorktree(ctx, spec, laneDir, primary); err != nil {
		t.Fatalf("restoreCollectedWorktree with a dropped pin and kept head: %v", err)
	}
	if got := runGit(t, primary, "rev-parse", "HEAD"); got != head {
		t.Fatalf("worktree HEAD = %s, want kept head %s", got, head)
	}
}

// D-ISD3 surface 4: a proved-stale carried node base is cleared on the decision, so no lane
// reset or continuation consumer reads it.
func TestDropStaleCarriedHeadClearsNodeBase(t *testing.T) {
	proof := carriedProof{stale: map[string]bool{"node-base": true}}
	spec := StageSpec{}
	d := Decision{NodeBaseSHA: "node-base"}
	dropStaleCarriedHead(&spec, &d, proof)
	if d.NodeBaseSHA != "" {
		t.Fatalf("stale node base kept: %q", d.NodeBaseSHA)
	}

	kept := Decision{NodeBaseSHA: "current-base"}
	dropStaleCarriedHead(&spec, &kept, proof)
	if kept.NodeBaseSHA != "current-base" {
		t.Fatalf("unproved node base dropped: %q", kept.NodeBaseSHA)
	}
}

// D-ISD3 surface 3: an answered conflict with an empty LastTakeInSHA falls back to the
// merge-base proof. An unresolvable head is then a lookup error, not an empty donor base.
func TestProveCarriedHeadsEmptyTakeInFallsBackToMergeBase(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	bogus := "0123456789012345678901234567890123456789"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		c := item.Conflict{ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a1", Text: "answered", Status: "answered", WaitingOn: "design", ObjectorHeadSHA: bogus, LastTakeInSHA: ""}
		return item.RecordConflict(tx, c, l.cfg.Now().UTC())
	})
	d := Decision{ItemID: "item-a", ConflictID: "conflict-item-a"}
	mainSHA := runGit(t, f.root, "rev-parse", TrunkRef)
	if _, err := l.proveCarriedHeads(ctx, d, strings.TrimSpace(mainSHA)); err == nil {
		t.Fatal("empty take-in conflict head answered without a merge-base lookup error")
	}
}

// D-ISD4: the afterPhase1Proof seam runs once per staged decision, after phase 1 succeeds,
// and receives the proof phase 1 computed.
func TestStageDispatchesAfterPhase1ProofHookRuns(t *testing.T) {
	ctx := context.Background()
	f, l, d, _ := staleDonorFixture(t)
	calls := 0
	var got carriedProof
	l.cfg.afterPhase1Proof = func(_ Decision, p carriedProof) {
		calls++
		got = p
	}
	tip := landTrunkAdvance(t, f)
	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if calls != 1 {
		t.Fatalf("afterPhase1Proof ran %d times, want 1", calls)
	}
	if !got.inScope {
		t.Fatalf("hook proof not in scope: %+v", got)
	}
}
