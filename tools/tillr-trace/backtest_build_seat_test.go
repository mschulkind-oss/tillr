package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// commitBacktestRunner stands in for a build candidate that edits the worktree
// and commits cleanly, but never calls land and never prints a RESULT footer.
// It commits with the job environment, so the benchmark identity is exercised.
type commitBacktestRunner struct {
	t      *testing.T
	commit bool
	// from, when set, is checked out (detached) before the builder commits.
	from string
	seen []string
}

func (r *commitBacktestRunner) RunCase(_ context.Context, job BacktestJob) BacktestOutcome {
	r.seen = job.Env
	if !r.commit {
		return BacktestOutcome{Status: "no-footer"}
	}
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", job.Worktree}, args...)...)
		cmd.Env = job.Env
		if out, err := cmd.CombinedOutput(); err != nil {
			r.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if r.from != "" {
		run("-c", "advice.detachedHead=false", "checkout", "--quiet", "--detach", r.from)
	}
	if err := os.WriteFile(filepath.Join(job.Worktree, "feature.go"), []byte("package main\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	run("add", "feature.go")
	run("commit", "--no-gpg-sign", "-m", "feat: add feature")
	return BacktestOutcome{Status: "no-footer"}
}

func TestBacktestBuildSeatEnvAndBrief(t *testing.T) {
	env := backtestBuildSeatEnv("build", "/tmp/progress.txt")
	want := map[string]bool{
		"GIT_AUTHOR_NAME=" + backtestBenchmarkName:      true,
		"GIT_AUTHOR_EMAIL=" + backtestBenchmarkEmail:    true,
		"GIT_COMMITTER_NAME=" + backtestBenchmarkName:   true,
		"GIT_COMMITTER_EMAIL=" + backtestBenchmarkEmail: true,
		"TILLR_PROGRESS_FILE=/tmp/progress.txt":         true,
	}
	for _, kv := range env {
		delete(want, kv)
	}
	if len(want) != 0 {
		t.Fatalf("build env missing %v in %v", want, env)
	}
	if backtestBuildSeatEnv("review", "/tmp/p") != nil {
		t.Fatal("non-build seats must get no extra benchmark env")
	}
	brief := frameBacktestBrief(BacktestCase{Seat: "build", Prompt: "Do it."}, "/wt", "/scratch")
	if !strings.Contains(brief, "`land` and `obstacle` tools are NOT available") || !strings.Contains(brief, "RESULT: done") {
		t.Fatalf("build brief lacks the benchmark ending note:\n%s", brief)
	}
	if strings.Contains(frameBacktestBrief(BacktestCase{Seat: "review", Prompt: "x"}, "/wt", "/s"), "land` and `obstacle") {
		t.Fatal("review brief must not get the build ending note")
	}
}

func TestBacktestBuildCleanCommitScoredByGate(t *testing.T) {
	repo, baseSHA := initTestGitRepo(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tillr-gate"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	newOpts := func() BacktestOpts {
		dir := t.TempDir()
		return BacktestOpts{Repo: repo, WorkRoot: filepath.Join(dir, "work"), Gate: "tillr-gate",
			Timeout: time.Minute, SourceHome: filepath.Join(dir, "home")}
	}
	cand := BacktestCandidate{Label: "m", Model: "x"}
	c := BacktestCase{Index: 1, RunID: "run-build", Seat: "build", BaseSHA: baseSHA, CheckoutSHAs: []string{baseSHA}}

	runner := &commitBacktestRunner{t: t, commit: true}
	cell := runBacktestCell(newOpts(), runner, c, cand)
	if cell.Error != "" {
		t.Fatalf("cell error: %s", cell.Error)
	}
	if !cell.Committed || cell.Gate == nil || !cell.Gate.Passed {
		t.Fatalf("clean commit must reach --gate: committed=%v gate=%+v", cell.Committed, cell.Gate)
	}
	if cell.Outcome.Status != "ok" || cell.Outcome.Verdict != "PASS" {
		t.Fatalf("clean build commit must be scorable, got %+v", cell.Outcome)
	}
	if entries := pairedEntriesFromCells([]BacktestCell{cell}); len(entries) != 1 || !entries[0].TrulyAccepted {
		t.Fatalf("gated clean commit must count as accepted: %+v", entries)
	}
	var sawAuthor, sawProgress bool
	for _, kv := range runner.seen {
		sawAuthor = sawAuthor || kv == "GIT_AUTHOR_NAME="+backtestBenchmarkName
		sawProgress = sawProgress || strings.HasPrefix(kv, "TILLR_PROGRESS_FILE=")
	}
	if !sawAuthor || !sawProgress {
		t.Fatalf("job env lacks benchmark identity or progress file: author=%v progress=%v", sawAuthor, sawProgress)
	}

	// No commit: the cell stays a no-footer and is not promoted to a PASS.
	idle := runBacktestCell(newOpts(), &commitBacktestRunner{t: t, commit: false}, c, cand)
	if idle.Outcome.Status != "no-footer" || idle.Outcome.Verdict != "" {
		t.Fatalf("uncommitted no-footer cell must stay unscored, got %+v", idle.Outcome)
	}
}

// TestBacktestBuildCleanCheckoutNotAheadOfBaseIsNotScored covers a build cell that
// ends clean at a commit that is not a strict descendant of base_sha: the checkout
// is clean and committed relative to a different base, so it must not be promoted.
func TestBacktestBuildCleanCheckoutNotAheadOfBaseIsNotScored(t *testing.T) {
	repo, baseSHA := initTestGitRepo(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tillr-gate"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	opts := BacktestOpts{Repo: repo, WorkRoot: filepath.Join(dir, "work"), Gate: "tillr-gate",
		Timeout: time.Minute, SourceHome: filepath.Join(dir, "home")}
	cand := BacktestCandidate{Label: "m", Model: "x"}
	// A divergent commit in the same repository: an unrelated root commit on
	// another line of history. The builder moves its checkout onto it and commits,
	// so HEAD is clean and committed but never descends from baseSHA.
	emptyTree, err := exec.Command("git", "-C", repo, "hash-object", "-t", "tree", "-w", "--stdin").Output()
	if err != nil {
		t.Fatal(err)
	}
	divOut, err := exec.Command("git", "-C", repo, "-c", "user.name=t", "-c", "user.email=t@t",
		"commit-tree", strings.TrimSpace(string(emptyTree)), "-m", "unrelated").Output()
	if err != nil {
		t.Fatalf("commit-tree: %v", err)
	}
	divergent := strings.TrimSpace(string(divOut))
	c := BacktestCase{Index: 1, RunID: "run-build-old", Seat: "build", BaseSHA: baseSHA,
		CheckoutSHAs: []string{baseSHA, divergent}}
	cell := runBacktestCell(opts, &commitBacktestRunner{t: t, commit: true, from: divergent}, c, cand)
	if cell.Error != "" {
		t.Fatalf("cell must reach the ancestry check without an error, got %q", cell.Error)
	}
	if cell.Outcome.Status == "ok" || cell.Outcome.Verdict == "PASS" {
		t.Fatalf("clean checkout not ahead of base_sha must not be scored PASS, got %+v", cell.Outcome)
	}
}
