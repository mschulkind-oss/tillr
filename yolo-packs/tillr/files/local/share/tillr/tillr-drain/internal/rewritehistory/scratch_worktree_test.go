package rewritehistory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSkipCommitMap(t *testing.T, c0, c1, c2, c1New string) string {
	t.Helper()
	mapPath := filepath.Join(t.TempDir(), "commit-map")
	mapBody := c0 + " " + strings.Repeat("0", 40) + "\n" +
		c1 + " " + c1New + "\n" +
		c2 + " " + c1New + "\n"
	if err := os.WriteFile(mapPath, []byte(mapBody), 0644); err != nil {
		t.Fatal(err)
	}
	return mapPath
}

// A locked scratch sub-worktree whose directory was already removed must not abort
// rewrite-history (exit 128 "cannot change to ...: No such file or directory").
func TestRewriteHistorySkipsLockedMissingScratchWorktree(t *testing.T) {
	root, storePath, c0, c1, c2, _, c1New := setupRewriteTestRepo(t)
	ctx := context.Background()

	scratchWT := filepath.Join(root, ".tillr", "items", "item-old", "scratch", "run-old", "worktrees", "wt")
	if err := os.MkdirAll(filepath.Dir(scratchWT), 0755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-q", "--detach", scratchWT, c1)
	runGitTest(t, root, "worktree", "lock", "--reason", "scratch", scratchWT)
	if err := os.RemoveAll(scratchWT); err != nil {
		t.Fatal(err)
	}

	if _, err := RewriteHistory(ctx, Request{
		Root: root, Store: storePath, CommitMapPath: writeSkipCommitMap(t, c0, c1, c2, c1New), Now: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RewriteHistory aborted on a locked missing scratch worktree: %v", err)
	}
}

// A prunable worktree under the configured lane root whose .git file is gone must be
// skipped with a warning, not reset. The lane root is explicit so the only guard that
// can skip this worktree is the prunable check.
func TestRewriteHistorySkipsPrunableWorktreeWithoutGitFile(t *testing.T) {
	root, storePath, c0, c1, c2, _, c1New := setupRewriteTestRepo(t)
	ctx := context.Background()

	laneRoot := t.TempDir()
	wt := filepath.Join(laneRoot, "item-prunable", "worktree")
	if err := os.MkdirAll(filepath.Dir(wt), 0755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-q", "--detach", wt, c1)
	if err := os.Remove(filepath.Join(wt, ".git")); err != nil {
		t.Fatal(err)
	}
	if !worktreeReportedPrunable(t, root, wt) {
		t.Fatalf("expected git to mark %s prunable", wt)
	}

	if _, err := RewriteHistory(ctx, Request{
		Root: root, Store: storePath, LaneRoot: laneRoot,
		CommitMapPath: writeSkipCommitMap(t, c0, c1, c2, c1New), Now: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RewriteHistory aborted on a prunable worktree: %v", err)
	}
}

// worktreeReportedPrunable reports whether git's porcelain block for exactly wt
// carries the prunable marker.
func worktreeReportedPrunable(t *testing.T, root, wt string) bool {
	t.Helper()
	list := runGitTest(t, root, "worktree", "list", "--porcelain")
	for _, block := range strings.Split(list, "\n\n") {
		lines := strings.Split(block, "\n")
		if len(lines) == 0 || strings.TrimPrefix(lines[0], "worktree ") != wt {
			continue
		}
		for _, line := range lines {
			if strings.HasPrefix(line, "prunable") {
				return true
			}
		}
	}
	return false
}
