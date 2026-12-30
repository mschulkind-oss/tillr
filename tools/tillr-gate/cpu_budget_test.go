package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-gate/checkdecl"
)

func TestHighWallTimeLowCPUTimeDoesNotOverrun(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	clock := func() time.Time {
		calls++
		// Simulate 250ms of wall clock per Now() call (e.g. CPU contention).
		return time.UnixMilli(int64(calls * 250))
	}
	outcome := runCheckWithOptions(PlanCheck{
		CheckID:  "low-cpu-high-wall",
		Scope:    "tree",
		Tier:     "fast",
		BudgetMS: 50,
		Command:  []string{"sh", "-c", "true"},
	}, dir, dir, 0, RunOptions{watchdog: &watchSources{Now: clock}}, nil)

	if outcome.Result != ResultPass {
		t.Fatalf("result = %q, want %q (cause=%q)", outcome.Result, ResultPass, outcome.Cause)
	}
	if outcome.DurationMS < 250 {
		t.Fatalf("DurationMS = %d, want >= 250 from injected wall clock", outcome.DurationMS)
	}
	if outcome.CPUTimeMS >= 50 {
		t.Fatalf("CPUTimeMS = %d, want < 50 for trivial command", outcome.CPUTimeMS)
	}
	if outcome.OverBudgetMS != 0 {
		t.Fatalf("OverBudgetMS = %d, want 0 when CPU time is within budget", outcome.OverBudgetMS)
	}
}

func TestGenuineCPUOverrunTripsOverBudget(t *testing.T) {
	dir := t.TempDir()
	outcome := runCheckWithOptions(PlanCheck{
		CheckID:     "cpu-overrun",
		Scope:       "tree",
		Tier:        "fast",
		CPUBudgetMS: 10,
		Command:     []string{"sh", "-c", "true"},
	}, dir, dir, 0, RunOptions{
		watchdog: &watchSources{
			Sample: func(_ int, log *os.File) (watchSample, error) {
				info, err := log.Stat()
				if err != nil {
					return watchSample{}, err
				}
				return watchSample{Bytes: info.Size(), CPUTimeMS: 45, CPUTimeNS: 45_000_000, CPUSource: "kernel task-clock counter"}, nil
			},
		},
	}, nil)

	if outcome.Result != ResultPass {
		t.Fatalf("result = %q, want %q (cause=%q)", outcome.Result, ResultPass, outcome.Cause)
	}
	if outcome.BudgetMS != 10 {
		t.Fatalf("BudgetMS = %d, want 10", outcome.BudgetMS)
	}
	if outcome.CPUTimeMS != 45 {
		t.Fatalf("CPUTimeMS = %d, want 45", outcome.CPUTimeMS)
	}
	if outcome.OverBudgetMS != 35 {
		t.Fatalf("OverBudgetMS = %d, want 35", outcome.OverBudgetMS)
	}
}

func TestCheckDeclCPUBudgetMSValidation(t *testing.T) {
	valid := []byte(`{"id":"cpu-check","label":"cpu check","command":["true"],"scope":"tree","tier":"fast","cpu_budget_ms":250}`)
	decl, err := checkdecl.Parse(valid)
	if err != nil {
		t.Fatalf("valid cpu_budget_ms declaration rejected: %v", err)
	}
	if decl.CPUBudgetMS == nil || *decl.CPUBudgetMS != 250 {
		t.Fatalf("CPUBudgetMS = %v, want 250", decl.CPUBudgetMS)
	}

	invalid := []byte(`{"id":"cpu-check","label":"cpu check","command":["true"],"scope":"tree","tier":"fast","cpu_budget_ms":0}`)
	if _, err := checkdecl.Parse(invalid); err == nil || !strings.Contains(err.Error(), "cpu_budget_ms must be positive") {
		t.Fatalf("zero cpu_budget_ms error = %v, want cpu_budget_ms must be positive", err)
	}
}
