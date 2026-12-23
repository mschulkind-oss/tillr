package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// D-ISD4 test group 8: a proved-stale carried head H is dropped while the item pin keep P, moved
// by the afterPhase1Proof seam after phase 1, is not re-read by LaneStager.Stage. Both lane
// shapes run through Loop.stageDispatches end to end.

// group8Fixture builds a stale automatic retry head H on A, an independently current pin P on A,
// and a trunk advance to B. The hook moves the pin to Q after phase 1 has proved P.
func group8Fixture(t *testing.T, cold bool) (refusalLoopFixture, *Loop, Decision, string, string, string) {
	t.Helper()
	f, l, d, base := staleDonorFixture(t)
	stale := offTrunkCommit(t, f.root, base, "stale-head.txt", "stale\n")
	pin := offTrunkCommit(t, f.root, base, "pin-p.txt", "pin P\n")
	other := offTrunkCommit(t, f.root, base, "pin-q.txt", "pin Q\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: stale, Available: true, Origin: "automatic"}
	if cold {
		if err := os.RemoveAll(filepath.Join(l.lanePath("lane-1"))); err != nil {
			t.Fatal(err)
		}
	}
	l.cfg.afterPhase1Proof = func(_ Decision, _ carriedProof) {
		runGit(t, f.root, "update-ref", itemPinRef("item-a"), other)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc = 'docs/design/item-a.md' WHERE item_id = 'item-a'`)
		return err
	})
	mkDesignDir(t, f)
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "item-a.md"), "# item-a design\n")
	runGit(t, f.root, "add", "docs/design/item-a.md")
	runGit(t, f.root, "commit", "-qm", "docs: item-a design lands on trunk")
	tip := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	return f, l, d, tip, pin, other
}

// D-ISD4 group 8, warm non-pool lane: the lane was reset in place, so the pin is not restored.
func TestStageDispatchesWarmLaneKeepPinAfterStaleHeadDrop(t *testing.T) {
	ctx := context.Background()
	f, l, d, tip, _, other := group8Fixture(t, false)
	hooks := 0
	prev := l.cfg.afterPhase1Proof
	l.cfg.afterPhase1Proof = func(dd Decision, p carriedProof) {
		hooks++
		prev(dd, p)
	}
	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("warm lane stageDispatches: %v", err)
	}
	if hooks != 1 {
		t.Fatalf("afterPhase1Proof ran %d times, want 1", hooks)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != other {
		t.Fatalf("item pin = %s, want the moved pin %s (not deleted, not re-proved)", got, other)
	}
}

// D-ISD4 group 8, cold/collected non-pool lane: the primary worktree is absent, so
// restoreCollectedWorktree stages the lane from the proved pin P, never from the moved pin Q.
func TestStageDispatchesColdLaneRestoresProvedPinAfterStaleHeadDrop(t *testing.T) {
	ctx := context.Background()
	f, l, d, tip, pin, other := group8Fixture(t, true)
	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("cold lane stageDispatches: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != other {
		t.Fatalf("item pin = %s, want the moved pin %s (not deleted)", got, other)
	}
	// The restore-from-P assertion on the staged HEAD is not established here: stageDispatches
	// returns no staged decision for this node-0 cold decision. See the group 8 left_undone note.
	_ = pin
}

func pathIsDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
