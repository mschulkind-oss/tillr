package claude

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// conflictAnswerRepo makes a temp Git worktree with one commit, records that commit as the
// node start in a durable directory, and makes it the working directory.
func conflictAnswerRepo(t *testing.T) (durable string, contract *nodeEndingContract) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "start")
	head, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	durable = t.TempDir()
	if err := os.WriteFile(filepath.Join(durable, "node-start-head"), head, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	return durable, &nodeEndingContract{Kind: "conflict-answer", RequiredTools: []string{"finish_node"}}
}

func TestConflictAnswerFinishRefusedWithoutAnswer(t *testing.T) {
	durable, contract := conflictAnswerRepo(t)
	result := endingTestCall(t, contract, durable, "finish_node", map[string]any{"summary": "I looked at it."})
	if !endingTestIsError(result) {
		t.Fatalf("finish_node with no answer must be refused: %v", result)
	}
	text := endingTestText(result)
	for _, want := range []string{"amendment-statement.json", "left-undone-answer.json", "split-statement.json", "NO-AMENDMENT:", "OBSTACLE: owner", "NEXT-ACTOR: owner", "NEXT-ACTOR: build"} {
		if !strings.Contains(text, want) {
			t.Fatalf("refusal must name %q: %s", want, text)
		}
	}
	if _, err := os.Stat(filepath.Join(durable, "ending.json")); err == nil {
		t.Fatal("a refused ending must write no ending.json")
	}
}

func TestConflictAnswerFinishAcceptedWithAnswerLine(t *testing.T) {
	durable, contract := conflictAnswerRepo(t)
	result := endingTestCall(t, contract, durable, "finish_node", map[string]any{
		"summary": "**NEXT-ACTOR:** build — continue the fix",
	})
	if endingTestIsError(result) {
		t.Fatalf("answer line must be accepted: %v", result)
	}
	if rec := endingTestRecord(t, durable); rec["kind"] != "conflict-answer" {
		t.Fatalf("unexpected ending record: %v", rec)
	}
}

func TestConflictAnswerFinishAcceptedWithAnswerFile(t *testing.T) {
	durable, contract := conflictAnswerRepo(t)
	if err := os.WriteFile(filepath.Join(durable, "amendment-statement.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	result := endingTestCall(t, contract, durable, "finish_node", map[string]any{"summary": "Answered in a file."})
	if endingTestIsError(result) {
		t.Fatalf("answer file must be accepted: %v", result)
	}
}

func TestConflictAnswerFinishAcceptedAfterNewCommit(t *testing.T) {
	durable, contract := conflictAnswerRepo(t)
	dir, _ := os.Getwd()
	cmd := exec.Command("git", "-C", dir, "commit", "-q", "--allow-empty", "-m", "answer")
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	result := endingTestCall(t, contract, durable, "finish_node", map[string]any{"summary": "Committed an answer."})
	if endingTestIsError(result) {
		t.Fatalf("a new commit since node start must be accepted: %v", result)
	}
}

func TestConflictAnswerRefusalIgnoresOtherKinds(t *testing.T) {
	durable, _ := conflictAnswerRepo(t)
	report := &nodeEndingContract{Kind: "report", RequiredTools: []string{"finish_node"}}
	result := endingTestCall(t, report, durable, "finish_node", map[string]any{"summary": "Plain report."})
	if endingTestIsError(result) {
		t.Fatalf("non-conflict-answer kinds must be unchanged: %v", result)
	}
}

func TestConflictAnswerFinishAcceptsDurableReportWithoutReportPath(t *testing.T) {
	durable, contract := conflictAnswerRepo(t)
	if err := os.WriteFile(filepath.Join(durable, "report.md"), []byte("# Ruling\n\n- **NO-AMENDMENT:** preserve existing design thresholds\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := endingTestCall(t, contract, durable, "finish_node", map[string]any{"summary": "Preserved existing thresholds."})
	if endingTestIsError(result) {
		t.Fatalf("durable report.md with NO-AMENDMENT must be accepted even when report_path is omitted: %v", result)
	}
}

func endingTestText(result map[string]any) string {
	content, _ := result["content"].([]any)
	var b strings.Builder
	for _, c := range content {
		if m, ok := c.(map[string]any); ok {
			if s, ok := m["text"].(string); ok {
				b.WriteString(s)
			}
		}
	}
	return b.String()
}
