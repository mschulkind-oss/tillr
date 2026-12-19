package drain

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
)

// TestReplayWorktreeEphemeralPlacement proves that replay worktrees default to a
// per-repo directory under os.TempDir() and honor TILLR_EPHEMERAL_DIR, rather
// than creating directories under <laneRoot>/.replay/.
func TestReplayWorktreeEphemeralPlacement(t *testing.T) {
	t.Run("default os.TempDir", func(t *testing.T) {
		tmpBase := t.TempDir()
		t.Setenv("TMPDIR", tmpBase)
		t.Setenv(EphemeralDirEnv, "")
		t.Setenv(detachedpool.Tier1MinFreeBytesEnv, "1")
		t.Setenv(detachedpool.Tier1MinFreePctEnv, "1")

		root, tip := committedRoot(t)
		laneRoot := filepath.Join(t.TempDir(), "lanes")
		steps := &ProcessSteps{Root: root, LaneRoot: laneRoot}
		t.Cleanup(steps.CloseReplayPool)

		dir, cleanup, err := steps.replayWorktree(context.Background(), tip)
		if err != nil {
			t.Fatalf("replayWorktree: %v", err)
		}
		defer cleanup()

		wantParent := EphemeralReplayRoot(root, "")
		if filepath.Dir(dir) != wantParent {
			t.Fatalf("worktree dir = %q, want parent %q", dir, wantParent)
		}
		if !strings.HasPrefix(dir, filepath.Join(canonicalTempDir(t, tmpBase), "tillr-ephemeral")+string(filepath.Separator)) {
			t.Fatalf("worktree dir %q is not under os.TempDir()/tillr-ephemeral (%q)", dir, tmpBase)
		}
		if _, err := os.Stat(filepath.Join(laneRoot, ".replay")); !os.IsNotExist(err) {
			t.Fatalf("laneRoot/.replay should not be created, stat err=%v", err)
		}
	})

	t.Run("TILLR_EPHEMERAL_DIR override", func(t *testing.T) {
		customBase := t.TempDir()
		root, tip := committedRoot(t)
		laneRoot := filepath.Join(t.TempDir(), "lanes")
		steps := &ProcessSteps{
			Root:     root,
			LaneRoot: laneRoot,
			ChildEnv: []string{
				EphemeralDirEnv + "=" + customBase,
				detachedpool.Tier1MinFreeBytesEnv + "=1",
				detachedpool.Tier1MinFreePctEnv + "=1",
			},
		}
		t.Cleanup(steps.CloseReplayPool)

		dir, cleanup, err := steps.replayWorktree(context.Background(), tip)
		if err != nil {
			t.Fatalf("replayWorktree: %v", err)
		}
		defer cleanup()

		wantParent := EphemeralReplayRoot(root, customBase)
		if filepath.Dir(dir) != wantParent {
			t.Fatalf("worktree dir = %q, want parent %q", dir, wantParent)
		}
		if !strings.HasPrefix(dir, canonicalTempDir(t, customBase)+string(filepath.Separator)) {
			t.Fatalf("worktree dir %q is not under TILLR_EPHEMERAL_DIR (%q)", dir, customBase)
		}
		if _, err := os.Stat(filepath.Join(laneRoot, ".replay")); !os.IsNotExist(err) {
			t.Fatalf("laneRoot/.replay should not be created, stat err=%v", err)
		}
	})
}

func canonicalTempDir(t *testing.T, p string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

// TestReplayWorktreeSequentialReuseCleansAndSwitchesRev proves that sequential
// replays reuse the same warm worktree directory (same path and inode), reset
// HEAD to the new revision, clean dirty tracked files and untracked files via
// git clean -ffdx, and fall back to a fresh git worktree add if corrupted.
func TestReplayWorktreeSequentialReuseCleansAndSwitchesRev(t *testing.T) {
	t.Parallel()
	root, rev1 := heavyRepo(t)
	if err := os.WriteFile(filepath.Join(root, "value"), []byte("rev2"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "value")
	runGit(t, root, "commit", "-m", "second revision")
	rev2 := strings.TrimSpace(runGitOut(t, root, "rev-parse", "HEAD"))

	ephemeralDir := t.TempDir()
	steps := &ProcessSteps{
		Root:     root,
		LaneRoot: filepath.Join(t.TempDir(), "lanes"),
		ChildEnv: []string{
			EphemeralDirEnv + "=" + ephemeralDir,
			detachedpool.Tier1MinFreeBytesEnv + "=1",
			detachedpool.Tier1MinFreePctEnv + "=1",
		},
	}
	t.Cleanup(steps.CloseReplayPool)

	// 1. First acquire at rev1.
	dir1, cleanup1, err := steps.replayWorktree(context.Background(), rev1)
	if err != nil {
		t.Fatalf("first replayWorktree(rev1): %v", err)
	}
	stat1, err := os.Stat(dir1)
	if err != nil {
		t.Fatalf("stat dir1: %v", err)
	}
	inode1 := stat1.Sys().(*syscall.Stat_t).Ino
	if got, err := os.ReadFile(filepath.Join(dir1, "value")); err != nil || string(got) != "good" {
		t.Fatalf("rev1 value = %q, err=%v, want \"good\"", got, err)
	}
	// Dirty both tracked and untracked files before releasing.
	if err := os.WriteFile(filepath.Join(dir1, "value"), []byte("dirty-tracked"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir1, "dirty-untracked.tmp"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir1, "nested-untracked"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir1, "nested-untracked", "extra.txt"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanup1()

	// 2. Second acquire at rev2 must reuse the exact same worktree directory & inode.
	dir2, cleanup2, err := steps.replayWorktree(context.Background(), rev2)
	if err != nil {
		t.Fatalf("second replayWorktree(rev2): %v", err)
	}
	if dir2 != dir1 {
		cleanup2()
		t.Fatalf("expected warm worktree reuse: first=%q, second=%q", dir1, dir2)
	}
	stat2, err := os.Stat(dir2)
	if err != nil {
		cleanup2()
		t.Fatalf("stat dir2: %v", err)
	}
	inode2 := stat2.Sys().(*syscall.Stat_t).Ino
	if inode2 != inode1 {
		cleanup2()
		t.Fatalf("worktree directory was recreated: inode %d -> %d", inode1, inode2)
	}
	if got, err := os.ReadFile(filepath.Join(dir2, "value")); err != nil || string(got) != "rev2" {
		cleanup2()
		t.Fatalf("rev2 value = %q, err=%v, want \"rev2\"", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "dirty-untracked.tmp")); !os.IsNotExist(err) {
		cleanup2()
		t.Fatalf("dirty-untracked.tmp survived warm reuse (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "nested-untracked")); !os.IsNotExist(err) {
		cleanup2()
		t.Fatalf("nested-untracked survived warm reuse (err=%v)", err)
	}
	if head := strings.TrimSpace(runGitOut(t, dir2, "rev-parse", "HEAD")); head != rev2 {
		cleanup2()
		t.Fatalf("HEAD = %s, want %s", head, rev2)
	}
	if status := strings.TrimSpace(runGitOut(t, dir2, "status", "--porcelain", "--untracked-files=all")); status != "" {
		cleanup2()
		t.Fatalf("reused worktree not clean:\n%s", status)
	}
	cleanup2()

	// 3. Corrupt the warm worktree by removing its .git file; next acquire must
	// discard it and fall back cleanly to a fresh git worktree add.
	if err := os.Remove(filepath.Join(dir2, ".git")); err != nil {
		t.Fatalf("corrupt .git: %v", err)
	}
	dir3, cleanup3, err := steps.replayWorktree(context.Background(), rev1)
	if err != nil {
		t.Fatalf("third replayWorktree(rev1) after corruption: %v", err)
	}
	if dir3 == dir2 {
		cleanup3()
		t.Fatalf("expected fresh worktree after corruption, got same dir %q", dir3)
	}
	if got, err := os.ReadFile(filepath.Join(dir3, "value")); err != nil || string(got) != "good" {
		cleanup3()
		t.Fatalf("fallback rev1 value = %q, err=%v, want \"good\"", got, err)
	}
	cleanup3()

	// 4. CloseReplayPool prunes all warm worktrees cleanly.
	steps.CloseReplayPool()
	if entries, err := os.ReadDir(steps.ReplayWorktreeRoot()); err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir after CloseReplayPool: %v", err)
	} else if len(entries) != 0 {
		t.Fatalf("CloseReplayPool left entries: %v", entries)
	}
}

// TestReplayWorktreeConcurrentPoolAllocation proves that concurrent replays
// safely allocate distinct pooled worktrees without colliding, return them to
// the pool for subsequent reuse, and prune them on CloseReplayPool.
func TestReplayWorktreeConcurrentPoolAllocation(t *testing.T) {
	t.Parallel()
	root, tip := heavyRepo(t)
	ephemeralDir := t.TempDir()

	const concurrency = 3
	entered := make(chan string, concurrency)
	release := make(chan struct{})
	var closeOnce sync.Once
	releaseAll := func() { closeOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseAll)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- r.URL.Query().Get("cwd")
		select {
		case <-release:
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)

	program := executable(t, `exec python3 - <<'PY'
import os, pathlib, sys, urllib.parse, urllib.request
cwd = os.getcwd()
if pathlib.Path("value").read_text() != "good":
    sys.exit(1)
qs = urllib.parse.urlencode({"cwd": cwd})
with urllib.request.urlopen("`+server.URL+`/enter?" + qs) as resp:
    if resp.status != 200:
        sys.exit(1)
PY`)

	steps := &ProcessSteps{
		Root:          root,
		LaneRoot:      filepath.Join(t.TempDir(), "lanes"),
		ReplayProgram: program,
		ChildEnv: []string{
			EphemeralDirEnv + "=" + ephemeralDir,
			detachedpool.Tier1MinFreeBytesEnv + "=1",
			detachedpool.Tier1MinFreePctEnv + "=1",
		},
	}
	t.Cleanup(steps.CloseReplayPool)

	type result struct {
		out ReplayOutcome
		err error
	}
	done := make(chan result, concurrency)
	for i := 0; i < concurrency; i++ {
		// Distinct check sets keep replayFlights from coalescing the replays into one run.
		checks := []string{fmt.Sprintf("unit-%d", i)}
		go func() {
			out, err := steps.Replay(context.Background(), Candidate{}, tip, checks)
			done <- result{out: out, err: err}
		}()
	}

	seen := map[string]bool{}
	wantParent := steps.ReplayWorktreeRoot()
	for len(seen) < concurrency {
		select {
		case cwd := <-entered:
			if filepath.Dir(cwd) != wantParent {
				releaseAll()
				t.Fatalf("concurrent replay ran in %q, want parent %q", cwd, wantParent)
			}
			if seen[cwd] {
				releaseAll()
				t.Fatalf("concurrent replays collided on worktree %q", cwd)
			}
			seen[cwd] = true
		case res := <-done:
			releaseAll()
			t.Fatalf("replay exited before barrier: out=%+v err=%v", res.out, res.err)
		}
	}

	releaseAll()
	for i := 0; i < concurrency; i++ {
		res := <-done
		if res.err != nil || !res.out.Known || len(res.out.Red) != 0 {
			t.Fatalf("concurrent replay failed: out=%+v err=%v", res.out, res.err)
		}
	}

	// Next sequential replay must reuse one of the pooled worktrees.
	reusedDir, cleanup, err := steps.replayWorktree(context.Background(), tip)
	if err != nil {
		t.Fatalf("post-concurrency replayWorktree: %v", err)
	}
	if !seen[reusedDir] {
		cleanup()
		t.Fatalf("sequential replay got %q, want reuse of one of %v", reusedDir, seen)
	}
	cleanup()

	// Shutdown removes all pooled worktrees.
	steps.CloseReplayPool()
	entries, err := os.ReadDir(wantParent)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir after CloseReplayPool: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("CloseReplayPool left worktrees: %v", entries)
	}
}
