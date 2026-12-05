package designsettle

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/vantage"
)

func initGitRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")
	return dir, runGit("rev-parse", "HEAD")
}

func commitFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", rel}, {"commit", "-m", "update " + rel}} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	cmd := exec.Command("git", "-C", dir, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func testGitRunner(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	return string(out), err
}

func TestZeroOQStageMismatchUnit(t *testing.T) {
	t.Parallel()
	const stageConfig = `"config":{"stages":{"SKETCH":"open","DESIGN":"open","DECIDED":"ready","BUILT":"built","SUPERSEDED":"done"}}`

	t.Run("design seat open stage zero OQ refused", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/foo.md","stage":"DESIGN","status":"in-review","questions":[]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if !strings.Contains(got, "docs/design/foo.md") {
			t.Fatalf("got %q, want refusal naming docs/design/foo.md", got)
		}
	})

	t.Run("design seat sketch draft zero OQ refused", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: SKETCH\nstatus: draft\n---\n# Foo\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/foo.md","stage":"SKETCH","status":"draft","questions":[]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got == "" {
			t.Fatal("expected refusal for SKETCH/draft with zero OQ")
		}
	})

	t.Run("design seat decided but status in-review zero OQ refused", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DECIDED\nstatus: in-review\n---\n# Foo\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/foo.md","stage":"DECIDED","status":"in-review","questions":[]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got == "" {
			t.Fatal("expected refusal for DECIDED with status: in-review and zero OQ")
		}
	})

	t.Run("comment item with empty seat refused", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/foo.md","stage":"DESIGN","status":"in-review","questions":[]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-comments-foo-1", "", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got == "" {
			t.Fatal("expected refusal for comment item")
		}
	})

	t.Run("non-design build seat allowed", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/foo.md","stage":"DESIGN","status":"in-review","questions":[]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-build-1", "build", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal for build seat: %s", got)
		}
	})

	t.Run("companion plan file allowed", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo-plan.md", "---\ntitle: Foo plan\nstage: SKETCH\nstatus: draft\n---\n# Plan\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/foo-plan.md","stage":"SKETCH","status":"draft","questions":[]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal for companion plan: %s", got)
		}
	})

	t.Run("BUILT and SUPERSEDED terminal stages allowed", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/built.md", "---\ntitle: Built\nstage: BUILT\nstatus: accepted\n---\n# Built\n")
		head = commitFile(t, dir, "docs/design/done.md", "---\ntitle: Done\nstage: SUPERSEDED\nstatus: accepted\n---\n# Done\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/built.md","stage":"BUILT","status":"accepted","questions":[]},{"path":"docs/design/done.md","stage":"SUPERSEDED","status":"accepted","questions":[]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-design-built", "design", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal for BUILT/SUPERSEDED: %s", got)
		}
	})

	t.Run("direct unanswered question allowed", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/foo.md","stage":"DESIGN","status":"in-review","questions":[{"id":"OQ-1","state":"open"}]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal with direct unanswered question: %s", got)
		}
	})

	t.Run("depends-on OQ fragment unanswered allowed", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/child.md", "---\ntitle: Child\nstage: DESIGN\nstatus: in-review\ndepends-on:\n  - upstream.md#OQ-UP1\n---\n# Child\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/child.md","stage":"DESIGN","status":"in-review","dependsOn":[{"target":"docs/design/upstream.md","fragment":"OQ-UP1"}],"questions":[]},{"path":"docs/design/upstream.md","stage":"DESIGN","status":"in-review","questions":[{"id":"OQ-UP1","state":"open"}]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-design-child", "design", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal with upstream #OQ-UP1: %s", got)
		}
	})

	t.Run("decided accepted zero OQ allowed", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DECIDED\nstatus: accepted\n---\n# Foo\n")
		idx := vantage.ParseIndex([]byte(`{"index":{`+stageConfig+`,"documents":[{"path":"docs/design/foo.md","stage":"DECIDED","status":"accepted","questions":[]}]}}`), "fixture")
		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, &idx, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal for DECIDED/accepted: %s", got)
		}
	})
}

func writeWorktreeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestZeroOQStageCandidateHeadSHAVsStaleWorktree(t *testing.T) {
	t.Parallel()

	const openQ = "## Open Questions\n\n1. 💬 **OQ-1: Still open?**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n"
	const answeredQ = "## Open Questions\n\n1. ✅ **OQ-1: Answered.**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:**\n   Settled.\n"

	t.Run("headSHA decided accepted allowed despite stale worktree open stage", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DECIDED\nstatus: accepted\n---\n# Foo\n")
		writeWorktreeFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n")

		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, nil, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal when headSHA is DECIDED/accepted: %s", got)
		}
	})

	t.Run("headSHA open stage zero OQ refused despite stale worktree decided", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n")
		writeWorktreeFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DECIDED\nstatus: accepted\n---\n# Foo\n")

		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, nil, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if !strings.Contains(got, "docs/design/foo.md") {
			t.Fatalf("got %q, want refusal naming docs/design/foo.md", got)
		}
	})

	t.Run("headSHA zero OQ open stage refused despite stale worktree open question", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n")
		writeWorktreeFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n\n"+openQ)

		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, nil, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if !strings.Contains(got, "docs/design/foo.md") {
			t.Fatalf("got %q, want refusal naming docs/design/foo.md", got)
		}
	})

	t.Run("headSHA open question allowed despite stale worktree zero OQ", func(t *testing.T) {
		dir, base := initGitRepo(t)
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n\n"+openQ)
		writeWorktreeFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: DESIGN\nstatus: in-review\n---\n# Foo\n")

		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, nil, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal when headSHA has open question: %s", got)
		}
	})

	t.Run("depends-on OQ fragment evaluated at headSHA vs stale worktree", func(t *testing.T) {
		dir, base := initGitRepo(t)
		commitFile(t, dir, "docs/design/upstream.md", "---\ntitle: Upstream\nstage: DESIGN\nstatus: in-review\n---\n# Upstream\n\n"+openQ)
		headOpen := commitFile(t, dir, "docs/design/child.md", "---\ntitle: Child\nstage: DESIGN\nstatus: in-review\ndepends-on:\n  - upstream.md#OQ-1\n---\n# Child\n")
		writeWorktreeFile(t, dir, "docs/design/upstream.md", "---\ntitle: Upstream\nstage: DECIDED\nstatus: accepted\n---\n# Upstream\n\n"+answeredQ)

		got, err := ValidateZeroOQStage(context.Background(), "item-design-child", "design", dir, base, headOpen, nil, nil, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage (headOpen): %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal when upstream OQ is open at headSHA: %s", got)
		}

		headAnswered := commitFile(t, dir, "docs/design/upstream.md", "---\ntitle: Upstream\nstage: DECIDED\nstatus: accepted\n---\n# Upstream\n\n"+answeredQ)
		writeWorktreeFile(t, dir, "docs/design/upstream.md", "---\ntitle: Upstream\nstage: DESIGN\nstatus: in-review\n---\n# Upstream\n\n"+openQ)

		got, err = ValidateZeroOQStage(context.Background(), "item-design-child", "design", dir, base, headAnswered, nil, nil, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage (headAnswered): %v", err)
		}
		if !strings.Contains(got, "docs/design/child.md") {
			t.Fatalf("got %q, want refusal naming docs/design/child.md when upstream OQ is answered at headSHA", got)
		}
	})

	t.Run("vantage.toml stages evaluated at headSHA vs stale worktree", func(t *testing.T) {
		dir, base := initGitRepo(t)
		commitFile(t, dir, ".vantage.toml", "[planning.stages]\nPROPOSED = \"ready\"\n")
		head := commitFile(t, dir, "docs/design/foo.md", "---\ntitle: Foo\nstage: PROPOSED\nstatus: accepted\n---\n# Foo\n")
		writeWorktreeFile(t, dir, ".vantage.toml", "[planning.stages]\nPROPOSED = \"open\"\n")

		got, err := ValidateZeroOQStage(context.Background(), "item-design-foo", "design", dir, base, head, nil, nil, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateZeroOQStage: %v", err)
		}
		if got != "" {
			t.Fatalf("unexpected refusal when .vantage.toml at headSHA maps PROPOSED=ready: %s", got)
		}
	})
}
