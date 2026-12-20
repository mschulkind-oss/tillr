package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A build run whose raw stream has no RESULT line in its final answer still
// carries its verdict in its report.md, so the cohort keeps it.
func TestBacktestCohortReadsBuildVerdictFromReport(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, _ := backtestFixture(t, dir)
	noFooter := backtestTurnLine("assistant", "Work is committed.") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "logs", "run-b.jsonl"), []byte(noFooter), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, skipped, err := selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Repo: filepath.Join(dir, "repo")})
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 2 || skipped[1].RunID != "run-b" || skipped[1].Reason != "no RESULT footer in baseline run log" {
		t.Fatalf("skipped = %+v, want run-b skipped without a report verdict", skipped)
	}
	if err := os.WriteFile(filepath.Join(loop, "run-b", "report.md"), []byte("# done\n\nRESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, skipped, err = selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Repo: filepath.Join(dir, "repo")})
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || len(cases) != 2 {
		t.Fatalf("cases = %d skipped = %+v, want run-a and run-b kept with run-d skipped", len(cases), skipped)
	}
	for _, c := range cases {
		if c.RunID == "run-b" && c.BaselineVerdict != "PASS" {
			t.Fatalf("run-b verdict = %q, want PASS from report.md", c.BaselineVerdict)
		}
	}
}

// A review brief that cites a base commit and a candidate commit resolving to
// the same tree has no diff to review, so its case is skipped.
func TestBacktestCohortSkipsReviewWithEmptyDiff(t *testing.T) {
	// Fix the commit timestamp so the 12-character candidate abbreviation is
	// digits-only. Valid abbreviated commits must not depend on containing
	// both a letter and a digit.
	t.Setenv("GIT_AUTHOR_DATE", "1700000741 +0000")
	t.Setenv("GIT_COMMITTER_DATE", "1700000741 +0000")
	dir := backtestFixtureDir(t)
	store, loop, base := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	if err := os.WriteFile(filepath.Join(loop, "run-c", "brief.md"), []byte("review "+base+" against "+base[:12]), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, skipped, err := selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "review", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 0 || len(skipped) != 1 || skipped[0].Reason != "no candidate diff to review" {
		t.Fatalf("cases = %d skipped = %+v, want run-c skipped for an empty diff", len(cases), skipped)
	}
}

// A review brief whose candidate commit changes the tree stays in the cohort.
func TestBacktestCohortKeepsReviewWithCandidateDiff(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, base := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	candidate := commitBacktestFile(t, repo, "feature.txt")
	if err := os.WriteFile(filepath.Join(loop, "run-c", "brief.md"), []byte("review "+base+" candidate "+candidate[:12]), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, skipped, err := selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "review", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 1 || cases[0].RunID != "run-c" || len(skipped) != 0 {
		t.Fatalf("cases = %+v skipped = %+v, want run-c kept", cases, skipped)
	}
}

// A build brief that names a lane scratch conflict.json absent from the repo is
// skipped before checkout. Once that conflict.json exists the case is kept.
func TestBacktestCohortSkipsMissingConflictInput(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, _ := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	brief := "Read .tillr/lanes/item-1/scratch/run-a/conflict.json first.\n"
	if err := os.WriteFile(filepath.Join(loop, "run-a", "brief.md"), []byte(brief), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, skipped, err := selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 1 || cases[0].RunID != "run-b" || len(skipped) != 2 ||
		skipped[1].RunID != "run-a" || skipped[1].Reason != "referenced conflict.json unavailable" {
		t.Fatalf("cases = %+v skipped = %+v, want run-a skipped for its missing conflict.json", cases, skipped)
	}
	conflict := filepath.Join(repo, ".tillr", "lanes", "item-1", "scratch", "run-a", "conflict.json")
	if err := os.MkdirAll(filepath.Dir(conflict), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conflict, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, skipped, err = selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 || len(skipped) != 1 || skipped[0].RunID != "run-d" {
		t.Fatalf("cases = %d skipped = %+v, want run-a kept once its conflict.json exists", len(cases), skipped)
	}
}

// A brief that names only an output scratch file, such as report.md, is not
// skipped: the run creates that file itself.
func TestBacktestCohortKeepsOutputScratchPath(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, _ := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	brief := "Write .tillr/lanes/item-1/scratch/run-a/report.md when done.\n"
	if err := os.WriteFile(filepath.Join(loop, "run-a", "brief.md"), []byte(brief), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, skipped, err := selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 || len(skipped) != 1 || skipped[0].RunID != "run-d" {
		t.Fatalf("cases = %d skipped = %+v, want run-a kept for an output path", len(cases), skipped)
	}
}

// commitBacktestFile adds one file to the repo's HEAD and returns the new commit.
func commitBacktestFile(t *testing.T, repo, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte("change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("add", name)
	run("commit", "-q", "-m", "candidate")
	return run("rev-parse", "HEAD")
}
