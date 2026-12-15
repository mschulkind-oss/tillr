package main

import (
	"os/exec"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestLaunchOrderPutsFastFormatChecksFirstInPlanOrder(t *testing.T) {
	checks := []PlanCheck{
		{CheckID: "go-vet", Tier: "heavy", Tools: []string{"go", "git"}},
		{CheckID: "disabled-tests", Tier: "fast", Tools: []string{"go"}},
		{CheckID: "format", Tier: "fast", Tools: []string{"just", "git", "gofmt"}},
		{CheckID: "format-test", Tier: "heavy", Tools: []string{"just", "git", "gofmt", "go"}},
		{CheckID: "scratch", Tier: "fast", Tools: []string{"sh", "git"}},
	}
	// format leads; the heavy gofmt check (format-test) is not a fast format check and
	// keeps its plan position, as does every other check.
	want := []int{2, 0, 1, 3, 4}
	if got := launchOrder(checks); !reflect.DeepEqual(got, want) {
		t.Fatalf("launchOrder = %v, want %v", got, want)
	}
}

func TestLaunchOrderIsIdentityWithoutFastFormatChecks(t *testing.T) {
	checks := []PlanCheck{
		{CheckID: "go-vet", Tier: "heavy", Tools: []string{"go"}},
		{CheckID: "scratch", Tier: "fast", Tools: []string{"sh", "git"}},
		{CheckID: "format-test", Tier: "heavy", Tools: []string{"gofmt"}},
	}
	want := []int{0, 1, 2}
	if got := launchOrder(checks); !reflect.DeepEqual(got, want) {
		t.Fatalf("launchOrder = %v, want %v", got, want)
	}
}

func TestLaunchOrderIsDeterministicAndLeavesPlanUntouched(t *testing.T) {
	checks := []PlanCheck{
		{CheckID: "go-build", Tier: "heavy", Tools: []string{"go"}},
		{CheckID: "format", Tier: "fast", Tools: []string{"gofmt"}},
		{CheckID: "go-vet", Tier: "heavy", Tools: []string{"go"}},
		{CheckID: "citations", Tier: "fast", Tools: []string{"go"}},
	}
	first := launchOrder(checks)
	for range 10 {
		if got := launchOrder(checks); !slices.Equal(got, first) {
			t.Fatalf("launchOrder changed between calls: %v then %v", first, got)
		}
	}
	if checks[0].CheckID != "go-build" || checks[1].CheckID != "format" {
		t.Fatalf("launchOrder reordered the plan: %+v", checks)
	}
}

func TestRunPlanChecksAdmitsFastFormatCheckBeforeHeavyCheck(t *testing.T) {
	root := scratch(t, "launch-order-root")
	logs := scratch(t, "launch-order-logs")
	// Both checks are exclusive, so admission is serial and the first admitted check is
	// the first one the scheduler started. The heavy check sits first in the plan.
	checks := []PlanCheck{
		{CheckID: "go-vet", Tier: "heavy", Exclusive: true, Command: []string{"sh", "-c", "exit 0", "go-vet"}},
		{CheckID: "format", Tier: "fast", Tools: []string{"gofmt"}, BudgetMS: 5000, Exclusive: true, Command: []string{"sh", "-c", "exit 0", "format"}},
	}
	var mu sync.Mutex
	var admitted []string
	options := RunOptions{watchdog: &watchSources{
		Command: func(args []string) *exec.Cmd {
			mu.Lock()
			admitted = append(admitted, args[3])
			mu.Unlock()
			return exec.Command(args[0], args[1:]...)
		},
		Ticks: func() (<-chan time.Time, func()) { return nil, func() {} },
	}}
	outcomes, errs := runPlanChecks(checks, nil, root, logs, options)
	if want := []string{"format", "go-vet"}; !slices.Equal(admitted, want) {
		t.Fatalf("admission order = %v, want %v", admitted, want)
	}
	for i, check := range checks {
		if outcomes[i].CheckID != check.CheckID || outcomes[i].Result != ResultPass || errs[i] != nil {
			t.Fatalf("outcome[%d] = %+v, error = %v; want %s/pass at plan position", i, outcomes[i], errs[i], check.CheckID)
		}
	}
}
