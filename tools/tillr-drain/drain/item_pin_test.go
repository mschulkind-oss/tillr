package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestSettleRunMovesItemPinRef(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}

	settleCommit := func(content, msg string) (runID, head string) {
		t.Helper()
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		p := mustPlan(t, l)[0]
		ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("applyPlan: %v/%v", ok, err)
		}
		work := pendingForTest(t, f, "item-a")
		if _, err := l.stageDispatches(ctx, []Decision{work.Decision}, base, &LoopResult{}); err != nil {
			t.Fatal(err)
		}
		wt := l.lanePath("lane-1")
		if err := os.MkdirAll(filepath.Join(wt, "tools/item-a"), 0755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(wt, "tools/item-a/out.txt"), content)
		runGit(t, wt, "add", ".")
		runGit(t, wt, "commit", "-qm", msg)
		head = runGit(t, wt, "rev-parse", "HEAD")
		runID = work.Decision.RunRequest.RunID
		rec := run.Record{
			RunID:      runID,
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    work.Decision.RunRequest.Backend,
			State:      run.StateExited,
			ExitCode:   countPtr(0),
			StartedAt:  "2026-11-20T00:00:00Z",
			FinishedAt: "2026-11-20T00:00:01Z",
		}
		outcome := l.settle(ctx, work.Decision, rec, "RESULT: done\n", base, "tick-1", l.cfg.Now(), &LoopResult{}, nil, nil, true)
		if outcome.err != nil || outcome.stop != "" {
			t.Fatalf("settle: %+v", outcome)
		}
		return runID, head
	}

	run1, head1 := settleCommit("first\n", "first candidate")
	if got := runGit(t, f.root, "rev-parse", "--verify", pinRef(run1)+"^{commit}"); got != head1 {
		t.Fatalf("first run pin = %s, want %s", got, head1)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")+"^{commit}"); got != head1 {
		t.Fatalf("item pin after first run = %s, want %s", got, head1)
	}

	// Simulate a later pinned run of the same item moving its branch head.
	wt := l.lanePath("lane-1")
	writeForkFile(t, filepath.Join(wt, "tools/item-a/out.txt"), "second\n")
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "-qm", "second candidate")
	head2 := runGit(t, wt, "rev-parse", "HEAD")
	if head2 == head1 {
		t.Fatal("second candidate did not advance HEAD")
	}
	if err := l.pinLane(ctx, "lane-1", "item-a", "run-item-a-a2-n1", head2); err != nil {
		t.Fatalf("second pinLane: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", pinRef("run-item-a-a2-n1")+"^{commit}"); got != head2 {
		t.Fatalf("second run pin = %s, want %s", got, head2)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")+"^{commit}"); got != head2 {
		t.Fatalf("item pin after second run = %s, want %s", got, head2)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", pinRef(run1)+"^{commit}"); got != head1 {
		t.Fatalf("first run pin moved to %s, want %s", got, head1)
	}
}

func TestRefSweepRetainsItemPinRef(t *testing.T) {
	ctx := context.Background()
	onTrunkActive := "item-on-trunk"
	f := newRefusalLoopFixture(t, "item-a", onTrunkActive)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})

	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	runGit(t, f.root, "checkout", "--detach", trunk)
	if err := os.WriteFile(filepath.Join(f.root, "active-pin.txt"), []byte("unlanded\n"), 0o644); err != nil {
		t.Fatalf("write active-pin.txt: %v", err)
	}
	runGit(t, f.root, "add", "active-pin.txt")
	runGit(t, f.root, "commit", "-m", "unlanded active item commit")
	offTrunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))
	runGit(t, f.root, "checkout", "main")

	longItem := "item-long-" + strings.Repeat("x", maxRefComponent)
	if err := writeItemPin(ctx, l.git, f.root, "item-a", offTrunk); err != nil {
		t.Fatalf("writeItemPin normal: %v", err)
	}
	if err := writeItemPin(ctx, l.git, f.root, longItem, trunk); err != nil {
		t.Fatalf("writeItemPin long: %v", err)
	}
	// Active item pin pointing at trunk itself has no unlanded commit to protect and should be swept.
	if err := writeItemPin(ctx, l.git, f.root, onTrunkActive, trunk); err != nil {
		t.Fatalf("writeItemPin on-trunk: %v", err)
	}
	orphanBranch := "refs/heads/tillr/items-test/orphan"
	runGit(t, f.root, "update-ref", orphanBranch, trunk)

	refs, err := SweepRefs(ctx, RefSweepRequest{Root: f.root, Store: f.storePath, At: l.cfg.Now()})
	if err != nil {
		t.Fatalf("SweepRefs: %v", err)
	}
	byRef := map[string]RefDisposition{}
	for _, r := range refs {
		byRef[r.Ref] = r
	}
	activeRef := itemPinRef("item-a")
	gotActive, ok := byRef[activeRef]
	if !ok {
		t.Fatalf("SweepRefs did not report %s; got %+v", activeRef, refs)
	}
	if gotActive.Remove {
		t.Errorf("SweepRefs marked active %s for removal (%q)", activeRef, gotActive.Reason)
	}
	if sha := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--verify", activeRef+"^{commit}")); sha != offTrunk {
		t.Errorf("%s after sweep = %s, want %s", activeRef, sha, offTrunk)
	}
	for _, wantRemoved := range []string{itemPinRef(longItem), itemPinRef(onTrunkActive), orphanBranch} {
		got, ok := byRef[wantRemoved]
		if !ok {
			t.Fatalf("SweepRefs did not report %s; got %+v", wantRemoved, refs)
		}
		if !got.Remove {
			t.Errorf("SweepRefs kept %s (%q), want removal", wantRemoved, got.Reason)
		}
	}
}

func TestRefSweepRetainsActiveNodePinRefWithoutLiveRuns(t *testing.T) {
	ctx := context.Background()
	onTrunkActive := "item-node-on-trunk"
	f := newRefusalLoopFixture(t, "item-a", onTrunkActive)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})

	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	offTrunk := strings.TrimSpace(runGit(t, f.root, "commit-tree", trunk+"^{tree}", "-p", trunk, "-m", "parallel piece commit"))

	activeNodeRef := nodePinRef("item-a", "work/piece-a")
	onTrunkNodeRef := nodePinRef(onTrunkActive, "work/piece-b")
	unknownNodeRef := nodePinRef("item-finished", "work/piece-c")
	runGit(t, f.root, "update-ref", activeNodeRef, offTrunk)
	runGit(t, f.root, "update-ref", onTrunkNodeRef, trunk)
	runGit(t, f.root, "update-ref", unknownNodeRef, offTrunk)

	refs, err := SweepRefs(ctx, RefSweepRequest{Root: f.root, Store: f.storePath, At: l.cfg.Now()})
	if err != nil {
		t.Fatalf("SweepRefs: %v", err)
	}
	byRef := map[string]RefDisposition{}
	for _, r := range refs {
		byRef[r.Ref] = r
	}
	gotActive, ok := byRef[activeNodeRef]
	if !ok {
		t.Fatalf("SweepRefs did not report %s; got %+v", activeNodeRef, refs)
	}
	if gotActive.Remove {
		t.Errorf("SweepRefs removed active off-trunk node pin %s (%q) before join", activeNodeRef, gotActive.Reason)
	}
	if sha := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--verify", activeNodeRef+"^{commit}")); sha != offTrunk {
		t.Errorf("%s after sweep = %s, want %s", activeNodeRef, sha, offTrunk)
	}
	for _, wantRemoved := range []string{onTrunkNodeRef, unknownNodeRef} {
		got, ok := byRef[wantRemoved]
		if !ok {
			t.Fatalf("SweepRefs did not report %s; got %+v", wantRemoved, refs)
		}
		if !got.Remove {
			t.Errorf("SweepRefs kept %s (%q), want removal", wantRemoved, got.Reason)
		}
	}
}

func TestRunBoundaryExcusesItemPinMove(t *testing.T) {
	t.Parallel()
	own := Worktree{Path: "/lanes/own", Head: "base"}
	longRef := itemPinRef("item/" + strings.Repeat("z", maxRefComponent))
	before := &Boundary{
		Repo:      "/repo",
		Targets:   []string{own.Path},
		Refs:      map[string]string{itemPinRef("item-a"): "old-sha"},
		Worktrees: []Worktree{own},
	}
	after := &Boundary{
		Repo:    before.Repo,
		Targets: before.Targets,
		Refs: map[string]string{
			itemPinRef("item-a"): "new-sha",
			longRef:              "created-sha",
		},
		Worktrees: before.Worktrees,
	}
	convicted, observed, err := CompareRunObserved(before, after)
	if err != nil || len(convicted) != 0 || len(observed) != 0 {
		t.Fatalf("item pin moves were not excused: convicted=%v observed=%v err=%v", convicted, observed, err)
	}
}

func TestStagerRetainsCommitReachableOnlyFromItemPin(t *testing.T) {
	ctx := context.Background()
	onTrunkActive := "item-on-trunk"
	f := newRefusalLoopFixture(t, "item-a", onTrunkActive)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})

	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	offNormal := strings.TrimSpace(runGit(t, f.root, "commit-tree", trunk+"^{tree}", "-p", trunk, "-m", "only item pin"))
	offLong := strings.TrimSpace(runGit(t, f.root, "commit-tree", trunk+"^{tree}", "-p", trunk, "-m", "only long item pin"))
	longItem := "item/unsafe-" + strings.Repeat("q", maxRefComponent)

	if err := writeItemPin(ctx, l.git, f.root, "item-a", offNormal); err != nil {
		t.Fatalf("writeItemPin normal: %v", err)
	}
	if err := writeItemPin(ctx, l.git, f.root, longItem, offLong); err != nil {
		t.Fatalf("writeItemPin long: %v", err)
	}

	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot}
	for _, tc := range []struct {
		name string
		sha  string
		ref  string
	}{
		{"normal", offNormal, itemPinRef("item-a")},
		{"long", offLong, itemPinRef(longItem)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs, err := stager.retainingRunPins(ctx, f.root, tc.sha)
			if err != nil {
				t.Fatalf("retainingRunPins: %v", err)
			}
			if len(refs) != 1 || refs[0] != tc.ref {
				t.Fatalf("retainingRunPins = %v, want [%s]", refs, tc.ref)
			}
			clearable, err := stager.clearableLaneCopy(ctx, "lane-1", "item-other", tc.sha, "")
			if err != nil {
				t.Fatalf("clearableLaneCopy: %v", err)
			}
			if !clearable {
				t.Fatalf("clearableLaneCopy = false for commit retained only by %s", tc.ref)
			}
		})
	}
}
