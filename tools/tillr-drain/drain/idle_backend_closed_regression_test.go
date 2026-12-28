package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestIdleClosedBackendFallbackSkipsRepeatedFallbackPasses(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	clock := at
	l.cfg.Now = func() time.Time { return clock }
	primary := &Policy{
		Profile: "claude-floor", DefaultBackend: "claude-build",
		Seats:    map[string]string{"build": "claude-build"},
		Backends: map[string]Backend{"claude-build": {Adapter: fixtureAdapterPath(t)}},
	}
	fallback := &Policy{
		Profile: "copilot-bedrock-floor", DefaultBackend: "copilot-build",
		Seats:    map[string]string{"build": "copilot-build"},
		Backends: map[string]Backend{"copilot-build": {Adapter: fixtureAdapterPath(t)}},
	}
	l.cfg.Policy = fallback
	l.profilePolicies = []*Policy{primary, fallback}
	l.policyState.ProfileIndex = 1
	backendRun(t, f, "claude-closed", "claude-build", 2)
	l.setIdleState(l.captureIdleState(context.Background(), []Decision{{
		ItemID: "item-a", Action: ActionHold, Reason: ReasonBackendClosed,
		BackendHoldCause: "backend-closed:claude-build", DeferredBy: "claude-build",
	}}, at))
	if l.idleState == nil {
		t.Fatal("closed primary with an open fallback did not capture an idle snapshot")
	}
	if l.idleState.backendWait {
		t.Fatal("open fallback unexpectedly activated backend-wide idle heartbeat")
	}

	requested := make(chan time.Duration, 8)
	ticks := make(chan time.Time, 8)
	l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
		requested <- d
		return ticks, func() {}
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

	for i := 0; i < 3; i++ {
		select {
		case got := <-requested:
			if got != DefaultFallbackPollInterval {
				t.Fatalf("tick %d wait = %s, want %s", i, got, DefaultFallbackPollInterval)
			}
		case <-time.After(hangGuard):
			t.Fatal("idle wait did not arm fallback poll")
		}
		clock = clock.Add(DefaultFallbackPollInterval)
		ticks <- clock
		select {
		case err := <-done:
			t.Fatalf("unchanged tick %d re-entered pass mode: %v", i, err)
		default:
		}
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (?, 'item.update', 'item', 'item-a', '{}')`, clock.UnixMilli())
		return err
	})
	l.actors.SignalPass()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("real store trigger: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("real store trigger did not wake idle wait")
	}
}

func TestIdlePolicyFingerprintIgnoresPointerReallocation(t *testing.T) {
	_, l := passFixture(t, "item-a")
	l.cfg.ExitWhenDrained = false
	at := l.cfg.Now().UTC()
	l.setIdleState(l.captureIdleState(context.Background(), []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, at))
	if l.idleState == nil {
		t.Fatal("captureIdleState = nil")
	}

	clone := *l.cfg.Policy
	clone.Seats = map[string]string{}
	for k, v := range l.cfg.Policy.Seats {
		clone.Seats[k] = v
	}
	l.cfg.Policy = &clone
	if !l.idleUnchanged(context.Background(), at) {
		t.Fatal("equivalent policy pointer replacement invalidated the idle snapshot")
	}

	l.cfg.Policy.Seats["build"] = "different"
	if l.idleUnchanged(context.Background(), at) {
		t.Fatal("semantic policy change stayed idle")
	}
}
