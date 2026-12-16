package drain_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
)

func TestLanePoolStageAndReusePreservesDeps(t *testing.T) {
	f := newStageFixture(t,
		fencedItemRecord("item-a", "in-queue", "base.txt"),
		fencedItemRecord("item-b", "in-queue", "base.txt"),
	)
	writeFile(t, filepath.Join(f.root, ".gitignore"), "node_modules/\n")
	writeFile(t, filepath.Join(f.root, ".tillr.toml"), "[pool]\nenabled = true\npreserve_paths = [\"node_modules\"]\n")
	git(t, f.root, "add", ".gitignore", ".tillr.toml")
	git(t, f.root, "commit", "-m", "add pool config")
	f.base = strings.TrimSpace(git(t, f.root, "rev-parse", "HEAD"))

	tier2 := t.TempDir()
	pool := lanepool.NewWarmPool(lanepool.WarmPoolConfig{
		RepoRoot:      f.root,
		LaneRoot:      f.laneRoot,
		MaxSlots:      lanepool.DefaultMaxSlots(1, 0),
		PreservePaths: []string{"node_modules"},
		Getenv: func(key string) string {
			if key == detachedpool.ScratchDirEnv {
				return tier2
			}
			return os.Getenv(key)
		},
	})
	defer pool.DestroyIdle(context.Background())

	stager := f.stager()
	stager.WarmPool = pool

	ctx := context.Background()
	specA := f.spec("item-a")
	specA.ItemID = "item-a"
	specA.RunID = "run-item-a-1"
	if err := stager.Stage(ctx, specA); err != nil {
		t.Fatalf("Stage item-a: %v", err)
	}

	wtA := filepath.Join(f.laneRoot, "item-a", drain.WorktreeDir)
	infoA, err := os.Lstat(wtA)
	if err != nil {
		t.Fatalf("Lstat wtA: %v", err)
	}
	if infoA.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected wtA to be a symlink to Tier-2 warm slot, got mode %v", infoA.Mode())
	}
	slotA, err := filepath.EvalSymlinks(wtA)
	if err != nil {
		t.Fatalf("EvalSymlinks wtA: %v", err)
	}

	// Plant preserved dep tree and untracked junk in slotA.
	depPath := filepath.Join(slotA, "node_modules", "pkg", "index.js")
	if err := os.MkdirAll(filepath.Dir(depPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, depPath, "preserved\n")
	junkPath := filepath.Join(slotA, "junk.tmp")
	writeFile(t, junkPath, "junk\n")

	// Release slotA (as ended-item collection does) and stage item-b.
	if err := os.Remove(wtA); err != nil {
		t.Fatalf("removing symlink wtA: %v", err)
	}
	pool.Release(ctx, slotA)

	specB := f.spec("item-b")
	specB.ItemID = "item-b"
	specB.RunID = "run-item-b-1"
	if err := stager.Stage(ctx, specB); err != nil {
		t.Fatalf("Stage item-b: %v", err)
	}

	wtB := filepath.Join(f.laneRoot, "item-b", drain.WorktreeDir)
	slotB, err := filepath.EvalSymlinks(wtB)
	if err != nil {
		t.Fatalf("EvalSymlinks wtB: %v", err)
	}
	if slotB != slotA {
		t.Fatalf("item-b slot = %q, want reused slot %q", slotB, slotA)
	}
	if pool.CreatedCount() != 1 {
		t.Fatalf("CreatedCount = %d, want 1", pool.CreatedCount())
	}
	if got, err := os.ReadFile(depPath); err != nil || string(got) != "preserved\n" {
		t.Fatalf("preserved dep after item-b stage: content=%q err=%v", string(got), err)
	}
	if _, err := os.Stat(junkPath); !os.IsNotExist(err) {
		t.Fatalf("untracked junk should be cleaned, stat err=%v", err)
	}
}

func TestLanePoolStageFallsBackWhenPoolFull(t *testing.T) {
	f := newStageFixture(t,
		fencedItemRecord("item-a", "in-queue", "base.txt"),
		fencedItemRecord("item-b", "in-queue", "base.txt"),
	)
	writeFile(t, filepath.Join(f.root, ".tillr.toml"), "[pool]\nenabled = true\n")
	git(t, f.root, "add", ".tillr.toml")
	git(t, f.root, "commit", "-m", "enable pool")
	f.base = strings.TrimSpace(git(t, f.root, "rev-parse", "HEAD"))

	tier2 := t.TempDir()
	pool := lanepool.NewWarmPool(lanepool.WarmPoolConfig{
		RepoRoot: f.root,
		LaneRoot: f.laneRoot,
		MaxSlots: 1,
		Getenv: func(key string) string {
			if key == detachedpool.ScratchDirEnv {
				return tier2
			}
			return os.Getenv(key)
		},
	})
	defer pool.DestroyIdle(context.Background())

	stager := f.stager()
	stager.WarmPool = pool

	ctx := context.Background()
	specA := f.spec("item-a")
	specA.ItemID = "item-a"
	specA.RunID = "run-item-a-1"
	if err := stager.Stage(ctx, specA); err != nil {
		t.Fatalf("Stage item-a: %v", err)
	}

	// Pool has MaxSlots=1 and item-a holds the only slot; item-b must fall back
	// to a dedicated worktree instead of blocking indefinitely.
	stager.WarmAcquireTimeout = 50 * time.Millisecond
	specB := f.spec("item-b")
	specB.ItemID = "item-b"
	specB.RunID = "run-item-b-1"
	if err := stager.Stage(ctx, specB); err != nil {
		t.Fatalf("Stage item-b fallback: %v", err)
	}

	wtB := filepath.Join(f.laneRoot, "item-b", drain.WorktreeDir)
	infoB, err := os.Lstat(wtB)
	if err != nil {
		t.Fatalf("Lstat wtB: %v", err)
	}
	if infoB.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected wtB to be a dedicated worktree directory, got symlink")
	}
	if !infoB.IsDir() {
		t.Fatalf("expected wtB to be a directory, got mode %v", infoB.Mode())
	}
}

// Two item worktrees that both link the same warm slot (a collision left by an earlier
// run) must not wedge re-staging: the restaged item detaches only its own symlink and
// acquires a fresh slot, while the other item's symlink and the shared slot stay intact.
func TestLanePoolRestageRecoversFromTwoSymlinkSlotCollision(t *testing.T) {
	f := newStageFixture(t,
		fencedItemRecord("item-a", "in-queue", "base.txt"),
		fencedItemRecord("item-b", "in-queue", "base.txt"),
	)
	writeFile(t, filepath.Join(f.root, ".tillr.toml"), "[pool]\nenabled = true\n")
	writeFile(t, filepath.Join(f.root, ".gitignore"), "*.marker\n")
	git(t, f.root, "add", ".tillr.toml", ".gitignore")
	git(t, f.root, "commit", "-m", "enable pool")
	f.base = strings.TrimSpace(git(t, f.root, "rev-parse", "HEAD"))

	tier2 := t.TempDir()
	pool := lanepool.NewWarmPool(lanepool.WarmPoolConfig{
		RepoRoot: f.root,
		LaneRoot: f.laneRoot,
		MaxSlots: 2,
		Getenv: func(key string) string {
			if key == detachedpool.ScratchDirEnv {
				return tier2
			}
			return os.Getenv(key)
		},
	})
	defer pool.DestroyIdle(context.Background())

	stager := f.stager()
	stager.WarmPool = pool

	ctx := context.Background()
	specA := f.spec("item-a")
	specA.ItemID = "item-a"
	specA.RunID = "run-item-a-1"
	if err := stager.Stage(ctx, specA); err != nil {
		t.Fatalf("Stage item-a: %v", err)
	}
	wtA := filepath.Join(f.laneRoot, "item-a", drain.WorktreeDir)
	slotA, err := filepath.EvalSymlinks(wtA)
	if err != nil {
		t.Fatalf("EvalSymlinks wtA: %v", err)
	}
	marker := filepath.Join(slotA, "other-item.marker")
	writeFile(t, marker, "keep\n")

	// Item-b's worktree is a second symlink to item-a's slot: the collision.
	wtB := filepath.Join(f.laneRoot, "item-b", drain.WorktreeDir)
	if err := os.MkdirAll(filepath.Dir(wtB), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slotA, wtB); err != nil {
		t.Fatalf("symlink wtB: %v", err)
	}

	specB := f.spec("item-b")
	specB.ItemID = "item-b"
	specB.RunID = "run-item-b-1"
	if err := stager.Stage(ctx, specB); err != nil {
		t.Fatalf("Stage item-b over collision: %v", err)
	}

	infoB, err := os.Lstat(wtB)
	if err != nil {
		t.Fatalf("Lstat wtB: %v", err)
	}
	if infoB.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("item-b worktree is not a symlink to a warm slot (mode %v): recovery did not acquire a pool slot", infoB.Mode())
	}
	slotB, err := filepath.EvalSymlinks(wtB)
	if err != nil {
		t.Fatalf("EvalSymlinks wtB: %v", err)
	}
	if slotB == slotA {
		t.Fatalf("item-b still links the colliding slot %q", slotA)
	}
	if !pool.Owns(slotB) {
		t.Fatalf("item-b links %q, which is not a pool-owned slot: fresh Acquire was bypassed", slotB)
	}
	if got, err := filepath.EvalSymlinks(wtA); err != nil || got != slotA {
		t.Fatalf("item-a symlink disturbed: target=%q err=%v, want %q", got, err, slotA)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "keep\n" {
		t.Fatalf("shared slot contents disturbed: content=%q err=%v", string(got), err)
	}
}
