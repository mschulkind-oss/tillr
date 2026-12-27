package gatepolicy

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
			"pre_gate_budget_ms": 120000,
			"post_merge_packages": ["github.com/mschulkind-oss/tillr/scenario"],
			"post_merge_tests": {
				"github.com/mschulkind-oss/tillr-drain": ["TestLoopRunsItemInItemWorktreeWithoutStagingPoolLanes"]
			},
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
			"drift": {"file_maintenance_item": true, "window_runs": 8, "min_over_target_runs": 2, "throttle_over_budget_packages": true}
		}
	}`)
	p2, absent2, err := ReadGatePolicy(root)
	if err != nil || absent2 || !p2.TestBudgets.Present {
		t.Fatalf("valid: p=%+v absent=%v err=%v", p2, absent2, err)
	}
	if p2.TestBudgets.PreGateBudgetMS == nil || *p2.TestBudgets.PreGateBudgetMS != 120000 {
		t.Fatalf("PreGateBudgetMS = %v, want 120000", p2.TestBudgets.PreGateBudgetMS)
	}
	if !p2.TestBudgets.IsPostMergePackage("github.com/mschulkind-oss/tillr/scenario") || p2.TestBudgets.IsPostMergePackage("github.com/mschulkind-oss/tillr-gate") {
		t.Fatalf("PostMergePackages = %v", p2.TestBudgets.PostMergePackages)
	}
	pmt := p2.TestBudgets.PostMergeTestMap()
	if !pmt["github.com/mschulkind-oss/tillr-drain"]["TestLoopRunsItemInItemWorktreeWithoutStagingPoolLanes"] {
		t.Fatalf("PostMergeTestMap = %v", pmt)
	}
	if !p2.TestBudgets.Drift.ThrottleOverBudgetPackages {
		t.Fatalf("ThrottleOverBudgetPackages = false, want true")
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
		{"pre_gate_budget_ms zero", `{"test_budgets":{"pre_gate_budget_ms":0}}`, "positive integer"},
		{"post_merge_packages null", `{"test_budgets":{"post_merge_packages":null}}`, "string array"},
		{"post_merge_tests null", `{"test_budgets":{"post_merge_tests":null}}`, "JSON object"},
		{"post_merge_tests bad value", `{"test_budgets":{"post_merge_tests":{"pkg":123}}}`, "string array"},
		{"throttle non-bool", `{"test_budgets":{"drift":{"throttle_over_budget_packages":"yes"}}}`, "boolean"},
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

// TestReadGatePolicyIgnoresRedCapKey: a gate-policy.json written before the red cap was
// removed still loads, and its other settings read as they always did.
func TestReadGatePolicyIgnoresRedCapKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
	}{
		{"enabled with bounds", `{"landing_strategy":"after-merge","budget_ms":500,"lane_base":"tip","red_cap":{"enabled":true,"landings":20,"minutes":60}}`},
		{"disabled with bounds", `{"landing_strategy":"after-merge","budget_ms":500,"lane_base":"tip","red_cap":{"enabled":false,"landings":5,"minutes":30}}`},
		{"non-object", `{"landing_strategy":"after-merge","budget_ms":500,"lane_base":"tip","red_cap":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writePolicyFile(t, dir, tc.raw)
			p, absent, err := ReadGatePolicy(dir)
			if err != nil || absent {
				t.Fatalf("ReadGatePolicy = (absent=%v, err=%v), want a loaded policy", absent, err)
			}
			if p.LandingStrategy != "after-merge" || p.BudgetMS != 500 || p.LaneBase != "tip" {
				t.Fatalf("settings = %q %d %q, want after-merge 500 tip", p.LandingStrategy, p.BudgetMS, p.LaneBase)
			}
		})
	}
}
