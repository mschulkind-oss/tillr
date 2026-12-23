package lanepool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/store"
)

func boundsHost(t *testing.T, b preserved.UntrackedBounds) (RepoHost, string) {
	t.Helper()
	root, laneRoot, storePath := initGuardRepo(t)
	h := guardHost(root, laneRoot, storePath)
	h.Bounds = b
	writeTestFile(t, filepath.Join(laneRoot, "lane-1", FenceFile), "")
	return h, filepath.Join(laneRoot, "lane-1", "worktree")
}

func treeHas(t *testing.T, wt, tree, path string) bool {
	t.Helper()
	return exec.Command("git", "-C", wt, "cat-file", "-e", tree+":"+path).Run() == nil
}

func TestUntrackedWithinBoundsStagesTrackedEditsAndEnumeratedFiles(t *testing.T) {
	t.Parallel()
	h, wt := boundsHost(t, preserved.UntrackedBounds{})
	writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")
	writeTestFile(t, filepath.Join(wt, "new/a.txt"), "a\n")
	if err := os.Symlink("base.txt", filepath.Join(wt, "link")); err != nil {
		t.Fatal(err)
	}
	snap, err := h.SnapshotWork(context.Background(), "lane-1", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if snap.OverBound != "" || snap.BoundError("lane-1", "run-1") != nil {
		t.Fatalf("within defaults: OverBound = %q", snap.OverBound)
	}
	for _, path := range []string{"base.txt", "new/a.txt", "link"} {
		if !treeHas(t, wt, snap.Tree, path) {
			t.Errorf("snapshot tree lacks %s", path)
		}
	}
}

func TestUntrackedOverBoundSavesTrackedEditsAndHashesNothing(t *testing.T) {
	cases := map[string]struct {
		bounds preserved.UntrackedBounds
		files  map[string]string
	}{
		"file count":  {preserved.UntrackedBounds{MaxFiles: 2}, map[string]string{"build/1": "one", "build/2": "two", "build/3": "three"}},
		"single file": {preserved.UntrackedBounds{MaxFileBytes: 8}, map[string]string{"build/big": "0123456789abcdef"}},
		"total bytes": {preserved.UntrackedBounds{MaxTotalBytes: 8}, map[string]string{"build/x": "01234", "build/y": "56789"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, wt := boundsHost(t, tc.bounds)
			writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")
			for path, body := range tc.files {
				writeTestFile(t, filepath.Join(wt, path), body)
			}
			snap, err := h.SnapshotWork(context.Background(), "lane-1", "run-1")
			if err != nil {
				t.Fatal(err)
			}
			bound := AsUntrackedBound(snap.BoundError("lane-1", "run-1"))
			if bound == nil || snap.OverBound == "" {
				t.Fatalf("over bound: OverBound = %q, want a hold", snap.OverBound)
			}
			if !treeHas(t, wt, snap.Tree, "base.txt") {
				t.Error("tracked edit missing from the snapshot")
			}
			for path, body := range tc.files {
				if treeHas(t, wt, snap.Tree, path) {
					t.Errorf("untracked %s was staged", path)
				}
				cmd := exec.Command("git", "-C", wt, "hash-object", "--stdin")
				cmd.Stdin = strings.NewReader(body)
				sha, err := cmd.Output()
				if err != nil {
					t.Fatal(err)
				}
				if exec.Command("git", "-C", wt, "cat-file", "-e", strings.TrimSpace(string(sha))).Run() == nil {
					t.Errorf("untracked %s was hashed into .git/objects", path)
				}
				if _, err := os.Stat(filepath.Join(wt, path)); err != nil {
					t.Errorf("untracked %s no longer on disk: %v", path, err)
				}
			}
		})
	}
}

func TestPreserveWorkOverBoundKeepsTrackedEditsAndReturnsHold(t *testing.T) {
	t.Parallel()
	h, wt := boundsHost(t, preserved.UntrackedBounds{MaxFiles: 1})
	st, err := store.Open(context.Background(), h.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES('dec-1','item-a','lane-1','run-1','dispatch','ready',1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")
	writeTestFile(t, filepath.Join(wt, "out/1"), "1")
	writeTestFile(t, filepath.Join(wt, "out/2"), "2")
	err = h.PreserveWorkFromBase(context.Background(), "lane-1", "run-1", "", "test")
	bound := AsUntrackedBound(err)
	if bound == nil || bound.Files != 2 || len(bound.TopDirs) != 1 || bound.TopDirs[0] != "out" {
		t.Fatalf("PreserveWorkFromBase = %v, want an untracked-bound hold naming out/", err)
	}
	if !treeHas(t, wt, PreservedPrefix+"run-1", "base.txt") || treeHas(t, wt, PreservedPrefix+"run-1", "out/1") {
		t.Error("preserved ref should hold the tracked edit and no untracked file")
	}
}

func TestSnapshotWorkAndUntrackedOverBoundRespectRootGitignore(t *testing.T) {
	t.Parallel()
	h, wt := boundsHost(t, preserved.UntrackedBounds{MaxFileBytes: 8})
	writeTestFile(t, filepath.Join(wt, "tools/drain.test"), "0123456789abcdef")

	over, err := h.UntrackedOverBound(context.Background(), "lane-1")
	if err != nil {
		t.Fatalf("UntrackedOverBound before .gitignore: %v", err)
	}
	if over == "" {
		t.Fatal("UntrackedOverBound before .gitignore = empty, want over-bound")
	}

	// Updating root .gitignore ignores *.test in older lane worktrees too.
	writeTestFile(t, filepath.Join(h.Root, ".gitignore"), "*.test\n")

	over, err = h.UntrackedOverBound(context.Background(), "lane-1")
	if err != nil {
		t.Fatalf("UntrackedOverBound after .gitignore: %v", err)
	}
	if over != "" {
		t.Fatalf("UntrackedOverBound after .gitignore = %q, want empty", over)
	}
	snap, err := h.SnapshotWork(context.Background(), "lane-1", "run-1")
	if err != nil {
		t.Fatalf("SnapshotWork after .gitignore: %v", err)
	}
	if snap.OverBound != "" || snap.BoundError("lane-1", "run-1") != nil {
		t.Fatalf("SnapshotWork OverBound = %q, want empty", snap.OverBound)
	}
	if treeHas(t, wt, snap.Tree, "tools/drain.test") {
		t.Error("ignored tools/drain.test should not be staged into snapshot tree")
	}
}

func TestPreserveWorkUsesNormalUntrackedModeAndPreservesNestedUntrackedFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h, wt := boundsHost(t, preserved.UntrackedBounds{})
	st, err := store.Open(ctx, h.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES('dec-1','item-a','lane-1','run-1','dispatch','ready',1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	baseGit := h.Git
	var gitCalls [][]string
	h.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
		gitCalls = append(gitCalls, append([]string(nil), args...))
		return baseGit(ctx, dir, args...)
	}

	// Only untracked files inside nested untracked directories (no tracked edits):
	// git status --porcelain --untracked-files=normal reports "?? nested/",
	// which must still trigger snapshotting and preserve the nested files.
	writeTestFile(t, filepath.Join(wt, "nested/deep/file.txt"), "deep content\n")
	writeTestFile(t, filepath.Join(wt, "nested/other.txt"), "other content\n")

	if err := h.PreserveWorkFromBase(ctx, "lane-1", "run-1", "", "test"); err != nil {
		t.Fatalf("PreserveWorkFromBase: %v", err)
	}

	sawNormalStatus := false
	for _, args := range gitCalls {
		if slices.Contains(args, "--untracked-files=all") {
			t.Fatalf("PreserveWorkFromBase invoked git with --untracked-files=all: %v", args)
		}
		if slices.Contains(args, "status") && slices.Contains(args, "--untracked-files=normal") {
			sawNormalStatus = true
		}
	}
	if !sawNormalStatus {
		t.Fatalf("PreserveWorkFromBase did not invoke git status --untracked-files=normal; calls = %v", gitCalls)
	}

	ref := PreservedPrefix + "run-1"
	for path, want := range map[string]string{
		"nested/deep/file.txt": "deep content\n",
		"nested/other.txt":     "other content\n",
	} {
		got := runGitTest(t, wt, "show", ref+":"+path)
		if got != strings.TrimSuffix(want, "\n") {
			t.Fatalf("preserved %s = %q, want %q", path, got, strings.TrimSuffix(want, "\n"))
		}
	}

	// Verify ApplyPreservedWork also uses --untracked-files=normal and refuses nested untracked dirs.
	gitCalls = nil
	_, err = h.ApplyPreservedWork(ctx, "lane-1", wt, preserved.PreservedWork{Ref: ref})
	var refErr *LaneRefusalError
	if !errors.As(err, &refErr) || refErr.Reason != drainmodel.ReasonLaneUncommittedWork {
		t.Fatalf("ApplyPreservedWork on dirty worktree = %v, want %s", err, drainmodel.ReasonLaneUncommittedWork)
	}
	sawNormalStatus = false
	for _, args := range gitCalls {
		if slices.Contains(args, "--untracked-files=all") {
			t.Fatalf("ApplyPreservedWork invoked git with --untracked-files=all: %v", args)
		}
		if slices.Contains(args, "status") && slices.Contains(args, "--untracked-files=normal") {
			sawNormalStatus = true
		}
	}
	if !sawNormalStatus {
		t.Fatalf("ApplyPreservedWork did not invoke git status --untracked-files=normal; calls = %v", gitCalls)
	}

	// Clean worktree and verify ApplyPreservedWork restores the nested untracked files.
	if err := os.RemoveAll(filepath.Join(wt, "nested")); err != nil {
		t.Fatal(err)
	}
	conflict, err := h.ApplyPreservedWork(ctx, "lane-1", wt, preserved.PreservedWork{Ref: ref})
	if err != nil || conflict != nil {
		t.Fatalf("ApplyPreservedWork on clean worktree: conflict=%+v err=%v", conflict, err)
	}
	for path, want := range map[string]string{
		"nested/deep/file.txt": "deep content\n",
		"nested/other.txt":     "other content\n",
	} {
		got, err := os.ReadFile(filepath.Join(wt, path))
		if err != nil {
			t.Fatalf("read restored %s: %v", path, err)
		}
		if string(got) != want {
			t.Fatalf("restored %s = %q, want %q", path, string(got), want)
		}
	}
}

func TestSnapshotWorkUpdatesModifiedDeletedAndStagedTrackedFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h, wt := boundsHost(t, preserved.UntrackedBounds{})
	gitRun := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", wt}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}

	// Seed a second tracked file so we can test deletion alongside modification.
	writeTestFile(t, filepath.Join(wt, "delete-me.txt"), "remove me\n")
	gitRun("add", "delete-me.txt")
	gitRun("commit", "-qm", "seed delete-me")

	// (e) Clean worktree (0 changed tracked files).
	cleanSnap, err := h.SnapshotWork(ctx, "lane-1", "run-clean")
	if err != nil {
		t.Fatalf("SnapshotWork on clean worktree: %v", err)
	}
	if cleanSnap.Tree == "" || len(cleanSnap.Files) != 0 {
		t.Fatalf("clean SnapshotWork files = %+v, want empty", cleanSnap.Files)
	}

	// (a) Modified tracked file, (b) deleted tracked file, (c) newly staged file, (d) untracked file.
	writeTestFile(t, filepath.Join(wt, "base.txt"), "modified content\n")
	if err := os.Remove(filepath.Join(wt, "delete-me.txt")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(wt, "staged-new.txt"), "staged new\n")
	gitRun("add", "staged-new.txt")
	writeTestFile(t, filepath.Join(wt, "untracked.txt"), "untracked\n")

	snap, err := h.SnapshotWork(ctx, "lane-1", "run-dirty")
	if err != nil {
		t.Fatalf("SnapshotWork on dirty worktree: %v", err)
	}
	if !treeHas(t, wt, snap.Tree, "base.txt") {
		t.Error("snapshot tree missing modified base.txt")
	}
	if treeHas(t, wt, snap.Tree, "delete-me.txt") {
		t.Error("snapshot tree still contains deleted delete-me.txt")
	}
	if !treeHas(t, wt, snap.Tree, "staged-new.txt") {
		t.Error("snapshot tree missing staged-new.txt")
	}
	if !treeHas(t, wt, snap.Tree, "untracked.txt") {
		t.Error("snapshot tree missing untracked.txt")
	}
	if got := strings.TrimSpace(gitRun("show", snap.Tree+":base.txt")); got != "modified content" {
		t.Fatalf("snapshot base.txt = %q, want %q", got, "modified content")
	}
}
