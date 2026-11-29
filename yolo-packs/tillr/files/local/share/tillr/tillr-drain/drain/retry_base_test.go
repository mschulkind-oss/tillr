package drain

import (
	"context"
	"encoding/json"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr/store"
	"path/filepath"
	"strings"
	"testing"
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
	// The held candidate's recorded head is gone: the retry candidate is unusable.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var raw []byte
		if err := tx.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, obstacles.HeldKind, d.ItemID).Scan(&raw); err != nil {
			return err
		}
		var h obstacles.Hold
		if err := json.Unmarshal(raw, &h); err != nil {
			return err
		}
		h.HeadSHA = strings.Repeat("b", 40)
		return appendEffectOn(tx, obstacles.HeldKind, "item", d.ItemID, h, l.cfg.Now())
	})
	if err := l.markExamined(ctx, d); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: d.ItemID, RunID: d.RunRequest.RunID, By: "owner", Why: "Use the targeted test evidence", At: l.cfg.Now()})
		return err
	})
	tip := conflictTestCommit(t, f.root, "later.txt", "later\n", "advance trunk")
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	d = mustPlan(t, l)[0].decision
	if d.Action != ActionRetry || d.RetryCandidate == nil || d.RetryCandidate.Available {
		t.Fatalf("retry: %+v candidate=%+v", d, d.RetryCandidate)
	}
	// The retry runs on the item's own lane, whose worktree directory was collected (it does
	// not exist), the lane shape an item run has outside the pool.
	d.LaneID, d.RunRequest.LaneID = d.ItemID, d.ItemID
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
