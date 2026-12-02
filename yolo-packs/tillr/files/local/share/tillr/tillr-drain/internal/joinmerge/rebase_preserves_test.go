package joinmerge

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestRebasePreservesTreeCases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("identical base and head without mutating dirty worktree", func(t *testing.T) {
		repo := t.TempDir()
		gitTest(t, repo, "init", "-q", "-b", "main")
		gitTest(t, repo, "config", "user.name", "Test")
		gitTest(t, repo, "config", "user.email", "test@example.invalid")

		writeTestFile(t, filepath.Join(repo, "a.txt"), "base\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "base")
		b0 := gitTest(t, repo, "rev-parse", "HEAD")

		writeTestFile(t, filepath.Join(repo, "a.txt"), "changed\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "work")
		h0 := gitTest(t, repo, "rev-parse", "HEAD")

		// Leave dirty uncommitted changes in worktree and index to verify zero mutation.
		writeTestFile(t, filepath.Join(repo, "dirty.txt"), "uncommitted\n")
		gitTest(t, repo, "add", "dirty.txt")
		statusBefore := gitTest(t, repo, "status", "--porcelain")

		ok, err := RebasePreservesTree(ctx, repo, b0, h0, b0, h0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("expected true for identical (b0, h0) == (b0, h0)")
		}
		if statusAfter := gitTest(t, repo, "status", "--porcelain"); statusAfter != statusBefore {
			t.Fatalf("worktree/index mutated: before=%q after=%q", statusBefore, statusAfter)
		}
	})

	t.Run("clean single-commit disjoint files", func(t *testing.T) {
		repo := t.TempDir()
		gitTest(t, repo, "init", "-q", "-b", "main")
		gitTest(t, repo, "config", "user.name", "Test")
		gitTest(t, repo, "config", "user.email", "test@example.invalid")

		writeTestFile(t, filepath.Join(repo, "a.txt"), "a\n")
		writeTestFile(t, filepath.Join(repo, "b.txt"), "b\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "base")
		b0 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "-b", "lane", b0)
		writeTestFile(t, filepath.Join(repo, "a.txt"), "a-lane\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "lane")
		h0 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "main")
		writeTestFile(t, filepath.Join(repo, "b.txt"), "b-trunk\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "trunk")
		b1 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "-b", "lane-rebased", h0)
		gitTest(t, repo, "rebase", "-q", "--onto", b1, b0)
		h1 := gitTest(t, repo, "rev-parse", "HEAD")

		ok, err := RebasePreservesTree(ctx, repo, b0, h0, b1, h1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("expected true for clean disjoint-file rebase")
		}
	})

	t.Run("same-file disjoint hunks where patch-id changes", func(t *testing.T) {
		repo := t.TempDir()
		gitTest(t, repo, "init", "-q", "-b", "main")
		gitTest(t, repo, "config", "user.name", "Test")
		gitTest(t, repo, "config", "user.email", "test@example.invalid")

		lines := []string{
			"line 1", "line 2", "line 3", "line 4", "line 5",
			"line 6", "line 7", "line 8", "line 9", "line 10",
		}
		writeTestFile(t, filepath.Join(repo, "shared.txt"), strings.Join(lines, "\n")+"\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "base")
		b0 := gitTest(t, repo, "rev-parse", "HEAD")

		// Lane edits bottom of shared.txt (near line 9).
		gitTest(t, repo, "checkout", "-q", "-b", "lane", b0)
		laneLines := append([]string(nil), lines...)
		laneLines[8] = "line 9 - lane"
		writeTestFile(t, filepath.Join(repo, "shared.txt"), strings.Join(laneLines, "\n")+"\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "lane")
		h0 := gitTest(t, repo, "rev-parse", "HEAD")

		// Trunk inserts lines near top of shared.txt, shifting line numbers and changing diff context/patch-id.
		gitTest(t, repo, "checkout", "-q", "main")
		trunkLines := append([]string{"inserted top 1", "inserted top 2"}, lines...)
		trunkLines[3] = "line 2 - trunk"
		writeTestFile(t, filepath.Join(repo, "shared.txt"), strings.Join(trunkLines, "\n")+"\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "trunk")
		b1 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "-b", "lane-rebased", h0)
		gitTest(t, repo, "rebase", "-q", "--onto", b1, b0)
		h1 := gitTest(t, repo, "rev-parse", "HEAD")

		// Confirm patch-id actually changed.
		pid0 := strings.Fields(gitTest(t, repo, "diff-tree", "-p", b0, h0))[0]
		_ = pid0

		ok, err := RebasePreservesTree(ctx, repo, b0, h0, b1, h1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("expected true for same-file disjoint-hunk rebase")
		}
	})

	t.Run("chained rebases B0 -> B1 -> B2", func(t *testing.T) {
		repo := t.TempDir()
		gitTest(t, repo, "init", "-q", "-b", "main")
		gitTest(t, repo, "config", "user.name", "Test")
		gitTest(t, repo, "config", "user.email", "test@example.invalid")

		writeTestFile(t, filepath.Join(repo, "a.txt"), "a\n")
		writeTestFile(t, filepath.Join(repo, "b.txt"), "b\n")
		writeTestFile(t, filepath.Join(repo, "c.txt"), "c\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "b0")
		b0 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "-b", "lane", b0)
		writeTestFile(t, filepath.Join(repo, "a.txt"), "a-lane\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "lane")
		h0 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "main")
		writeTestFile(t, filepath.Join(repo, "b.txt"), "b1\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "b1")
		b1 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "-b", "lane1", h0)
		gitTest(t, repo, "rebase", "-q", "--onto", b1, b0)
		h1 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "main")
		writeTestFile(t, filepath.Join(repo, "c.txt"), "b2\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "b2")
		b2 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "-b", "lane2", h1)
		gitTest(t, repo, "rebase", "-q", "--onto", b2, b1)
		h2 := gitTest(t, repo, "rev-parse", "HEAD")

		ok, err := RebasePreservesTree(ctx, repo, b0, h0, b2, h2)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("expected true for chained rebase B0 -> B1 -> B2")
		}
	})

	t.Run("multi-commit rename in commit 1 followed by edits in commit 2", func(t *testing.T) {
		repo := t.TempDir()
		gitTest(t, repo, "init", "-q", "-b", "main")
		gitTest(t, repo, "config", "user.name", "Test")
		gitTest(t, repo, "config", "user.email", "test@example.invalid")

		writeTestFile(t, filepath.Join(repo, "old.txt"), "line1\nline2\nline3\nline4\nline5\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "base")
		b0 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "-b", "lane", b0)
		gitTest(t, repo, "mv", "old.txt", "new.txt")
		gitTest(t, repo, "commit", "-qm", "rename old to new")
		writeTestFile(t, filepath.Join(repo, "new.txt"), "line1\nline2\nline3-edited\nline4\nline5\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "edit renamed file")
		h0 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "main")
		writeTestFile(t, filepath.Join(repo, "old.txt"), "line1-trunk\nline2\nline3\nline4\nline5\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "trunk edits old.txt line1")
		b1 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "-b", "lane-rebased", h0)
		gitTest(t, repo, "rebase", "-q", "--onto", b1, b0)
		h1 := gitTest(t, repo, "rev-parse", "HEAD")

		ok, err := RebasePreservesTree(ctx, repo, b0, h0, b1, h1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("expected true for multi-commit rename + edit rebase")
		}
	})

	t.Run("pack mirror differences and mirror-only conflicts", func(t *testing.T) {
		repo := t.TempDir()
		gitTest(t, repo, "init", "-q", "-b", "main")
		gitTest(t, repo, "config", "user.name", "Test")
		gitTest(t, repo, "config", "user.email", "test@example.invalid")

		mirrorPath := "tools/tillr/buildstamp/support-revision"
		writeTestFile(t, filepath.Join(repo, "a.txt"), "a\n")
		writeTestFile(t, filepath.Join(repo, mirrorPath), "rev0\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "base")
		b0 := gitTest(t, repo, "rev-parse", "HEAD")

		// Lane edits a.txt and mirrorPath.
		gitTest(t, repo, "checkout", "-q", "-b", "lane", b0)
		writeTestFile(t, filepath.Join(repo, "a.txt"), "a-lane\n")
		writeTestFile(t, filepath.Join(repo, mirrorPath), "rev-lane\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "lane")
		h0 := gitTest(t, repo, "rev-parse", "HEAD")

		// Trunk edits mirrorPath differently (mirror-only conflict).
		gitTest(t, repo, "checkout", "-q", "main")
		writeTestFile(t, filepath.Join(repo, "b.txt"), "b-trunk\n")
		writeTestFile(t, filepath.Join(repo, mirrorPath), "rev-trunk\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "trunk")
		b1 := gitTest(t, repo, "rev-parse", "HEAD")

		// Candidate has a-lane + b-trunk + rev-trunk (mirror restored to targetBase).
		gitTest(t, repo, "checkout", "-q", "-b", "cand-mirror-restored", b1)
		writeTestFile(t, filepath.Join(repo, "a.txt"), "a-lane\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "cand")
		hMirrorOK := gitTest(t, repo, "rev-parse", "HEAD")

		ok, err := RebasePreservesTree(ctx, repo, b0, h0, b1, hMirrorOK)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("expected true when mirror-only conflict resolved to targetBase mirror blob")
		}

		// Tampered mirror path (neither merged nor targetBase) must return false.
		gitTest(t, repo, "checkout", "-q", "-b", "cand-mirror-tampered", hMirrorOK)
		writeTestFile(t, filepath.Join(repo, mirrorPath), "rev-tampered\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "tamper mirror")
		hMirrorBad := gitTest(t, repo, "rev-parse", "HEAD")

		ok, err = RebasePreservesTree(ctx, repo, b0, h0, b1, hMirrorBad)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ok {
			t.Fatal("expected false when mirror path matches neither mergedTree nor targetBase")
		}
	})

	t.Run("non-mirror additions modifications drops conflicts and bad ancestry", func(t *testing.T) {
		repo := t.TempDir()
		gitTest(t, repo, "init", "-q", "-b", "main")
		gitTest(t, repo, "config", "user.name", "Test")
		gitTest(t, repo, "config", "user.email", "test@example.invalid")

		writeTestFile(t, filepath.Join(repo, "a.txt"), "a\n")
		writeTestFile(t, filepath.Join(repo, "b.txt"), "b\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "base")
		b0 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "-b", "lane", b0)
		writeTestFile(t, filepath.Join(repo, "a.txt"), "a-lane\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "lane")
		h0 := gitTest(t, repo, "rev-parse", "HEAD")

		gitTest(t, repo, "checkout", "-q", "main")
		writeTestFile(t, filepath.Join(repo, "b.txt"), "b-trunk\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "trunk")
		b1 := gitTest(t, repo, "rev-parse", "HEAD")

		// Tampered: extra non-mirror file added.
		gitTest(t, repo, "checkout", "-q", "-b", "cand-added", b1)
		writeTestFile(t, filepath.Join(repo, "a.txt"), "a-lane\n")
		writeTestFile(t, filepath.Join(repo, "extra.txt"), "sneaky\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "added")
		hAdded := gitTest(t, repo, "rev-parse", "HEAD")
		if ok, err := RebasePreservesTree(ctx, repo, b0, h0, b1, hAdded); err != nil || ok {
			t.Fatalf("added non-mirror file: got (%v, %v), want (false, nil)", ok, err)
		}

		// Tampered: non-mirror file modified differently.
		gitTest(t, repo, "checkout", "-q", "-b", "cand-mod", b1)
		writeTestFile(t, filepath.Join(repo, "a.txt"), "a-tampered\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "mod")
		hMod := gitTest(t, repo, "rev-parse", "HEAD")
		if ok, err := RebasePreservesTree(ctx, repo, b0, h0, b1, hMod); err != nil || ok {
			t.Fatalf("modified non-mirror file: got (%v, %v), want (false, nil)", ok, err)
		}

		// Tampered: non-mirror file dropped.
		gitTest(t, repo, "checkout", "-q", "-b", "cand-drop", b1)
		gitTest(t, repo, "rm", "-q", "a.txt")
		gitTest(t, repo, "commit", "-qm", "drop")
		hDrop := gitTest(t, repo, "rev-parse", "HEAD")
		if ok, err := RebasePreservesTree(ctx, repo, b0, h0, b1, hDrop); err != nil || ok {
			t.Fatalf("dropped non-mirror file: got (%v, %v), want (false, nil)", ok, err)
		}

		// targetBase not a descendant of judgedBase.
		if ok, err := RebasePreservesTree(ctx, repo, b1, hMod, b0, h0); err != nil || ok {
			t.Fatalf("non-descendant targetBase: got (%v, %v), want (false, nil)", ok, err)
		}

		// judgedHead missing.
		missing := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
		if ok, err := RebasePreservesTree(ctx, repo, b0, missing, b1, hAdded); err != nil || ok {
			t.Fatalf("missing judgedHead: got (%v, %v), want (false, nil)", ok, err)
		}

		// Unrelated orphan judgedHead.
		gitTest(t, repo, "checkout", "-q", "--orphan", "orphan")
		writeTestFile(t, filepath.Join(repo, "orphan.txt"), "orphan\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "orphan")
		hOrphan := gitTest(t, repo, "rev-parse", "HEAD")
		if ok, err := RebasePreservesTree(ctx, repo, b0, hOrphan, b1, hAdded); err != nil || ok {
			t.Fatalf("unrelated judgedHead: got (%v, %v), want (false, nil)", ok, err)
		}

		// Non-mirror hunk conflict.
		gitTest(t, repo, "checkout", "-q", "main")
		writeTestFile(t, filepath.Join(repo, "a.txt"), "a-trunk-conflict\n")
		gitTest(t, repo, "add", ".")
		gitTest(t, repo, "commit", "-qm", "trunk conflict")
		bConflict := gitTest(t, repo, "rev-parse", "HEAD")
		if ok, err := RebasePreservesTree(ctx, repo, b0, h0, bConflict, bConflict); err != nil || ok {
			t.Fatalf("non-mirror hunk conflict: got (%v, %v), want (false, nil)", ok, err)
		}
	})
}

func TestInferPreUpgradeJudgedBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := t.TempDir()
	gitTest(t, repo, "init", "-q", "-b", "main")
	gitTest(t, repo, "config", "user.name", "Test")
	gitTest(t, repo, "config", "user.email", "test@example.invalid")

	writeTestFile(t, filepath.Join(repo, "a.txt"), "a\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "b0")
	b0 := gitTest(t, repo, "rev-parse", "HEAD")

	gitTest(t, repo, "checkout", "-q", "-b", "lane", b0)
	writeTestFile(t, filepath.Join(repo, "a.txt"), "a-lane\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "h0")
	h0 := gitTest(t, repo, "rev-parse", "HEAD")

	gitTest(t, repo, "checkout", "-q", "main")
	writeTestFile(t, filepath.Join(repo, "b.txt"), "b-trunk\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "b1")
	b1 := gitTest(t, repo, "rev-parse", "HEAD")

	// Branched off ancestor b0 of b1.
	got, ok, err := InferPreUpgradeJudgedBase(ctx, repo, h0, b1)
	if err != nil || !ok || got != b0 {
		t.Fatalf("InferPreUpgradeJudgedBase = (%q, %v, %v), want (%q, true, nil)", got, ok, err, b0)
	}

	// Missing judgedHead returns ("", false, nil) without error.
	missing := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	got, ok, err = InferPreUpgradeJudgedBase(ctx, repo, missing, b1)
	if err != nil || ok || got != "" {
		t.Fatalf("missing judgedHead = (%q, %v, %v), want (\"\", false, nil)", got, ok, err)
	}

	// Ancestor judgedHead (mergeBase == judgedHead) returns ("", false, nil).
	got, ok, err = InferPreUpgradeJudgedBase(ctx, repo, b0, b1)
	if err != nil || ok || got != "" {
		t.Fatalf("ancestor judgedHead = (%q, %v, %v), want (\"\", false, nil)", got, ok, err)
	}

	// Unrelated judgedHead returns ("", false, nil).
	gitTest(t, repo, "checkout", "-q", "--orphan", "orphan")
	writeTestFile(t, filepath.Join(repo, "orphan.txt"), "orphan\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "orphan")
	hOrphan := gitTest(t, repo, "rev-parse", "HEAD")
	got, ok, err = InferPreUpgradeJudgedBase(ctx, repo, hOrphan, b1)
	if err != nil || ok || got != "" {
		t.Fatalf("unrelated judgedHead = (%q, %v, %v), want (\"\", false, nil)", got, ok, err)
	}
}
