package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureWorktreeCleansUntrackedZeroByteNoBackup(t *testing.T) {
	t.Run("untracked zero-byte .nobackup is removed", func(t *testing.T) {
		ctx := context.Background()
		f, l := passFixture(t, "item-a")
		l.cfg.Lanes = []string{"lane-1"}
		if err := l.stageLanes(ctx); err != nil {
			t.Fatal(err)
		}
		wt := l.lanePath("lane-1")
		nb := filepath.Join(wt, ".nobackup")
		if err := os.WriteFile(nb, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
		if err := s.ensureWorktree(ctx, StageSpec{LaneID: "lane-1", ItemID: "item-a", BaseSHA: base}, filepath.Dir(wt), wt); err != nil {
			t.Fatalf("ensureWorktree with untracked zero-byte .nobackup failed: %v", err)
		}
		if _, err := os.Stat(nb); !os.IsNotExist(err) {
			t.Fatalf("expected untracked zero-byte .nobackup to be removed, stat err = %v", err)
		}
	})

	t.Run("non-empty .nobackup is preserved and refused", func(t *testing.T) {
		ctx := context.Background()
		f, l := passFixture(t, "item-a")
		l.cfg.Lanes = []string{"lane-1"}
		if err := l.stageLanes(ctx); err != nil {
			t.Fatal(err)
		}
		wt := l.lanePath("lane-1")
		nb := filepath.Join(wt, ".nobackup")
		writeForkFile(t, nb, "real content\n")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
		err := s.ensureWorktree(ctx, StageSpec{LaneID: "lane-1", ItemID: "item-a", BaseSHA: base}, filepath.Dir(wt), wt)
		var refusal *LaneRefusalError
		if !errors.As(err, &refusal) || refusal.Reason != ReasonLaneUncommittedWork {
			t.Fatalf("want %s refusal for non-empty .nobackup, got %v", ReasonLaneUncommittedWork, err)
		}
		if raw, readErr := os.ReadFile(nb); readErr != nil || string(raw) != "real content\n" {
			t.Fatalf("non-empty .nobackup was modified: %q / %v", raw, readErr)
		}
	})

	t.Run("tracked zero-byte .nobackup is preserved and refused", func(t *testing.T) {
		ctx := context.Background()
		f, l := passFixture(t, "item-a")
		l.cfg.Lanes = []string{"lane-1"}
		if err := l.stageLanes(ctx); err != nil {
			t.Fatal(err)
		}
		wt := l.lanePath("lane-1")
		nb := filepath.Join(wt, ".nobackup")
		if err := os.WriteFile(nb, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", ".nobackup")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
		err := s.ensureWorktree(ctx, StageSpec{LaneID: "lane-1", ItemID: "item-a", BaseSHA: base}, filepath.Dir(wt), wt)
		var refusal *LaneRefusalError
		if !errors.As(err, &refusal) || refusal.Reason != ReasonLaneUncommittedWork {
			t.Fatalf("want %s refusal for tracked zero-byte .nobackup, got %v", ReasonLaneUncommittedWork, err)
		}
		if _, statErr := os.Stat(nb); statErr != nil {
			t.Fatalf("tracked zero-byte .nobackup was removed: %v", statErr)
		}
	})
}
