package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/vantage"
)

func runBoth(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(itemBin(t), args...)
	cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+scratch(t, "state"))
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), stdout.String(), stderr.String()
	}
	if err != nil {
		t.Fatalf("running %v failed: %v", args, err)
	}
	return 0, stdout.String(), stderr.String()
}

func TestStampAuditCLIFlagsAndRefusals(t *testing.T) {
	root := scratch(t, "stamp-audit-repo")
	if err := os.MkdirAll(filepath.Join(root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeDoc := func(rel, content string) string {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}

	writeDoc("docs/roadmap.md", strings.Join([]string{
		"# Roadmap",
		"- [Open A](design/open-a.md)",
		"- [Open B](design/open-b.md)",
		"- [Zero OQ](design/zero-oq.md)",
		"- [Decided](design/decided.md)",
		"- [Plain](design/plain.md)",
	}, "\n"))

	openAContent := "---\ntitle: \"Open A\"\nstage: DESIGN\n---\n# Open A\n"
	openBContent := "---\ntitle: \"Open B\"\nstage: PROVISIONAL\n---\n# Open B\n"
	zeroOQContent := "---\ntitle: \"Zero OQ\"\nstage: DESIGN\n---\n# Zero OQ\n"
	decidedContent := "---\ntitle: \"Decided\"\nstage: DECIDED\n---\n# Decided\n"
	plainContent := "# Plain frontmatter-free design\n"

	openAPath := writeDoc("docs/design/open-a.md", openAContent)
	openBPath := writeDoc("docs/design/open-b.md", openBContent)
	writeDoc("docs/design/zero-oq.md", zeroOQContent)
	writeDoc("docs/design/decided.md", decidedContent)
	writeDoc("docs/design/plain.md", plainContent)

	gitInit := exec.Command("git", "init", root)
	if out, err := gitInit.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	gitAdd := exec.Command("git", "-C", root, "add", "docs")
	if out, err := gitAdd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}

	indexJSON := `{
		"index": {
			"config": {"stages": {"DESIGN": "open", "PROVISIONAL": "open", "DECIDED": "ready"}},
			"documents": [
				{"path": "docs/design/open-a.md", "status": "in-review", "stage": "DESIGN", "questions": [{"id": "OQ-A1", "state": "open", "title": "Q A1"}]},
				{"path": "docs/design/open-b.md", "status": "draft", "stage": "PROVISIONAL", "questions": [{"id": "OQ-B1", "state": "open", "title": "Q B1"}]},
				{"path": "docs/design/zero-oq.md", "status": "in-review", "stage": "DESIGN", "questions": []},
				{"path": "docs/design/decided.md", "status": "accepted", "stage": "DECIDED", "questions": [{"id": "OQ-D1", "state": "open", "title": "Q D1"}]},
				{"path": "docs/design/plain.md", "status": "draft", "stage": "", "questions": [{"id": "OQ-P1", "state": "open", "title": "Q P1"}]}
			]
		}
	}`
	indexFile := filepath.Join(root, "index.json")
	if err := os.WriteFile(indexFile, []byte(indexJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cmdScript := filepath.Join(root, "index-cmd.sh")
	if err := os.WriteFile(cmdScript, []byte("#!/bin/sh\ncat "+indexFile+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. --dry-run on open-a prints planned action without modifying the file.
	code, out, errOut := runBoth(t, "stamp-audit", "--root", root, "--questions-cmd", cmdScript, "--dry-run", "docs/design/open-a.md")
	if code != 0 {
		t.Fatalf("dry-run exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "would stamp docs/design/open-a.md") {
		t.Fatalf("dry-run output = %q", out)
	}
	if got, _ := os.ReadFile(openAPath); string(got) != openAContent {
		t.Fatalf("dry-run modified file:\n%s", got)
	}

	// 2. Positional <doc>... stamps open-a and is idempotent on second run.
	code, out, errOut = runBoth(t, "stamp-audit", "--root", root, "--questions-cmd", cmdScript, "docs/design/open-a.md")
	if code != 0 {
		t.Fatalf("stamp exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "stamped docs/design/open-a.md") {
		t.Fatalf("stamp output = %q", out)
	}
	stampedA, _ := os.ReadFile(openAPath)
	eval := vantage.EvaluateDesignAudit("docs/design/open-a.md", stampedA, []vantage.Question{{ID: "OQ-A1", State: "open", SourceDoc: "docs/design/open-a.md"}})
	if !eval.Present || !eval.Fresh {
		t.Fatalf("stamped open-a eval = %+v", eval)
	}

	code, out, errOut = runBoth(t, "stamp-audit", "--root", root, "--questions-cmd", cmdScript, "docs/design/open-a.md")
	if code != 0 || !strings.Contains(out, "unchanged docs/design/open-a.md") {
		t.Fatalf("second stamp = code=%d out=%q err=%q", code, out, errOut)
	}

	// 3. --all-open-oqs --dry-run reports open-b without modifying it, then --all-open-oqs stamps open-b (and skips zero-oq, decided, plain).
	code, out, errOut = runBoth(t, "stamp-audit", "--root", root, "--questions-cmd", cmdScript, "--all-open-oqs", "--dry-run")
	if code != 0 {
		t.Fatalf("all-open-oqs dry-run exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "would stamp docs/design/open-b.md") || strings.Contains(out, "decided.md") || strings.Contains(out, "zero-oq.md") || strings.Contains(out, "plain.md") {
		t.Fatalf("all-open-oqs dry-run output = %q", out)
	}
	if got, _ := os.ReadFile(openBPath); string(got) != openBContent {
		t.Fatalf("all-open-oqs dry-run modified open-b")
	}

	code, out, errOut = runBoth(t, "stamp-audit", "--root", root, "--questions-cmd", cmdScript, "--all-open-oqs")
	if code != 0 {
		t.Fatalf("all-open-oqs exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "stamped docs/design/open-b.md") {
		t.Fatalf("all-open-oqs output = %q", out)
	}
	stampedB, _ := os.ReadFile(openBPath)
	evalB := vantage.EvaluateDesignAudit("docs/design/open-b.md", stampedB, []vantage.Question{{ID: "OQ-B1", State: "open", SourceDoc: "docs/design/open-b.md"}})
	if !evalB.Present || !evalB.Fresh {
		t.Fatalf("stamped open-b eval = %+v", evalB)
	}

	// 4. --clear removes design-audit: cleanly.
	code, out, errOut = runBoth(t, "stamp-audit", "--root", root, "--clear", "docs/design/open-a.md")
	if code != 0 || !strings.Contains(out, "cleared docs/design/open-a.md") {
		t.Fatalf("clear = code=%d out=%q err=%q", code, out, errOut)
	}
	if got, _ := os.ReadFile(openAPath); string(got) != openAContent {
		t.Fatalf("clear did not restore original content:\ngot:\n%s\nwant:\n%s", got, openAContent)
	}

	// 5. Refuses zero-OQ document with clear error.
	code, _, errOut = runBoth(t, "stamp-audit", "--root", root, "--questions-cmd", cmdScript, "docs/design/zero-oq.md")
	if code == 0 || !strings.Contains(errOut, "no unanswered open questions") {
		t.Fatalf("zero-OQ refusal = code=%d stderr=%q", code, errOut)
	}

	// 6. Refuses frontmatter-free document with clear error.
	code, _, errOut = runBoth(t, "stamp-audit", "--root", root, "--questions-cmd", cmdScript, "docs/design/plain.md")
	if code == 0 || !strings.Contains(errOut, "no YAML frontmatter") {
		t.Fatalf("frontmatter-free refusal = code=%d stderr=%q", code, errOut)
	}
}
