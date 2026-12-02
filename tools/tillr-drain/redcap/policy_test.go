package redcap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePolicyFile(t *testing.T, root, raw string) {
	t.Helper()
	p := filepath.Join(root, "config", "tillr", "gate-policy.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadGatePolicyTestBudgetsAbsentAndValid(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p, absent, err := ReadGatePolicy(root)
	if err != nil || !absent || p.TestBudgets.Present {
		t.Fatalf("absent: p=%+v absent=%v err=%v", p, absent, err)
	}
	if p.TestBudgets.TopSlowestTests != 10 || p.TestBudgets.Drift.WindowRuns != 10 || p.TestBudgets.Drift.MinOverTargetRuns != 3 {
		t.Fatalf("absent defaults: %+v", p.TestBudgets)
	}

	writePolicyFile(t, root, `{
		"landing_strategy": "after-merge",
		"test_budgets": {
			"top_slowest_tests": 15,
			"checks": {
				"*": {"cpu_budget_ms": 20000, "wall_target_ms": 30000},
				"go-affected": {"cpu_budget_ms": 10000}
			},
			"structural": {
				"forbid_explicit_sleep": {"mode": "block"},
				"forbid_redundant_builds": {"mode": "block", "max_builds_per_package": 1},
				"require_parallel_tests": {"packages": ["tools/tillr-gate/"]}
			},
			"drift": {"file_maintenance_item": true, "window_runs": 8, "min_over_target_runs": 2}
		}
	}`)
	p2, absent2, err := ReadGatePolicy(root)
	if err != nil || absent2 || !p2.TestBudgets.Present {
		t.Fatalf("valid: p=%+v absent=%v err=%v", p2, absent2, err)
	}
	if p2.TestBudgets.TopSlowestTests != 15 {
		t.Fatalf("TopSlowestTests = %d, want 15", p2.TestBudgets.TopSlowestTests)
	}
	cb := p2.TestBudgets.ResolveCheck("go-affected")
	if cb.CPUBudgetMS == nil || *cb.CPUBudgetMS != 10000 || cb.WallTargetMS == nil || *cb.WallTargetMS != 30000 {
		t.Fatalf("ResolveCheck(go-affected) = %+v", cb)
	}
	if p2.TestBudgets.Structural.RequireParallelTests.Mode != "profile" {
		t.Fatalf("require_parallel_tests default mode = %q, want profile", p2.TestBudgets.Structural.RequireParallelTests.Mode)
	}
	if !p2.TestBudgets.Drift.FileMaintenanceItem || p2.TestBudgets.Drift.WindowRuns != 8 || p2.TestBudgets.Drift.MinOverTargetRuns != 2 {
		t.Fatalf("drift = %+v", p2.TestBudgets.Drift)
	}
}

func TestReadGatePolicyTestBudgetsRejectsInvalid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"null", `{"test_budgets":null}`, "test_budgets=null"},
		{"non-positive ms", `{"test_budgets":{"checks":{"*":{"cpu_budget_ms":0}}}}`, "positive integer"},
		{"invalid mode", `{"test_budgets":{"structural":{"forbid_explicit_sleep":{"mode":"bad"}}}}`, "off, profile, or block"},
		{"min > window", `{"test_budgets":{"drift":{"window_runs":3,"min_over_target_runs":4}}}`, "min_over_target_runs"},
		{"cpu_block_multiplier", `{"test_budgets":{"cpu_block_multiplier":1.5}}`, "cpu_block_multiplier"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writePolicyFile(t, root, tc.raw)
			_, _, err := ReadGatePolicy(root)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want substring %q", err, tc.want)
			}
		})
	}
}
