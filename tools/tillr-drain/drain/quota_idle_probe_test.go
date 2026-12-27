package drain

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr/store"
)

// idleFallbackLoop starts the live sync actor with an injected fallback timer.
// The initial scan runs first; then fire takes one fallback poll with an
// unchanged idle snapshot and waits for that poll to finish. Each poll either
// runs the sync step or returns early, and Sync.Runs tells the two apart.
func idleFallbackLoop(t *testing.T, ctx context.Context, l *Loop) (fire func(), stop func()) {
	t.Helper()
	tick := make(chan time.Time, 1)
	calls := make(chan struct{}, 16)
	l.actors.Sync.Timer = func(time.Duration) (<-chan time.Time, func()) {
		select {
		case calls <- struct{}{}:
		default:
		}
		return tick, func() {}
	}
	var result LoopResult
	stopSync := l.startSyncActor(ctx, &result)
	<-calls // the initial scan has finished
	fire = func() {
		t.Helper()
		l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: l.syncedTrunkSHA(), Valid: true})
		l.setIdleState(l.captureIdleState(ctx, nil, l.cfg.Now()))
		if !l.syncIdleFallbackUnchanged(ctx) {
			t.Fatal("the idle snapshot is not unchanged before the fallback poll")
		}
		tick <- l.cfg.Now()
		<-calls
	}
	return fire, stopSync
}

// backendWindowAlarm returns the cause of the active backend-window alarm for
// fixture, or "" when none is raised.
func backendWindowAlarm(t *testing.T, f refusalLoopFixture, now time.Time) string {
	t.Helper()
	var cause string
	fixtureRead(t, f, func(r *store.Reader) error {
		active, err := alarms.Read(r, now, nil)
		if err != nil {
			return err
		}
		for _, a := range active {
			if a.Kind == alarms.Window && a.Backend == "fixture" {
				cause = a.Cause
			}
		}
		return nil
	})
	return cause
}

// writeQuotaPayload writes a single window at fraction that resets at reset.
func writeQuotaPayload(t *testing.T, q backendWindowQuotaFixture, fraction float64, reset time.Time) {
	t.Helper()
	body := fmt.Sprintf(`{"windows":[{"kind":"five_hour","fraction":%g,"reset_at":%q}]}`, fraction, reset.UTC().Format(time.RFC3339))
	if err := os.WriteFile(q.payload, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// idleQuotaFixture is a passFixture loop whose fixture backend has a quota
// command, a reserve of 0.2, and a clock the test moves.
func idleQuotaFixture(t *testing.T) (refusalLoopFixture, *Loop, backendWindowQuotaFixture, *time.Time) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.ExitWhenDrained = false
	at := time.Now().UTC().Truncate(time.Second)
	clock := at
	l.cfg.Now = func() time.Time { return clock }
	q := newBackendWindowQuotaFixture(t, f, func() time.Time { return clock })
	backend := l.cfg.Policy.Backends["fixture"]
	backend.Quota, backend.Reserve = []string{q.command}, 0.2
	l.cfg.Policy.Backends["fixture"] = backend
	return f, l, q, &clock
}

// The idle fallback runs the ordinary sync step when a stored reading is stale,
// so a healthy backend's stale backend-window alarm clears with no restart.
func TestIdleFallbackRefreshesStaleQuotaReading(t *testing.T) {
	ctx := context.Background()
	f, l, q, clock := idleQuotaFixture(t)
	q.set(t, 0.1)
	if err := l.refreshQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	fire, stop := idleFallbackLoop(t, ctx, l)
	defer stop()
	*clock = clock.Add(policy.QuotaProbeInterval + time.Second)
	if got := backendWindowAlarm(t, f, *clock); got != "quota reading is stale" {
		t.Fatalf("setup: backend-window cause %q, want stale", got)
	}
	before := maxEventSeq(t, f)
	fire()
	if n := quotaUpdatedSince(t, f, before); n == 0 {
		t.Fatal("the idle fallback did not re-probe the stale reading")
	}
	if got := backendWindowAlarm(t, f, *clock); got != "" {
		t.Fatalf("backend-window still raised after the refresh: %q", got)
	}
}

// A reading whose window ResetAt has passed is due before it is stale by time.
func TestIdleFallbackRefreshesReadingPastResetAt(t *testing.T) {
	ctx := context.Background()
	f, l, q, clock := idleQuotaFixture(t)
	reset := clock.Add(2 * time.Minute)
	writeQuotaPayload(t, q, 0.95, reset)
	if err := l.refreshQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	fire, stop := idleFallbackLoop(t, ctx, l)
	defer stop()
	*clock = reset.Add(time.Second)
	if got := backendWindowAlarm(t, f, *clock); got != "quota reading predates the provider reset" {
		t.Fatalf("setup: backend-window cause %q, want predates the provider reset", got)
	}
	writeQuotaPayload(t, q, 0.1, clock.Add(time.Hour))
	before := maxEventSeq(t, f)
	fire()
	if n := quotaUpdatedSince(t, f, before); n == 0 {
		t.Fatal("the idle fallback did not re-probe the reading past its reset")
	}
	if got := backendWindowAlarm(t, f, *clock); got != "" {
		t.Fatalf("backend-window still raised after the refresh: %q", got)
	}
}

// A fresh reading takes the idle early return: the sync step does not run.
func TestIdleFallbackReturnsEarlyForFreshReading(t *testing.T) {
	ctx := context.Background()
	_, l, q, _ := idleQuotaFixture(t)
	q.set(t, 0.1)
	if err := l.refreshQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	fire, stop := idleFallbackLoop(t, ctx, l)
	defer stop()
	runs := l.actors.Sync.Runs.Load()
	fire()
	if got := l.actors.Sync.Runs.Load(); got != runs {
		t.Fatalf("idle fallback ran the sync step for a fresh reading (runs %d -> %d)", runs, got)
	}
}

// A profile that is not active defines the same backend with another quota
// command. The shadowed command is never probed, so it must not defeat the early return.
func TestIdleFallbackReturnsEarlyForShadowedInactiveProfile(t *testing.T) {
	ctx := context.Background()
	_, l, q, _ := idleQuotaFixture(t)
	q.set(t, 0.1)
	if err := l.refreshQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	shadow := *l.cfg.Policy
	shadow.Backends = map[string]Backend{}
	for name, b := range l.cfg.Policy.Backends {
		shadow.Backends[name] = b
	}
	sb := shadow.Backends["fixture"]
	sb.Quota = []string{q.command + "-shadow"}
	shadow.Backends["fixture"] = sb
	l.profilePolicies = []*Policy{l.cfg.Policy, &shadow}
	l.policyState.ProfileIndex = 0
	fire, stop := idleFallbackLoop(t, ctx, l)
	defer stop()
	runs := l.actors.Sync.Runs.Load()
	fire()
	if got := l.actors.Sync.Runs.Load(); got != runs {
		t.Fatalf("idle fallback ran the sync step for a shadowed inactive command (runs %d -> %d)", runs, got)
	}
}

// A stale pool still in failure backoff takes the idle early return: the next
// poll inside the backoff does not run the sync step.
func TestIdleFallbackReturnsEarlyForStalePoolInBackoff(t *testing.T) {
	ctx := context.Background()
	_, l, q, clock := idleQuotaFixture(t)
	q.set(t, 0.1)
	if err := l.refreshQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	fire, stop := idleFallbackLoop(t, ctx, l)
	defer stop()
	*clock = clock.Add(policy.QuotaProbeInterval + time.Second)
	if err := os.WriteFile(q.command, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// The first poll sees a stale pool and refreshes quota only; it must not run
	// the full document/comment sync step, even if the probe fails.
	runs := l.actors.Sync.Runs.Load()
	fire()
	if got := l.actors.Sync.Runs.Load(); got != runs {
		t.Fatalf("stale pool ran the full sync step on the first poll (runs %d -> %d)", runs, got)
	}
	// The next poll is inside the failure backoff, so the pool is not due.
	*clock = clock.Add(time.Second)
	runs = l.actors.Sync.Runs.Load()
	fire()
	if got := l.actors.Sync.Runs.Load(); got != runs {
		t.Fatalf("idle fallback ran the sync step for a pool in failure backoff (runs %d -> %d)", runs, got)
	}
}
