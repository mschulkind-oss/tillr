package main

import (
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCheckTimeoutMSEnforcesHardWallClockKill(t *testing.T) {
	dir := t.TempDir()
	childPIDFile := filepath.Join(dir, "child.pid")
	script := `sleep 60 & echo $! > "` + childPIDFile + `"; wait`

	started := time.Now()
	outcome := runCheck(PlanCheck{
		CheckID:   "hard-timeout",
		Scope:     "tree",
		Tier:      "heavy",
		TimeoutMS: 150,
		Command:   []string{"sh", "-c", script},
	}, dir, dir, 0)
	elapsed := time.Since(started)

	if outcome.Result != ResultError {
		t.Fatalf("result = %q, want %q (cause=%q)", outcome.Result, ResultError, outcome.Cause)
	}
	if !strings.Contains(outcome.Cause, "timed out") || !strings.Contains(outcome.Cause, "timeout_ms=150") {
		t.Fatalf("cause = %q, want timed out with timeout_ms=150", outcome.Cause)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("timed-out check took %s, expected prompt termination", elapsed)
	}
	logBytes, err := os.ReadFile(outcome.LogRef)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !strings.Contains(string(logBytes), "sending SIGTERM") {
		t.Fatalf("log missing SIGTERM notice:\n%s", string(logBytes))
	}
	if rawPID, err := os.ReadFile(childPIDFile); err == nil {
		if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(rawPID))); parseErr == nil && pid > 0 {
			const hangGuard = 5 * time.Minute
			deadline := time.Now().Add(hangGuard)
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for !processExited(pid) {
				if time.Now().After(deadline) {
					t.Fatalf("child pid %d still alive after timeout process group kill", pid)
				}
				<-ticker.C
			}
		}
	}
}

func processExited(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return true
	}
	// When PID 1 does not reap reparented children (e.g. inside a container),
	// a terminated child remains a zombie ('Z') so syscall.Kill(pid, 0) still
	// succeeds. Treat zombie/dead states in /proc/<pid>/stat as exited.
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return os.IsNotExist(err)
	}
	if idx := strings.LastIndex(string(stat), ") "); idx != -1 && idx+2 < len(stat) {
		state := stat[idx+2]
		return state == 'Z' || state == 'X'
	}
	return false
}

func TestCheckTimeoutMSEscalatesSIGTERMToSIGKILL(t *testing.T) {
	// Ignore SIGTERM and keep sleeping; must be escalated to SIGKILL after TermGrace.
	assertSIGTERMEscalatesToSIGKILL(t, `trap '' TERM; sleep 60`)
}

// The shell is still starting when the 120ms timeout fires, so SIGTERM arrives
// before `trap` has run. The child must still escalate to SIGKILL.
func TestCheckTimeoutMSEscalatesWhenTrapInstallsAfterTimeout(t *testing.T) {
	assertSIGTERMEscalatesToSIGKILL(t, `sleep 0.3; trap '' TERM; sleep 60`)
}

func assertSIGTERMEscalatesToSIGKILL(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	// The watchdog's timeout timer starts only after the child is forked, so a
	// SIGTERM can land before the shell has run its `trap`. An ignored signal is
	// inherited across exec, so ignoring SIGTERM here makes the child ignore it
	// from its first instruction. Scripts still install their own trap.
	signal.Ignore(syscall.SIGTERM)
	// signal.Reset leaves SIGTERM ignored for later children, so clear the
	// ignore by catching the signal and then stopping the catch.
	t.Cleanup(func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGTERM)
		signal.Stop(c)
	})

	started := time.Now()
	outcome := runCheckWithOptions(PlanCheck{
		CheckID:   "sigterm-ignoring",
		Scope:     "tree",
		Tier:      "heavy",
		TimeoutMS: 120,
		Command:   []string{"sh", "-c", script},
	}, dir, dir, 0, RunOptions{
		watchdog: &watchSources{TermGrace: 80 * time.Millisecond},
	}, nil)
	elapsed := time.Since(started)

	if outcome.Result != ResultError {
		t.Fatalf("result = %q, want %q (cause=%q)", outcome.Result, ResultError, outcome.Cause)
	}
	if !strings.Contains(outcome.Cause, "timed out") {
		t.Fatalf("cause = %q, want timed out", outcome.Cause)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("SIGKILL escalation took %s, expected prompt termination", elapsed)
	}
	logBytes, err := os.ReadFile(outcome.LogRef)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	logText := string(logBytes)
	if !strings.Contains(logText, "sending SIGTERM") || !strings.Contains(logText, "sending SIGKILL") {
		t.Fatalf("log missing SIGTERM -> SIGKILL escalation:\n%s", logText)
	}
}

func TestFastCheckTimeoutIsDerivedFromCPUBudget(t *testing.T) {
	for _, tc := range []struct {
		name string
		ms   int
		want time.Duration
	}{
		{name: "small budget gets hang-only floor", ms: 10, want: 15 * time.Minute},
		{name: "large budget gets three wall clocks", ms: 600000, want: 30 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := checkTimeout(PlanCheck{Tier: "fast", BudgetMS: tc.ms})
			if got != tc.want {
				t.Fatalf("checkTimeout = %s, want %s", got, tc.want)
			}
		})
	}
	if got := checkTimeout(PlanCheck{Tier: "fast", BudgetMS: 100, TimeoutMS: 250}); got != 250*time.Millisecond {
		t.Fatalf("explicit timeout = %s, want 250ms", got)
	}
	if got := checkTimeout(PlanCheck{Tier: "heavy"}); got != 0 {
		t.Fatalf("heavy check without timeout got %s, want no inferred cap", got)
	}
}

func TestCheckTimeoutMSZeroDoesNotKill(t *testing.T) {
	dir := t.TempDir()
	outcome := runCheck(PlanCheck{
		CheckID:   "no-timeout",
		Scope:     "tree",
		Tier:      "fast",
		BudgetMS:  10,
		TimeoutMS: 0,
		Command:   []string{"sh", "-c", "sleep 0.05"},
	}, dir, dir, 0)

	if outcome.Result != ResultPass {
		t.Fatalf("result = %q, want %q (cause=%q)", outcome.Result, ResultPass, outcome.Cause)
	}
	if outcome.OverBudgetMS != 0 {
		t.Fatalf("expected OverBudgetMS == 0 for low-CPU sleep, got %d (cpu_time_ms=%d)", outcome.OverBudgetMS, outcome.CPUTimeMS)
	}
}

func TestHeavyTimeoutExtendsWhileMakingProgress(t *testing.T) {
	dir := t.TempDir()
	// Emit periodic output across >2x TimeoutMS so liveness/progress keeps the
	// heavy check alive past its wall-clock timeout_ms instead of killing it.
	outcome := runCheck(PlanCheck{
		CheckID:   "heavy-progress",
		Scope:     "tree",
		Tier:      "heavy",
		TimeoutMS: 100,
		Command:   []string{"sh", "-c", "for i in 1 2 3 4; do echo step-$i; sleep 0.06; done"},
	}, dir, dir, 0)

	if outcome.Result != ResultPass {
		t.Fatalf("progressing heavy check killed: result=%q cause=%q", outcome.Result, outcome.Cause)
	}
	if outcome.DurationMS < 200 {
		t.Fatalf("expected check to run past 200ms wall time, got %d ms", outcome.DurationMS)
	}
}
