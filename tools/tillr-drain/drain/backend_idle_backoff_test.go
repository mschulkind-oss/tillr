package drain

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func backendWindowIdleFixture(t *testing.T, resetIn time.Duration) (refusalLoopFixture, *Loop, *time.Time, time.Time) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	at := time.Now().UTC().Truncate(time.Second)
	clock := at
	l.cfg.Now = func() time.Time { return clock }
	reset := at.Add(resetIn)
	closeFixtureBackendWindow(t, context.Background(), f, l, at, reset)
	l.setIdleState(l.captureIdleState(context.Background(), []Decision{{
		ItemID: "item-a", Action: ActionHold, Reason: ReasonBackendWindow, DeferredBy: "fixture",
	}}, at))
	if l.idleState == nil || !l.idleState.backendWait {
		t.Fatal("backend window did not enter the bounded idle wait")
	}
	return f, l, &clock, reset
}

func TestEligibleBackendWindowResetUsesEarliestEligibleBackend(t *testing.T) {
	at := time.Now().UTC()
	p := &Policy{
		DefaultBackend: "slow",
		Seats:          map[string]string{"build": "fast", "review": "slow"},
		Backends:       map[string]Backend{"fast": {}, "slow": {}, "inactive": {}},
	}
	fast, slow := at.Add(2*time.Hour), at.Add(time.Hour)
	got, ok := eligibleBackendIdleReset([]*Policy{p}, map[string]time.Time{
		"fast": fast, "slow": slow, "inactive": at.Add(time.Second),
	}, nil, at)
	if !ok || !got.Equal(slow) {
		t.Fatalf("eligible reset = (%s, %v), want (%s, true)", got, ok, slow)
	}
	delete(p.Backends, "fast")
	if reset, ok := eligibleBackendIdleReset([]*Policy{p}, map[string]time.Time{"slow": slow}, nil, at); ok || !reset.IsZero() {
		t.Fatalf("missing eligible backend reset = (%s, %v), want zero/false", reset, ok)
	}
}

func TestBackendWindowIdleWaitAcrossWindowedPrimaryAndClosedFallback(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	at := l.cfg.Now().UTC()
	primaryNames := []string{"claude-a", "claude-b", "claude-c", "claude-d", "claude-e"}
	primary := &Policy{
		Profile: "claude", DefaultBackend: primaryNames[0],
		Seats:     map[string]string{"build": primaryNames[0]},
		SeatLists: map[string][]string{"build": primaryNames},
		Backends:  make(map[string]Backend),
	}
	for _, name := range primaryNames {
		primary.Backends[name] = Backend{Adapter: fixtureAdapterPath(t)}
	}
	fallback := &Policy{
		Profile: "pi", DefaultBackend: "pi-build",
		Seats:    map[string]string{"build": "pi-build"},
		Backends: map[string]Backend{"pi-build": {Adapter: fixtureAdapterPath(t)}},
	}
	l.cfg.Policy = primary
	l.cfg.PolicyProfiles = []string{"claude", "pi"}
	l.profilePolicies = []*Policy{primary, fallback}
	l.policyState.ProfileIndex = 0
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i, name := range primaryNames {
			reset := at.Add(2*time.Minute + time.Duration(i)*time.Minute)
			if _, err := tx.Exec(`INSERT OR REPLACE INTO backend_windows(backend,kind,fraction,status,reset_at,run_id) VALUES(?,'five_hour',1,'rejected',?,'quota-refusal')`, name, reset.UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
	backendRun(t, f, "pi-build-closed", "pi-build", 2)

	plans := mustPlan(t, l)
	if len(plans) != 1 || plans[0].decision.Action != ActionHold || plans[0].decision.Reason != ReasonBackendWindow {
		t.Fatalf("windowed primary plan = %+v, want one backend-window hold", plans)
	}
	l.setIdleState(l.captureIdleState(context.Background(), []Decision{plans[0].decision}, at))
	if l.idleState == nil || !l.idleState.backendWait {
		t.Fatal("windowed primary plus closed fallback did not enter backend idle backoff")
	}

	requested := make(chan time.Duration, 2)
	l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
		requested <- d
		return make(chan time.Time), func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		stop, err := l.waitForTrigger(ctx, nil, at, &LoopResult{})
		if err == nil && stop != "" {
			err = context.Canceled
		}
		done <- err
	}()
	select {
	case got := <-requested:
		if got != BackendWindowIdleHeartbeat {
			t.Fatalf("mixed-backend idle wait = %s, want %s", got, BackendWindowIdleHeartbeat)
		}
	case <-time.After(hangGuard):
		t.Fatal("mixed-backend idle wait did not arm the heartbeat")
	}

	// Pass alarm/bookkeeping wakeups must stay inside the same heartbeat wait.
	l.actors.SignalPass()
	select {
	case err := <-done:
		t.Fatalf("pass alarm/bookkeeping wake ended mixed-backend idle wait: %v", err)
	case <-requested:
		t.Fatal("pass alarm/bookkeeping wake rearmed the 15s fallback poll")
	case <-time.After(50 * time.Millisecond):
	}

	// A successful manual probe is a real store mutation and clears the fallback
	// immediately, rather than waiting for either the heartbeat or a quota reset.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (?, 'drain.backend-probe', 'backend', 'pi-build', '{"backend":"pi-build","success":true}')`, at.UnixMilli())
		return err
	})
	l.actors.SignalPass()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("fallback recovery wake: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("fallback recovery did not wake the mixed-backend idle wait")
	}
}

func TestBackendWindowIdleWaitRearmsHeartbeatUntilReset(t *testing.T) {
	_, l, clock, reset := backendWindowIdleFixture(t, 2*BackendWindowIdleHeartbeat)
	requested := make(chan time.Duration, 3)
	ticks := make(chan time.Time, 3)
	l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
		requested <- d
		return ticks, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		stop, err := l.waitForTrigger(ctx, nil, *clock, &LoopResult{})
		if err == nil && stop != "" {
			err = context.Canceled
		}
		done <- err
	}()

	select {
	case got := <-requested:
		if got != BackendWindowIdleHeartbeat {
			t.Fatalf("initial wait = %s, want %s", got, BackendWindowIdleHeartbeat)
		}
	case <-time.After(hangGuard):
		t.Fatal("idle wait did not arm a heartbeat")
	}

	*clock = (*clock).Add(BackendWindowIdleHeartbeat)
	ticks <- *clock
	select {
	case got := <-requested:
		if got != BackendWindowIdleHeartbeat {
			t.Fatalf("rearmed wait = %s, want %s", got, BackendWindowIdleHeartbeat)
		}
	case <-time.After(hangGuard):
		t.Fatal("unchanged backend heartbeat did not rearm")
	}
	select {
	case err := <-done:
		t.Fatalf("unchanged heartbeat returned from wait: %v", err)
	default:
	}

	*clock = reset
	ticks <- reset
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("wait at quota reset: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("quota reset did not wake the idle wait")
	}
}

func TestBackendWindowIdleWaitWakesOnStoreEvent(t *testing.T) {
	f, l, clock, _ := backendWindowIdleFixture(t, time.Hour)
	requested := make(chan time.Duration, 1)
	l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
		requested <- d
		return make(chan time.Time), func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		stop, err := l.waitForTrigger(ctx, nil, *clock, &LoopResult{})
		if err == nil && stop != "" {
			err = context.Canceled
		}
		done <- err
	}()
	select {
	case <-requested:
	case <-time.After(hangGuard):
		t.Fatal("idle wait did not start")
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`,
			clock.UnixMilli(), "item.update", "item", "item-a", `{}`)
		return err
	})
	l.actors.SignalPass()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("wait after store event: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("store event did not wake the backend-window wait")
	}
}

func TestBackendWindowIdleWaitSkipsReadFaceTimingChild(t *testing.T) {
	_, l, _, _ := backendWindowIdleFixture(t, time.Hour)
	var executableCalls atomic.Int32
	l.actors.ReadFaceTiming.Faces = []string{"drain.why"}
	l.actors.ReadFaceTiming.Executable = func() (string, error) {
		executableCalls.Add(1)
		return "/bin/true", nil
	}
	var timers atomic.Int32
	cycled := make(chan struct{}, 1)
	l.actors.ReadFaceTiming.Slot.Timer = func(time.Duration) (<-chan time.Time, func()) {
		ch := make(chan time.Time, 1)
		if timers.Add(1) == 1 {
			ch <- time.Now()
		} else {
			cycled <- struct{}{}
		}
		return ch, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	stop := l.startReadFaceTimingActor(ctx)
	select {
	case <-cycled:
	case <-time.After(hangGuard):
		cancel()
		stop()
		t.Fatal("read-face actor did not finish an idle cycle")
	}
	cancel()
	stop()
	if got := executableCalls.Load(); got != 0 {
		t.Fatalf("backend-window idle spawned %d read-face child processes, want 0", got)
	}
}
