package testbudgets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAbsentAndDefaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p, absent, err := ReadRepo(dir)
	if err != nil {
		t.Fatalf("absent file: %v", err)
	}
	if !absent || p.Present {
		t.Fatalf("want absent=true Present=false, got absent=%v Present=%v", absent, p.Present)
	}
	if p.TopSlowestTests != 10 {
		t.Fatalf("TopSlowestTests = %d, want 10", p.TopSlowestTests)
	}
	if p.Structural.ForbidExplicitSleep.Mode != "off" ||
		p.Structural.ForbidRedundantBuilds.Mode != "off" ||
		p.Structural.RequireParallelTests.Mode != "off" {
		t.Fatalf("absent structural modes = %+v, want all off", p.Structural)
	}
	if p.Drift.FileMaintenanceItem || p.Drift.WindowRuns != 10 || p.Drift.MinOverTargetRuns != 3 {
		t.Fatalf("absent drift = %+v", p.Drift)
	}

	// Present file without test_budgets key.
	p2, err := ParseGatePolicyBytes([]byte(`{"landing_strategy":"after-merge"}`), "gate-policy.json")
	if err != nil {
		t.Fatalf("no test_budgets key: %v", err)
	}
	if p2.Present {
		t.Fatalf("want Present=false when test_budgets omitted")
	}

	// Present test_budgets: {} defaults require_parallel_tests to "profile" per OQ-TB2.
	p3, err := ParseGatePolicyBytes([]byte(`{"test_budgets":{}}`), "gate-policy.json")
	if err != nil {
		t.Fatalf("empty test_budgets: %v", err)
	}
	if !p3.Present {
		t.Fatalf("want Present=true")
	}
	if p3.Structural.RequireParallelTests.Mode != "profile" {
		t.Fatalf("require_parallel_tests mode = %q, want profile", p3.Structural.RequireParallelTests.Mode)
	}
	if p3.Structural.ForbidExplicitSleep.Mode != "off" || p3.Structural.ForbidRedundantBuilds.Mode != "off" {
		t.Fatalf("other structural modes = %+v, want off", p3.Structural)
	}
}

func TestWildcardFallbackFieldByField(t *testing.T) {
	t.Parallel()
	raw := []byte(`{
		"test_budgets": {
			"top_slowest_tests": 250,
			"checks": {
				"*": {"cpu_budget_ms": 30000, "wall_target_ms": 60000},
				"go-affected": {"cpu_budget_ms": 15000},
				"go-vet": {"wall_target_ms": 5000}
			}
		}
	}`)
	p, err := ParseGatePolicyBytes(raw, "gate-policy.json")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if p.TopSlowestTests != 100 {
		t.Fatalf("TopSlowestTests = %d, want clamped 100", p.TopSlowestTests)
	}
	ga := p.ResolveCheck("go-affected")
	if ga.CPUBudgetMS == nil || *ga.CPUBudgetMS != 15000 {
		t.Fatalf("go-affected cpu_budget_ms = %v, want 15000", ga.CPUBudgetMS)
	}
	if ga.WallTargetMS == nil || *ga.WallTargetMS != 60000 {
		t.Fatalf("go-affected wall_target_ms = %v, want 60000 from *", ga.WallTargetMS)
	}
	gv := p.ResolveCheck("go-vet")
	if gv.CPUBudgetMS == nil || *gv.CPUBudgetMS != 30000 {
		t.Fatalf("go-vet cpu_budget_ms = %v, want 30000 from *", gv.CPUBudgetMS)
	}
	if gv.WallTargetMS == nil || *gv.WallTargetMS != 5000 {
		t.Fatalf("go-vet wall_target_ms = %v, want 5000", gv.WallTargetMS)
	}
	other := p.ResolveCheck("other-check")
	if other.CPUBudgetMS == nil || *other.CPUBudgetMS != 30000 || other.WallTargetMS == nil || *other.WallTargetMS != 60000 {
		t.Fatalf("other-check = %+v, want wildcard values", other)
	}
}

func TestRejectsInvalidValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"null test_budgets", `{"test_budgets":null}`, "test_budgets=null"},
		{"null checks", `{"test_budgets":{"checks":null}}`, "checks=null"},
		{"null check entry", `{"test_budgets":{"checks":{"go-vet":null}}}`, "checks.go-vet=null"},
		{"null cpu_budget_ms", `{"test_budgets":{"checks":{"go-vet":{"cpu_budget_ms":null}}}}`, "cpu_budget_ms=null"},
		{"zero cpu_budget_ms", `{"test_budgets":{"checks":{"go-vet":{"cpu_budget_ms":0}}}}`, "positive integer"},
		{"negative wall_target_ms", `{"test_budgets":{"checks":{"go-vet":{"wall_target_ms":-5}}}}`, "positive integer"},
		{"float cpu_budget_ms", `{"test_budgets":{"checks":{"go-vet":{"cpu_budget_ms":1.5}}}}`, "positive integer"},
		{"invalid mode", `{"test_budgets":{"structural":{"forbid_explicit_sleep":{"mode":"warn"}}}}`, "off, profile, or block"},
		{"null mode", `{"test_budgets":{"structural":{"require_parallel_tests":{"mode":null}}}}`, "mode=null"},
		{"null structural", `{"test_budgets":{"structural":null}}`, "structural=null"},
		{"null drift", `{"test_budgets":{"drift":null}}`, "drift=null"},
		{"min > window", `{"test_budgets":{"drift":{"window_runs":5,"min_over_target_runs":6}}}`, "min_over_target_runs (6) must be <= window_runs (5)"},
		{"cpu_block_multiplier top", `{"test_budgets":{"cpu_block_multiplier":2}}`, "cpu_block_multiplier"},
		{"cpu_block_multiplier check", `{"test_budgets":{"checks":{"*":{"cpu_block_multiplier":2}}}}`, "cpu_block_multiplier"},
		{"null packages", `{"test_budgets":{"structural":{"require_parallel_tests":{"packages":null}}}}`, "packages=null"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseGatePolicyBytes([]byte(tc.raw), "gate-policy.json")
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.raw)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

func TestReadRepoFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "tillr", "gate-policy.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"test_budgets":{"structural":{"forbid_explicit_sleep":{"mode":"block"}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p, absent, err := ReadRepo(dir)
	if err != nil || absent || !p.Present {
		t.Fatalf("ReadRepo: p=%+v absent=%v err=%v", p, absent, err)
	}
	if p.Structural.ForbidExplicitSleep.Mode != "block" {
		t.Fatalf("ForbidExplicitSleep.Mode = %q, want block", p.Structural.ForbidExplicitSleep.Mode)
	}
}
