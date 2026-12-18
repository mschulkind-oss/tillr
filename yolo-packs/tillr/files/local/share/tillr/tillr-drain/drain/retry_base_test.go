package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr/store"
)

// An operator retry whose kept candidate is unusable restages a collected item lane. The
// base the run records must be one the lane's commit descends from.
func TestRetryOfCollectedItemLaneRecordsABaseTheLaneDescendsFrom(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	first := runGit(t, f.root, "rev-parse", TrunkRef)
	// The first attempt committed on a lane cut from first, and its head is the item pin.
	scratch := filepath.Join(f.root, "..", "pin-src")
	runGit(t, f.root, "worktree", "add", "--detach", scratch, first)
	head := conflictTestCommit(t, scratch, "candidate.txt", "first attempt\n", "first attempt")
	if err := writeItemPin(ctx, l.git, f.root, "item-a", head); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "remove", "--force", scratch)
	tip := conflictTestCommit(t, f.root, "later.txt", "later\n", "advance trunk")

	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	err := stager.Stage(ctx, StageSpec{ItemID: "item-a", LaneID: "item-a", RunID: "run-item-a-a2", Backend: "fixture", WorkingDir: WorktreeDir, BaseSHA: tip,
		RetryCandidate: &RetryCandidate{RunID: "run-item-a-a1", BaseSHA: first, HeadSHA: head}})
	if err != nil {
		t.Fatal(err)
	}
	laneHead := runGit(t, l.laneTarget("item-a"), "rev-parse", "HEAD")
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		base := l.laneFile("item-a", name)
		if out, err := l.git(ctx, f.root, "merge-base", "--is-ancestor", base, laneHead); err != nil {
			t.Errorf("recorded %s %s is not an ancestor of the lane head %s: %v %s", name, base, laneHead, err, out)
		}
	}
}

// An operator retry after an obstacle hold, on an item lane whose worktree was collected and
// whose kept candidate is no longer usable, records a base the lane's HEAD descends from
// while the trunk has moved since the first attempt committed.
func TestOperatorRetryOfCollectedLaneRecordsBaseTheLaneDescendsFrom(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	target := l.laneTarget(d.LaneID)
	head := runGit(t, target, "rev-parse", "HEAD")
	obs := parseObstacle("RESULT: blocked\nOBSTACLE: owner\nQUESTION: Which regression evidence should I provide?\n")
	if err := l.recordObstacleHold(ctx, d, obs); err != nil {
		t.Fatal(err)
	}
	if err := l.pin(ctx, d.RunRequest.RunID, head); err != nil {
		t.Fatal(err)
	}
	if err := writeItemPin(ctx, l.git, f.root, d.ItemID, head); err != nil {
		t.Fatal(err)
	}
	if err := l.markExamined(ctx, d); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: d.ItemID, RunID: d.RunRequest.RunID, By: "owner", Why: "Use the targeted test evidence", At: l.cfg.Now()})
		return err
	})
	tip := conflictTestCommit(t, f.root, "later.txt", "later\n", "advance trunk")
	l.cfg.ItemWorktrees = true
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	p := mustPlan(t, l)[0]
	d = p.decision
	if d.Action != ActionRetry || d.RetryCandidate == nil {
		t.Fatalf("retry: %+v candidate=%+v", d, d.RetryCandidate)
	}
	// The retry runs on the item's own lane, whose worktree directory was collected (it does
	// not exist), the lane shape an item run has outside the pool.
	d.LaneID, d.RunRequest.LaneID = d.ItemID, d.ItemID
	p.decision = d
	if ok, _, err := l.applyPlan(ctx, p, tip, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	if staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil || len(staged) != 1 {
		t.Fatalf("stage: %v %+v", err, staged)
	}
	laneHead := runGit(t, l.laneTarget(d.LaneID), "rev-parse", "HEAD")
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		base := l.laneFile(d.LaneID, name)
		if out, err := l.git(ctx, f.root, "merge-base", "--is-ancestor", base, laneHead); err != nil {
			t.Errorf("recorded %s %s is not an ancestor of the lane head %s: %v %s", name, base, laneHead, err, out)
		}
	}
}

// A conflict, revert, or live-run return on a collected/cold item lane must cut the worktree
// at the current trunk tip (spec.BaseSHA), not restore the stale conflicting commit from itemPinRef.
func TestTrunkReturnOnCollectedLaneStagesAtTrunkTip(t *testing.T) {
	for _, cause := range []string{RefusalConflict, RefusalReverted, RefusalLiveRun} {
		t.Run(cause, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			first := runGit(t, f.root, "rev-parse", TrunkRef)

			// Seed an older conflicting commit as the item pin, then advance trunk on the same file.
			scratch := filepath.Join(f.root, "..", "pin-src-"+cause)
			runGit(t, f.root, "worktree", "add", "--detach", scratch, first)
			head := conflictTestCommit(t, scratch, "shared.txt", "candidate edit\n", "conflicting candidate")
			if err := writeItemPin(ctx, l.git, f.root, "item-a", head); err != nil {
				t.Fatal(err)
			}
			runGit(t, f.root, "worktree", "remove", "--force", scratch)
			tip := conflictTestCommit(t, f.root, "shared.txt", "trunk edit\n", "advance trunk")

			stager := &LaneStager{
				Root:     f.root,
				LaneRoot: f.laneRoot,
				Store:    f.storePath,
				Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
				Now:      l.cfg.Now,
			}
			err := stager.Stage(ctx, StageSpec{
				ItemID:     "item-a",
				LaneID:     "item-a",
				RunID:      "run-item-a-a2",
				Backend:    "fixture",
				WorkingDir: WorktreeDir,
				BaseSHA:    tip,
				Returned:   &ReturnedEnding{RunID: "run-item-a-a1", Cause: cause, Detail: "returned"},
			})
			if err != nil {
				t.Fatalf("Stage(%s): %v", cause, err)
			}
			laneHead := runGit(t, l.laneTarget("item-a"), "rev-parse", "HEAD")
			if laneHead != tip {
				t.Fatalf("lane HEAD = %s, want trunk tip %s (not stale pin %s)", laneHead, tip, head)
			}
		})
	}
}

func TestOperatorRetryRebasesKeptCandidateOntoAdvancedTrunkTip(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.gatePolicy.LaneBase = "tip"
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	target := l.laneTarget(d.LaneID)
	head := runGit(t, target, "rev-parse", "HEAD")
	if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(f.root, d.RunRequest.RunID), ItemBaseSHAFile), base+"\n")
	hold := obstacles.NewHold(d.ItemID, d.RunRequest.RunID, ObstacleTrunk, map[string]string{"CHECKS": "unit", "BASE": base}, []string{"unit"}, base, nil)
	hold.BaseSHA = base
	hold.HeadSHA = head
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, obstacles.HeldKind, "item", d.ItemID, hold, l.cfg.Now())
	})
	if err := l.pin(ctx, d.RunRequest.RunID, head); err != nil {
		t.Fatal(err)
	}
	if err := writeItemPin(ctx, l.git, f.root, d.ItemID, head); err != nil {
		t.Fatal(err)
	}
	if err := l.markExamined(ctx, d); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: d.ItemID, RunID: d.RunRequest.RunID, By: "owner", Why: "Trunk fixed directly on main", At: l.cfg.Now()})
		return err
	})

	// Advance main directly (e.g. a trunk fix landed outside the drain).
	tip := conflictTestCommit(t, f.root, "later.txt", "trunk fix\n", "advance trunk")
	l.cfg.ItemWorktrees = true
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}

	p := mustPlan(t, l)[0]
	d = p.decision
	if d.Action != ActionRetry || d.RetryCandidate == nil || !d.RetryCandidate.Available {
		t.Fatalf("retry: %+v candidate=%+v", d, d.RetryCandidate)
	}
	if d.RetryCandidate.BaseSHA != tip || d.RetryCandidate.ReplayedFrom != head {
		t.Fatalf("RetryCandidate = %+v, want BaseSHA=%s ReplayedFrom=%s", d.RetryCandidate, tip, head)
	}
	if ok, _, err := l.applyPlan(ctx, p, tip, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	if staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches: err=%v staged=%+v", err, staged)
	}

	gotItemBase := l.laneFile(d.LaneID, ItemBaseSHAFile)
	if gotItemBase != tip {
		t.Fatalf("item_base_sha = %s, want advanced trunk tip %s", gotItemBase, tip)
	}
	laneTarget := l.laneTarget(d.LaneID)
	laneHead := runGit(t, laneTarget, "rev-parse", "HEAD")
	if out, err := l.git(ctx, f.root, "merge-base", "--is-ancestor", tip, laneHead); err != nil {
		t.Fatalf("tip %s is not an ancestor of lane HEAD %s: %v %s", tip, laneHead, err, out)
	}
	for _, file := range []string{"later.txt", "candidate.txt"} {
		if _, err := os.Stat(filepath.Join(laneTarget, file)); err != nil {
			t.Fatalf("expected %s in rebased retry worktree: %v", file, err)
		}
	}
}
