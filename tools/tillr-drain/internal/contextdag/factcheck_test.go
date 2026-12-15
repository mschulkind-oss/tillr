package contextdag

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initFactCheckGitRepo(t *testing.T) (repoRoot, baseSHA, headSHA string) {
	t.Helper()
	repoRoot = t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoRoot}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	runGit("init")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")

	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeFile("docs/reference/operating-rulings.md", "# Operating Rulings\n\n## Ruling A\n\nKeep it simple.\n")
	writeFile("docs/tillr/roadmap.md", "# Roadmap\n\n## Priority\n\n1. Ship pc6\n")
	writeFile("tools/tillr-drain/main.go", "package main\nfunc main() {}\n")
	runGit("add", ".")
	runGit("commit", "-m", "base")
	baseSHA = runGit("rev-parse", "HEAD")

	writeFile("tools/tillr-drain/main.go", "package main\nfunc main() { println(\"hi\") }\n")
	runGit("add", ".")
	runGit("commit", "-m", "head")
	headSHA = runGit("rev-parse", "HEAD")
	return repoRoot, baseSHA, headSHA
}

func TestBuildFactCheckReport(t *testing.T) {
	repoRoot, baseSHA, headSHA := initFactCheckGitRepo(t)

	// Create an unmerged commit on a side branch to test non-ancestor SHA detection.
	cmd := exec.Command("git", "-C", repoRoot, "checkout", "-b", "side", baseSHA)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git checkout side: %v\n%s", err, string(out))
	}
	if err := os.WriteFile(filepath.Join(repoRoot, "tools/tillr-drain/side.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "side"}} {
		c := exec.Command("git", append([]string{"-C", repoRoot}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	sideCmd := exec.Command("git", "-C", repoRoot, "rev-parse", "HEAD")
	sideOut, err := sideCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	sideSHA := strings.TrimSpace(string(sideOut))
	if out, err := exec.Command("git", "-C", repoRoot, "checkout", headSHA).CombinedOutput(); err != nil {
		t.Fatalf("git checkout head: %v\n%s", err, string(out))
	}

	diff := "diff --git a/tools/tillr-drain/main.go b/tools/tillr-drain/main.go\n+println(\"hi\")\n"
	candidateDoc := "See [main](tools/tillr-drain/main.go) and `docs/missing.md`. Verified in commit " + baseSHA[:10] + " and unlanded commit " + sideSHA[:10] + ".\n"

	report, err := BuildFactCheckReport(context.Background(), FactCheckInput{
		RepoRoot:       repoRoot,
		BaseSHA:        baseSHA,
		HeadSHA:        headSHA,
		ChangedPaths:   []string{"tools/tillr-drain/main.go"},
		CandidateTexts: []string{candidateDoc},
		CandidateDiff:  diff,
		PackMirrorCheck: func(_ context.Context, _ string) (bool, string) {
			return true, "mock pack-mirror pass"
		},
	})
	if err != nil {
		t.Fatalf("BuildFactCheckReport: %v", err)
	}

	if len(report.MissingPaths) != 1 || report.MissingPaths[0] != "docs/missing.md" {
		t.Fatalf("MissingPaths = %v, want [docs/missing.md]", report.MissingPaths)
	}
	if len(report.AncestryChecks) != 2 {
		t.Fatalf("AncestryChecks len = %d, want 2: %+v", len(report.AncestryChecks), report.AncestryChecks)
	}
	if !report.PackMirror.Checked || !report.PackMirror.OK {
		t.Fatalf("PackMirror = %+v, want Checked=true OK=true", report.PackMirror)
	}
	if !strings.Contains(report.RulingsRoadmap, "Ruling A") || !strings.Contains(report.RulingsRoadmap, "Priority") {
		t.Fatalf("RulingsRoadmap missing expected headings/items:\n%s", report.RulingsRoadmap)
	}
	if report.InlineDiff != strings.TrimRight(diff, "\n") || report.DiffTruncated {
		t.Fatalf("InlineDiff = %q (truncated=%v)", report.InlineDiff, report.DiffTruncated)
	}
	for _, want := range []string{"Paths checked:", "`docs/missing.md`", sideSHA[:10], "mock pack-mirror pass", "Candidate Diff (bounded inline)"} {
		if !strings.Contains(report.Rendered, want) {
			t.Fatalf("Rendered missing %q:\n%s", want, report.Rendered)
		}
	}
}

func TestBuildFactCheckReportTruncatesLargeDiff(t *testing.T) {
	largeDiff := strings.Repeat("+line\n", 100)
	report, err := BuildFactCheckReport(context.Background(), FactCheckInput{
		CandidateDiff: largeDiff,
		MaxDiffBytes:  64,
	})
	if err != nil {
		t.Fatalf("BuildFactCheckReport: %v", err)
	}
	if !report.DiffTruncated || len(report.InlineDiff) > 64 {
		t.Fatalf("expected truncated diff <= 64 bytes, got len=%d truncated=%v", len(report.InlineDiff), report.DiffTruncated)
	}
	if !strings.Contains(report.Rendered, "[diff truncated:") {
		t.Fatalf("expected truncation notice in Rendered:\n%s", report.Rendered)
	}
}

// An all-digit commit prefix must be checked when an explicit "commit " or
// "sha:" marker cites it, but a bare backticked numeric literal (a count, date
// or byte size) must not be read as a commit.
func TestCollectCitedSHAsKeepsAllDigitPrefix(t *testing.T) {
	explicit := "Verified in commit 1234567890 and sha: 0123456789."
	got := collectCitedSHAs([]string{explicit}, "", "")
	want := []string{"0123456789", "1234567890"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("explicit collectCitedSHAs = %v, want %v", got, want)
	}

	literals := "Limit `3600000` bytes, dated `20261215`, cap `4455667788`."
	if got := collectCitedSHAs([]string{literals}, "", ""); len(got) != 0 {
		t.Fatalf("bare backticked literals collected as SHAs: %v", got)
	}
}
