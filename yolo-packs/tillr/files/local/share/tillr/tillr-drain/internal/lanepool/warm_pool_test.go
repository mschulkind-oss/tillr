package lanepool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
