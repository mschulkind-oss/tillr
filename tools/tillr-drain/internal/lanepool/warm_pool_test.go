package lanepool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
)

func initTestRepo(t *testing.T) (repo string, commit1 string) {
	t.Helper()
	repo = t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules/\n.venv/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "package-lock.json"), []byte(`{"lockfileVersion":3,"v":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "index.js"), []byte("console.log(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	commit1 = runGit("rev-parse", "HEAD")
	return repo, commit1
}

func commitLockfileChange(t *testing.T, repo, body string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "package-lock.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "package-lock.json"},
		{"commit", "-m", "update lockfile"},
	} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestLanePoolWarmSlotReusePreservesDeps(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	tier1 := t.TempDir()
	tier2 := t.TempDir()
	laneRoot := t.TempDir()

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot:      repo,
		LaneRoot:      laneRoot,
		MaxSlots:      DefaultMaxSlots(1, 0),
		PreservePaths: []string{"node_modules"},
		Getenv: func(key string) string {
			switch key {
			case detachedpool.EphemeralDirEnv:
				return tier1
			case detachedpool.ScratchDirEnv:
				return tier2
			default:
				return os.Getenv(key)
			}
		},
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	slot1, rel1, err := pool.Acquire(ctx, "tillr/test/item-1", commit1)
	if err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}
	// Must live on Tier 2, NEVER Tier 1 tmpfs.
	canonTier2 := canonicalSlotPath(tier2)
	if !strings.HasPrefix(slot1, canonTier2+string(filepath.Separator)) {
		t.Fatalf("slot1 = %q, want under Tier-2 %q", slot1, canonTier2)
	}
	if strings.HasPrefix(slot1, canonicalSlotPath(tier1)+string(filepath.Separator)) {
		t.Fatalf("slot1 = %q must never live under Tier-1 %q", slot1, tier1)
	}

	// Simulate installed node_modules and untracked junk outside preserve_paths.
	depFile := filepath.Join(slot1, "node_modules", "left-pad", "index.js")
	if err := os.MkdirAll(filepath.Dir(depFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(depFile, []byte("module.exports = 'kept'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	junkFile := filepath.Join(slot1, "untracked-junk.tmp")
	if err := os.WriteFile(junkFile, []byte("delete me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	junkDirFile := filepath.Join(slot1, "scratch-dir", "junk.txt")
	if err := os.MkdirAll(filepath.Dir(junkDirFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(junkDirFile, []byte("delete dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rel1()

	// Second run reuses the exact same warm slot on a different branch.
	slot2, rel2, err := pool.Acquire(ctx, "tillr/test/item-2", commit1)
	if err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}
	defer rel2()
	if slot2 != slot1 {
		t.Fatalf("expected warm slot reuse: slot2=%q != slot1=%q", slot2, slot1)
	}
	if pool.CreatedCount() != 1 {
		t.Fatalf("CreatedCount = %d, want 1 (reused warm slot)", pool.CreatedCount())
	}

	// Preserved node_modules MUST survive.
	gotDep, err := os.ReadFile(depFile)
	if err != nil {
		t.Fatalf("preserved dep missing after slot reuse: %v", err)
	}
	if string(gotDep) != "module.exports = 'kept'\n" {
		t.Fatalf("preserved dep content = %q", string(gotDep))
	}

	// Untracked junk outside preserve_paths MUST be wiped.
	if _, err := os.Stat(junkFile); !os.IsNotExist(err) {
		t.Fatalf("untracked junk file should be deleted, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(junkDirFile)); !os.IsNotExist(err) {
		t.Fatalf("untracked junk dir should be deleted, stat err = %v", err)
	}
}

func TestLanePoolLockfileHashSyncAndSelfHealingRetry(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	tier2 := t.TempDir()
	counterFile := filepath.Join(t.TempDir(), "sync-count.log")

	// Script: appends one line to counterFile, fails if node_modules/.corrupt exists,
	// otherwise creates node_modules/ok.txt and records NPM_CONFIG_CACHE.
	syncScript := `
echo "run" >> "` + counterFile + `"
if [ -f node_modules/.corrupt ]; then
  echo "corrupted node_modules!" >&2
  exit 1
fi
mkdir -p node_modules
printf "%s" "$NPM_CONFIG_CACHE" > node_modules/npm-cache.txt
`

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot:      repo,
		MaxSlots:      2,
		PreservePaths: []string{"node_modules"},
		Lockfiles:     []string{"package-lock.json"},
		DepsSyncCmd:   []string{"sh", "-c", syncScript},
		SyncEnv:       []string{"PATH=" + os.Getenv("PATH")},
		Getenv: func(key string) string {
			if key == detachedpool.ScratchDirEnv {
				return tier2
			}
			return os.Getenv(key)
		},
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()

	// Run 1: initial sync must execute.
	slot, rel, err := pool.Acquire(ctx, "tillr/test/item-1", commit1)
	if err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}
	if pool.SyncCount() != 1 {
		t.Fatalf("SyncCount after run 1 = %d, want 1", pool.SyncCount())
	}
	// Verify shared Tier-2 NPM_CONFIG_CACHE was propagated.
	cacheGot, err := os.ReadFile(filepath.Join(slot, "node_modules", "npm-cache.txt"))
	if err != nil {
		t.Fatalf("reading npm-cache.txt: %v", err)
	}
	wantCache := filepath.Join(tier2, "caches", "npm")
	if string(cacheGot) != wantCache {
		t.Fatalf("NPM_CONFIG_CACHE = %q, want %q", string(cacheGot), wantCache)
	}
	rel()

	// Run 2: same lockfile hash -> sync MUST be skipped!
	slot2, rel2, err := pool.Acquire(ctx, "tillr/test/item-2", commit1)
	if err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}
	if slot2 != slot {
		t.Fatalf("expected same slot, got %q != %q", slot2, slot)
	}
	if pool.SyncCount() != 1 {
		t.Fatalf("SyncCount after unchanged lockfile = %d, want 1 (skipped)", pool.SyncCount())
	}
	rel2()

	// Run 3: lockfile changes + preserved node_modules is corrupted -> first sync fails,
	// auto-wipes node_modules (removing .corrupt), and retries once -> succeeds!
	if err := os.WriteFile(filepath.Join(slot, "node_modules", ".corrupt"), []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	commit2 := commitLockfileChange(t, repo, `{"lockfileVersion":3,"v":2}`)

	slot3, rel3, err := pool.Acquire(ctx, "tillr/test/item-3", commit2)
	if err != nil {
		t.Fatalf("Acquire 3 (auto-wipe retry): %v", err)
	}
	defer rel3()
	if slot3 != slot {
		t.Fatalf("expected same slot, got %q != %q", slot3, slot)
	}
	if pool.SyncCount() != 2 {
		t.Fatalf("SyncCount after lockfile change = %d, want 2", pool.SyncCount())
	}
	if pool.RetryCount() != 1 {
		t.Fatalf("RetryCount after corruption = %d, want 1", pool.RetryCount())
	}
	if _, err := os.Stat(filepath.Join(slot3, "node_modules", ".corrupt")); !os.IsNotExist(err) {
		t.Fatalf(".corrupt marker should have been wiped before retry")
	}
	if _, err := os.Stat(filepath.Join(slot3, "node_modules", "npm-cache.txt")); err != nil {
		t.Fatalf("rebuilt node_modules missing after retry: %v", err)
	}
}

func TestLanePoolDepsSyncRetryFailureEscalates(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	tier2 := t.TempDir()

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot:      repo,
		MaxSlots:      2,
		PreservePaths: []string{"node_modules"},
		Lockfiles:     []string{"package-lock.json"},
		DepsSyncCmd:   []string{"sh", "-c", "echo broken >&2; exit 2"},
		Getenv: func(key string) string {
			if key == detachedpool.ScratchDirEnv {
				return tier2
			}
			return os.Getenv(key)
		},
	})
	defer pool.DestroyIdle(context.Background())

	_, _, err := pool.Acquire(context.Background(), "tillr/test/item-fail", commit1)
	if err == nil {
		t.Fatalf("expected error when both sync and retry fail")
	}
	if !strings.Contains(err.Error(), "auto-wipe retry also failed") {
		t.Fatalf("unexpected error: %v", err)
	}
	if pool.RetryCount() != 1 {
		t.Fatalf("RetryCount = %d, want 1", pool.RetryCount())
	}
}

func TestLanePoolSharedCacheEnvPropagation(t *testing.T) {
	t.Parallel()
	tier2 := t.TempDir()
	baseEnv := []string{
		"PATH=/usr/bin:/bin",
		"GOCACHE=/existing/gocache",
		"UV_CACHE_DIR=/custom/uv",
	}
	got := SharedCacheEnv(baseEnv, tier2, "", "")

	if v := envLookup(got, "GOCACHE"); v != "/existing/gocache" {
		t.Fatalf("GOCACHE was modified: got %q", v)
	}
	if v := envLookup(got, "UV_CACHE_DIR"); v != "/custom/uv" {
		t.Fatalf("pre-set UV_CACHE_DIR was overwritten: got %q", v)
	}
	for _, tc := range []struct {
		envVar string
		subdir string
	}{
		{"NPM_CONFIG_CACHE", "npm"},
		{"PNPM_STORE_DIR", "pnpm"},
		{"CARGO_HOME", "cargo"},
		{"PIP_CACHE_DIR", "pip"},
	} {
		want := filepath.Join(tier2, "caches", tc.subdir)
		if v := envLookup(got, tc.envVar); v != want {
			t.Fatalf("%s = %q, want %q", tc.envVar, v, want)
		}
	}
}

func TestLanePoolBoundedSlotsWaitAndRelease(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	tier2 := t.TempDir()

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		MaxSlots: 1,
		Getenv: func(key string) string {
			if key == detachedpool.ScratchDirEnv {
				return tier2
			}
			return os.Getenv(key)
		},
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	slot1, rel1, err := pool.Acquire(ctx, "tillr/test/item-1", commit1)
	if err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}

	// Second acquire blocks while MaxSlots==1 is full, then succeeds once rel1 is called.
	done := make(chan string, 1)
	go func() {
		s, rel, err := pool.Acquire(ctx, "tillr/test/item-2", commit1)
		if err == nil {
			rel()
			done <- s
		}
	}()
	select {
	case s := <-done:
		t.Fatalf("second Acquire returned %q while slot1 was still leased", s)
	case <-time.After(50 * time.Millisecond):
	}
	rel1()
	select {
	case s := <-done:
		if s != slot1 {
			t.Fatalf("second Acquire got %q, want reused %q", s, slot1)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second Acquire after release")
	}
}

func TestLanePoolPinnedSlotSurvivesReleaseAndShrinkWhileSymlinked(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		MaxSlots: 2,
		Getenv:   func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	slot0, _, err := pool.Acquire(ctx, "tillr/test/item-a", commit1)
	if err != nil {
		t.Fatalf("Acquire slot0: %v", err)
	}
	linkA := filepath.Join(laneRoot, "item-a", "worktree")
	if err := os.MkdirAll(filepath.Dir(linkA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, linkA); err != nil {
		t.Fatal(err)
	}

	// Acquire a second slot and shrink MaxSlots so Release would normally delete excess slots.
	slot1, rel1, err := pool.Acquire(ctx, "tillr/test/item-b", commit1)
	if err != nil {
		t.Fatalf("Acquire slot1: %v", err)
	}
	pool.SetMaxSlots(0, 0) // MaxSlots = 2; keep slot0 pinned by symlink

	// Calling Release while item-a's symlink still points at slot0 MUST keep slot0
	// intact on disk, on item-a's branch, and pinned as leased.
	pool.Release(ctx, slot0)
	if _, err := os.Stat(filepath.Join(slot0, ".git")); err != nil {
		t.Fatalf("slot0 vanished while symlinked: %v", err)
	}
	if !pool.IsLeased(slot0) {
		t.Fatalf("expected slot0 to remain leased while symlink %s exists", linkA)
	}
	if branch, err := pool.gitOutput(ctx, slot0, "symbolic-ref", "--short", "HEAD"); err != nil || branch != "tillr/test/item-a" {
		t.Fatalf("slot0 branch = %q (err=%v), want tillr/test/item-a", branch, err)
	}

	// DestroyIdle must also leave the symlinked slot untouched.
	pool.DestroyIdle(ctx)
	if _, err := os.Stat(filepath.Join(slot0, ".git")); err != nil {
		t.Fatalf("DestroyIdle removed symlinked slot0: %v", err)
	}

	rel1()
	_ = slot1

	// Once the symlink is removed, Release detaches and returns/reclaims cleanly.
	if err := os.Remove(linkA); err != nil {
		t.Fatal(err)
	}
	pool.Release(ctx, slot0)
	if pool.IsLeased(slot0) {
		t.Fatalf("expected slot0 to be unleased after symlink removal and Release")
	}
}

func TestLanePoolReuseSlotAndRestartSkipLiveSymlinkedSlots(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()

	pool1 := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		MaxSlots: 4,
		Getenv:   func(string) string { return "" },
	})
	ctx := context.Background()
	slot0, _, err := pool1.Acquire(ctx, "tillr/test/item-a", commit1)
	if err != nil {
		t.Fatalf("pool1 Acquire: %v", err)
	}
	linkA := filepath.Join(laneRoot, "item-a", "worktree")
	if err := os.MkdirAll(filepath.Dir(linkA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, linkA); err != nil {
		t.Fatal(err)
	}
	pool1.Close()

	// Fresh pool after drain restart: empty inUse/idle, but item-a/worktree still points to slot0.
	pool2 := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		MaxSlots: 4,
		Getenv:   func(string) string { return "" },
	})
	defer func() {
		_ = os.Remove(linkA)
		pool2.Release(ctx, slot0)
		pool2.DestroyIdle(ctx)
	}()

	// Acquire for a different item before ReuseSlot is even called MUST skip slot0.
	slotB, relB, err := pool2.Acquire(ctx, "tillr/test/item-b", commit1)
	if err != nil {
		t.Fatalf("pool2 Acquire item-b: %v", err)
	}
	if slotB == slot0 {
		t.Fatalf("pool2 Acquire stole symlinked slot0 %q for item-b", slot0)
	}
	relB()

	// ReuseSlot for item-a pins slot0 in inUse so subsequent Acquire cannot claim it
	// and shrinking/releasing another slot never deletes slot0.
	if err := pool2.ReuseSlot(ctx, slot0, "tillr/test/item-a", commit1); err != nil {
		t.Fatalf("pool2 ReuseSlot: %v", err)
	}
	slotC, relC, err := pool2.Acquire(ctx, "tillr/test/item-c", commit1)
	if err != nil {
		t.Fatalf("pool2 Acquire item-c: %v", err)
	}
	if slotC == slot0 {
		t.Fatalf("pool2 Acquire stole reused slot0 %q for item-c", slot0)
	}
	pool2.SetMaxSlots(0, 0)
	relC()

	if _, err := os.Stat(filepath.Join(slot0, ".git")); err != nil {
		t.Fatalf("slot0 vanished after sibling release under shrunk pool: %v", err)
	}
	if resolved, err := filepath.EvalSymlinks(linkA); err != nil || resolved != slot0 {
		t.Fatalf("EvalSymlinks(%s) = (%q, %v), want %q", linkA, resolved, err, slot0)
	}
}

func TestWarmPoolReclaimsLeakedSlotLocksWithMissingWorktrees(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()
	tier2 := t.TempDir()

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot:        repo,
		LaneRoot:        laneRoot,
		MaxSlots:        2,
		ReclaimInterval: 20 * time.Millisecond,
		Getenv: func(key string) string {
			if key == detachedpool.ScratchDirEnv {
				return tier2
			}
			return os.Getenv(key)
		},
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	slot0, _, err := pool.Acquire(ctx, "tillr/test/item-0", commit1)
	if err != nil {
		t.Fatalf("Acquire slot0: %v", err)
	}
	slot1, _, err := pool.Acquire(ctx, "tillr/test/item-1", commit1)
	if err != nil {
		t.Fatalf("Acquire slot1: %v", err)
	}

	// Simulate leaked .slot-locks with 0 git worktree checkouts on disk (TILLR-117):
	// neither release() was called, and both worktree directories vanished.
	if err := os.RemoveAll(slot0); err != nil {
		t.Fatalf("RemoveAll slot0: %v", err)
	}
	if err := os.RemoveAll(slot1); err != nil {
		t.Fatalf("RemoveAll slot1: %v", err)
	}

	// Acquire must reclaim the orphaned slots and their .slot-locks instead of
	// deadlocking in claimSlot.
	acquireCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	slot2, rel2, err := pool.Acquire(acquireCtx, "tillr/test/item-2", commit1)
	if err != nil {
		t.Fatalf("Acquire after leaked missing-worktree slots failed: %v", err)
	}
	defer rel2()
	if _, err := os.Stat(filepath.Join(slot2, ".git")); err != nil {
		t.Fatalf("reclaimed slot %s missing .git: %v", slot2, err)
	}
}

func TestWarmPoolReclaimsOrphanedLinkedSlotAndRespectsContextCancel(t *testing.T) {
	t.Parallel()

	t.Run("orphaned-symlink-while-waiting", func(t *testing.T) {
		t.Parallel()
		repo, commit1 := initTestRepo(t)
		laneRoot := t.TempDir()

		pool := NewWarmPool(WarmPoolConfig{
			RepoRoot:        repo,
			LaneRoot:        laneRoot,
			MaxSlots:        1,
			ReclaimInterval: 20 * time.Millisecond,
			Getenv:          func(string) string { return "" },
		})
		defer pool.DestroyIdle(context.Background())

		ctx := context.Background()
		slot0, _, err := pool.Acquire(ctx, "tillr/test/item-a", commit1)
		if err != nil {
			t.Fatalf("Acquire slot0: %v", err)
		}
		linkA := filepath.Join(laneRoot, "item-a", "worktree")
		if err := os.MkdirAll(filepath.Dir(linkA), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(slot0, linkA); err != nil {
			t.Fatal(err)
		}
		pool.NoteLinked(slot0)

		// Start a second Acquire that blocks while slot0 is legitimately symlinked.
		type res struct {
			slot string
			err  error
		}
		done := make(chan res, 1)
		go func() {
			waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			s, rel, err := pool.Acquire(waitCtx, "tillr/test/item-b", commit1)
			if err == nil {
				rel()
			}
			done <- res{slot: s, err: err}
		}()

		select {
		case r := <-done:
			t.Fatalf("Acquire returned early while symlink was still live: %+v", r)
		case <-time.After(60 * time.Millisecond):
		}

		// Delete the lane symlink without calling Release (simulating external/dirgc removal).
		if err := os.Remove(linkA); err != nil {
			t.Fatalf("Remove symlink: %v", err)
		}

		select {
		case r := <-done:
			if r.err != nil {
				t.Fatalf("waiting Acquire failed after symlink removal: %v", r.err)
			}
			if r.slot != slot0 {
				t.Fatalf("reclaimed slot = %q, want %q", r.slot, slot0)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for claimSlot to reclaim orphaned linked slot")
		}
	})

	t.Run("context-cancel-in-claimSlot", func(t *testing.T) {
		t.Parallel()
		repo, commit1 := initTestRepo(t)
		tier2 := t.TempDir()

		pool := NewWarmPool(WarmPoolConfig{
			RepoRoot:        repo,
			MaxSlots:        1,
			ReclaimInterval: 20 * time.Millisecond,
			Getenv: func(key string) string {
				if key == detachedpool.ScratchDirEnv {
					return tier2
				}
				return os.Getenv(key)
			},
		})
		defer pool.DestroyIdle(context.Background())

		ctx := context.Background()
		_, rel1, err := pool.Acquire(ctx, "tillr/test/item-1", commit1)
		if err != nil {
			t.Fatalf("Acquire 1: %v", err)
		}
		defer rel1()

		cancelCtx, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
		defer cancel()
		_, _, err = pool.Acquire(cancelCtx, "tillr/test/item-2", commit1)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Acquire under full pool err = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestWarmPoolConcurrentAcquireNeverCollides(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	itemsRoot := filepath.Join(repo, ".tillr", "items")
	if err := os.MkdirAll(itemsRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot:        repo,
		LaneRoot:        itemsRoot,
		MaxSlots:        3,
		ReclaimInterval: 10 * time.Millisecond,
		Getenv:          func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())

	const workers = 6
	const rounds = 4
	var mu sync.Mutex
	activeSlots := map[string]string{} // canonical slot -> itemID

	var wg sync.WaitGroup
	errCh := make(chan error, workers*rounds)
	for w := 0; w < workers; w++ {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			for r := 0; r < rounds; r++ {
				itemID := fmt.Sprintf("item-request-%d-%d", w, r)
				branch := "tillr/test/" + itemID
				slot, rel, err := pool.Acquire(ctx, branch, commit1)
				if err != nil {
					errCh <- fmt.Errorf("%s Acquire: %w", itemID, err)
					return
				}

				linkPath := filepath.Join(itemsRoot, itemID, "worktree")
				if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
					rel()
					errCh <- fmt.Errorf("%s mkdir: %w", itemID, err)
					return
				}
				if err := os.Symlink(slot, linkPath); err != nil {
					rel()
					errCh <- fmt.Errorf("%s symlink: %w", itemID, err)
					return
				}
				pool.NoteLinked(slot)

				mu.Lock()
				if prev, exists := activeSlots[slot]; exists {
					mu.Unlock()
					errCh <- fmt.Errorf("COLLISION: slot %s assigned concurrently to %s and %s", slot, prev, itemID)
					return
				}
				activeSlots[slot] = itemID
				mu.Unlock()

				// Write an uncommitted sentinel file and verify it is not clobbered.
				sentinel := filepath.Join(linkPath, "uncommitted-"+itemID+".txt")
				if err := os.WriteFile(sentinel, []byte(itemID), 0o644); err != nil {
					errCh <- fmt.Errorf("%s write sentinel: %w", itemID, err)
					return
				}
				time.Sleep(5 * time.Millisecond)
				got, err := os.ReadFile(sentinel)
				if err != nil || string(got) != itemID {
					errCh <- fmt.Errorf("%s sentinel clobbered: got=%q err=%v", itemID, string(got), err)
					return
				}
				gotBranch, err := pool.gitOutput(ctx, linkPath, "symbolic-ref", "--short", "HEAD")
				if err != nil || gotBranch != branch {
					errCh <- fmt.Errorf("%s branch clobbered: got=%q want=%q err=%v", itemID, gotBranch, branch, err)
					return
				}

				mu.Lock()
				delete(activeSlots, slot)
				mu.Unlock()

				if err := os.Remove(linkPath); err != nil {
					errCh <- fmt.Errorf("%s remove link: %w", itemID, err)
					return
				}
				if r%2 == 0 {
					pool.Release(ctx, slot)
				} else {
					rel()
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestWarmPoolOrphanReclaimScansItemsAndLanesDirs(t *testing.T) {
	t.Parallel()

	t.Run("lane-root-points-to-lanes-while-symlink-lives-in-items", func(t *testing.T) {
		t.Parallel()
		repo, commit1 := initTestRepo(t)
		lanesRoot := filepath.Join(repo, ".tillr", "lanes")
		itemsRoot := filepath.Join(repo, ".tillr", "items")
		if err := os.MkdirAll(lanesRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(itemsRoot, 0o755); err != nil {
			t.Fatal(err)
		}

		pool := NewWarmPool(WarmPoolConfig{
			RepoRoot:        repo,
			LaneRoot:        lanesRoot,
			Tier2Dir:        filepath.Join(itemsRoot, ".pool-lanes"),
			MaxSlots:        4,
			ReclaimInterval: 10 * time.Millisecond,
			Getenv:          func(string) string { return "" },
		})
		defer pool.DestroyIdle(context.Background())

		ctx := context.Background()
		slot0, _, err := pool.Acquire(ctx, "tillr/test/item-request-f1c7286680", commit1)
		if err != nil {
			t.Fatalf("Acquire item-1: %v", err)
		}
		link1 := filepath.Join(itemsRoot, "item-request-f1c7286680", "worktree")
		if err := os.MkdirAll(filepath.Dir(link1), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(slot0, link1); err != nil {
			t.Fatal(err)
		}
		pool.NoteLinked(slot0)

		// Plant uncommitted work in item-1's worktree.
		wipFile := filepath.Join(link1, "wip.txt")
		if err := os.WriteFile(wipFile, []byte("item-1-wip"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Second concurrent item MUST NOT reclaim slot0 even though LaneRoot is .tillr/lanes
		// and item-1's symlink lives under .tillr/items.
		slot1, rel1, err := pool.Acquire(ctx, "tillr/test/item-request-460423dcda", commit1)
		if err != nil {
			t.Fatalf("Acquire item-2: %v", err)
		}
		defer rel1()

		if slot1 == slot0 {
			t.Fatalf("COLLISION: item-2 acquired slot0 %q while item-1 was still linked at %s", slot0, link1)
		}
		data, err := os.ReadFile(wipFile)
		if err != nil || string(data) != "item-1-wip" {
			t.Fatalf("item-1 uncommitted work damaged: data=%q err=%v", string(data), err)
		}
		branch1, err := pool.gitOutput(ctx, slot0, "symbolic-ref", "--short", "HEAD")
		if err != nil || branch1 != "tillr/test/item-request-f1c7286680" {
			t.Fatalf("slot0 branch = %q (err=%v), want tillr/test/item-request-f1c7286680", branch1, err)
		}

		if err := os.Remove(link1); err != nil {
			t.Fatal(err)
		}
		pool.Release(ctx, slot0)
	})

	t.Run("relative-lane-root-still-finds-items-symlinks", func(t *testing.T) {
		t.Parallel()
		repo, commit1 := initTestRepo(t)
		itemsRoot := filepath.Join(repo, ".tillr", "items")
		if err := os.MkdirAll(itemsRoot, 0o755); err != nil {
			t.Fatal(err)
		}

		pool := NewWarmPool(WarmPoolConfig{
			RepoRoot: repo,
			LaneRoot: filepath.Join(".tillr", "items"),
			Tier2Dir: filepath.Join(itemsRoot, ".pool-lanes"),
			MaxSlots: 4,
			Getenv:   func(string) string { return "" },
		})
		defer pool.DestroyIdle(context.Background())

		ctx := context.Background()
		slot0, _, err := pool.Acquire(ctx, "tillr/test/item-rel-1", commit1)
		if err != nil {
			t.Fatalf("Acquire 1: %v", err)
		}
		link1 := filepath.Join(itemsRoot, "item-rel-1", "worktree")
		if err := os.MkdirAll(filepath.Dir(link1), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(slot0, link1); err != nil {
			t.Fatal(err)
		}
		pool.NoteLinked(slot0)

		slot1, rel1, err := pool.Acquire(ctx, "tillr/test/item-rel-2", commit1)
		if err != nil {
			t.Fatalf("Acquire 2: %v", err)
		}
		defer rel1()
		if slot1 == slot0 {
			t.Fatalf("COLLISION with relative LaneRoot: item-2 stole slot0 %q", slot0)
		}

		_ = os.Remove(link1)
		pool.Release(ctx, slot0)
	})
}

func TestWarmPoolStaleReleaseCannotStealFreshlyAcquiredSlot(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	itemsRoot := filepath.Join(repo, ".tillr", "items")
	if err := os.MkdirAll(itemsRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot:        repo,
		LaneRoot:        itemsRoot,
		MaxSlots:        4,
		ReclaimInterval: 10 * time.Millisecond,
		Getenv:          func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	slotA, relA, err := pool.Acquire(ctx, "tillr/test/item-a", commit1)
	if err != nil {
		t.Fatalf("Acquire A: %v", err)
	}
	linkA := filepath.Join(itemsRoot, "item-a", "worktree")
	if err := os.MkdirAll(filepath.Dir(linkA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slotA, linkA); err != nil {
		t.Fatal(err)
	}
	pool.NoteLinked(slotA)

	// Simulate item-a's symlink being removed before item-a calls Release, and item-b
	// immediately reclaiming + acquiring slotA (before item-b creates its symlink).
	if err := os.Remove(linkA); err != nil {
		t.Fatal(err)
	}
	slotB, relB, err := pool.Acquire(ctx, "tillr/test/item-b", commit1)
	if err != nil {
		t.Fatalf("Acquire B: %v", err)
	}
	defer relB()
	if slotB != slotA {
		t.Fatalf("expected item-b to reclaim %q, got %q", slotA, slotB)
	}

	// Now BOTH item-a's stale closure relA() and a direct pool.Release(ctx, slotA)
	// arrive BEFORE item-b symlinks slotB. Neither may detach or free slotB!
	relA()
	pool.Release(ctx, slotA)

	if !pool.IsLeased(slotB) {
		t.Fatalf("stale Release unleased item-b's active slot %q", slotB)
	}
	branchB, err := pool.gitOutput(ctx, slotB, "symbolic-ref", "--short", "HEAD")
	if err != nil || branchB != "tillr/test/item-b" {
		t.Fatalf("stale Release detached/changed slotB branch: got %q (err=%v), want tillr/test/item-b", branchB, err)
	}

	// A concurrent item-c MUST get a different slot, not slotB.
	slotC, relC, err := pool.Acquire(ctx, "tillr/test/item-c", commit1)
	if err != nil {
		t.Fatalf("Acquire C: %v", err)
	}
	defer relC()
	if slotC == slotB {
		t.Fatalf("COLLISION: item-c acquired slotB %q after stale Release from item-a", slotB)
	}
}

func TestWarmPoolHardInvariantRefusesOrAvoidsLiveSymlinkedSlot(t *testing.T) {
	t.Parallel()

	t.Run("ReuseSlot-refuses-multi-symlink-collision", func(t *testing.T) {
		t.Parallel()
		repo, commit1 := initTestRepo(t)
		itemsRoot := filepath.Join(repo, ".tillr", "items")
		if err := os.MkdirAll(itemsRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		pool := NewWarmPool(WarmPoolConfig{
			RepoRoot: repo,
			LaneRoot: itemsRoot,
			MaxSlots: 4,
			Getenv:   func(string) string { return "" },
		})
		defer pool.DestroyIdle(context.Background())

		ctx := context.Background()
		slot0, _, err := pool.Acquire(ctx, "tillr/test/item-1", commit1)
		if err != nil {
			t.Fatalf("Acquire: %v", err)
		}
		link1 := filepath.Join(itemsRoot, "item-1", "worktree")
		link2 := filepath.Join(itemsRoot, "item-2", "worktree")
		for _, l := range []string{link1, link2} {
			if err := os.MkdirAll(filepath.Dir(l), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(slot0, l); err != nil {
				t.Fatal(err)
			}
		}
		pool.NoteLinked(slot0)

		wip := filepath.Join(slot0, "precious.txt")
		if err := os.WriteFile(wip, []byte("do-not-wipe"), 0o644); err != nil {
			t.Fatal(err)
		}

		// ReuseSlot MUST refuse when two distinct item symlinks point to slot0.
		err = pool.ReuseSlot(ctx, slot0, "tillr/test/item-2", commit1)
		if !errors.Is(err, errSlotReferenced) {
			t.Fatalf("ReuseSlot with 2 symlinks err = %v, want errSlotReferenced", err)
		}
		// Uncommitted work and branch must remain untouched.
		got, readErr := os.ReadFile(wip)
		if readErr != nil || string(got) != "do-not-wipe" {
			t.Fatalf("slot0 wiped despite ReuseSlot refusal: data=%q err=%v", string(got), readErr)
		}
		branch, err := pool.gitOutput(ctx, slot0, "symbolic-ref", "--short", "HEAD")
		if err != nil || branch != "tillr/test/item-1" {
			t.Fatalf("slot0 branch changed despite refusal: got %q (err=%v)", branch, err)
		}

		_ = os.Remove(link1)
		_ = os.Remove(link2)
		pool.Release(ctx, slot0)
	})

	t.Run("prepareSlot-refuses-live-symlink-on-acquire", func(t *testing.T) {
		t.Parallel()
		repo, commit1 := initTestRepo(t)
		itemsRoot := filepath.Join(repo, ".tillr", "items")
		if err := os.MkdirAll(itemsRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		pool := NewWarmPool(WarmPoolConfig{
			RepoRoot: repo,
			LaneRoot: itemsRoot,
			MaxSlots: 4,
			Getenv:   func(string) string { return "" },
		})
		defer pool.DestroyIdle(context.Background())

		ctx := context.Background()
		slot0, _, err := pool.Acquire(ctx, "tillr/test/item-1", commit1)
		if err != nil {
			t.Fatalf("Acquire: %v", err)
		}
		link1 := filepath.Join(itemsRoot, "item-1", "worktree")
		if err := os.MkdirAll(filepath.Dir(link1), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(slot0, link1); err != nil {
			t.Fatal(err)
		}
		wip := filepath.Join(slot0, "keep-me.txt")
		if err := os.WriteFile(wip, []byte("intact"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Direct prepareSlot with allowSingleReferrer=false MUST refuse before
		// running git checkout/reset/clean.
		err = pool.prepareSlot(ctx, pool.Tier2Root(), slot0, "tillr/test/item-2", commit1, true, false)
		if !errors.Is(err, errSlotReferenced) {
			t.Fatalf("prepareSlot on live symlinked slot err = %v, want errSlotReferenced", err)
		}
		got, readErr := os.ReadFile(wip)
		if readErr != nil || string(got) != "intact" {
			t.Fatalf("slot0 wiped despite prepareSlot invariant: data=%q err=%v", string(got), readErr)
		}

		_ = os.Remove(link1)
		pool.Release(ctx, slot0)
	})
}

func TestWarmPoolCrossPoolInstanceExclusivity(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	itemsRoot := filepath.Join(repo, ".tillr", "items")
	if err := os.MkdirAll(itemsRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: itemsRoot,
		MaxSlots: 4,
		Getenv:   func(string) string { return "" },
	}
	pool1 := NewWarmPool(cfg)
	pool2 := NewWarmPool(cfg)
	defer pool1.DestroyIdle(context.Background())
	defer pool2.DestroyIdle(context.Background())

	ctx := context.Background()
	// Pool 1 acquires slot-0 (not yet symlinked).
	slot1, rel1, err := pool1.Acquire(ctx, "tillr/test/p1-item", commit1)
	if err != nil {
		t.Fatalf("pool1 Acquire: %v", err)
	}
	defer rel1()

	// Pool 2 (simulating a second process sharing the same Tier-2 root) MUST skip
	// slot-0 via advisory flock and acquire a distinct slot.
	slot2, rel2, err := pool2.Acquire(ctx, "tillr/test/p2-item", commit1)
	if err != nil {
		t.Fatalf("pool2 Acquire: %v", err)
	}
	defer rel2()

	if slot1 == slot2 {
		t.Fatalf("COLLISION across WarmPool instances: both acquired %q", slot1)
	}

	// Verify lock file contains owner PID metadata.
	lockPath := slotLockFilePath(pool1.Tier2Root(), filepath.Base(slot1))
	meta, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("reading slot lock metadata %s: %v", lockPath, err)
	}
	if !strings.Contains(string(meta), fmt.Sprintf("pid=%d", os.Getpid())) {
		t.Fatalf("slot lock metadata = %q, want pid=%d", string(meta), os.Getpid())
	}
}

func TestWarmPoolMissingGitNeverMutatesPrimaryRepo(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	commit2 := commitLockfileChange(t, repo, `{"lockfileVersion":3,"v":2}`)

	untrackedPath := filepath.Join(repo, "untracked-primary.txt")
	const untrackedBody = "primary repo untracked file must survive\n"
	if err := os.WriteFile(untrackedPath, []byte(untrackedBody), 0o644); err != nil {
		t.Fatal(err)
	}

	itemsRoot := filepath.Join(repo, ".tillr", "items")
	if err := os.MkdirAll(itemsRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot:      repo,
		LaneRoot:      itemsRoot,
		MaxSlots:      2,
		PreservePaths: []string{"node_modules"},
		Getenv:        func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())

	slot0 := filepath.Join(pool.Tier2Root(), "slot-0")
	if !strings.HasPrefix(canonicalSlotPath(slot0), canonicalSlotPath(repo)+string(filepath.Separator)) {
		t.Fatalf("slot0 %q must be nested inside primary repo %q", slot0, repo)
	}

	assertPrimaryIntact := func(t *testing.T, phase string) {
		t.Helper()
		headOut, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").CombinedOutput()
		if err != nil {
			t.Fatalf("%s: rev-parse HEAD: %v\n%s", phase, err, headOut)
		}
		if got := strings.TrimSpace(string(headOut)); got != commit2 {
			t.Fatalf("%s: primary repo HEAD changed to %s, want %s", phase, got, commit2)
		}
		branchOut, err := exec.Command("git", "-C", repo, "symbolic-ref", "--short", "HEAD").CombinedOutput()
		if err != nil {
			t.Fatalf("%s: symbolic-ref HEAD: %v\n%s", phase, err, branchOut)
		}
		if got := strings.TrimSpace(string(branchOut)); got != "main" {
			t.Fatalf("%s: primary repo branch changed to %q, want %q", phase, got, "main")
		}
		gotUntracked, err := os.ReadFile(untrackedPath)
		if err != nil {
			t.Fatalf("%s: primary repo untracked file lost: %v", phase, err)
		}
		if string(gotUntracked) != untrackedBody {
			t.Fatalf("%s: primary repo untracked file = %q, want %q", phase, string(gotUntracked), untrackedBody)
		}
	}

	ctx := context.Background()

	// 1. Broken slot directory nested inside primary repo with no .git file.
	if err := os.MkdirAll(slot0, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.slotGitOutput(ctx, slot0, "rev-parse", "--show-toplevel"); err == nil {
		t.Fatalf("slotGitOutput on missing-.git slot unexpectedly succeeded (GIT_CEILING_DIRECTORIES failed to stop ascent)")
	}
	if err := pool.resetSlotInPlace(ctx, slot0, "tillr/test/reset-broken", commit1); err == nil {
		t.Fatalf("resetSlotInPlace on missing-.git slot unexpectedly succeeded")
	}
	assertPrimaryIntact(t, "after resetSlotInPlace on missing .git")

	if err := SelectiveClean(ctx, slot0, []string{"node_modules"}, nil); err == nil {
		t.Fatalf("SelectiveClean on missing-.git slot unexpectedly succeeded")
	}
	assertPrimaryIntact(t, "after SelectiveClean on missing .git")

	// 2. Crafted .git file pointing directly at the primary repository's .git dir.
	if err := os.WriteFile(filepath.Join(slot0, ".git"), []byte("gitdir: "+filepath.Join(repo, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pool.resetSlotInPlace(ctx, slot0, "tillr/test/reset-crafted", commit1); err == nil {
		t.Fatalf("resetSlotInPlace on primary-pointing .git file unexpectedly succeeded")
	}
	assertPrimaryIntact(t, "after resetSlotInPlace on primary-pointing .git")

	if err := SelectiveClean(ctx, slot0, []string{"node_modules"}, nil); err == nil {
		t.Fatalf("SelectiveClean on primary-pointing .git file unexpectedly succeeded")
	}
	assertPrimaryIntact(t, "after SelectiveClean on primary-pointing .git")

	// 3. Primary repo root itself must also be refused by SelectiveClean.
	if err := SelectiveClean(ctx, repo, []string{"node_modules"}, nil); err == nil {
		t.Fatalf("SelectiveClean on primary repo root unexpectedly succeeded")
	}
	assertPrimaryIntact(t, "after SelectiveClean on primary repo root")

	// 4. Acquire on the broken slot (no .git file) must cleanly recreate it
	// without mutating the primary repo.
	if err := os.Remove(filepath.Join(slot0, ".git")); err != nil {
		t.Fatal(err)
	}
	acquiredSlot, release, err := pool.Acquire(ctx, "tillr/test/recover-acquire", commit1)
	if err != nil {
		t.Fatalf("Acquire over broken slot: %v", err)
	}
	assertPrimaryIntact(t, "after Acquire over broken slot")
	if _, err := verifyLinkedWorktree(ctx, acquiredSlot, repo, nil); err != nil {
		t.Fatalf("acquired slot %q failed linked worktree verification: %v", acquiredSlot, err)
	}

	// 5. Removing .git while leased and calling ReuseSlot must cleanly recreate
	// the slot without touching the primary repo.
	if err := os.Remove(filepath.Join(acquiredSlot, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := pool.ReuseSlot(ctx, acquiredSlot, "tillr/test/recover-reuse", commit1); err != nil {
		t.Fatalf("ReuseSlot over broken slot: %v", err)
	}
	assertPrimaryIntact(t, "after ReuseSlot over broken slot")
	if _, err := verifyLinkedWorktree(ctx, acquiredSlot, repo, nil); err != nil {
		t.Fatalf("reused slot %q failed linked worktree verification: %v", acquiredSlot, err)
	}

	// 6. Removing .git before Release must not detach or mutate the primary repo.
	if err := os.Remove(filepath.Join(acquiredSlot, ".git")); err != nil {
		t.Fatal(err)
	}
	release()
	assertPrimaryIntact(t, "after Release on missing .git")
}

func assertSlotFlockState(t *testing.T, tier2Root, slotPath string, wantLocked bool) {
	t.Helper()
	lockPath := slotLockFilePath(tier2Root, filepath.Base(slotPath))
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock file %s: %v", lockPath, err)
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if wantLocked {
		if err == nil {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			t.Fatalf("expected %s to be flock-held, but LOCK_EX|LOCK_NB succeeded", lockPath)
		}
		return
	}
	if err != nil {
		t.Fatalf("expected %s to be unlocked, but LOCK_EX|LOCK_NB failed: %v", lockPath, err)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

func TestWarmPoolSlotFlockReleasedOnReclaimAndReuse(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		MaxSlots: 2,
		Getenv:   func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	tier2Root := pool.Tier2Root()

	// 1. Acquire + symlink + ReuseSlot + unlink + Release must unlock flock.
	slot0, _, err := pool.Acquire(ctx, "tillr/test/item-a", commit1)
	if err != nil {
		t.Fatalf("Acquire slot0: %v", err)
	}
	assertSlotFlockState(t, tier2Root, slot0, true)
	if pool.HeldCount() != 1 {
		t.Fatalf("HeldCount = %d, want 1", pool.HeldCount())
	}

	linkA := filepath.Join(laneRoot, "item-a", "worktree")
	if err := os.MkdirAll(filepath.Dir(linkA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, linkA); err != nil {
		t.Fatal(err)
	}
	pool.NoteLinked(slot0)

	refs := pool.HeldSlotReferrers()
	if len(refs[slot0]) != 1 {
		t.Fatalf("HeldSlotReferrers[%s] = %v, want 1 referrer", slot0, refs[slot0])
	}

	if err := pool.ReuseSlot(ctx, slot0, "tillr/test/item-a", commit1); err != nil {
		t.Fatalf("ReuseSlot slot0: %v", err)
	}
	assertSlotFlockState(t, tier2Root, slot0, true)

	if err := os.Remove(linkA); err != nil {
		t.Fatal(err)
	}
	pool.Release(ctx, slot0)
	// Idempotent double-release must be safe.
	pool.Release(ctx, slot0)
	assertSlotFlockState(t, tier2Root, slot0, false)
	if pool.HeldCount() != 0 {
		t.Fatalf("HeldCount after Release = %d, want 0", pool.HeldCount())
	}

	// 2. Acquire + symlink + unlink without Release must be immediately reclaimed by ReclaimOrphaned.
	slot1, _, err := pool.Acquire(ctx, "tillr/test/item-b", commit1)
	if err != nil {
		t.Fatalf("Acquire slot1: %v", err)
	}
	linkB := filepath.Join(laneRoot, "item-b", "worktree")
	if err := os.MkdirAll(filepath.Dir(linkB), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot1, linkB); err != nil {
		t.Fatal(err)
	}
	pool.NoteLinked(slot1)
	assertSlotFlockState(t, tier2Root, slot1, true)

	if err := os.Remove(linkB); err != nil {
		t.Fatal(err)
	}
	if n := pool.ReclaimOrphaned(); n != 1 {
		t.Fatalf("ReclaimOrphaned() = %d, want 1", n)
	}
	assertSlotFlockState(t, tier2Root, slot1, false)
	if pool.HeldCount() != 0 {
		t.Fatalf("HeldCount after ReclaimOrphaned = %d, want 0", pool.HeldCount())
	}
}

func TestWarmPoolAcquireDetachesIdleSiblingHoldingBranch(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()

	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		MaxSlots: 2,
		Getenv:   func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())
	ctx := context.Background()
	const branch = "tillr/test/shared"

	slotA, relA, err := pool.Acquire(ctx, "tillr/test/item-a", commit1)
	if err != nil {
		t.Fatalf("Acquire item-a: %v", err)
	}
	slotB, relB, err := pool.Acquire(ctx, "tillr/test/item-b", commit1)
	if err != nil {
		t.Fatalf("Acquire item-b: %v", err)
	}
	relA()
	relB()

	// Park branch on an idle sibling slot, as a prior run that left it checked out would.
	idleSibling := slotA
	if _, err := exec.Command("git", "-C", idleSibling, "checkout", "-B", branch).CombinedOutput(); err != nil {
		t.Fatalf("checkout -B %s in idle sibling: %v", branch, err)
	}

	slot, rel, err := pool.Acquire(ctx, branch, commit1)
	if err != nil {
		t.Fatalf("Acquire %s with idle sibling holding it: %v", branch, err)
	}
	defer rel()
	if slot == idleSibling {
		t.Fatalf("Acquire returned the sibling %q that holds %s", slot, branch)
	}
	if slot != slotA && slot != slotB {
		t.Fatalf("Acquire returned unknown slot %q", slot)
	}
	out, err := exec.Command("git", "-C", slot, "symbolic-ref", "-q", "HEAD").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "refs/heads/"+branch {
		t.Fatalf("target slot HEAD = (%q, %v), want refs/heads/%s", strings.TrimSpace(string(out)), err, branch)
	}
	out, err = exec.Command("git", "-C", idleSibling, "symbolic-ref", "-q", "HEAD").CombinedOutput()
	if err == nil {
		t.Fatalf("idle sibling %q still holds %q after Acquire", idleSibling, strings.TrimSpace(string(out)))
	}
}
