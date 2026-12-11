package scenario

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckTrunkExpectWaitsForGreenToReachMain: the heavy supervisor advances
// refs/tillr/green after the drain exits, so the assertion waits for it.
func TestCheckTrunkExpectWaitsForGreenToReachMain(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	w := &World{Dir: dir, RepoDir: repo, FakeStateDir: filepath.Join(dir, "state"), SourceRoot: dir}
	ctx := context.Background()
	git := func(args ...string) string {
		t.Helper()
		out, err := w.runGitOut(ctx, repo, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	git("init", "-q", "-b", "main")
	git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "one")
	first := git("rev-parse", "main")
	git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "two")
	git("update-ref", "refs/tillr/green", first)

	polls := 0
	old := greenPoll
	greenPoll = func() {
		polls++
		_ = exec.Command("git", "-C", repo, "update-ref", "refs/tillr/green", "main").Run()
	}
	t.Cleanup(func() { greenPoll = old })

	res := &CheckResult{}
	w.checkTrunkExpect(ctx, &TrunkExpectSpec{GreenMatchesHead: true}, res)
	if len(res.Failures) != 0 {
		t.Fatalf("failures = %v, want none once green catches up", res.Failures)
	}
	if polls != 1 {
		t.Fatalf("polls = %d, want 1", polls)
	}
}
