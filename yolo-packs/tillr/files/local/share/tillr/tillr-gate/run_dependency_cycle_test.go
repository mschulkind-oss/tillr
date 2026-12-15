package main

import (
	"fmt"
	"reflect"
	"testing"
	"testing/synctest"
)

// Disabled checks finish entirely in memory after dependency admission. Nil
// memory and empty commands keep these controls independent of subprocesses.
func TestRunPlanChecksDependencyCycleTerminates(t *testing.T) {
	for _, tc := range []struct {
		name   string
		checks []PlanCheck
	}{
		{
			name: "independent-completion",
			checks: []PlanCheck{
				{CheckID: "A", DependsOn: []string{"B"}},
				{CheckID: "B", DependsOn: []string{"A"}},
				{CheckID: "C"},
			},
		},
		{
			name: "no-initial-producer",
			checks: []PlanCheck{
				{CheckID: "A", DependsOn: []string{"B"}},
				{CheckID: "B", DependsOn: []string{"A"}},
			},
		},
		{
			name: "blocked-descendants-and-completed-chain",
			checks: []PlanCheck{
				{CheckID: "A", DependsOn: []string{"B"}},
				{CheckID: "B", DependsOn: []string{"A"}},
				{CheckID: "blocked", DependsOn: []string{"A"}},
				{CheckID: "blocked-child", DependsOn: []string{"blocked"}},
				{CheckID: "C"},
				{CheckID: "D", DependsOn: []string{"C"}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, measure := range []bool{true, false} {
				t.Run(fmt.Sprintf("measure-%t", measure), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						assertGateCycleOutcomes(t, tc.checks, measure, map[string]bool{
							"A": true, "B": true, "blocked": true, "blocked-child": true,
						})
					})
				})
			}
		})
	}
}

// Removing the back edge must drain normally, including checks admitted only
// after another worker completes. No blanket plan refusal is acceptable.
func TestRunPlanChecksAcyclicDisabledChecksTerminate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		assertGateCycleOutcomes(t, []PlanCheck{
			{CheckID: "A", DependsOn: []string{"B"}},
			{CheckID: "B"},
			{CheckID: "C"},
		}, true, nil)
	})
}

func assertGateCycleOutcomes(t *testing.T, checks []PlanCheck, measure bool, unschedulable map[string]bool) {
	t.Helper()
	disabled := make(map[string]bool, len(checks))
	for _, check := range checks {
		disabled[check.CheckID] = true
	}
	outcomes, errs := runPlanChecks(checks, nil, "", "", RunOptions{
		measureLanding: measure,
		disabledChecks: disabled,
	})
	if len(outcomes) != len(checks) || len(errs) != len(checks) {
		t.Fatalf("got %d outcomes and %d errors, want %d each", len(outcomes), len(errs), len(checks))
	}
	for i, check := range checks {
		want := VerdictCheck{CheckID: check.CheckID, Result: ResultDisabled}
		if measure {
			want.Execution = executionNotRun
		}
		if unschedulable[check.CheckID] {
			want.Result = ResultError
			wantError := fmt.Sprintf("check %q cannot be scheduled: unresolved dependencies with no active checks", check.CheckID)
			if errs[i] == nil || errs[i].Error() != wantError {
				t.Errorf("error[%d] = %v, want %q", i, errs[i], wantError)
			}
		} else if errs[i] != nil {
			t.Errorf("error[%d] = %v, want nil for completed %s", i, errs[i], check.CheckID)
		}
		// Compare the entire result, including absence of timing, log, cache,
		// and command evidence for checks that never ran a command.
		if !reflect.DeepEqual(outcomes[i], want) {
			t.Errorf("outcome[%d] = %+v, want %+v", i, outcomes[i], want)
		}
	}
}
