package boundary

import (
	"context"
	"strings"
	"testing"
)

func initMechanicBoundaryRepo(t *testing.T, files map[string]string) (dir, baseSHA string) {
	t.Helper()
	dir = t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.name", "Test User")
	runGit(t, dir, "config", "user.email", "test@example.com")
	for rel, body := range files {
		writeForkFile(t, dir+"/"+rel, body)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "base")
	baseSHA = runGit(t, dir, "rev-parse", "HEAD")
	return dir, baseSHA
}

func commitMechanicChange(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for rel, body := range files {
		writeForkFile(t, dir+"/"+rel, body)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "candidate")
	return runGit(t, dir, "rev-parse", "HEAD")
}

func TestMechanicBoundaryViolationDisabledTests(t *testing.T) {
	t.Parallel()
	baseDisabled := `{
  "version": 1,
  "disabled": [
    {"selector": "go-test:tools/gate:pkg:TestA"},
    {"selector": "go-test:tools/gate:pkg:TestB"}
  ]
}
`
	t.Run("allows removing repaired selector", func(t *testing.T) {
		dir, base := initMechanicBoundaryRepo(t, map[string]string{
			"tools/gate/disabled-tests.json": baseDisabled,
		})
		head := commitMechanicChange(t, dir, map[string]string{
			"tools/gate/disabled-tests.json": `{
  "version": 1,
  "disabled": [
    {"selector": "go-test:tools/gate:pkg:TestB"}
  ]
}
`,
		})
		detail, err := MechanicBoundaryViolation(context.Background(), MechanicBoundaryRequest{
			Seat: "mechanic", Worktree: dir, BaseSHA: base, HeadSHA: head,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if detail != "" {
			t.Fatalf("expected selector removal to be allowed, got refusal: %s", detail)
		}
	})

	t.Run("refuses adding selector", func(t *testing.T) {
		dir, base := initMechanicBoundaryRepo(t, map[string]string{
			"tools/gate/disabled-tests.json": baseDisabled,
		})
		head := commitMechanicChange(t, dir, map[string]string{
			"tools/gate/disabled-tests.json": `{
  "version": 1,
  "disabled": [
    {"selector": "go-test:tools/gate:pkg:TestA"},
    {"selector": "go-test:tools/gate:pkg:TestB"},
    {"selector": "go-test:tools/gate:pkg:TestNew"}
  ]
}
`,
		})
		detail, err := MechanicBoundaryViolation(context.Background(), MechanicBoundaryRequest{
			Seat: "mechanic", Worktree: dir, BaseSHA: base, HeadSHA: head,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(detail, "cannot add selector") {
			t.Fatalf("expected selector addition refusal, got %q", detail)
		}
	})

	t.Run("refuses tools/gate/checks edits", func(t *testing.T) {
		dir, base := initMechanicBoundaryRepo(t, map[string]string{
			"tools/gate/checks/example.json": `{"id":"example","budget_ms":1000}` + "\n",
		})
		head := commitMechanicChange(t, dir, map[string]string{
			"tools/gate/checks/example.json": `{"id":"example","budget_ms":2000}` + "\n",
		})
		detail, err := MechanicBoundaryViolation(context.Background(), MechanicBoundaryRequest{
			Seat: "mechanic", Worktree: dir, BaseSHA: base, HeadSHA: head,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(detail, "tools/gate/**") {
			t.Fatalf("expected tools/gate/** refusal, got %q", detail)
		}
	})

	t.Run("non-mechanic seat is not restricted by MechanicBoundaryViolation", func(t *testing.T) {
		dir, base := initMechanicBoundaryRepo(t, map[string]string{
			"tools/gate/checks/example.json": `{"id":"example"}` + "\n",
		})
		head := commitMechanicChange(t, dir, map[string]string{
			"tools/gate/checks/example.json": `{"id":"example","v":2}` + "\n",
		})
		detail, err := MechanicBoundaryViolation(context.Background(), MechanicBoundaryRequest{
			Seat: "build", Worktree: dir, BaseSHA: base, HeadSHA: head,
		})
		if err != nil || detail != "" {
			t.Fatalf("expected build seat to pass, got detail=%q err=%v", detail, err)
		}
	})
}

func TestMechanicBoundaryViolationTomlDocsSkipsAndBudgets(t *testing.T) {
	t.Parallel()
	baseToml := `[gate]
disabled_tests = ["TestX"]

[candidate_size]
warn_lines = 200

[review]
enabled = true

[mechanic]
max_concurrent = 1
`
	t.Run("refuses .tillr.toml [gate], [candidate_size], [review] and disabled_tests additions", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			updated string
			want    string
		}{
			{
				name:    "gate disabled_tests addition",
				updated: strings.Replace(baseToml, `["TestX"]`, `["TestX", "TestY"]`, 1),
				want:    "[gate]",
			},
			{
				name:    "candidate_size edit",
				updated: strings.Replace(baseToml, "warn_lines = 200", "warn_lines = 500", 1),
				want:    "[candidate_size]",
			},
			{
				name:    "review edit",
				updated: strings.Replace(baseToml, "enabled = true", "enabled = false", 1),
				want:    "[review]",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir, base := initMechanicBoundaryRepo(t, map[string]string{".tillr.toml": baseToml})
				head := commitMechanicChange(t, dir, map[string]string{".tillr.toml": tc.updated})
				detail, err := MechanicBoundaryViolation(context.Background(), MechanicBoundaryRequest{
					Seat: "mechanic", Worktree: dir, BaseSHA: base, HeadSHA: head,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !strings.Contains(detail, tc.want) {
					t.Fatalf("expected refusal naming %s, got %q", tc.want, detail)
				}
			})
		}
	})

	baseDoc := `# Example Design

## Open Questions

1. **OQ-EX1: Which option?**

**Answer:**

> _(empty)_

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| R-EX1 | **Owner ruling:** Keep X. | 2026-11-27, owner | §1 | Yes |
| D-EX2 | Designer choice. | 2026-11-27, designer | §2 | No |
`
	t.Run("refuses editing owner row in Decision Ledger", func(t *testing.T) {
		dir, base := initMechanicBoundaryRepo(t, map[string]string{"docs/design/example.md": baseDoc})
		head := commitMechanicChange(t, dir, map[string]string{
			"docs/design/example.md": strings.Replace(baseDoc, "Keep X.", "Drop X.", 1),
		})
		detail, err := MechanicBoundaryViolation(context.Background(), MechanicBoundaryRequest{
			Seat: "mechanic", Worktree: dir, BaseSHA: base, HeadSHA: head,
		})
		if err != nil || !strings.Contains(detail, "owner rows in Decision Ledger") {
			t.Fatalf("expected owner ledger refusal, got detail=%q err=%v", detail, err)
		}
	})

	t.Run("refuses editing Answer block under OQ-*", func(t *testing.T) {
		dir, base := initMechanicBoundaryRepo(t, map[string]string{"docs/design/example.md": baseDoc})
		head := commitMechanicChange(t, dir, map[string]string{
			"docs/design/example.md": strings.Replace(baseDoc, "> _(empty)_", "> Option A", 1),
		})
		detail, err := MechanicBoundaryViolation(context.Background(), MechanicBoundaryRequest{
			Seat: "mechanic", Worktree: dir, BaseSHA: base, HeadSHA: head,
		})
		if err != nil || !strings.Contains(detail, "Answer: block under OQ-EX1") {
			t.Fatalf("expected OQ Answer refusal, got detail=%q err=%v", detail, err)
		}
	})

	t.Run("refuses adding test-skip directives", func(t *testing.T) {
		dir, base := initMechanicBoundaryRepo(t, map[string]string{
			"pkg/foo_test.go": "package pkg\nimport \"testing\"\nfunc TestFoo(t *testing.T) {\n}\n",
		})
		head := commitMechanicChange(t, dir, map[string]string{
			"pkg/foo_test.go": "package pkg\nimport \"testing\"\nfunc TestFoo(t *testing.T) {\n\tt.Skip(\"flaky\")\n}\n",
		})
		detail, err := MechanicBoundaryViolation(context.Background(), MechanicBoundaryRequest{
			Seat: "mechanic", Worktree: dir, BaseSHA: base, HeadSHA: head,
		})
		if err != nil || !strings.Contains(detail, "test-skip directive") {
			t.Fatalf("expected test-skip refusal, got detail=%q err=%v", detail, err)
		}
	})

	t.Run("refuses increasing gate budget constants", func(t *testing.T) {
		dir, base := initMechanicBoundaryRepo(t, map[string]string{
			"pkg/limits.ts": "const tsSizeRefuseLines = 500;\n",
		})
		head := commitMechanicChange(t, dir, map[string]string{
			"pkg/limits.ts": "const tsSizeRefuseLines = 900;\n",
		})
		detail, err := MechanicBoundaryViolation(context.Background(), MechanicBoundaryRequest{
			Seat: "mechanic", Worktree: dir, BaseSHA: base, HeadSHA: head,
		})
		if err != nil || !strings.Contains(detail, "tsSizeRefuseLines") {
			t.Fatalf("expected budget increase refusal, got detail=%q err=%v", detail, err)
		}
	})
}
