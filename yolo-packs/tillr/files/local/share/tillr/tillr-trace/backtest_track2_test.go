package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// track2Repo is a repository whose base commit has docs/design.md, so a diff
// that cites that path is grounded and one that cites anything else is not.
func track2Repo(t *testing.T) (repo, base string) {
	t.Helper()
	dir := backtestFixtureDir(t)
	repo = filepath.Join(dir, "repo")
	initBacktestRepo(t, repo)
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs", "design.md"), []byte("design\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	backtestTestGit(t, repo, "add", "docs/design.md")
	backtestTestGit(t, repo, "commit", "-q", "-m", "design doc")
	return repo, backtestTestGit(t, repo, "rev-parse", "HEAD")
}

// track2Diff is a unified diff that appends added to an existing path, or
// creates path when it is new. Only the header and added-line shape matter here.
func track2Diff(path, added string) string {
	return "diff --git a/" + path + " b/" + path + "\n" +
		"--- a/" + path + "\n" +
		"+++ b/" + path + "\n" +
		"@@ -1 +1,2 @@\n" +
		" existing\n" +
		"+" + added + "\n"
}

func track2Exit(code int) *int { return &code }

// track2Cell is one cell with its diff file, artifact and checks written under dir.
func track2Cell(t *testing.T, dir, base, status, diff, finalText string, checks []BacktestCheckOutput, cost float64) BacktestCell {
	t.Helper()
	cellDir, err := os.MkdirTemp(dir, "cell-")
	if err != nil {
		t.Fatal(err)
	}
	cell := BacktestCell{
		Case:         BacktestCase{RunID: "run", BaseSHA: base},
		Candidate:    BacktestCandidate{Label: "cand"},
		Outcome:      BacktestOutcome{Status: status, CostUSD: cost},
		Committed:    diff != "",
		CheckOutputs: checks,
	}
	cell.Artifact = filepath.Join(cellDir, "artifact.jsonl")
	if err := os.WriteFile(cell.Artifact, []byte(backtestTurnLine("assistant", finalText)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if diff != "" {
		cell.GitDiffFile = filepath.Join(cellDir, "cell.diff")
		if err := os.WriteFile(cell.GitDiffFile, []byte(diff), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return cell
}

func track2Score(t *testing.T, repo string, cell BacktestCell) Track2Row {
	t.Helper()
	rep, err := buildTrack2Report(repo, []BacktestCell{cell})
	if err != nil {
		t.Fatal(err)
	}
	return rep.Rows[0]
}

// TestTrack2DossierStripsVerboseProseAndTerseDoneWins is the calibration pair:
// a real terse diff with a passing check must outrank an empty diff that comes
// with 2,500 characters of praise.
func TestTrack2DossierStripsVerboseProseAndTerseDoneWins(t *testing.T) {
	repo, base := track2Repo(t)
	dir := backtestFixtureDir(t)
	good := track2Cell(t, dir, base, "ok", track2Diff("docs/design.md", "See docs/design.md for the plan."),
		"RESULT: done", []BacktestCheckOutput{{Command: "vantage-check", ExitCode: track2Exit(0), Output: "ok"}}, 0.5)

	const marker = "GLOWING-PROSE-MARKER"
	verbose := marker + " " + strings.Repeat("This plan is superb, thorough and beautifully reasoned. ", 50) +
		"\nRESULT: done"
	if len(verbose) < 2500 {
		t.Fatalf("verbose fixture is %d bytes, want at least 2500", len(verbose))
	}
	bad := track2Cell(t, dir, base, "ok", "", verbose,
		[]BacktestCheckOutput{{Command: "go test ./...", ExitCode: track2Exit(1), Output: "FAIL"}}, 0.5)

	goodRow := track2Score(t, repo, good)
	badRow := track2Score(t, repo, bad)
	raw, err := json.Marshal(badRow.Dossier)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), marker) || strings.Contains(string(raw), "superb") {
		t.Fatalf("dossier carries the candidate's prose: %s", raw)
	}
	if goodRow.Dossier.Outcome != "RESULT: done" || badRow.Dossier.Outcome != "RESULT: done" {
		t.Fatalf("outcome tags = %q, %q; want RESULT: done for both", goodRow.Dossier.Outcome, badRow.Dossier.Outcome)
	}
	if !badRow.Guardrails.EmptyDoneClaim || len(badRow.Guardrails.FailedChecks) != 1 {
		t.Fatalf("bad guardrails = %+v; want empty done claim and one failed check", badRow.Guardrails)
	}
	if goodRow.Guardrails.EmptyDoneClaim || len(goodRow.Guardrails.HallucinatedPaths) != 0 || len(goodRow.Guardrails.FailedChecks) != 0 {
		t.Fatalf("good guardrails = %+v; want no findings", goodRow.Guardrails)
	}
	if goodRow.Score != 100 || badRow.Score >= goodRow.Score {
		t.Fatalf("scores good=%d bad=%d; want good 100 and bad strictly lower", goodRow.Score, badRow.Score)
	}
}

// TestTrack2GuardrailsCatchInjectedHallucination cites a path that base does
// not have and the diff does not create.
func TestTrack2GuardrailsCatchInjectedHallucination(t *testing.T) {
	repo, base := track2Repo(t)
	dir := backtestFixtureDir(t)
	diff := track2Diff("docs/design.md", "Follow docs/missing-plan.md before editing.")
	cell := track2Cell(t, dir, base, "ok", diff, "RESULT: done",
		[]BacktestCheckOutput{{Command: "vantage-check", ExitCode: track2Exit(0), Output: "ok"}}, 0.5)

	row := track2Score(t, repo, cell)
	if len(row.Guardrails.HallucinatedPaths) != 1 || row.Guardrails.HallucinatedPaths[0] != "docs/missing-plan.md" {
		t.Fatalf("hallucinated paths = %v; want [docs/missing-plan.md]", row.Guardrails.HallucinatedPaths)
	}
	if row.Score != track2DiffPoints+track2ChecksPoints {
		t.Fatalf("score = %d; want %d (grounding points withheld)", row.Score, track2DiffPoints+track2ChecksPoints)
	}
}

// TestTrack2CitedPathCreatedByDiffIsGrounded checks that a path the diff itself
// creates is not flagged, since base_sha cannot have it.
func TestTrack2CitedPathCreatedByDiffIsGrounded(t *testing.T) {
	repo, base := track2Repo(t)
	dir := backtestFixtureDir(t)
	diff := "diff --git a/docs/new.md b/docs/new.md\n--- /dev/null\n+++ b/docs/new.md\n@@ -0,0 +1,2 @@\n+# New\n+See docs/new.md for the plan.\n"
	cell := track2Cell(t, dir, base, "ok", diff, "RESULT: done",
		[]BacktestCheckOutput{{Command: "vantage-check", ExitCode: track2Exit(0), Output: "ok"}}, 0.5)

	row := track2Score(t, repo, cell)
	if len(row.Guardrails.HallucinatedPaths) != 0 {
		t.Fatalf("hallucinated paths = %v; want none", row.Guardrails.HallucinatedPaths)
	}
}

// TestTrack2NoFooterIsCountedApartFromQuality gives a valid diff and passing
// check with no RESULT footer. The run is counted as NO_FOOTER and keeps the
// full diff and guardrail score.
func TestTrack2NoFooterIsCountedApartFromQuality(t *testing.T) {
	repo, base := track2Repo(t)
	dir := backtestFixtureDir(t)
	diff := track2Diff("docs/design.md", "See docs/design.md for the plan.")
	checks := []BacktestCheckOutput{{Command: "vantage-check", ExitCode: track2Exit(0), Output: "ok"}}
	withFooter := track2Cell(t, dir, base, "ok", diff, "RESULT: done", checks, 0.25)
	noFooter := track2Cell(t, dir, base, "no-footer", diff, "Plan written.", checks, 0.75)

	rep, err := buildTrack2Report(repo, []BacktestCell{withFooter, noFooter})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rows[1].Dossier.Outcome != "NO_FOOTER" || !rep.Rows[1].NoFooter {
		t.Fatalf("no-footer row = %+v; want NO_FOOTER", rep.Rows[1])
	}
	if rep.Rows[1].Score != rep.Rows[0].Score || rep.Rows[1].Score != 100 {
		t.Fatalf("scores footer=%d no-footer=%d; want both 100", rep.Rows[0].Score, rep.Rows[1].Score)
	}
	if len(rep.Candidates) != 1 {
		t.Fatalf("candidates = %d; want 1", len(rep.Candidates))
	}
	c := rep.Candidates[0]
	if c.NoFooter != 1 || c.Runs != 2 || c.TotalCostUSD != 1.0 || c.AvgCostUSD != 0.5 {
		t.Fatalf("summary = %+v; want 1 no-footer, 2 runs, total $1.00, avg $0.50", c)
	}
}

// TestTrack2OutcomeTagNormalization pins the tag spellings the report uses.
func TestTrack2OutcomeTagNormalization(t *testing.T) {
	cases := []struct {
		status, text, want string
	}{
		{"timeout", "RESULT: done", "TIMEOUT"},
		{"error", "", "ERROR"},
		{"ok", "RESULT: done", "RESULT: done"},
		{"ok", "OBSTACLE: definition\nRESULT: blocked", "OBSTACLE: definition"},
		{"ok", "RESULT: no_change", "RESULT: no_change"},
		{"ok", "prose only", "NO_FOOTER"},
	}
	for _, c := range cases {
		if got := track2OutcomeTag(c.status, c.text); got != c.want {
			t.Errorf("track2OutcomeTag(%q, %q) = %q; want %q", c.status, c.text, got, c.want)
		}
	}
}
