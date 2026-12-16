package drain

import (
	"context"
	"testing"
	"time"
)

// A lane whose lease already ran out is not a future wake time. Before the fix,
// waitForTrigger took the negative remainder as the wait, clamped it to zero, and the
// pass loop re-planned with no pause while stale draining lanes held every berth.
func TestWaitForTriggerIgnoresExpiredLeaseWhenComputingWait(t *testing.T) {
	_, l := passFixture(t, "held-a")
	l.cfg.NoNotify = true
	l.cfg.StorePollInterval = 250 * time.Millisecond
	at := l.cfg.Now().UTC()
	expired := at.Add(-time.Minute)
	leases := []LaneLease{{LaneID: "lane-stale", RunID: "run-stale", LeasedUntil: &expired}}

	var waits []time.Duration
	l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
		waits = append(waits, d)
		ch := make(chan time.Time, 1)
		ch <- at
		return ch, func() {}
	}
	var result LoopResult
	if stop, err := l.waitForTrigger(context.Background(), leases, at, &result); err != nil || stop != "" {
		t.Fatalf("waitForTrigger: stop=%q err=%v", stop, err)
	}
	if len(waits) != 1 {
		t.Fatalf("triggerTimer calls = %d, want 1", len(waits))
	}
	if waits[0] != l.cfg.StorePollInterval {
		t.Fatalf("wait with expired lease = %s, want the store poll interval %s (a zero wait hot-loops the pass)", waits[0], l.cfg.StorePollInterval)
	}
}
