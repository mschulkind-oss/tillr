package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// staleDonorFixture stages lane-1 for item-a at trunk A and returns the fixture, the loop, the
// planned decision and A. The trunk has not moved yet, so a donor taken now is built on A.
func staleDonorFixture(t *testing.T) (refusalLoopFixture, *Loop, Decision, string) {
	t.Helper()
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
	return f, l, pendingForTest(t, f, "item-a").Decision, base
}

// landTrunkAdvance commits an unrelated trunk advance and returns the new tip B.
func landTrunkAdvance(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	writeForkFile(t, filepath.Join(f.root, "trunk-b.txt"), "trunk B\n")
	runGit(t, f.root, "add", "trunk-b.txt")
	runGit(t, f.root, "commit", "-qm", "trunk advances to B")
	return strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
}

// e2eBlobPin points refs/tillr/items/item-a at a blob, which names no commit.
func e2eBlobPin(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "blob.txt")
	if err := os.WriteFile(file, []byte("not a commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	blob := strings.TrimSpace(runGit(t, f.root, "hash-object", "-w", file))
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), blob)
	return blob
}

// D-ISD4 test group 4: a donor whose base does not resolve is a lookup error. stageDispatches
// returns it before any change, so the item pin still names its commit and the lane keeps its HEAD.
func TestStageDispatchesLookupErrorPreservesPinAndLane(t *testing.T) {
	ctx := context.Background()
	f, l, d, base := staleDonorFixture(t)
	pin := offTrunkCommit(t, f.root, base, "lookup-pin.txt", "lookup pin\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	wt := l.lanePath("lane-1")
	headBefore := runGit(t, wt, "rev-parse", "HEAD")
	bogus := "0123456789012345678901234567890123456789"
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: bogus, HeadSHA: bogus, Available: true, Origin: "automatic"}
	tip := landTrunkAdvance(t, f)

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err == nil {
		t.Fatal("stageDispatches with an unresolvable donor base returned no error")
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("item pin moved to %s, want %s", got, pin)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("lane HEAD moved to %s, want %s", got, headBefore)
	}
}

// D-ISD4 test group 10-staging: an empty Origin on an available retry candidate is an error
// before any change, so the pin and the lane are untouched.
func TestStageDispatchesEmptyOriginRetryErrorsBeforeChange(t *testing.T) {
	ctx := context.Background()
	f, l, d, base := staleDonorFixture(t)
	pin := offTrunkCommit(t, f.root, base, "empty-origin-pin.txt", "pin\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	wt := l.lanePath("lane-1")
	headBefore := runGit(t, wt, "rev-parse", "HEAD")
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: base, Available: true}
	tip := landTrunkAdvance(t, f)

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err == nil {
		t.Fatal("empty-origin retry staged without error")
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("item pin moved to %s, want %s", got, pin)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("lane HEAD moved to %s, want %s", got, headBefore)
	}
}

// D-ISD4 test group 10-staging and D-JL38: an operator retry is outside the proof, so a blob
// pin it would otherwise probe is left in place and staging succeeds.
func TestStageDispatchesOperatorRetrySkipsProofAndPin(t *testing.T) {
	ctx := context.Background()
	f, l, d, base := staleDonorFixture(t)
	head := offTrunkCommit(t, f.root, base, "operator-kept.txt", "kept\n")
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: head, Available: true, Origin: "operator"}
	pin := e2eBlobPin(t, f)
	landTrunkAdvance(t, f)
	tip := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("operator retry with a blob pin returned an error: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("operator retry moved the item pin to %s, want %s", got, pin)
	}
}

// D-ISD4 test group 11: a raised conflict's design continuation is outside the scope gate. With a
// blob pin and a stale lane, stageDispatches stages it without a staleness error or a lane reset.
func TestStageDispatchesDesignContinuationExemptWithBlobPin(t *testing.T) {
	ctx := context.Background()
	f, l, d, _ := staleDonorFixture(t)
	wt := l.lanePath("lane-1")
	headBefore := runGit(t, wt, "rev-parse", "HEAD")
	d.DesignContinuationFrom = "run-design"
	pin := e2eBlobPin(t, f)
	tip := landTrunkAdvance(t, f)

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("design continuation with a blob pin returned an error: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("exempt staging moved the blob pin to %s, want %s", got, pin)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("exempt staging reset the lane to %s, want untouched %s", got, headBefore)
	}
}

// replanAt plans item-a again at trunk tip, the way the next pass does after a landed update,
// and returns the fresh pending decision.
func replanAt(t *testing.T, l *Loop, f refusalLoopFixture, tip string) Decision {
	t.Helper()
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(context.Background(), p, tip, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("replan applyPlan: %v/%v", ok, err)
	}
	return pendingForTest(t, f, "item-a").Decision
}
