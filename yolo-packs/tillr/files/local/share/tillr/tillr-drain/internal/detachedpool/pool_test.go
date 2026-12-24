package detachedpool

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func initTestRepo(t *testing.T) (string, string, string) {
	t.Helper()
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("rev1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "file.txt")
	runGit("commit", "-m", "rev1")
	rev1 := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("rev2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "file.txt")
	runGit("commit", "-m", "rev2")
	rev2 := runGit("rev-parse", "HEAD")
	return repo, rev1, rev2
}

func TestPoolWarmReuseZeroSecondWorktreeAddAndCleanReset(t *testing.T) {
	t.Parallel()
	repo, rev1, rev2 := initTestRepo(t)
	tier1 := t.TempDir()
	laneRoot := filepath.Join(t.TempDir(), "lanes")

	pool := New(Config{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		Getenv: func(key string) string {
			switch key {
			case EphemeralDirEnv:
				return tier1
			case Tier1MinFreeBytesEnv:
				return "1"
			case Tier1MinFreePctEnv:
				return "0"
			default:
				return ""
			}
		},
	})
	t.Cleanup(pool.Close)

	dir1, release1, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatalf("first Acquire(rev1): %v", err)
	}
	if pool.CreatedCount() != 1 {
		t.Fatalf("CreatedCount after first acquire = %d, want 1", pool.CreatedCount())
	}
	if filepath.Dir(dir1) != pool.Tier1Root() {
		t.Fatalf("dir1 = %q, want under Tier1Root %q", dir1, pool.Tier1Root())
	}
	if !pool.Owns(dir1) {
		t.Fatalf("pool.Owns(%q) = false, want true", dir1)
	}
	st1, err := os.Stat(dir1)
	if err != nil {
		t.Fatal(err)
	}
	ino1 := st1.Sys().(*syscall.Stat_t).Ino

	// Dirty tracked and untracked files before release.
	if err := os.WriteFile(filepath.Join(dir1, "file.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir1, "junk.tmp"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir1, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir1, "nested", "extra.txt"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	release1()

	// Second checkout at rev2 must reuse exact same slot & inode with zero second worktree add.
	dir2, release2, err := pool.Acquire(context.Background(), rev2)
	if err != nil {
		t.Fatalf("second Acquire(rev2): %v", err)
	}
	if dir2 != dir1 {
		release2()
		t.Fatalf("expected warm reuse: dir1=%q dir2=%q", dir1, dir2)
	}
	if pool.CreatedCount() != 1 {
		release2()
		t.Fatalf("CreatedCount after reuse = %d, want 1 (zero second git worktree add)", pool.CreatedCount())
	}
	st2, err := os.Stat(dir2)
	if err != nil {
		release2()
		t.Fatal(err)
	}
	if ino2 := st2.Sys().(*syscall.Stat_t).Ino; ino2 != ino1 {
		release2()
		t.Fatalf("slot recreated: inode %d -> %d", ino1, ino2)
	}
	got, err := os.ReadFile(filepath.Join(dir2, "file.txt"))
	if err != nil || string(got) != "rev2\n" {
		release2()
		t.Fatalf("file.txt = %q (err=%v), want rev2\\n", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "junk.tmp")); !os.IsNotExist(err) {
		release2()
		t.Fatalf("junk.tmp survived warm reuse (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "nested")); !os.IsNotExist(err) {
		release2()
		t.Fatalf("nested untracked dir survived warm reuse (err=%v)", err)
	}
	release2()

	// Corrupt the warm slot and verify Acquire falls back cleanly to a fresh worktree add.
	if err := os.Remove(filepath.Join(dir2, ".git")); err != nil {
		t.Fatal(err)
	}
	dir3, release3, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatalf("third Acquire(rev1) after corruption: %v", err)
	}
	if dir3 == dir2 {
		release3()
		t.Fatalf("expected fresh slot after corruption, got same %q", dir3)
	}
	if pool.CreatedCount() != 2 {
		release3()
		t.Fatalf("CreatedCount after corruption fallback = %d, want 2", pool.CreatedCount())
	}
	release3()

	// Shutdown prunes cleanly.
	pool.Close()
	if entries, err := os.ReadDir(pool.Tier1Root()); err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir after Close: %v", err)
	} else if len(entries) != 0 {
		t.Fatalf("Close left entries behind: %v", entries)
	}
	out, err := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").CombinedOutput()
	if err != nil {
		t.Fatalf("worktree list: %v", err)
	}
	var worktreePaths []string
	for _, line := range strings.Split(string(out), "\n") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			worktreePaths = append(worktreePaths, path)
		}
	}
	if len(worktreePaths) != 1 {
		t.Fatalf("Close left registered worktrees (%d):\n%s", len(worktreePaths), out)
	}
}

func TestResolveDetachedRootUsesStorageDefaultsAndEnvOverride(t *testing.T) {
	repo := t.TempDir()
	laneRoot := filepath.Join(repo, "lanes")
	if err := os.MkdirAll(laneRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[storage]\nephemeral_dir = \"ram\"\nscratch_dir = \"scratch\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	getenv := func(key string) string {
		if key == Tier1MinFreeBytesEnv || key == Tier1MinFreePctEnv {
			return "0"
		}
		return ""
	}
	healthy := func(string) (uint64, uint64, error) { return 100, 100, nil }
	root, spilled := ResolveDetachedRoot(repo, laneRoot, getenv, healthy)
	if spilled || root != filepath.Join(repo, "ram", repoScope(repo), "detached") {
		t.Fatalf("configured Tier 1 = (%q, %v)", root, spilled)
	}
	full := func(string) (uint64, uint64, error) { return 100, 0, nil }
	spillGetenv := func(string) string { return "" }
	root, spilled = ResolveDetachedRoot(repo, laneRoot, spillGetenv, full)
	want := filepath.Join(repo, "scratch", repoScope(repo), "detached")
	if !spilled || root != want {
		t.Fatalf("configured Tier 2 = (%q, %v), want %q", root, spilled, want)
	}
	envScratch := t.TempDir()
	envGetenv := func(key string) string {
		if key == ScratchDirEnv {
			return envScratch
		}
		return ""
	}
	root, spilled = ResolveDetachedRoot(repo, laneRoot, envGetenv, full)
	want = filepath.Join(envScratch, repoScope(repo), "detached")
	if !spilled || root != want {
		t.Fatalf("env Tier 2 = (%q, %v), want %q", root, spilled, want)
	}
}

func TestPoolConservativeTier1ToTier2Spillover(t *testing.T) {
	t.Parallel()
	repo, rev1, rev2 := initTestRepo(t)

	t.Run("spills to TILLR_SCRATCH_DIR when byte floor is not met", func(t *testing.T) {
		t.Parallel()
		tier1 := t.TempDir()
		tier2 := t.TempDir()
		laneRoot := filepath.Join(t.TempDir(), "lanes")

		pool := New(Config{
			RepoRoot: repo,
			LaneRoot: laneRoot,
			Getenv: func(key string) string {
				switch key {
				case EphemeralDirEnv:
					return tier1
				case ScratchDirEnv:
					return tier2
				default:
					return ""
				}
			},
			// Total 10 GiB, avail 1 GiB -> fails 2 GiB default floor (and 25% = 2.5 GiB).
			Statfs: func(string) (uint64, uint64, error) {
				return 10 << 30, 1 << 30, nil
			},
		})
		t.Cleanup(pool.Close)

		resolved, spilled := pool.ResolveRoot()
		if !spilled {
			t.Fatalf("expected Tier-1 -> Tier-2 spillover, got spilled=false (dir=%q)", resolved)
		}
		if resolved != pool.ScratchRoot() {
			t.Fatalf("resolved = %q, want ScratchRoot %q", resolved, pool.ScratchRoot())
		}

		dir1, rel1, err := pool.Acquire(context.Background(), rev1)
		if err != nil {
			t.Fatalf("Acquire spilled: %v", err)
		}
		if filepath.Dir(dir1) != pool.ScratchRoot() {
			rel1()
			t.Fatalf("dir1 = %q, want under ScratchRoot %q", dir1, pool.ScratchRoot())
		}
		rel1()

		// Subsequent checkout reuses the warm Tier-2 slot without another worktree add.
		dir2, rel2, err := pool.Acquire(context.Background(), rev2)
		if err != nil {
			t.Fatalf("second Acquire spilled: %v", err)
		}
		if dir2 != dir1 || pool.CreatedCount() != 1 {
			rel2()
			t.Fatalf("expected Tier-2 warm reuse: dir1=%q dir2=%q created=%d", dir1, dir2, pool.CreatedCount())
		}
		rel2()

		pool.Close()
		if entries, err := os.ReadDir(pool.ScratchRoot()); err != nil && !os.IsNotExist(err) {
			t.Fatalf("ReadDir after Close: %v", err)
		} else if len(entries) != 0 {
			t.Fatalf("Close left Tier-2 entries behind: %v", entries)
		}
	})

	t.Run("spills to <lane-root>/.pool-detached when TILLR_SCRATCH_DIR is unset and pct floor fails", func(t *testing.T) {
		t.Parallel()
		tier1 := t.TempDir()
		laneRoot := filepath.Join(t.TempDir(), "lanes")

		pool := New(Config{
			RepoRoot: repo,
			LaneRoot: laneRoot,
			Getenv: func(key string) string {
				if key == EphemeralDirEnv {
					return tier1
				}
				return ""
			},
			// Total 100 GiB, avail 20 GiB (20% < 25% default pct floor, even though > 2 GiB).
			Statfs: func(string) (uint64, uint64, error) {
				return 100 << 30, 20 << 30, nil
			},
		})
		t.Cleanup(pool.Close)

		dir, rel, err := pool.Acquire(context.Background(), rev1)
		if err != nil {
			t.Fatalf("Acquire fallback: %v", err)
		}
		wantParent := filepath.Join(canonicalBasePath(laneRoot), FallbackScratchSubdir)
		if filepath.Dir(dir) != wantParent {
			rel()
			t.Fatalf("dir = %q, want under %q", dir, wantParent)
		}
		rel()
		pool.Close()
		if entries, err := os.ReadDir(wantParent); err != nil && !os.IsNotExist(err) {
			t.Fatalf("ReadDir after Close: %v", err)
		} else if len(entries) != 0 {
			t.Fatalf("Close left fallback entries behind: %v", entries)
		}
	})

	t.Run("honors TILLR_TIER1_MIN_FREE_BYTES and TILLR_TIER1_MIN_FREE_PCT overrides", func(t *testing.T) {
		t.Parallel()
		tier1 := t.TempDir()
		tier2 := t.TempDir()

		pool := New(Config{
			RepoRoot: repo,
			Getenv: func(key string) string {
				switch key {
				case EphemeralDirEnv:
					return tier1
				case ScratchDirEnv:
					return tier2
				case Tier1MinFreeBytesEnv:
					return "1152921504606846976" // 1 EiB
				case Tier1MinFreePctEnv:
					return "0"
				default:
					return ""
				}
			},
		})
		t.Cleanup(pool.Close)

		resolved, spilled := pool.ResolveRoot()
		if !spilled || resolved != pool.ScratchRoot() {
			t.Fatalf("ResolveRoot = (%q, %v), want (%q, true)", resolved, spilled, pool.ScratchRoot())
		}
	})
}

func TestPoolCloseDestroysInFlightOnReleaseAndConcurrentSafety(t *testing.T) {
	t.Parallel()
	repo, rev1, _ := initTestRepo(t)
	tier1 := t.TempDir()

	pool := New(Config{
		RepoRoot: repo,
		MaxIdle:  4,
		Getenv: func(key string) string {
			switch key {
			case EphemeralDirEnv:
				return tier1
			case Tier1MinFreeBytesEnv:
				return "1"
			case Tier1MinFreePctEnv:
				return "0"
			default:
				return ""
			}
		},
	})

	const n = 3
	dirs := make([]string, n)
	rels := make([]func(), n)
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			dirs[idx], rels[idx], errs[idx] = pool.Acquire(context.Background(), rev1)
		}(i)
	}
	wg.Wait()

	seen := map[string]bool{}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent Acquire[%d]: %v", i, errs[i])
		}
		if seen[dirs[i]] {
			t.Fatalf("concurrent Acquire collided on %q", dirs[i])
		}
		seen[dirs[i]] = true
	}

	// Release two back to idle, keep one in-flight across Close().
	rels[0]()
	rels[1]()
	pool.Close()

	// Idle slots should already be pruned.
	for _, d := range dirs[:2] {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("idle slot %q still exists after Close (err=%v)", d, err)
		}
	}
	// Releasing the in-flight slot after Close() must destroy it immediately.
	rels[2]()
	if _, err := os.Stat(dirs[2]); !os.IsNotExist(err) {
		t.Fatalf("in-flight slot %q still exists after post-Close release (err=%v)", dirs[2], err)
	}
}

// A slot is a worktree the gate's tests run inside, and a test may run as a
// different user than the drain that created the slot. os.MkdirTemp makes the
// slot root 0700, which hides every file in it from other users. The slot must
// be traversable and readable like the git worktree it holds.
func TestPoolSlotRootIsReadableByOtherUsers(t *testing.T) {
	t.Parallel()
	repo, rev1, _ := initTestRepo(t)
	tier1 := t.TempDir()
	pool := New(Config{
		RepoRoot: repo,
		LaneRoot: filepath.Join(t.TempDir(), "lanes"),
		Getenv: func(key string) string {
			if key == EphemeralDirEnv {
				return tier1
			}
			return ""
		},
	})
	t.Cleanup(pool.Close)

	dir, release, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o055 != 0o055 {
		t.Fatalf("slot root %s has mode %o; other users cannot traverse it", dir, perm)
	}
}
