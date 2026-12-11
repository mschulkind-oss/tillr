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

func TestReadGatePolicyRedCapDefaultsAndValidation(t *testing.T) {
	t.Parallel()
	// Absent file defaults red_cap to disabled (false, 0, 0).
	root := t.TempDir()
	p, absent, err := ReadGatePolicy(root)
	if err != nil || !absent {
		t.Fatalf("absent: p=%+v absent=%v err=%v", p, absent, err)
	}
	if p.RedCap.Enabled || p.RedCap.Landings != 0 || p.RedCap.Minutes != 0 {
		t.Fatalf("absent red_cap defaults = %+v, want {false 0 0}", p.RedCap)
	}

	// Omitted red_cap key defaults to disabled (false, 0, 0).
	writePolicyFile(t, root, `{"landing_strategy":"after-merge"}`)
	p, absent, err = ReadGatePolicy(root)
	if err != nil || absent {
		t.Fatalf("omitted: p=%+v absent=%v err=%v", p, absent, err)
	}
	if p.RedCap.Enabled || p.RedCap.Landings != 0 || p.RedCap.Minutes != 0 {
		t.Fatalf("omitted red_cap defaults = %+v, want {false 0 0}", p.RedCap)
	}

	// Valid configurations.
	writePolicyFile(t, root, `{"red_cap":{"enabled":false,"landings":5,"minutes":30}}`)
	p, _, err = ReadGatePolicy(root)
	if err != nil || p.RedCap.Enabled || p.RedCap.Landings != 5 || p.RedCap.Minutes != 30 {
		t.Fatalf("disabled with bounds: p=%+v err=%v", p.RedCap, err)
	}

	writePolicyFile(t, root, `{"red_cap":{"enabled":true,"landings":3}}`)
	p, _, err = ReadGatePolicy(root)
	if err != nil || !p.RedCap.Enabled || p.RedCap.Landings != 3 || p.RedCap.Minutes != 0 {
		t.Fatalf("enabled landings only: p=%+v err=%v", p.RedCap, err)
	}

	writePolicyFile(t, root, `{"red_cap":{"enabled":true,"minutes":15}}`)
	p, _, err = ReadGatePolicy(root)
	if err != nil || !p.RedCap.Enabled || p.RedCap.Landings != 0 || p.RedCap.Minutes != 15 {
		t.Fatalf("enabled minutes only: p=%+v err=%v", p.RedCap, err)
	}

	// Invalid configurations.
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"null red_cap", `{"red_cap":null}`, "red_cap=null"},
		{"non-object red_cap", `{"red_cap":true}`, "JSON object"},
		{"null enabled", `{"red_cap":{"enabled":null,"landings":1}}`, "red_cap.enabled=null"},
		{"null landings", `{"red_cap":{"landings":null}}`, "red_cap.landings=null"},
		{"null minutes", `{"red_cap":{"minutes":null}}`, "red_cap.minutes=null"},
		{"negative landings", `{"red_cap":{"landings":-1}}`, "non-negative integer"},
		{"negative minutes", `{"red_cap":{"minutes":-5}}`, "non-negative integer"},
		{"enabled both zero", `{"red_cap":{"enabled":true,"landings":0,"minutes":0}}`, "requires red_cap.landings > 0 or red_cap.minutes > 0"},
		{"enabled omitted bounds", `{"red_cap":{"enabled":true}}`, "requires red_cap.landings > 0 or red_cap.minutes > 0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writePolicyFile(t, dir, tc.raw)
			_, _, err := ReadGatePolicy(dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want substring %q", err, tc.want)
			}
		})
	}
}
