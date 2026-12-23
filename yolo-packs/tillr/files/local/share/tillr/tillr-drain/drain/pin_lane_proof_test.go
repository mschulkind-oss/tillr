package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An unreadable item pin is an error from phase 1: staging returns it before the lane is
// touched, and the pin ref is left where it is (D-ISD3, D-ISD4 test 4).
func TestUnreadableItemPinFailsPhaseOneWithoutMutation(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: %v/%v", ok, err)
	}
	decision := pendingForTest(t, f, "item-a").Decision

	blobFile := filepath.Join(t.TempDir(), "blob.txt")
	if err := os.WriteFile(blobFile, []byte("not a commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	blob := strings.TrimSpace(runGit(t, f.root, "hash-object", "-w", blobFile))
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), blob)

	wt := l.lanePath("lane-1")
	headBefore := runGit(t, wt, "rev-parse", "HEAD")
	if _, err := l.stageDispatches(ctx, []Decision{decision}, base, &LoopResult{}); err == nil {
		t.Fatal("stageDispatches with an unreadable item pin returned no error")
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != blob {
		t.Fatalf("item pin moved to %s, want %s", got, blob)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("lane HEAD moved to %s, want %s", got, headBefore)
	}
}

// Phase 2 deletes a proved-stale pin only while it still holds the value phase 1 read: a
// guard that names another object refuses the deletion and leaves the pin in place.
func TestDroppedItemPinDeletionIsGuardedByPhaseOneValue(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), trunk)

	d := Decision{ItemID: "item-a"}
	stale := carriedProof{inScope: true, mainSHA: trunk, pin: PinVerdict{Kind: PinVerdictDropped}, pinObject: "0123456789012345678901234567890123456789"}
	if _, err := l.applyItemPinAndLane(ctx, d, stale); err == nil {
		t.Fatal("deletion with a stale guard succeeded")
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != trunk {
		t.Fatalf("guarded deletion moved the pin to %s", got)
	}

	proof := carriedProof{inScope: true, mainSHA: trunk, pin: PinVerdict{Kind: PinVerdictDropped}, pinObject: trunk}
	verdict, err := l.applyItemPinAndLane(ctx, d, proof)
	if err != nil || verdict.Kind != PinVerdictDropped {
		t.Fatalf("applyItemPinAndLane = %+v, %v; want dropped, nil", verdict, err)
	}
	if out := runGit(t, f.root, "for-each-ref", itemPinRef("item-a")); strings.TrimSpace(out) != "" {
		t.Fatalf("item pin survived a guarded deletion: %q", out)
	}
}

// An out-of-scope proof runs no phase 2 and hands the stager the exempt verdict.
func TestExemptProofRunsNoPhaseTwo(t *testing.T) {
	verdict, err := (&Loop{}).applyItemPinAndLane(context.Background(), Decision{ItemID: "item-a"}, carriedProof{pin: PinVerdict{Kind: PinVerdictDropped}, pinObject: "x"})
	if err != nil || verdict.Kind != PinVerdictExempt {
		t.Fatalf("exempt phase 2 = %+v, %v; want exempt, nil", verdict, err)
	}
}

// A pin phase 1 proved stale that is already gone when phase 2 runs (removed between the
// two reads) is dropped already: phase 2 succeeds and the stager is handed the dropped verdict
// without a pin to delete. A pin that still exists under another value keeps the guard's refusal.
func TestDroppedItemPinAlreadyRemovedIsNotAnError(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))

	d := Decision{ItemID: "item-a"}
	proof := carriedProof{inScope: true, mainSHA: trunk, pin: PinVerdict{Kind: PinVerdictDropped}, pinObject: trunk}
	verdict, err := l.applyItemPinAndLane(ctx, d, proof)
	if err != nil || verdict.Kind != PinVerdictDropped {
		t.Fatalf("applyItemPinAndLane with pin already removed = %+v, %v; want dropped, nil", verdict, err)
	}
	if out := runGit(t, f.root, "for-each-ref", itemPinRef("item-a")); strings.TrimSpace(out) != "" {
		t.Fatalf("item pin reappeared: %q", out)
	}
}
