package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadTestBudgetsPolicy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p, absent, err := ReadTestBudgetsPolicy(root)
	if err != nil || !absent || p.Present {
		t.Fatalf("absent: p=%+v absent=%v err=%v", p, absent, err)
	}

	policyPath := filepath.Join(root, "config", "tillr", "gate-policy.json")
	if err := os.MkdirAll(filepath.Dir(policyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policyPath, []byte(`{
		"test_budgets": {
			"checks": {
				"*": {"cpu_budget_ms": 10000, "wall_target_ms": 20000},
				"go-affected": {"wall_target_ms": 15000}
			}
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p2, absent2, err := ReadTestBudgetsPolicy(root)
	if err != nil || absent2 || !p2.Present {
		t.Fatalf("valid: p=%+v absent=%v err=%v", p2, absent2, err)
	}
	ga := p2.ResolveCheck("go-affected")
	if ga.CPUBudgetMS == nil || *ga.CPUBudgetMS != 10000 || ga.WallTargetMS == nil || *ga.WallTargetMS != 15000 {
		t.Fatalf("ResolveCheck(go-affected) = %+v", ga)
	}

	if err := os.WriteFile(policyPath, []byte(`{"test_budgets":{"cpu_block_multiplier":2}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadTestBudgetsPolicy(root); err == nil || !strings.Contains(err.Error(), "cpu_block_multiplier") {
		t.Fatalf("expected cpu_block_multiplier error, got %v", err)
	}
}

func TestReadHeavyCadencePolicy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p, absent, err := ReadHeavyCadencePolicy(root)
	if err != nil || !absent || p.Present {
		t.Fatalf("absent: p=%+v absent=%v err=%v", p, absent, err)
	}

	policyPath := filepath.Join(root, "config", "tillr", "gate-policy.json")
	if err := os.MkdirAll(filepath.Dir(policyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policyPath, []byte(`{
		"heavy_cadence": {
			"interval_minutes": 45,
			"commit_threshold": 4
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p2, absent2, err := ReadHeavyCadencePolicy(root)
	if err != nil || absent2 || !p2.Present || !p2.Enabled() {
		t.Fatalf("valid: p=%+v absent=%v err=%v", p2, absent2, err)
	}
	if p2.IntervalMinutes != 45 || p2.CommitThreshold != 4 || !p2.DecoupleTrunk {
		t.Fatalf("parsed = %+v", p2)
	}
}

func TestCheckExceedsPreGateBudgetRepoPolicy(t *testing.T) {
	t.Parallel()
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	policy, absent, err := ReadTestBudgetsPolicy(repoRoot)
	if err != nil || absent || !policy.Present {
		t.Fatalf("ReadTestBudgetsPolicy: policy=%+v absent=%v err=%v", policy, absent, err)
	}
	if !checkExceedsPreGateBudget(policy, "go-test-tillr") {
		t.Fatalf("expected checkExceedsPreGateBudget(policy, %q) to be true", "go-test-tillr")
	}
	if !checkExceedsPreGateBudget(policy, "go-test-tillr-drain") {
		t.Fatalf("expected checkExceedsPreGateBudget(policy, %q) to be true", "go-test-tillr-drain")
	}
}
