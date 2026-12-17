package gateland

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

const hangGuard = 5 * time.Minute

func waitForHeavyQueued(t *testing.T, sem *GateSemaphore, want int) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		if sem.Snapshot().HeavyQueued >= want {
			return
		}
		<-ticker.C
	}
	t.Fatalf("timed out waiting for %d heavy waiters, got %+v", want, sem.Snapshot())
}

func TestGateSemaphoreKeepWarmBoostPromotesOverFreshOrdinaryAndRespectsExpressRepair(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	now := base

	sem := NewGateSemaphoreWithPools(1, 0, 0)
	sem.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	ctx := context.Background()
	blocker, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: 1})
	if err != nil {
		t.Fatalf("blocker acquire: %v", err)
	}
	if blocker.QueueWait != 0 {
		t.Fatalf("immediate acquire QueueWait = %v, want 0", blocker.QueueWait)
	}

	type spec struct {
		name string
		pri  GatePriority
	}
	waiters := []spec{
		{
			name: "fresh-ordinary-place-1",
			pri: GatePriority{
				Tier:          GateTierOrdinary,
				Place:         1,
				LastLLMTurnAt: base.Add(-30 * time.Second),
			},
		},
		{
			name: "keep-warm-ordinary-place-5",
			pri: GatePriority{
				Tier:          GateTierOrdinary,
				Place:         5,
				LastLLMTurnAt: base.Add(-4 * time.Minute),
			},
		},
		{
			name: "express-fresh",
			pri: GatePriority{
				Tier:          GateTierExpress,
				Place:         10,
				LastLLMTurnAt: base.Add(-5 * time.Second),
			},
		},
		{
			name: "trunk-repair-fresh",
			pri: GatePriority{
				Tier:          GateTierTrunkRepair,
				LastLLMTurnAt: base.Add(-5 * time.Second),
			},
		},
	}

	var mu sync.Mutex
	order := make([]string, 0, len(waiters))
	var wg sync.WaitGroup
	for _, sp := range waiters {
		wg.Add(1)
		go func(sp spec) {
			defer wg.Done()
			p, err := sem.Acquire(ctx, sp.pri)
			if err != nil {
				t.Errorf("%s acquire: %v", sp.name, err)
				return
			}
			mu.Lock()
			order = append(order, sp.name)
			mu.Unlock()
			p.Release()
		}(sp)
	}

	waitForHeavyQueued(t, sem, len(waiters))
	if st := sem.Stats(); st.Active != 1 || st.Waiting != len(waiters) {
		t.Fatalf("Stats() while blocked = %+v, want Active=1 Waiting=%d", st, len(waiters))
	}

	blocker.Release()
	wg.Wait()

	want := []string{
		"trunk-repair-fresh",
		"express-fresh",
		"keep-warm-ordinary-place-5",
		"fresh-ordinary-place-1",
	}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order[%d] = %q, want %q (full order: %v)", i, order[i], want[i], order)
		}
	}

	stats := sem.Stats()
	if stats.KeepWarmBoosts != 1 {
		t.Fatalf("KeepWarmBoosts = %d, want 1", stats.KeepWarmBoosts)
	}
	if stats.Active != 0 || stats.Waiting != 0 {
		t.Fatalf("final Stats() = %+v, want Active=0 Waiting=0", stats)
	}
}

func TestGateSemaphoreKeepWarmThresholdConfigurableAndEvaluatedAtRelease(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	now := base

	sem := NewGateSemaphoreWithPools(1, 0, 0)
	sem.SetKeepWarmThreshold(2 * time.Minute)
	sem.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	ctx := context.Background()
	blocker, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: 1})
	if err != nil {
		t.Fatalf("blocker acquire: %v", err)
	}

	// Queue waiter A (Place 1, fresh) and waiter B (Place 5, 1m50s old — not yet over 2m).
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	for _, tc := range []struct {
		name string
		pri  GatePriority
	}{
		{"place-1-fresh", GatePriority{Tier: GateTierOrdinary, Place: 1, LastLLMTurnAt: base.Add(-10 * time.Second)}},
		{"place-5-crosses-ttl", GatePriority{Tier: GateTierOrdinary, Place: 5, LastLLMTurnAt: base.Add(-110 * time.Second)}},
	} {
		wg.Add(1)
		go func(name string, pri GatePriority) {
			defer wg.Done()
			p, err := sem.Acquire(ctx, pri)
			if err != nil {
				t.Errorf("%s acquire: %v", name, err)
				return
			}
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			p.Release()
		}(tc.name, tc.pri)
	}

	waitForHeavyQueued(t, sem, 2)

	// Advance clock by 20s so waiter B is now 2m10s old (>= 2m threshold) while waiter A is 30s old.
	clockMu.Lock()
	now = base.Add(20 * time.Second)
	clockMu.Unlock()

	blocker.Release()
	wg.Wait()

	if len(order) != 2 || order[0] != "place-5-crosses-ttl" || order[1] != "place-1-fresh" {
		t.Fatalf("order = %v, want [place-5-crosses-ttl place-1-fresh]", order)
	}
	if got := sem.Stats().KeepWarmBoosts; got != 1 {
		t.Fatalf("KeepWarmBoosts = %d, want 1", got)
	}
}

func TestGateSemaphoreQueueWaitTelemetryAndPercentiles(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	now := base

	sem := NewGateSemaphoreWithPools(1, 0, 0)
	sem.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	ctx := context.Background()

	// Acquire 5 queued permits with deterministic waits: 100ms, 200ms, 300ms, 400ms, 500ms.
	// Note: the initial blocker is an immediate acquire (0ms wait).
	blocker, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: 1})
	if err != nil {
		t.Fatalf("blocker acquire: %v", err)
	}
	if blocker.QueueWait != 0 {
		t.Fatalf("blocker QueueWait = %v, want 0", blocker.QueueWait)
	}

	waits := []time.Duration{
		100 * time.Millisecond,
		200 * time.Millisecond,
		300 * time.Millisecond,
		400 * time.Millisecond,
		500 * time.Millisecond,
	}
	current := blocker
	for i, wantWait := range waits {
		done := make(chan GatePermit, 1)
		go func(place int) {
			p, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: place})
			if err != nil {
				t.Errorf("acquire %d: %v", place, err)
				return
			}
			done <- p
		}(i + 2)

		waitForHeavyQueued(t, sem, 1)

		clockMu.Lock()
		now = now.Add(wantWait)
		clockMu.Unlock()

		current.Release()
		next := <-done
		if next.QueueWait != wantWait {
			t.Fatalf("waiter %d QueueWait = %v, want %v", i, next.QueueWait, wantWait)
		}
		current = next
	}
	current.Release()

	// Samples in ring: [0, 100, 200, 300, 400, 500] (6 samples).
	// p50 -> ceil(0.50 * 6) - 1 = 2 -> 200ms
	// p90 -> ceil(0.90 * 6) - 1 = 5 -> 500ms
	stats := sem.Stats()
	if stats.QueueWaitP50MS != 200 {
		t.Fatalf("QueueWaitP50MS = %d, want 200", stats.QueueWaitP50MS)
	}
	if stats.QueueWaitP90MS != 500 {
		t.Fatalf("QueueWaitP90MS = %d, want 500", stats.QueueWaitP90MS)
	}
	if stats.Active != 0 || stats.Waiting != 0 {
		t.Fatalf("Stats = %+v, want Active=0 Waiting=0", stats)
	}

	raw, err := json.Marshal(stats)
	if err != nil {
		t.Fatalf("marshal stats: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal stats: %v", err)
	}
	for _, key := range []string{"queue_wait_p50_ms", "queue_wait_p90_ms", "keep_warm_boosts", "active", "waiting"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("missing JSON key %q in %s", key, string(raw))
		}
	}
}

func TestGateSemaphoreAcquireAdoptedBlocksWaitersUntilBothFinish(t *testing.T) {
	sem := NewGateSemaphoreWithPools(1, 0, 0)
	ctx := context.Background()

	active, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: 1})
	if err != nil {
		t.Fatalf("Acquire(active): %v", err)
	}

	waiterAcquired := make(chan GatePermit, 1)
	go func() {
		p, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: 2})
		if err != nil {
			t.Errorf("Acquire(waiter): %v", err)
			return
		}
		waiterAcquired <- p
	}()
	waitForHeavyQueued(t, sem, 1)

	adopted := sem.AcquireAdopted(GatePriority{Tier: GateTierOrdinary, Place: 3})
	if snap := sem.Snapshot(); snap.OrdinaryInFlight != 2 || snap.HeavyQueued != 1 {
		t.Fatalf("snapshot after AcquireAdopted = %+v, want OrdinaryInFlight=2 HeavyQueued=1", snap)
	}

	// Releasing active while adopted is still running must decrement OrdinaryInFlight to 1
	// without waking the queued waiter.
	active.Release()
	select {
	case p := <-waiterAcquired:
		p.Release()
		adopted.Release()
		t.Fatal("queued waiter acquired slot while adopted permit was still held")
	case <-time.After(100 * time.Millisecond):
	}
	if snap := sem.Snapshot(); snap.OrdinaryInFlight != 1 || snap.HeavyQueued != 1 {
		t.Fatalf("snapshot after releasing active = %+v, want OrdinaryInFlight=1 HeavyQueued=1", snap)
	}

	// Releasing adopted drops in-flight to capacity and hands off to the queued waiter.
	adopted.Release()
	var waiterPermit GatePermit
	select {
	case waiterPermit = <-waiterAcquired:
	case <-time.After(hangGuard):
		t.Fatal("queued waiter did not acquire slot after adopted permit released")
	}
	waiterPermit.Release()

	if snap := sem.Snapshot(); snap != (GateSemaphoreSnapshot{}) {
		t.Fatalf("final snapshot = %+v, want all zero", snap)
	}
}
