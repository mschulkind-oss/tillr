package main_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestGitLeanCharterRepositoryLandsACleanCandidate: a repository whose .tillr.toml names the
// git-lean charter lands a clean candidate by squash, the same as a repository without one.
func TestGitLeanCharterRepositoryLandsACleanCandidate(t *testing.T) {
	t.Parallel()
	f := newGitLeanFixture(t, "candidate.txt", "candidate\n")
	db := filepath.Join(scratch(t, "store"), "state.db")
	code, out := run(t, "pass", "--store", db, "--repo", f.dir, "--item", "item_042", "--run", "run-git-lean-clean",
		"--base", f.baseSHA, "--head", f.headSHA, "--verdict", f.verdictFile(t, "pass"), "--now", "2026-12-15T00:00:00Z")
	if code != 0 {
		t.Fatalf("pass exited %d: %s", code, out)
	}
	got := decodeLanding(t, out)
	if got.Payload.Result != "landed" {
		t.Fatalf("landing is %s/%s, want landed", got.Payload.Result, got.Payload.Reason)
	}
	if trunk := git(t, f.dir, "rev-parse", "refs/heads/main"); trunk != got.Payload.TrunkAfter {
		t.Fatalf("the trunk is at %s, the landing says %s", trunk, got.Payload.TrunkAfter)
	}
}

// TestGitLeanCharterRepositoryRefusesAConflictingCandidate: a candidate that changes the same
// line the trunk moved lands nothing, under the git-lean charter as under any other.
func TestGitLeanCharterRepositoryRefusesAConflictingCandidate(t *testing.T) {
	t.Parallel()
	f := newGitLeanFixture(t, "base.txt", "candidate\n")
	write(t, filepath.Join(f.dir, "base.txt"), "trunk\n")
	git(t, f.dir, "commit", "-am", "trunk")
	trunkBefore := git(t, f.dir, "rev-parse", "refs/heads/main")
	db := filepath.Join(scratch(t, "store"), "state.db")
	code, out := run(t, "pass", "--store", db, "--repo", f.dir, "--item", "item_042", "--run", "run-git-lean-conflict",
		"--base", f.baseSHA, "--head", f.headSHA, "--verdict", f.verdictFile(t, "pass"), "--now", "2026-12-15T00:00:00Z")
	if code != 1 {
		t.Fatalf("pass exited %d, want 1: %s", code, out)
	}
	got := decodeLanding(t, out)
	if got.Payload.Result != "squash-conflict" {
		t.Fatalf("landing is %s/%s, want squash-conflict", got.Payload.Result, got.Payload.Reason)
	}
	if !strings.Contains(strings.Join(got.Payload.ConflictPaths, ","), "base.txt") {
		t.Fatalf("the conflict paths are %v, want base.txt", got.Payload.ConflictPaths)
	}
	if trunk := git(t, f.dir, "rev-parse", "refs/heads/main"); trunk != trunkBefore {
		t.Fatalf("a conflicted landing moved the trunk from %s to %s", trunkBefore, trunk)
	}
}

// newGitLeanFixture is a repository on main whose .tillr.toml names the git-lean charter,
// with a candidate branch that changes one file from the base commit.
func newGitLeanFixture(t *testing.T, path, body string) fixture {
	t.Helper()
	dir := scratch(t, "repo-git-lean")
	git(t, dir, "init", "-b", "main")
	write(t, filepath.Join(dir, "base.txt"), "base\n")
	write(t, filepath.Join(dir, ".tillr.toml"), "[charter]\nname = \"git-lean\"\n")
	git(t, dir, "add", "base.txt", ".tillr.toml")
	git(t, dir, "commit", "-m", "base")
	baseSHA := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "-b", "candidate", baseSHA)
	write(t, filepath.Join(dir, path), body)
	git(t, dir, "add", path)
	git(t, dir, "commit", "-m", "candidate")
	headSHA := git(t, dir, "rev-parse", "HEAD")
	treeSHA := git(t, dir, "rev-parse", "HEAD^{tree}")
	git(t, dir, "checkout", "main")
	return fixture{dir: dir, ref: "main", baseSHA: baseSHA, headSHA: headSHA, treeSHA: treeSHA}
}
