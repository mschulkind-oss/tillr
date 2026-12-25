package gatespans

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitCommit makes a one-commit repository in dir and returns its head commit sha.
func gitCommit(t *testing.T, dir string) string {
	t.Helper()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
			"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Head\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-qm", "head")
	return run("rev-parse", "HEAD")
}

// TestCandidateTreeSHARootFallback resolves a candidate's tree in its worktree and falls back
// to the drain's root when the worktree is empty or cannot resolve the commit.
func TestCandidateTreeSHARootFallback(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	head := gitCommit(t, root)
	wantTree := CandidateTreeSHA(root, head)
	if wantTree == "" {
		t.Fatalf("CandidateTreeSHA(root, %s) = \"\", want a tree", head)
	}
	notRepo := t.TempDir()
	if got := CandidateTreeSHA(notRepo, head); got != "" {
		t.Fatalf("CandidateTreeSHA(non-repo worktree) = %q, want \"\"", got)
	}
	if got := ResolveCandidateTreeSHA("", root, head); got != wantTree {
		t.Fatalf("ResolveCandidateTreeSHA(empty worktree, root) = %q, want root tree %q", got, wantTree)
	}
	if got := ResolveCandidateTreeSHA(notRepo, root, head); got != wantTree {
		t.Fatalf("ResolveCandidateTreeSHA(unresolvable worktree, root) = %q, want root tree %q", got, wantTree)
	}
	if got := ResolveCandidateTreeSHA(notRepo, "", head); got != "" {
		t.Fatalf("ResolveCandidateTreeSHA(no tree anywhere) = %q, want \"\"", got)
	}
}
