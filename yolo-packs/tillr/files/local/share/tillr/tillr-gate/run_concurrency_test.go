package main

import (
	"fmt"
	"os/exec"
	"runtime"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunPlanChecksBoundsIndependentConcurrencyByGOMAXPROCS(t *testing.T) {
	for _, tc := range []struct{ procs, want int }{{1, 2}, {2, 2}, {4, 4}, {8, 8}, {16, 8}} {
		t.Run(fmt.Sprintf("procs-%d", tc.procs), func(t *testing.T) {
			checkPlanConcurrency(t, tc.procs, tc.want, false)
		})
	}
}

func TestRunPlanChecksSerializesGoButOverlapsOtherTools(t *testing.T) {
	checkPlanConcurrency(t, 4, 3, true)
}

func TestRunPlanChecksSerializesHeavyChecksEvenWithoutGoTool(t *testing.T) {
	previous := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(previous)
	root := scratch(t, "heavy-serial-root")
	logs := scratch(t, "heavy-serial-logs")
	checks := []PlanCheck{
		{CheckID: "lint-ci", Tier: "heavy", Tools: []string{"golangci-lint"}, Command: []string{"sh", "-c", "exit 0", "lint-ci"}},
		{CheckID: "test-fast", Tier: "heavy", Tools: []string{"go"}, Command: []string{"sh", "-c", "exit 0", "test-fast"}},
		{CheckID: "format", Tier: "fast", Tools: []string{"gofmt"}, BudgetMS: 5000, Command: []string{"sh", "-c", "exit 0", "format"}},
		{CheckID: "citations", Tier: "fast", Tools: []string{"go"}, BudgetMS: 5000, Command: []string{"sh", "-c", "exit 0", "citations"}},
	}

	synctest.Test(t, func(t *testing.T) {
		type admission struct {
			id      string
			release chan struct{}
		}
		admitted := make(chan admission, len(checks))
		options := RunOptions{watchdog: &watchSources{
			Command: func(args []string) *exec.Cmd {
				release := make(chan struct{})
				admitted <- admission{id: args[3], release: release}
				<-release
				return exec.Command(args[0], args[1:]...)
			},
			Ticks: func() (<-chan time.Time, func()) { return nil, func() {} },
		}}
		var outcomes []VerdictCheck
		var errs []error
		done := make(chan struct{})
		go func() {
			outcomes, errs = runPlanChecks(checks, nil, root, logs, options)
			close(done)
		}()

		peak := 0
		for {
			synctest.Wait()
			batch := make([]admission, 0, len(admitted))
			for len(admitted) > 0 {
				batch = append(batch, <-admitted)
			}
			heavyCount := 0
			for _, entry := range batch {
				if entry.id == "lint-ci" || entry.id == "test-fast" {
					heavyCount++
				}
			}
			if heavyCount > 1 {
				t.Errorf("%d heavy checks admitted together, want at most 1 (batch=%v)", heavyCount, batch)
			}
			if len(batch) > peak {
				peak = len(batch)
			}
			for _, entry := range batch {
				close(entry.release)
			}
			select {
			case <-done:
				if peak != 3 {
					t.Errorf("peak overlapping check executions = %d, want 3 (1 heavy + 2 fast)", peak)
				}
				if len(outcomes) != len(checks) || len(errs) != len(checks) {
					t.Fatalf("got %d outcomes and %d errors, want %d each", len(outcomes), len(errs), len(checks))
				}
				return
			default:
			}
		}
	})
}

func checkPlanConcurrency(t *testing.T, procs, limit int, sharedGo bool) {
	previous := runtime.GOMAXPROCS(procs)
	defer runtime.GOMAXPROCS(previous)
	root := scratch(t, "bounded-plan-root")
	logs := scratch(t, "bounded-plan-logs")
	checks := []PlanCheck{
		{CheckID: "check-a", Command: []string{"sh", "-c", "exit 0", "check-a"}},
		{CheckID: "check-b", Command: []string{"sh", "-c", "exit 0", "check-b"}},
		{CheckID: "check-c", Command: []string{"sh", "-c", "exit 1", "check-c"}},
		{CheckID: "check-d", Command: []string{"sh", "-c", "exit 0", "check-d"}},
		{CheckID: "check-e", Command: []string{"sh", "-c", "exit 0", "check-e"}},
	}

	goChecks := make(map[string]bool)
	if sharedGo {
		// Lightweight checks (including Go) can still overlap with one heavy check.
		checks[3].Tools = []string{"go"}
		checks[3].Tier = "fast"
		checks[3].BudgetMS = 5000
		checks[4].Tier = "fast"
		checks[4].BudgetMS = 5000
		for i := range 3 {
			checks[i].Tier = "heavy"
			checks[i].Tools = []string{"sh", "go"}
			goChecks[checks[i].CheckID] = true
		}
	}
	for len(checks) <= limit {
		id := fmt.Sprintf("extra-%d", len(checks))
		checks = append(checks, PlanCheck{CheckID: id, Command: []string{"sh", "-c", "exit 0", id}})
	}

	synctest.Test(t, func(t *testing.T) {
		type admission struct {
			id      string
			release chan struct{}
		}
		admitted := make(chan admission, len(checks))
		options := RunOptions{watchdog: &watchSources{
			Command: func(args []string) *exec.Cmd {
				release := make(chan struct{})
				admitted <- admission{id: args[3], release: release}
				<-release
				return exec.Command(args[0], args[1:]...)
			},
			// No watchdog ticks are needed for these trivial commands. In particular,
			// virtual time must not turn the admission barrier into a stall verdict.
			Ticks: func() (<-chan time.Time, func()) { return nil, func() {} },
		}}
		var outcomes []VerdictCheck
		var errs []error
		done := make(chan struct{})
		go func() {
			outcomes, errs = runPlanChecks(checks, nil, root, logs, options)
			close(done)
		}()

		seen := make(map[string]int)
		peak := 0
		for {
			// All runnable goroutines must reach a durable block before we inspect
			// admissions. Thus an unbounded scheduler exposes every independent check,
			// not just whichever checks happened to win a race to the command factory.
			synctest.Wait()
			batch := make([]admission, 0, len(admitted))
			for len(admitted) > 0 {
				entry := <-admitted
				seen[entry.id]++
				batch = append(batch, entry)
			}
			goCount := 0
			for _, entry := range batch {
				if goChecks[entry.id] {
					goCount++
				}
			}
			if goCount > 1 {
				t.Errorf("%d Go coordinators admitted together, want at most one", goCount)
			}
			if len(batch) > peak {
				peak = len(batch)
			}
			if len(batch) > limit {
				t.Errorf("%d independent checks admitted concurrently, want at most %d", len(batch), limit)
			}
			// Release every observed check even on failure, so the red regression
			// drains its workers rather than deadlocking the test bubble.
			for _, entry := range batch {
				close(entry.release)
			}
			select {
			case <-done:
				if peak != limit {
					t.Errorf("peak overlapping check executions = %d, want %d", peak, limit)
				}
				if len(outcomes) != len(checks) || len(errs) != len(checks) {
					t.Fatalf("got %d outcomes and %d errors, want %d each", len(outcomes), len(errs), len(checks))
				}
				for i, check := range checks {
					if seen[check.CheckID] != 1 {
						t.Errorf("check %q executed %d times, want once", check.CheckID, seen[check.CheckID])
					}
					want := ResultPass
					if check.CheckID == "check-c" {
						want = ResultFail
					}
					if got := outcomes[i]; got.CheckID != check.CheckID || got.Result != want || errs[i] != nil {
						t.Errorf("outcome[%d] = %+v, error = %v; want %s/%s, nil error", i, got, errs[i], check.CheckID, want)
					}
				}
				return
			default:
			}
		}
	})
}
