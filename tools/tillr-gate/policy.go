package main

import "github.com/mschulkind-oss/tillr/testbudgets"

// ReadTestBudgetsPolicy reads config/tillr/gate-policy.json read-only from root
// and parses its optional test_budgets section.
func ReadTestBudgetsPolicy(root string) (testbudgets.Policy, bool, error) {
	return testbudgets.ReadRepo(root)
}

// ReadHeavyCadencePolicy reads config/tillr/gate-policy.json read-only from root
// and parses its optional heavy_cadence section.
func ReadHeavyCadencePolicy(root string) (testbudgets.HeavyCadencePolicy, bool, error) {
	return testbudgets.ReadHeavyCadenceRepo(root)
}

func checkExceedsPreGateBudget(policy testbudgets.Policy, checkID string) bool {
	if policy.PreGateBudgetMS == nil {
		return false
	}
	budget := policy.ResolveCheck(checkID)
	return budget.CPUBudgetMS != nil && policy.PackageExceedsPreGateBudget(*budget.CPUBudgetMS)
}
