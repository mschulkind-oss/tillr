package main

import "github.com/mschulkind-oss/tillr/testbudgets"

// ReadTestBudgetsPolicy reads config/tillr/gate-policy.json read-only from root
// and parses its optional test_budgets section.
func ReadTestBudgetsPolicy(root string) (testbudgets.Policy, bool, error) {
	return testbudgets.ReadRepo(root)
}
