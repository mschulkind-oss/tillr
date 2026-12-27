package heavy

import (
	"container/list"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommitParentCacheAvoidsRepeatedLooseObjectDecodes(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Cache Test", "GIT_AUTHOR_EMAIL=cache@example.invalid",
			"GIT_COMMITTER_NAME=Cache Test", "GIT_COMMITTER_EMAIL=cache@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	var commits []string
	for i := 0; i < 6; i++ {
		if err := os.WriteFile(filepath.Join(dir, "history"), []byte{byte('a' + i)}, 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "history")
		git("commit", "-m", "commit")
		commits = append(commits, git("rev-parse", "HEAD"))
	}
	_, commonDir, ok := GitLayoutFast(dir)
	if !ok {
		t.Fatal("GitLayoutFast did not recognize test repository")
	}

	// Exercise the same decoder used by ancestry walks: a repeated request for each
	// commit in overlapping walks must call the loose-object decoder only once.
	cache := commitParentCache{entries: make(map[commitParentKey]*list.Element)}
	decodeCalls := make(map[string]int)
	for _, sha := range commits {
		for range 3 {
			_, ok := cache.get(commonDir, sha, func() ([]string, bool) {
				decodeCalls[sha]++
				return readLooseCommitParents(commonDir, sha)
			})
			if !ok {
				t.Fatalf("could not decode parents for %s", sha)
			}
		}
	}
	for _, sha := range commits {
		if decodeCalls[sha] != 1 {
			t.Errorf("decoded %s %d times, want once", sha, decodeCalls[sha])
		}
	}

	// Repeated production ancestry walks over overlapping history use the shared cache.
	for _, pair := range [][2]int{{0, 5}, {1, 5}, {2, 4}, {4, 5}} {
		ancestor, certain := isAncestorFast(dir, commits[pair[0]], commits[pair[1]])
		if !certain || !ancestor {
			t.Fatalf("isAncestorFast(%d, %d) = (%v, %v), want (true, true)", pair[0], pair[1], ancestor, certain)
		}
	}
	ancestor, certain := isAncestorFast(dir, commits[5], commits[0])
	if !certain || ancestor {
		t.Fatalf("reverse ancestry = (%v, %v), want (false, true)", ancestor, certain)
	}
}

func TestCommitParentCacheDoesNotCacheFailuresOrMissingObjects(t *testing.T) {
	dir := t.TempDir()
	git := exec.Command("git", "-C", dir, "init", "-b", "main")
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	cmd := exec.Command("git", "-C", dir, "commit", "--allow-empty", "-m", "root")
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Cache Test", "GIT_AUTHOR_EMAIL=cache@example.invalid", "GIT_COMMITTER_NAME=Cache Test", "GIT_COMMITTER_EMAIL=cache@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	shaCmd := exec.Command("git", "-C", dir, "rev-parse", "HEAD")
	shaBytes, err := shaCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.TrimSpace(string(shaBytes))
	_, commonDir, ok := GitLayoutFast(dir)
	if !ok {
		t.Fatal("GitLayoutFast did not recognize test repository")
	}
	cache := commitParentCache{entries: make(map[commitParentKey]*list.Element)}
	calls := 0
	load := func() ([]string, bool) { calls++; return nil, false }
	if _, ok := cache.get(commonDir, strings.Repeat("f", 40), load); ok {
		t.Fatal("missing-object loader unexpectedly succeeded")
	}
	if _, ok := cache.get(commonDir, strings.Repeat("f", 40), load); ok || calls != 2 {
		t.Fatalf("missing object was cached: ok=%v load calls=%d", ok, calls)
	}
	if _, ok := cache.get(commonDir, sha, func() ([]string, bool) { return readLooseCommitParents(commonDir, sha) }); !ok {
		t.Fatal("valid commit did not cache")
	}
	object := filepath.Join(commonDir, "objects", sha[:2], sha[2:])
	if err := os.Remove(object); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.get(commonDir, sha, func() ([]string, bool) { return readLooseCommitParents(commonDir, sha) }); ok {
		t.Fatal("deleted loose object was served from cache")
	}
}
