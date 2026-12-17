package drain

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// memoRepo returns a git repo whose HEAD commit carries a check registry, so
// baseReplayRegistryDigest resolves for that commit.
func memoRepo(t *testing.T) (root, sha string) {
	t.Helper()
	root = t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	run("init", "-q")
	if err := os.MkdirAll(filepath.Join(root, "tools/gate/checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools/gate/checks/unit.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "registry")
	return root, strings.TrimSpace(run("rev-parse", "HEAD"))
}

func TestBaseReplayMemoReusesDefiniteVerdictAcrossRestart(t *testing.T) {
	ctx := context.Background()
	root, sha := memoRepo(t)
	loop, storePath := newTestReplayLoop(t)
	loop.cfg.Root = root

	step := &singleFlightReplayStep{outcome: ReplayOutcome{Rev: sha, Known: true}}
	if _, err := loop.runReplay(ctx, step, Candidate{ItemID: "i1", RunID: "r1"}, sha, []string{"unit"}); err != nil {
		t.Fatalf("first replay: %v", err)
	}
	if got := step.calls.Load(); got != 1 {
		t.Fatalf("first replay calls = %d, want 1", got)
	}

	// A fresh loop over the same store (a restart or another lane) reuses the verdict.
	restarted := &Loop{cfg: LoopConfig{Store: storePath, Root: root, Report: io.Discard, Now: loop.cfg.Now}}
	out, err := restarted.runReplay(ctx, step, Candidate{ItemID: "i2", RunID: "r2"}, sha, []string{"unit"})
	if err != nil {
		t.Fatalf("memoized replay: %v", err)
	}
	if got := step.calls.Load(); got != 1 {
		t.Fatalf("memoized replay re-ran the check: calls = %d, want 1", got)
	}
	if !out.Known || len(out.Red) != 0 {
		t.Fatalf("memoized green = %+v, want Known green", out)
	}
}

func TestBaseReplayMemoDoesNotPersistUnknown(t *testing.T) {
	ctx := context.Background()
	root, sha := memoRepo(t)
	loop, _ := newTestReplayLoop(t)
	loop.cfg.Root = root

	step := &singleFlightReplayStep{outcome: ReplayOutcome{Rev: sha, Known: false, Detail: "could not judge"}}
	for i := 0; i < 2; i++ {
		out, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r"}, sha, []string{"unit"})
		if err != nil || out.Known {
			t.Fatalf("unknown replay = (%+v, %v), want Known=false", out, err)
		}
	}
	if got := step.calls.Load(); got != 2 {
		t.Fatalf("unknown verdict was memoized: calls = %d, want 2", got)
	}
}

func TestBaseReplayMemoFailsClosedWithoutRegistryDigest(t *testing.T) {
	ctx := context.Background()
	_, sha := memoRepo(t)
	loop, _ := newTestReplayLoop(t)
	loop.cfg.Root = "" // no registry to digest: never memoize

	step := &singleFlightReplayStep{outcome: ReplayOutcome{Rev: sha, Known: true}}
	for i := 0; i < 2; i++ {
		if _, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r"}, sha, []string{"unit"}); err != nil {
			t.Fatalf("replay: %v", err)
		}
	}
	if got := step.calls.Load(); got != 2 {
		t.Fatalf("verdict memoized without a registry digest: calls = %d, want 2", got)
	}
}

func TestBaseReplayMemoIsolatesTargetedGoSubsetReplays(t *testing.T) {
	ctx := context.Background()
	root, sha := memoRepo(t)
	loop, _ := newTestReplayLoop(t)
	loop.cfg.Root = root

	// A targeted go-test subset judges only the named cases, so it must not seed the
	// whole-check memo row that another candidate would read as the full verdict.
	step := &singleFlightReplayStep{outcome: ReplayOutcome{Rev: sha, Known: true}}
	for i := 0; i < 2; i++ {
		if _, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r"}, sha, []string{"go-test-unit"}); err != nil {
			t.Fatalf("targeted replay: %v", err)
		}
	}
	if got := step.calls.Load(); got != 2 {
		t.Fatalf("targeted subset was memoized: calls = %d, want 2", got)
	}
}
