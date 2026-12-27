package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// Stale draining lanes hold every ordinary berth, so ready items plan as no-lane and the
// pass has nothing that could take a lane. laneSaturated names that state so the pass waits
// for a trigger instead of re-planning the same answer at once.
func TestLaneSaturatedNeedsEveryPlanToWaitOnABusyBerth(t *testing.T) {
	hold := func(reason string) plannedApplication {
		return plannedApplication{decision: Decision{Action: ActionHold, Reason: reason}}
	}
	dispatch := plannedApplication{decision: Decision{Action: ActionDispatch, Reason: "dispatch", LaneID: "lane-1"}}
	cases := []struct {
		name  string
		plans []plannedApplication
		want  bool
	}{
		{"all no-lane", []plannedApplication{hold(ReasonNoLane), hold(ReasonNoLane)}, true},
		{"pool cap beside a not-ready hold", []plannedApplication{hold(ReasonAgentLimit), hold(ReasonNotReady)}, true},
		{"no-lane beside a not-ready hold", []plannedApplication{hold(ReasonNoLane), hold(ReasonNotReady)}, true},
		{"a dispatch can take a lane", []plannedApplication{hold(ReasonNoLane), dispatch}, false},
		{"no no-lane hold", []plannedApplication{hold(ReasonNotReady)}, false},
		{"empty plan", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := laneSaturated(tc.plans); got != tc.want {
				t.Fatalf("laneSaturated = %v, want %v", got, tc.want)
			}
		})
	}
}

// With the one ordinary pool slot held by a live foreign run, the planner holds the ready item
// at the pool cap, and the saturation predicate sees the real plan.
func TestPlannedReadyItemOnBusyOnlyLaneIsSaturated(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.ClaimLease(context.Background(), tx, run.Request{RunID: "foreign", ItemID: "item-a", Backend: "fixture"}, "lane-1", l.cfg.Now())
		return err
	})
	plans := mustPlan(t, l)
	if len(plans) != 1 || plans[0].decision.Reason != ReasonAgentLimit {
		t.Fatalf("plans = %+v, want one agent-limit hold", plans)
	}
	if !laneSaturated(plans) {
		t.Fatalf("a ready item held on the only busy lane is not saturated: %+v", plans[0].decision)
	}
}

// A saturated pass with a live worker waits for a trigger once. Re-planning at once would
// repeat the same pool-cap answer on every turn of the pass loop.
func TestSaturatedPassWaitsOnceInsteadOfReplanning(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.NoNotify = true
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.ClaimLease(context.Background(), tx, run.Request{RunID: "foreign", ItemID: "item-a", Backend: "fixture"}, "lane-1", l.cfg.Now())
		return err
	})
	// The worker of the live lease is still active in this loop.
	l.mu.Lock()
	l.active["foreign"] = true
	l.mu.Unlock()
	waits := 0
	at := l.cfg.Now()
	l.cfg.Now = func() time.Time { return at }
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		waits++
		// Advance the fixed clock so the unchanged-frontier backstop can come due.
		at = at.Add(l.fallbackReplanInterval())
		ch := make(chan time.Time, 1)
		ch <- at
		return ch, func() {}
	}
	var result LoopResult
	stop, err := l.passMode(context.Background(), &result)
	if err != nil || stop != "" {
		t.Fatalf("passMode: stop=%q err=%v", stop, err)
	}
	if waits != 1 {
		t.Fatalf("saturated pass waited %d times, want exactly 1 before re-planning", waits)
	}
}
