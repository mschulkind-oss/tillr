package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// gitLeanCharterPath is the shipped git-lean charter definition, relative to this package.
const gitLeanCharterPath = "../../config/tillr/charters/git-lean/definition.json"

// gitLeanStore opens a fresh temporary store and initializes it with the shipped git-lean charter.
func gitLeanStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	raw, err := os.ReadFile(gitLeanCharterPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := definition.Set(ctx, s, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestShippedRulesLintCleanAgainstGitLeanCharter(t *testing.T) {
	ctx := context.Background()
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) == 0 {
		t.Fatal("no shipped rules loaded from rules/")
	}

	policies, err := filepath.Glob(filepath.Join("..", "..", "config", "tillr", "backend-policy*.json"))
	if err != nil || len(policies) == 0 {
		t.Fatalf("glob policies: %v (len=%d)", err, len(policies))
	}
	slices.Sort(policies)
	report, err := watch.LintWithReport(ctx, watch.LintOptions{
		Root:           filepath.Join("..", ".."),
		CharterPath:    gitLeanCharterPath,
		PolicyPaths:    policies,
		RulesPath:      "rules",
		NoShippedRules: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("git-lean lint findings: %v", report.Findings)
	}
	lintedIDs := map[string]bool{}
	for _, r := range report.Rules {
		lintedIDs[r.ID] = true
	}
	for _, r := range rules {
		if !lintedIDs[r.ID] {
			t.Errorf("shipped rule %s was not linted", r.ID)
		}
	}
}

// emptyGitRoot is a fresh repository with its own gate ledger, so the result
// does not depend on the live checkout's check-watermarks.json.
func emptyGitRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return root
}

func TestShippedRulesEvaluateCleanOnEmptyGitLeanStore(t *testing.T) {
	ctx := context.Background()
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	s := gitLeanStore(t)

	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: rules, Root: emptyGitRoot(t), Clock: func() time.Time { return now }}
	results, err := e.EvaluateRules(ctx)
	if err != nil {
		t.Fatalf("evaluate shipped rules on git-lean store: %v", err)
	}
	if len(results) != len(rules) {
		t.Fatalf("got %d rule results, want %d", len(results), len(rules))
	}
	for _, r := range results {
		if d := r.Diagnostic(); d != "" && r.OutOfScope == "" {
			t.Errorf("rule %s evaluation diagnostic: %s", r.ID, d)
		}
	}

	var opened int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'watch.alert.opened'`).Scan(&opened)
	}); err != nil {
		t.Fatal(err)
	}
	if opened != 0 {
		t.Fatalf("empty git-lean store opened %d alerts, want 0", opened)
	}
}

func TestGitLeanCharterLintRejectsUnknownCharterOperand(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	rulesDir := filepath.Join(dir, "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Derive the negative control from a shipped rule so only the charter operand differs.
	template, err := os.ReadFile(filepath.Join("rules", "drain-resolved-elsewhere-after-run.toml"))
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(template), `item.state == "resolved-elsewhere" and not`, `item.state == charter.bogus and not`, 1)
	bad = strings.Replace(bad, `id = "drain-resolved-elsewhere-after-run"`, `id = "unknown-charter-operand"`, 1)
	if !strings.Contains(bad, "charter.bogus") {
		t.Fatal("negative control template no longer contains the expected match clause")
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "unknown-charter-operand.toml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := watch.LintWithReport(ctx, watch.LintOptions{
		Root:           dir,
		CharterPath:    gitLeanCharterPath,
		RulesPath:      rulesDir,
		NoShippedRules: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, f := range report.Findings {
		out.WriteString(f.String() + "\n")
	}
	if !strings.Contains(out.String(), "unknown charter operand charter.bogus") {
		t.Fatalf("want charter lint to reject charter.bogus, got findings:\n%s", out.String())
	}
}
