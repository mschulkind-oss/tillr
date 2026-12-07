package drain

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
)

func TestOverBudgetThrottleHoldsOrdinaryItemsOnSlowPackage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	policyJSON := `{
  "test_budgets": {
    "pre_gate_budget_ms": 120000,
    "drift": {
      "file_maintenance_item": true,
      "window_runs": 10,
      "min_over_target_runs": 3,
      "throttle_over_budget_packages": true
    }
  }
}`
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "gate-policy.json"), []byte(policyJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	def, _ := definition.GitLanding()
	slowItem := itemRow{
		ItemID:  "slow-check-tillr-drain-drain",
		State:   StateInQueue,
		Allowed: []string{"tools/tillr-drain/drain/"},
	}
	ordinarySlowPkg := itemRow{
		ItemID:  "item-feature-in-drain",
		State:   StateInQueue,
		Allowed: []string{"tools/tillr-drain/drain/loop.go"},
	}
	ordinaryOtherPkg := itemRow{
		ItemID:  "item-feature-in-gate",
		State:   StateInQueue,
		Allowed: []string{"tools/tillr-gate/run.go"},
	}
	expressSlowPkg := itemRow{
		ItemID:  "item-express-in-drain",
		State:   StateInQueue,
		Express: true,
		Allowed: []string{"tools/tillr-drain/drain/loop.go"},
	}

	p := &planner{
		Root:       root,
		Definition: &def,
		Items:      []itemRow{slowItem, ordinarySlowPkg, ordinaryOtherPkg, expressSlowPkg},
	}

	if got := p.OverBudgetThrottle(ordinarySlowPkg); got != slowItem.ItemID {
		t.Fatalf("overBudgetThrottle(ordinarySlowPkg) = %q, want %q", got, slowItem.ItemID)
	}
	if got := p.OverBudgetThrottle(slowItem); got != "" {
		t.Fatalf("overBudgetThrottle(slowItem) = %q, want empty", got)
	}
	if got := p.OverBudgetThrottle(ordinaryOtherPkg); got != "" {
		t.Fatalf("overBudgetThrottle(ordinaryOtherPkg) = %q, want empty", got)
	}
	if got := p.OverBudgetThrottle(expressSlowPkg); got != "" {
		t.Fatalf("overBudgetThrottle(expressSlowPkg) = %q, want empty", got)
	}
}
