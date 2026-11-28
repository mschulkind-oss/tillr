package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// An idle lane whose head is the trunk holds no commit to refuse, but staging resets it
// with `git clean` or by deleting the directory. Files the lane holds that nothing
// preserved must stop that reset, whatever the head.
func TestStagingRefusesAnIdleTrunkLaneHoldingUncoveredFiles(t *testing.T) {
	for _, mode := range []string{"untracked", "modified"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}
			if err := l.stageLanes(ctx); err != nil {
				t.Fatal(err)
			}
			wt := l.lanePath("lane-1")
			path := filepath.Join(wt, "leftover.txt")
			if mode == "modified" {
				path = filepath.Join(wt, "base.txt")
			}
			writeForkFile(t, path, "kept bytes\n")
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
			err := s.ensureWorktree(ctx, StageSpec{LaneID: "lane-1", ItemID: "item-a", BaseSHA: base}, filepath.Dir(wt), wt)
			var refusal *LaneRefusalError
			if !errors.As(err, &refusal) || refusal.Reason != ReasonLaneUncommittedWork {
				t.Fatalf("want %s refusal, got %v", ReasonLaneUncommittedWork, err)
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != "kept bytes\n" {
				t.Fatalf("the refused lane's file was touched: %q/%v", raw, err)
			}
		})
	}
}

// A clean idle lane still restages.
func TestStagingResetsACleanIdleTrunkLane(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	wt := l.lanePath("lane-1")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
	if err := s.ensureWorktree(ctx, StageSpec{LaneID: "lane-1", ItemID: "item-a", BaseSHA: base}, filepath.Dir(wt), wt); err != nil {
		t.Fatal(err)
	}
}
