package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBudgetDeclarationsPlanAndRunTheirOwnDirectory(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sourceTools := filepath.Join(root, "tools")
	source := filepath.Join(sourceTools, "gate", "checks")
	// Runs must use a fixture Git repository and its own store, never the owner's
	// common Git directory. Copy the programs beside their declarations.
	root = gitRepo(t)
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "gate-budget") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if entry.Name() == "gate-budget.json" {
			// Give the copied fixture generous wall-time headroom under concurrent
			// gate load while staying within the 9000ms fast-tier cap.
			var decl map[string]any
			if err := json.Unmarshal(raw, &decl); err != nil {
				t.Fatal(err)
			}
			decl["budget_ms"] = 5000
			if raw, err = json.MarshalIndent(decl, "", "  "); err != nil {
				t.Fatal(err)
			}
		}
		if entry.Name() == "gate-budget-test.json" {
			// Give the copied fixture generous wall-time headroom under concurrent
			// gate load (go test compile+run can exceed 10s wall time on <1s CPU).
			var decl map[string]any
			if err := json.Unmarshal(raw, &decl); err != nil {
				t.Fatal(err)
			}
			decl["timeout_ms"] = 60000
			if raw, err = json.MarshalIndent(decl, "", "  "); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gateDir := filepath.Join(root, "tools", "gate")
	gateEntries, err := os.ReadDir(filepath.Join("..", "gate"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range gateEntries {
		if entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("..", "gate", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if entry.Name() == "repo-gate" {
			mode = 0o755
		}
		if err := os.WriteFile(filepath.Join(gateDir, entry.Name()), raw, mode); err != nil {
			t.Fatal(err)
		}
	}
	// The copied tools/gate module uses local replacements for both modules.
	for _, module := range []string{"tillr", "tillr-gate"} {
		if err := os.Symlink(filepath.Join(sourceTools, module), filepath.Join(root, "tools", module)); err != nil {
			t.Fatal(err)
		}
	}
	git(t, root, "add", ".")
	git(t, root, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "checks")
	code, out := filePlan(t, dir, []string{"tools/gate/gate_budget.go"}, git(t, root, "rev-parse", "HEAD^{tree}"))
	if code != 0 {
		t.Fatalf("plan exit %d: %s", code, out)
	}
	checks := decodedFilePlan(t, out)
	if len(checks) != 2 {
		t.Fatalf("budget and its test not planned: %s", out)
	}
	wantReads := map[string][]any{
		"gate-budget":      {"tools/gate/checks/", "tools/tillr-gate/", "tools/tillr/"},
		"gate-budget-test": {"tools/gate/", "tools/tillr-gate/", "tools/tillr/"},
	}
	for _, check := range checks {
		id, _ := check["check_id"].(string)
		if reads, ok := wantReads[id]; !ok || !reflect.DeepEqual(check["reads"], reads) {
			t.Fatalf("unexpected budget check read scope: %v", check)
		}
		delete(wantReads, id)
	}
	planPath := filepath.Join(scratch(t, "budget-plan"), "plan.json")
	if err := os.WriteFile(planPath, out, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = run(t, "run", "--input", planPath, "--worktree", root, "--logs", filepath.Join(scratch(t, "budget-run"), "logs"))
	if code != 0 {
		t.Fatalf("run exit %d: %s", code, out)
	}
	code, out = filePlan(t, dir, []string{"unrelated/file"})
	if code != 0 {
		t.Fatalf("plan exit %d: %s", code, out)
	}
	checks = decodedFilePlan(t, out)
	if len(checks) != 1 || checks[0]["check_id"] != "gate-budget" {
		t.Fatalf("unrelated change selected budget test: %s", out)
	}
}
