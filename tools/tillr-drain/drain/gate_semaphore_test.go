package drain

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitForQueued(t *testing.T, sem *GateSemaphore, wantHeavy int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sem.Snapshot().HeavyQueued >= wantHeavy {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d heavy waiters (got %d)", wantHeavy, sem.Snapshot().HeavyQueued)
}

func TestGateSemaphoreConcurrencyCap(t *testing.T) {
	const capSlots = 2
	const totalCallers = 6
	sem := NewGateSemaphoreWithPools(capSlots, 0, 2)

	var inFlight atomic.Int32
	var peak atomic.Int32
	var wg sync.WaitGroup
	wg.Add(totalCallers)

	for i := 0; i < totalCallers; i++ {
		go func(idx int) {
			defer wg.Done()
			permit, err := sem.Acquire(context.Background(), GatePriority{
				Tier:  GateTierOrdinary,
				Place: idx + 1,
			})
			if err != nil {
				t.Errorf("caller %d Acquire failed: %v", idx, err)
				return
			}
			defer permit.Release()

			cur := inFlight.Add(1)
			for {
				old := peak.Load()
				if cur <= old || peak.CompareAndSwap(old, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			inFlight.Add(-1)
		}(i)
	}
	wg.Wait()

	if got := peak.Load(); got > capSlots {
		t.Fatalf("peak concurrent heavy gates = %d, want <= %d", got, capSlots)
	}
	if got := peak.Load(); got != capSlots {
		t.Fatalf("peak concurrent heavy gates = %d, want %d (cap should be fully utilized)", got, capSlots)
	}
	if snap := sem.Snapshot(); snap != (GateSemaphoreSnapshot{}) {
		t.Fatalf("final semaphore snapshot = %+v, want all zero", snap)
	}
}

func TestGateSemaphorePriorityOrdering(t *testing.T) {
	// Single heavy slot, no reserved slots, so all waiters contend on the same queue.
	sem := NewGateSemaphoreWithPools(1, 0, 1)
	ctx := context.Background()

	blocker, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: 1})
	if err != nil {
		t.Fatalf("blocker Acquire: %v", err)
	}

	type spec struct {
		name string
		pri  GatePriority
	}
	specs := []spec{
		{name: "ord-low", pri: GatePriority{Tier: GateTierOrdinary, Rank: "zz", Place: 10}},
		{name: "ord-mid-1", pri: GatePriority{Tier: GateTierOrdinary, Rank: "mm", Place: 5}},
		{name: "ord-mid-2", pri: GatePriority{Tier: GateTierOrdinary, Rank: "mm", Place: 5}},
		{name: "ord-high", pri: GatePriority{Tier: GateTierOrdinary, Rank: "aa", Place: 1}},
		{name: "express", pri: GatePriority{Tier: GateTierExpress, Rank: "dd", Place: 4}},
		{name: "trunk-repair", pri: GatePriority{Tier: GateTierTrunkRepair}},
	}

	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	wg.Add(len(specs))

	for i, sp := range specs {
		go func(sp spec) {
			defer wg.Done()
			permit, err := sem.Acquire(ctx, sp.pri)
			if err != nil {
				t.Errorf("%s Acquire: %v", sp.name, err)
				return
			}
			mu.Lock()
			order = append(order, sp.name)
			mu.Unlock()
			permit.Release()
		}(sp)
		// Wait for each waiter to enqueue in deterministic order so FIFO tie-breaking
		// between ord-mid-1 and ord-mid-2 is strictly deterministic.
		waitForQueued(t, sem, i+1)
	}

	blocker.Release()
	wg.Wait()

	want := []string{"trunk-repair", "express", "ord-high", "ord-mid-1", "ord-mid-2", "ord-low"}
	if !slices.Equal(order, want) {
		t.Fatalf("wake order = %v, want %v", order, want)
	}
	if snap := sem.Snapshot(); snap != (GateSemaphoreSnapshot{}) {
		t.Fatalf("final semaphore snapshot = %+v, want all zero", snap)
	}
}

func TestGateSemaphoreContextCancellation(t *testing.T) {
	sem := NewGateSemaphoreWithPools(1, 0, 1)

	blocker, err := sem.Acquire(context.Background(), GatePriority{Tier: GateTierOrdinary, Rank: "aa"})
	if err != nil {
		t.Fatalf("blocker Acquire: %v", err)
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	canceledErrCh := make(chan error, 1)
	go func() {
		_, err := sem.Acquire(cancelCtx, GatePriority{Tier: GateTierOrdinary, Rank: "ab"})
		canceledErrCh <- err
	}()
	waitForQueued(t, sem, 1)

	nextAcquired := make(chan string, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	for _, tc := range []struct {
		name string
		rank string
	}{
		{name: "second", rank: "bb"},
		{name: "third", rank: "cc"},
	} {
		go func(name, rank string) {
			defer wg.Done()
			permit, err := sem.Acquire(context.Background(), GatePriority{Tier: GateTierOrdinary, Rank: rank})
			if err != nil {
				t.Errorf("%s Acquire: %v", name, err)
				return
			}
			nextAcquired <- name
			permit.Release()
		}(tc.name, tc.rank)
	}
	waitForQueued(t, sem, 3)

	// Cancel the highest-priority queued waiter before releasing the blocker.
	cancel()
	select {
	case err := <-canceledErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for canceled waiter to return")
	}

	if got := sem.Snapshot().HeavyQueued; got != 2 {
		t.Fatalf("HeavyQueued after cancel = %d, want 2", got)
	}

	blocker.Release()
	wg.Wait()
	close(nextAcquired)

	var got []string
	for name := range nextAcquired {
		got = append(got, name)
	}
	want := []string{"second", "third"}
	if !slices.Equal(got, want) {
		t.Fatalf("remaining waiters order = %v, want %v", got, want)
	}
	if snap := sem.Snapshot(); snap != (GateSemaphoreSnapshot{}) {
		t.Fatalf("final semaphore snapshot = %+v, want all zero", snap)
	}
}

func TestGateSemaphoreFastDocsBypass(t *testing.T) {
	sem := NewGateSemaphore(4)
	ctx := context.Background()

	// Occupy all 4 ordinary heavy slots and both reserved heavy slots.
	var heavyPermits []GatePermit
	for i := 0; i < 4; i++ {
		p, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: i + 1})
		if err != nil {
			t.Fatalf("ordinary heavy Acquire %d: %v", i, err)
		}
		heavyPermits = append(heavyPermits, p)
	}
	for i := 0; i < DefaultReservedGateSlots; i++ {
		p, err := sem.Acquire(ctx, GatePriority{Tier: GateTierExpress, Place: i + 1})
		if err != nil {
			t.Fatalf("reserved heavy Acquire %d: %v", i, err)
		}
		heavyPermits = append(heavyPermits, p)
	}

	if snap := sem.Snapshot(); snap.OrdinaryInFlight != 4 || snap.ReservedInFlight != DefaultReservedGateSlots {
		t.Fatalf("heavy slots not saturated: %+v", snap)
	}

	// A fast/docs-only candidate must acquire immediately and complete without
	// waiting for any heavy slot to release.
	if !IsFastGatePaths([]string{"docs/design/overview.md", "README.md"}) {
		t.Fatal("expected docs-only paths to classify as fast")
	}
	fastCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	fastPermit, err := sem.Acquire(fastCtx, GatePriority{Tier: GateTierOrdinary, Fast: true})
	if err != nil {
		t.Fatalf("fast/docs-only gate blocked behind saturated heavy slots: %v", err)
	}
	if snap := sem.Snapshot(); snap.FastInFlight != 1 {
		t.Fatalf("FastInFlight = %d, want 1", snap.FastInFlight)
	}
	fastPermit.Release()

	for _, p := range heavyPermits {
		p.Release()
	}
	if snap := sem.Snapshot(); snap != (GateSemaphoreSnapshot{}) {
		t.Fatalf("final semaphore snapshot = %+v, want all zero", snap)
	}
}

func TestGateSemaphoreExpressAndRepairReservedSlots(t *testing.T) {
	sem := NewGateSemaphore(4)
	ctx := context.Background()

	// Fill all 4 ordinary heavy slots.
	ordinary := make([]GatePermit, 4)
	for i := 0; i < 4; i++ {
		p, err := sem.Acquire(ctx, GatePriority{Tier: GateTierOrdinary, Place: i + 1})
		if err != nil {
			t.Fatalf("ordinary Acquire %d: %v", i, err)
		}
		ordinary[i] = p
	}

	// Express and trunk-repair must immediately acquire the 2 dedicated reserved
	// slots without waiting for any ordinary slot to release.
	fastCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	expressReserved, err := sem.Acquire(fastCtx, GatePriority{Tier: GateTierExpress, Rank: "aa"})
	if err != nil {
		t.Fatalf("express gate blocked when reserved slot should be free: %v", err)
	}
	repairReserved, err := sem.Acquire(fastCtx, GatePriority{Tier: GateTierTrunkRepair})
	if err != nil {
		t.Fatalf("trunk-repair gate blocked when reserved slot should be free: %v", err)
	}
	if snap := sem.Snapshot(); snap.OrdinaryInFlight != 4 || snap.ReservedInFlight != 2 {
		t.Fatalf("unexpected occupancy = %+v, want ordinary=4 reserved=2", snap)
	}

	// Now both reserved and ordinary pools are full. Queue an ordinary waiter
	// first, then express and trunk-repair waiters. When an ordinary slot is
	// released, trunk-repair and express must claim it ahead of the ordinary waiter.
	acquiredCh := make(chan string, 3)
	permitsCh := make(chan GatePermit, 3)

	enqueue := func(name string, pri GatePriority, wantQueued int) {
		go func() {
			p, err := sem.Acquire(ctx, pri)
			if err != nil {
				t.Errorf("%s Acquire: %v", name, err)
				return
			}
			acquiredCh <- name
			permitsCh <- p
		}()
		waitForQueued(t, sem, wantQueued)
	}
	enqueue("ordinary-waiter", GatePriority{Tier: GateTierOrdinary, Rank: "aa"}, 1)
	enqueue("express-waiter", GatePriority{Tier: GateTierExpress, Rank: "bb"}, 2)
	enqueue("repair-waiter", GatePriority{Tier: GateTierTrunkRepair}, 3)

	// Releasing an ordinary slot wakes trunk-repair first.
	ordinary[0].Release()
	if got := <-acquiredCh; got != "repair-waiter" {
		t.Fatalf("first released ordinary slot went to %q, want repair-waiter", got)
	}
	// Releasing a second ordinary slot wakes express next.
	ordinary[1].Release()
	if got := <-acquiredCh; got != "express-waiter" {
		t.Fatalf("second released ordinary slot went to %q, want express-waiter", got)
	}
	// Releasing a third ordinary slot wakes the ordinary waiter.
	ordinary[2].Release()
	if got := <-acquiredCh; got != "ordinary-waiter" {
		t.Fatalf("third released ordinary slot went to %q, want ordinary-waiter", got)
	}

	// Clean up all held permits.
	ordinary[3].Release()
	expressReserved.Release()
	repairReserved.Release()
	for i := 0; i < 3; i++ {
		(<-permitsCh).Release()
	}
	if snap := sem.Snapshot(); snap != (GateSemaphoreSnapshot{}) {
		t.Fatalf("final semaphore snapshot = %+v, want all zero", snap)
	}
}

func TestGateSemaphoreFastPathsClassification(t *testing.T) {
	cases := []struct {
		name  string
		paths []string
		want  bool
	}{
		{name: "empty", paths: nil, want: false},
		{name: "markdown-only", paths: []string{"docs/design/foo.md", "README.md"}, want: true},
		{name: "config-and-docs", paths: []string{".tillr.toml", "config/tillr/backend-policy.json", "docs/guide.md"}, want: true},
		{name: "go-file", paths: []string{"tools/tillr-drain/drain/loop.go"}, want: false},
		{name: "mixed-doc-and-go", paths: []string{"README.md", "tools/tillr-drain/main.go"}, want: false},
		{name: "go-mod", paths: []string{"tools/tillr-drain/go.mod"}, want: false},
		{name: "package-json", paths: []string{"observatory/web/package.json"}, want: false},
		{name: "gate-check-json", paths: []string{"tools/gate/checks/go-test-tillr.json"}, want: false},
		{name: "shell-script", paths: []string{"bin/check.sh"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsFastGatePaths(tc.paths); got != tc.want {
				t.Fatalf("IsFastGatePaths(%v) = %v, want %v", tc.paths, got, tc.want)
			}
		})
	}
}

type gateConcurrencyStubSteps struct {
	Steps
	onGate func(ctx context.Context, c Candidate) (GateOutcome, error)
}

func (s *gateConcurrencyStubSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	return s.onGate(ctx, c)
}

func TestLoopGateConcurrencyBound(t *testing.T) {
	const heavyCap = 2
	var heavyInFlight atomic.Int32
	var heavyPeak atomic.Int32
	heavyStarted := make(chan struct{}, heavyCap)
	releaseHeavy := make(chan struct{})

	steps := &gateConcurrencyStubSteps{
		onGate: func(ctx context.Context, c Candidate) (GateOutcome, error) {
			if IsFastGatePaths(c.CandidateChangedPaths) {
				return GateOutcome{Outcome: GatePassed}, nil
			}
			cur := heavyInFlight.Add(1)
			for {
				old := heavyPeak.Load()
				if cur <= old || heavyPeak.CompareAndSwap(old, cur) {
					break
				}
			}
			select {
			case heavyStarted <- struct{}{}:
			default:
			}
			<-releaseHeavy
			heavyInFlight.Add(-1)
			return GateOutcome{Outcome: GatePassed}, nil
		},
	}

	l := &Loop{
		cfg: LoopConfig{
			Steps:              steps,
			MaxConcurrentGates: heavyCap,
		},
	}
	l.gateLand.GateSem = NewGateSemaphore(heavyCap)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := l.runStepsGate(context.Background(), Candidate{
				ItemID:                "item-code",
				LaneID:                "lane-1",
				CandidateChangedPaths: []string{"tools/tillr-drain/drain/loop.go"},
			})
			if err != nil {
				t.Errorf("heavy gate %d: %v", idx, err)
			}
		}(i)
	}

	// Wait until both ordinary heavy slots are occupied.
	for i := 0; i < heavyCap; i++ {
		select {
		case <-heavyStarted:
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for heavy gate %d to start", i)
		}
	}

	// Docs-only candidate must complete immediately while heavy gates are blocked.
	fastCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	out, err := l.runStepsGate(fastCtx, Candidate{
		ItemID:                "item-docs",
		LaneID:                "lane-2",
		CandidateChangedPaths: []string{"docs/reference/guide.md"},
	})
	if err != nil || out.Outcome != GatePassed {
		t.Fatalf("docs-only gate = (%+v, %v), want passed immediately", out, err)
	}

	close(releaseHeavy)
	wg.Wait()

	if got := heavyPeak.Load(); got != heavyCap {
		t.Fatalf("heavyPeak = %d, want %d", got, heavyCap)
	}
	if snap := l.gateLand.GateSem.Snapshot(); snap != (GateSemaphoreSnapshot{}) {
		t.Fatalf("final semaphore snapshot = %+v, want all zero", snap)
	}
}
