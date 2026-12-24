package main

import (
	"database/sql"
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

// Verify cases start at the commit their historical prompt judged, not at the
// base_sha used to compute the candidate diff.
func TestBacktestCohortBindsVerifyToJudgedCandidate(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, base := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	candidate := commitBacktestFile(t, repo, "feature.txt")
	if err := os.WriteFile(filepath.Join(loop, "run-c", "brief.md"), []byte("verify "+base+" candidate "+candidate+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE runs SET seat='verify', node='verify' WHERE run_id='run-c'`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	cases, skipped, err := selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "verify", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 1 || len(skipped) != 0 {
		t.Fatalf("cases = %+v skipped = %+v", cases, skipped)
	}
	if cases[0].JudgedSHA != candidate || cases[0].CheckoutSHAs[0] != base {
		t.Fatalf("verify binding = judged %q checkout %v, want candidate %q after base %q", cases[0].JudgedSHA, cases[0].CheckoutSHAs, candidate, base)
	}
}

func TestBacktestCohortSkipsWhenJudgedCandidateIsUnavailable(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, base := backtestFixture(t, dir)
	missing := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	if err := os.WriteFile(filepath.Join(loop, "run-c", "brief.md"), []byte("review "+base+" candidate "+missing+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, skipped, err := selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "review", Repo: filepath.Join(dir, "repo"), DryRun: true})
	if err != nil {
		t.Fatalf("selectBacktestCohort returned fatal error: %v", err)
	}
	if len(cases) != 0 || len(skipped) != 1 || !strings.Contains(skipped[0].Reason, "judged candidate commit unavailable") || !strings.Contains(skipped[0].Reason, missing) {
		t.Fatalf("cases=%+v skipped=%+v, want 1 skipped with judged candidate commit unavailable (%s)", cases, skipped, missing)
	}
}

func TestBacktestCrossRepoBriefConflictJSONRebased(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, base := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	conflictRel := filepath.Join(".tillr", "lanes", "item-1", "scratch", "run-a", "conflict.json")
	conflictAbs := filepath.Join(repo, conflictRel)
	if err := os.MkdirAll(filepath.Dir(conflictAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conflictAbs, []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	brief := "Read /workspace/.tillr/lanes/item-1/scratch/run-a/conflict.json first against " + base + ".\n"
	if err := os.WriteFile(filepath.Join(loop, "run-a", "brief.md"), []byte(brief), 0o644); err != nil {
		t.Fatal(err)
	}
	if backtestMissingConflictInput(repo, brief) {
		t.Fatal("backtestMissingConflictInput = true, want false after rebasing /workspace/.tillr onto repo/.tillr")
	}
	rewritten, err := stageBacktestReplayInputs(repo, brief, t.TempDir())
	if err != nil {
		t.Fatalf("stageBacktestReplayInputs: %v", err)
	}
	if strings.Contains(rewritten, "/workspace/.tillr/") {
		t.Fatalf("rewritten brief still contains /workspace/.tillr/: %q", rewritten)
	}
	_ = store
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
