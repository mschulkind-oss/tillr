package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	for _, overBudgetCheck := range []string{
		"go-test-tillr",
		"go-test-tillr-drain",
		"go-test-tillr-gate",
		"go-test-tillr-item",
	} {
		if !checkExceedsPreGateBudget(policy, overBudgetCheck) {
			t.Fatalf("expected checkExceedsPreGateBudget(policy, %q) to be true", overBudgetCheck)
		}
	}

	t.Run("documents_parallel_contention_budget", func(t *testing.T) {
		docBudget := policy.ResolveCheck("documents")
		if docBudget.CPUBudgetMS == nil || *docBudget.CPUBudgetMS != 2000 {
			t.Fatalf("documents cpu_budget_ms = %v, want 2000", docBudget.CPUBudgetMS)
		}
		if docBudget.WallTargetMS == nil || *docBudget.WallTargetMS < 6500 {
			t.Fatalf("documents wall_target_ms = %v, want >= 6500 for parallel lane contention", docBudget.WallTargetMS)
		}
		wallMS := int64(6300)
		profile := BuildSlownessProfile(VerdictPayload{
			VerdictID: "verdict-docs",
			Result:    ResultPass,
			Checks: []VerdictCheck{
				{
					CheckID:    "documents",
					Execution:  executionRan,
					Result:     ResultPass,
					WallMS:     &wallMS,
					DurationMS: wallMS,
					CPUTimeMS:  988,
					CPUSource:  "kernel task-clock counter",
				},
			},
		}, "run-docs", policy, nil, time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
		if len(profile.Checks) != 1 {
			t.Fatalf("len(profile.Checks) = %d, want 1", len(profile.Checks))
		}
		b := profile.Checks[0].Budget
		if b.OverCPUBudgetMS == nil || *b.OverCPUBudgetMS != 0 {
			t.Fatalf("documents over_cpu_budget_ms = %v, want 0", b.OverCPUBudgetMS)
		}
		if b.OverWallTargetMS == nil || *b.OverWallTargetMS != 0 {
			t.Fatalf("documents over_wall_target_ms = %v, want 0", b.OverWallTargetMS)
		}
	})
}
