package boundary

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

func runGitForFastTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v: %s", args, dir, err, out)
	}
	return string(out)
}

func TestRevParseAndForEachRefFastAgreeWithGit(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	runGitForFastTest(t, filepath.Dir(root), "init", "-q", "-b", "main", root)
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForFastTest(t, root, "add", ".")
	runGitForFastTest(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "one")
	headSHA := strings.TrimSpace(runGitForFastTest(t, root, "rev-parse", "HEAD"))

	linked := filepath.Join(filepath.Dir(root), "linked")
	runGitForFastTest(t, root, "worktree", "add", "-q", "-b", "side", linked)
	if err := os.WriteFile(filepath.Join(linked, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForFastTest(t, linked, "add", ".")
	runGitForFastTest(t, linked, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "two")

	for _, dir := range []string{root, linked} {
		for _, args := range [][]string{
			{"rev-parse", "HEAD"},
			{"rev-parse", "main"},
			{"rev-parse", "refs/heads/side"},
			{"rev-parse", "--verify", "--quiet", "main^{commit}"},
			{"rev-parse", "--verify", "-q", "refs/heads/side^{commit}"},
			{"rev-parse", headSHA + "^{tree}"},
			{"rev-parse", "--git-dir"},
			{"rev-parse", "--show-prefix"},
			{"rev-parse", "--show-toplevel"},
			{"rev-parse", "--path-format=absolute", "--git-dir"},
			{"rev-parse", "--path-format=absolute", "--git-common-dir"},
			{"for-each-ref", "--format=%(objectname)", "refs/heads/main"},
			{"for-each-ref", "--format=%(objectname)", "refs/tillr/green"},
			{"for-each-ref", "--count=1", "--format=%(refname)", "refs/tillr/runs", "refs/tillr/landed"},
		} {
			want := runGitForFastTest(t, dir, args...)
			got, err, handled := heavy.RevParseFast(dir, args...)
			if !handled || err != nil || got != want {
				t.Errorf("%s %v: fast=(%q, %v, %v), want=%q", dir, args, got, err, handled, want)
			}
		}
		// Missing ref with --verify --quiet should return handled=true, err!=nil.
		if _, err, handled := heavy.RevParseFast(dir, "rev-parse", "--verify", "--quiet", "refs/tillr/green^{commit}"); !handled || err == nil {
			t.Errorf("%s missing ref: handled=%v err=%v, want handled=true err!=nil", dir, handled, err)
		}
		// cat-file -e <sha>^{commit}
		if _, err, handled := heavy.RevParseFast(dir, "cat-file", "-e", headSHA+"^{commit}"); !handled || err != nil {
			t.Errorf("%s cat-file -e: handled=%v err=%v", dir, handled, err)
		}
	}

	// listWorktreesFast and listRefsFast agree with git.
	gotWT, ok := listWorktreesFast(root)
	if !ok {
		t.Fatal("listWorktreesFast returned false")
	}
	// Reset worktrees fast path check by comparing against BoundaryGit.
	out, err := BoundaryGit(context.Background(), root, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotWT) != 2 || !strings.Contains(out, gotWT[0].Path) || !strings.Contains(out, gotWT[1].Path) {
		t.Fatalf("listWorktreesFast = %+v, porcelain = %q", gotWT, out)
	}
	gotRefs, ok := listRefsFast(root)
	if !ok {
		t.Fatal("listRefsFast returned false")
	}
	if !reflect.DeepEqual(gotRefs["refs/heads/main"], headSHA) {
		t.Fatalf("listRefsFast[refs/heads/main] = %q, want %q", gotRefs["refs/heads/main"], headSHA)
	}
}
