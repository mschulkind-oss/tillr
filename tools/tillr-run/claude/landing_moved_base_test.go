package claude

import (
	"os/exec"
	"strings"
	"testing"
)

func movedBaseGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A base that moved ahead of the branch's merge-base is not offered against: the branch
// must contain it first.
func TestMovedBeyondBranch(t *testing.T) {
	dir := t.TempDir()
	movedBaseGit(t, dir, "init", "-q", "-b", "main")
	movedBaseGit(t, dir, "commit", "-q", "--allow-empty", "-m", "root")
	root := movedBaseGit(t, dir, "rev-parse", "HEAD")
	movedBaseGit(t, dir, "checkout", "-q", "-b", "worker")
	movedBaseGit(t, dir, "commit", "-q", "--allow-empty", "-m", "worker")
	head := movedBaseGit(t, dir, "rev-parse", "HEAD")
	movedBaseGit(t, dir, "checkout", "-q", "main")
	movedBaseGit(t, dir, "commit", "-q", "--allow-empty", "-m", "trunk moved")
	trunk := movedBaseGit(t, dir, "rev-parse", "HEAD")

	if movedBeyondBranch(dir, root, head) {
		t.Fatal("a base the branch descends from was refused")
	}
	if !movedBeyondBranch(dir, trunk, head) {
		t.Fatal("a base ahead of the branch's merge-base was accepted")
	}
	if movedBeyondBranch(dir, "not-a-commit", head) {
		t.Fatal("an unresolvable base was judged")
	}
	movedBaseGit(t, dir, "checkout", "-q", "worker")
	movedBaseGit(t, dir, "merge", "-q", "--no-edit", "main")
	merged := movedBaseGit(t, dir, "rev-parse", "HEAD")
	if movedBeyondBranch(dir, trunk, merged) {
		t.Fatal("a branch that merged the base was refused")
	}
}
