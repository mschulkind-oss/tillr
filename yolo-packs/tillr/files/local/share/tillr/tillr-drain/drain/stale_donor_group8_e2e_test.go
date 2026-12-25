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
// shapes run through Loop.stageDispatches end to end on non-pool lane "item-a".

// landItemADesignDoc records item-a's design document on the item and lands it on trunk, and
// returns the new trunk tip B. A donor built on the earlier trunk predates this update.
func landItemADesignDoc(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc = 'docs/design/item-a.md' WHERE item_id = 'item-a'`)
		return err
	})
	mkDesignDir(t, f)
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "item-a.md"), "# item-a design\n")
	runGit(t, f.root, "add", "docs/design/item-a.md")
	runGit(t, f.root, "commit", "-qm", "docs: item-a design lands on trunk")
	return strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
}

// group8Fixture builds, on non-pool lane "item-a", a stale automatic retry head H on A and the
// trunk advance to B. The keep pin P is built on B, after the design document lands. The warm
// shape leaves the lane worktree at H; the cold shape leaves the lane absent. The returned hook
// moves the pin after phase 1 has proved it: to a blob for warm, to Q for cold.
func group8Fixture(t *testing.T, cold bool) (refusalLoopFixture, *Loop, Decision, string, string, string) {
	t.Helper()
	f, l, d, base := staleDonorFixture(t)
	d.LaneID = "item-a"
	stale := offTrunkCommit(t, f.root, base, "stale-head.txt", "stale\n")
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: stale, Available: true, Origin: "automatic"}
	tip := landItemADesignDoc(t, f)
	pin := offTrunkCommit(t, f.root, tip, "pin-p.txt", "pin P\n")
	other := offTrunkCommit(t, f.root, tip, "pin-q.txt", "pin Q\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	if cold {
		d.Returned = &ReturnedEnding{RunID: "run-x", Cause: RefusalGate, Detail: "RESULT: gate\n"}
		if err := os.RemoveAll(l.laneDirPath("item-a")); err != nil {
			t.Fatal(err)
		}
		l.cfg.afterPhase1Proof = func(_ Decision, _ carriedProof) {
			runGit(t, f.root, "update-ref", itemPinRef("item-a"), other)
		}
		return f, l, d, tip, pin, other
	}
	runGit(t, f.root, "worktree", "add", "--detach", l.lanePath("item-a"), stale)
	l.cfg.afterPhase1Proof = func(_ Decision, _ carriedProof) {
		runGit(t, f.root, "update-ref", itemPinRef("item-a"), e2eBlobPinFile(t, f))
	}
	return f, l, d, tip, pin, ""
}

// e2eBlobPinFile writes a blob that names no commit and returns its object id.
func e2eBlobPinFile(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "blob.txt")
	if err := os.WriteFile(file, []byte("not a commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(runGit(t, f.root, "hash-object", "-w", file))
}

// D-ISD4 group 8, warm non-pool lane: the lane is reset in place to trunk B, so the pin is not
// restored and the blob the hook moved it to is preserved.
func TestStageDispatchesWarmLaneKeepPinAfterStaleHeadDrop(t *testing.T) {
	ctx := context.Background()
	f, l, d, tip, _, _ := group8Fixture(t, false)
	hooks := 0
	prev := l.cfg.afterPhase1Proof
	l.cfg.afterPhase1Proof = func(dd Decision, p carriedProof) {
		hooks++
		prev(dd, p)
	}
	staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{})
	if err != nil {
		t.Fatalf("warm lane stageDispatches: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("warm lane staged %d decisions, want 1", len(staged))
	}
	if hooks != 1 {
		t.Fatalf("afterPhase1Proof ran %d times, want 1", hooks)
	}
	wt := l.lanePath("item-a")
	if got := headOf(t, wt); got != tip {
		t.Fatalf("warm lane HEAD = %s, want trunk B %s", got, tip)
	}
	if _, err := os.Stat(filepath.Join(wt, "stale-head.txt")); !os.IsNotExist(err) {
		t.Fatalf("stale-head.txt survived the warm reset: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != e2eBlobPinFile(t, f) {
		t.Fatalf("blob pin ref = %s, want the blob the hook set", got)
	}
}

// D-ISD4 group 8, cold/collected non-pool lane: the primary worktree is absent, so the lane is
// restored from the proved pin P, never from the moved pin Q, and H is dropped.
func TestStageDispatchesColdLaneRestoresProvedPinAfterStaleHeadDrop(t *testing.T) {
	ctx := context.Background()
	f, l, d, tip, pin, other := group8Fixture(t, true)
	staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{})
	if err != nil {
		t.Fatalf("cold lane stageDispatches: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("cold lane staged %d decisions, want 1", len(staged))
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != other {
		t.Fatalf("item pin = %s, want the moved pin Q %s", got, other)
	}
	wt := l.lanePath("item-a")
	if got := headOf(t, wt); got != pin {
		t.Fatalf("cold lane HEAD = %s, want the proved pin P %s", got, pin)
	}
	if _, err := os.Stat(filepath.Join(wt, "pin-p.txt")); err != nil {
		t.Fatalf("pin-p.txt missing from the restored lane: %v", err)
	}
	for _, gone := range []string{"stale-head.txt", "pin-q.txt"} {
		if _, err := os.Stat(filepath.Join(wt, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s present in the restored lane: %v", gone, err)
		}
	}
}
