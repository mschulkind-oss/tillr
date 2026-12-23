package heavyrun

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// deadGuardTokenSeq numbers every dead-supervisor guard token this process issues. The
// token combines it with the process ID, so tokens are unique across concurrent sibling
// shard processes (distinct PIDs) and across rapid same-process calls (distinct
// counters), without depending on the wall clock's resolution.
var deadGuardTokenSeq atomic.Uint64

// deadGuardStartTicks returns a decimal uint64 StartTicks value that is unique to this
// call: the PID in the high 32 bits and a per-process counter in the low 32 bits.
func deadGuardStartTicks() string {
	seq := deadGuardTokenSeq.Add(1) & 0xffffffff
	return strconv.FormatUint(uint64(uint32(os.Getpid()))<<32|seq, 10)
}

// deadSupervisorGuard writes a prior run's guard whose supervisor has exited and
// returns the guard path and the checkout it names. Its owner token is unique to this
// call, because survivors from sibling test processes run in parallel and a shared token
// would attribute their processes to this checkout.
func deadSupervisorGuard(t *testing.T, root, name string) (string, string) {
	t.Helper()
	dir := filepath.Join(root, ".git", "tillr-gate")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(scratchUnderDurable(t), "prior-worktree")
	if err := os.MkdirAll(checkout, 0755); err != nil {
		t.Fatal(err)
	}
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: deadGuardStartTicks(), Checkout: checkout}
	guard := filepath.Join(dir, name)
	if err := os.WriteFile(guard, []byte(marker.Format()), 0600); err != nil {
		t.Fatal(err)
	}
	return guard, checkout
}

func TestHeavyCleanupGuardsArePerRun(t *testing.T) {
	dir := t.TempDir()
	first, err := newHeavyCleanupGuard(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := newHeavyCleanupGuard(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("two runs share guard %s", first)
	}
	for _, g := range []string{first, second} {
		if filepath.Dir(g) != dir || filepath.Base(g) == HeavyCleanupGuard {
			t.Fatalf("guard %s is not a per-run name in %s", g, dir)
		}
	}
	// A prior run's unacknowledged guard is listed for reconciliation, never reused.
	if err := os.WriteFile(first, []byte("prior"), 0600); err != nil {
		t.Fatal(err)
	}
	names, err := listHeavyCleanupGuards(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != filepath.Base(first) {
		t.Fatalf("listed guards=%q, want only %s", names, filepath.Base(first))
	}
	if err := os.WriteFile(first+heavyStartErrorSuffix, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if names, _ = listHeavyCleanupGuards(dir); len(names) != 1 {
		t.Fatalf("start-error companion listed as a guard: %q", names)
	}
}

func TestHeavyPriorRunGuardIsReconciledBeforeNextProof(t *testing.T) {
	root, tip := heavyRepo(t)
	prior, checkout := deadSupervisorGuard(t, root, HeavyCleanupGuard+".priorrun")
	runner := heavyFixture(t, root, func(_ context.Context, _, _ string) ([]HeavyCheck, error) {
		if _, err := os.Stat(prior); !os.IsNotExist(err) {
			t.Errorf("prior run's guard still present when the next proof starts: %v", err)
		}
		if _, err := os.Stat(checkout); !os.IsNotExist(err) {
			t.Errorf("prior run's checkout not reconciled before the next proof: %v", err)
		}
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	})
	if _, err := runner.Run(context.Background()); err != nil {
		t.Fatalf("next run after a dead prior guard: %v", err)
	}
	if green := heavyGit(t, root, "rev-parse", GreenRef); green != tip {
		t.Fatalf("green=%s, want %s", green, tip)
	}
}

func TestHeavyLiveRunGuardIsNeverOverwritten(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("live supervisor identity is read from /proc")
	}
	root, _ := heavyRepo(t)
	dir := filepath.Join(root, ".git", "tillr-gate")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	self, err := ReadHeavyProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, HeavyCleanupGuard+".livesupervisor")
	content := []byte(HeavyCleanupMarker{PID: os.Getpid(), StartTicks: self.Start, Checkout: filepath.Join(scratchUnderDurable(t), "live-worktree")}.Format())
	if err := os.WriteFile(live, content, 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
		calls++
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	})
	if _, err := runner.Run(context.Background()); !CleanupLost(err) {
		t.Fatalf("err=%v, want cleanup held for the live supervisor", err)
	}
	if calls != 0 {
		t.Fatalf("proof ran over a live supervisor's guard: calls=%d", calls)
	}
	got, err := os.ReadFile(live)
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("live guard changed: err=%v got=%q", err, got)
	}
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background()); err != nil {
		t.Fatalf("run after the live guard is reconciled: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls=%d, want 1", calls)
	}
}

// Two prior runs that each ended with unacknowledged cleanup keep distinct guards
// and checkouts; the next proof reconciles both before it starts and neither guard
// is overwritten by the new run's guard.
func TestHeavyTwoPriorRunGuardsAreEachReconciledBeforeNextProof(t *testing.T) {
	root, tip := heavyRepo(t)
	priorA, checkoutA := deadSupervisorGuard(t, root, HeavyCleanupGuard+".priorrun-a")
	priorB, checkoutB := deadSupervisorGuard(t, root, HeavyCleanupGuard+".priorrun-b")
	if priorA == priorB || checkoutA == checkoutB {
		t.Fatalf("prior runs share a guard or checkout: %s / %s", priorA, priorB)
	}
	runner := heavyFixture(t, root, func(_ context.Context, _, _ string) ([]HeavyCheck, error) {
		for _, g := range []string{priorA, priorB} {
			if _, err := os.Stat(g); !os.IsNotExist(err) {
				t.Errorf("prior guard %s still present when the next proof starts: %v", g, err)
			}
		}
		for _, c := range []string{checkoutA, checkoutB} {
			if _, err := os.Stat(c); !os.IsNotExist(err) {
				t.Errorf("prior checkout %s not reconciled before the next proof: %v", c, err)
			}
		}
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	})
	if _, err := runner.Run(context.Background()); err != nil {
		t.Fatalf("next run after two dead prior guards: %v", err)
	}
	if green := heavyGit(t, root, "rev-parse", GreenRef); green != tip {
		t.Fatalf("green=%s, want %s", green, tip)
	}
}

// Two dead-supervisor guards must never share an owner token: a survivor of one test
// process carries its token, and a shared token would attribute it to another checkout.
func TestDeadSupervisorGuardOwnerTokensAreUnique(t *testing.T) {
	t.Parallel()
	root, _ := heavyRepo(t)
	first, _ := deadSupervisorGuard(t, root, HeavyCleanupGuard+".unique-a")
	second, _ := deadSupervisorGuard(t, root, HeavyCleanupGuard+".unique-b")
	markerOf := func(guard string) HeavyCleanupMarker {
		raw, err := os.ReadFile(guard)
		if err != nil {
			t.Fatal(err)
		}
		m, err := parseHeavyCleanupMarker(raw)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if a, b := cleanupOwnerToken(markerOf(first)), cleanupOwnerToken(markerOf(second)); a == b {
		t.Fatalf("two dead supervisors share owner token %q", a)
	}

	// Concurrent callers, as parallel tests and sibling shard processes produce, must
	// never be issued the same StartTicks, even when they request tokens in the same
	// clock tick.
	const workers, perWorker = 32, 200
	got := make([][]string, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticks := make([]string, 0, perWorker)
			for range perWorker {
				ticks = append(ticks, deadGuardStartTicks())
			}
			got[w] = ticks
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, ticks := range got {
		for _, tick := range ticks {
			if seen[tick] {
				t.Fatalf("StartTicks %q issued twice across concurrent callers", tick)
			}
			seen[tick] = true
			value, err := strconv.ParseUint(tick, 10, 64)
			if err != nil {
				t.Fatalf("StartTicks %q is not a uint64 decimal: %v", tick, err)
			}
			if value>>32 != uint64(uint32(os.Getpid())) {
				t.Fatalf("StartTicks %q does not carry this process's PID %d", tick, os.Getpid())
			}
		}
	}
	if len(seen) != workers*perWorker {
		t.Fatalf("issued %d distinct tokens, want %d", len(seen), workers*perWorker)
	}
}
