package drain

import (
	"path/filepath"
	"strings"
	"testing"
)

// The in-process answers for HEAD, a loose branch ref and the common directory must equal
// what git prints, for a plain repository and for a linked worktree of it.
func TestGitLayoutFastAgreesWithGit(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	runGit(t, filepath.Dir(root), "init", "-q", "-b", TrunkRef, root)
	writeForkFile(t, filepath.Join(root, "a.txt"), "a\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "one")
	linked := filepath.Join(filepath.Dir(root), "linked")
	runGit(t, root, "worktree", "add", "-q", "-b", "side", linked)
	writeForkFile(t, filepath.Join(linked, "b.txt"), "b\n")
	runGit(t, linked, "add", ".")
	runGit(t, linked, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "two")

	for _, dir := range []string{root, linked} {
		for _, rev := range []string{"HEAD", TrunkRef, "refs/heads/side"} {
			want := strings.TrimSpace(runGit(t, dir, "rev-parse", rev))
			got, ok := revParseLooseFast(dir, rev)
			if !ok || got != want {
				t.Errorf("%s rev-parse %s: fast %q ok=%v, git %q", dir, rev, got, ok, want)
			}
		}
		want := strings.TrimSpace(runGit(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir"))
		_, got, ok := gitLayoutFast(dir)
		if !ok || got != want {
			t.Errorf("%s common dir: fast %q ok=%v, git %q", dir, got, ok, want)
		}
	}
	if _, ok := revParseLooseFast(root, "HEAD~1"); ok {
		t.Error("an expression the fast path cannot answer was answered")
	}
	if _, _, ok := gitLayoutFast(filepath.Join(root, "missing")); ok {
		t.Error("a directory with no checkout was answered")
	}
}
