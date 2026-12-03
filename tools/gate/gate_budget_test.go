package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

var (
	testBinDirsMu sync.Mutex
	testBinDirs   []string

	repoGateBuildOnce sync.Once
	repoGateBinPath   string
	repoGateBuildErr  error
)

func registerTestBinDir(dir string) {
	testBinDirsMu.Lock()
	testBinDirs = append(testBinDirs, dir)
	testBinDirsMu.Unlock()
}

func cleanupTestBinaries() {
	testBinDirsMu.Lock()
	dirs := append([]string(nil), testBinDirs...)
	testBinDirs = nil
	testBinDirsMu.Unlock()
	for _, dir := range dirs {
		_ = os.RemoveAll(dir)
	}
}

func buildRepoGateForTest(t *testing.T) string {
	t.Helper()
	loadTestContext(t)
	repoGateBuildOnce.Do(func() {
		self, err := os.Executable()
		if err != nil {
			repoGateBuildErr = fmt.Errorf("os.Executable: %w", err)
			return
		}
		var dir string
		dir, repoGateBuildErr = os.MkdirTemp("", "repo-gate-test-*")
		if repoGateBuildErr != nil {
			return
		}
		registerTestBinDir(dir)
		bin := filepath.Join(dir, "repo-gate")
		wrapper := "#!/bin/sh\nREPO_GATE_TEST_AS_MAIN=1 exec " + shellSingleQuote(self) + " \"$@\"\n"
		if err := os.WriteFile(bin, []byte(wrapper), 0o755); err != nil {
			repoGateBuildErr = fmt.Errorf("write repo-gate wrapper: %w", err)
			return
		}
		repoGateBinPath = bin
	})
	if repoGateBuildErr != nil {
		t.Fatal(repoGateBuildErr)
	}
	return repoGateBinPath
}

func invokeGateBudgetFixture(t *testing.T, bin string, budgets []struct {
	name string
	tier string
	cost int
}) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	for _, b := range budgets {
		decl := map[string]any{
			"id":      b.name,
			"label":   b.name,
			"command": []string{"true"},
			"scope":   "tree",
			"tier":    b.tier,
		}
		if b.tier == "fast" {
			decl["budget_ms"] = b.cost
		} else {
			decl["timeout_ms"] = b.cost
		}
		raw, _ := json.Marshal(decl)
		if err := os.WriteFile(filepath.Join(dir, b.name+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "program.py"), []byte("not JSON"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "gate-budget", dir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	return code, stdout.String(), stderr.String()
}

func TestGateBudgetPassesAt9000(t *testing.T) {
	t.Parallel()
	bin := buildRepoGateForTest(t)
	code, out, errOut := invokeGateBudgetFixture(t, bin, []struct {
		name string
		tier string
		cost int
	}{
		{"one", "fast", 4000},
		{"two", "fast", 5000},
		{"slow", "heavy", 90001},
	})
	if code != 0 || !strings.Contains(out, "9000") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestGateBudgetFailsWhenAddedCheckExceeds9000(t *testing.T) {
	t.Parallel()
	bin := buildRepoGateForTest(t)
	code, out, errOut := invokeGateBudgetFixture(t, bin, []struct {
		name string
		tier string
		cost int
	}{
		{"one", "fast", 4000},
		{"two", "fast", 5000},
		{"added", "fast", 1},
	})
	if code != 1 || !strings.Contains(out, "9001") || !strings.Contains(out, "9000") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestGateBudgetEveryFastTimeoutIsRefused(t *testing.T) {
	t.Parallel()
	bin := buildRepoGateForTest(t)
	cases := []struct {
		timeout any
		code    int
	}{
		{nil, 0},
		{1000, 1},
		{5000, 1},
		{9000, 1},
		{999, 1},
		{9001, 1},
		{600000, 1},
		{0, 1},
		{true, 1},
		{"5000", 1},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		decl := map[string]any{"id": "ceiling", "tier": "fast", "budget_ms": 1000}
		if tc.timeout != nil {
			decl["timeout_ms"] = tc.timeout
		}
		raw, _ := json.Marshal(decl)
		if err := os.WriteFile(filepath.Join(dir, "ceiling.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin, "gate-budget", dir)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		if code != tc.code {
			t.Fatalf("timeout=%v: code=%d want=%d out=%s err=%s", tc.timeout, code, tc.code, stdout.String(), stderr.String())
		}
		if tc.code != 0 && (!strings.Contains(stdout.String()+stderr.String(), "ceiling.json") || !strings.Contains(stdout.String()+stderr.String(), "timeout_ms")) {
			t.Fatalf("timeout=%v: expected ceiling.json and timeout_ms in output", tc.timeout)
		}
	}
}

func TestGateBudgetInvalidCostIsNotZeroBudget(t *testing.T) {
	t.Parallel()
	bin := buildRepoGateForTest(t)
	for _, val := range []any{nil, 0, -1, true, 1.5, "100"} {
		dir := t.TempDir()
		decl := map[string]any{"id": "bad", "tier": "fast", "budget_ms": val}
		raw, _ := json.Marshal(decl)
		if err := os.WriteFile(filepath.Join(dir, "invalid.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin, "gate-budget", dir)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		if code != 4 || !strings.Contains(stderr.String(), "invalid.json") || !strings.Contains(stderr.String(), "budget_ms") {
			t.Fatalf("val=%v: code=%d out=%s err=%s", val, code, stdout.String(), stderr.String())
		}
	}
}

func TestGateBudgetDoesNotReadAClock(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "gate_budget.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range file.Imports {
		if strings.Trim(imp.Path.Value, `"`) == "time" {
			t.Fatalf("gate_budget.go imports time; budget admission must not read a clock")
		}
	}
}

func runGateBudgetInRepo(t *testing.T, bin string, checks []string, policyJSON string) (int, string) {
	t.Helper()
	repo := t.TempDir()
	checksDir := filepath.Join(repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range checks {
		decl, _ := json.Marshal(map[string]any{
			"id": id, "label": id, "command": []string{"true"}, "scope": "tree", "tier": "fast", "budget_ms": 100,
		})
		if err := os.WriteFile(filepath.Join(checksDir, id+".json"), decl, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	policyDir := filepath.Join(repo, "config", "tillr")
	if err := os.MkdirAll(policyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(policyDir, "gate-policy.json"), []byte(policyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "gate-budget", checksDir)
	cmd.Dir = repo
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	return code, string(out)
}

func TestGateBudgetRejectsUnknownTestBudgetCheckKey(t *testing.T) {
	t.Parallel()
	bin := buildRepoGateForTest(t)
	code, out := runGateBudgetInRepo(t, bin, []string{"go-affected", "go-vet"}, `{
		"test_budgets": {
			"checks": {
				"*": {"cpu_budget_ms": 10000},
				"go-afected": {"cpu_budget_ms": 5000}
			}
		}
	}`)
	if code != 1 || !strings.Contains(out, "go-afected") || !strings.Contains(out, "does not match any declared check ID") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestGateBudgetAcceptsWildcardAndDeclaredCheckKeys(t *testing.T) {
	t.Parallel()
	bin := buildRepoGateForTest(t)
	code, out := runGateBudgetInRepo(t, bin, []string{"go-affected", "go-vet"}, `{
		"test_budgets": {
			"checks": {
				"*": {"cpu_budget_ms": 10000, "wall_target_ms": 20000},
				"go-affected": {"cpu_budget_ms": 5000}
			}
		}
	}`)
	if code != 0 {
		t.Fatalf("code=%d out=%s", code, out)
	}
}
