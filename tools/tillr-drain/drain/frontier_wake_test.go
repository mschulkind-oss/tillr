package drain

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr/store"
)

// Advisory-only events (run heartbeats and idle telemetry) must not move the
// actionable head that the GC and trunk-proof sweep marks compare, while an
// actionable event must advance it.
func TestSweepMarksIgnoreAdvisoryEventsButNotActionableOnes(t *testing.T) {
	f, l := passFixture(t, "sweep-advisory-a")
	ctx := context.Background()

	before, err := l.actionableEventHead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'run.activity', 'run', 'sweep-advisory-a', '{}')`)
		return err
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99998, 'drain.loop-pass', 'session', 'sweep-advisory-a', '{}')`)
		return err
	})
	afterAdvisory, err := l.actionableEventHead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterAdvisory != before {
		t.Fatalf("advisory-only events moved the actionable head from %d to %d", before, afterAdvisory)
	}
	changed, err := l.hasActionableEventAfter(ctx, before)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("hasActionableEventAfter reported an advisory-only burst as actionable")
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99997, 'fixture.changed', 'item', 'sweep-advisory-a', '{}')`)
		return err
	})
	afterActionable, err := l.actionableEventHead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterActionable <= before {
		t.Fatalf("actionable event left the head at %d, want it to advance past %d", afterActionable, before)
	}
	changed, err = l.hasActionableEventAfter(ctx, before)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("hasActionableEventAfter missed an actionable event")
	}
}

// A non-docs sync wake is a duplicate only against the inputs the last sync read,
// and a docs-dirty wake is never treated as a duplicate.
func TestSyncWakeSkipsDuplicateButDocsDirtyAlwaysRuns(t *testing.T) {
	var actors bgactors.State
	actors.Ensure()
	actors.SetSyncInputs(bgactors.SyncInputs{Known: true, ActionSeq: 7, Trunk: "abc"})

	in := actors.SyncInputsSnapshot()
	if !in.Known || in.ActionSeq != 7 || in.Trunk != "abc" {
		t.Fatalf("SyncInputsSnapshot = %+v, want the recorded inputs", in)
	}
	if actors.DocsDirty.Load() {
		t.Fatal("DocsDirty set before any docs change")
	}

	actors.SignalSync()
	if actors.DocsDirty.Load() {
		t.Fatal("a non-docs SignalSync must not set DocsDirty")
	}

	actors.SignalDocsSync()
	if !actors.DocsDirty.Load() {
		t.Fatal("SignalDocsSync did not set DocsDirty, so the sync actor would skip a real doc edit")
	}
}

// Repeated fallback polls leave a full plan asleep while its actionable frontier is unchanged.
func TestFallbackTimerKeepsWaitingOnUnchangedFrontier(t *testing.T) {
	f, l := passFixture(t, "fallback-frontier-a")
	l.cfg.NoNotify = true
	l.cfg.ExitWhenDrained = false
	l.cfg.StorePollInterval = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := l.cfg.Now().UTC()
	l.setIdleState(l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, now))

	ticks := make(chan time.Time, 1)
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	done := make(chan error, 1)
	go func() {
		stop, err := l.waitForTrigger(ctx, nil, now, &LoopResult{})
		if err == nil && stop != "" {
			err = fmt.Errorf("unexpected stop %q", stop)
		}
		done <- err
	}()

	for n := 1; n <= 3; n++ {
		ticks <- now.Add(time.Duration(n) * 10 * time.Millisecond)
		select {
		case err := <-done:
			t.Fatalf("unchanged fallback tick %d returned and would run another full pass: %v", n, err)
		case <-time.After(25 * time.Millisecond):
		}
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99995, 'fixture.changed', 'item', 'fallback-frontier-a', '{}')`)
		return err
	})
	ticks <- now.Add(40 * time.Millisecond)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("actionable frontier change did not release fallback wait")
	}
}

func TestFallbackTimerDeadlineWakesDespiteUnchangedFrontier(t *testing.T) {
	_, l := passFixture(t, "fallback-deadline-a")
	l.cfg.NoNotify = true
	l.cfg.ExitWhenDrained = false
	l.cfg.StorePollInterval = time.Minute
	ctx := context.Background()
	now := l.cfg.Now().UTC()
	l.idleWait.nextExpiry = now.Add(time.Second)
	l.setIdleState(l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, now))

	ticks := make(chan time.Time, 1)
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	done := make(chan error, 1)
	go func() {
		stop, err := l.waitForTrigger(ctx, nil, now, &LoopResult{})
		if err == nil && stop != "" {
			err = fmt.Errorf("unexpected stop %q", stop)
		}
		done <- err
	}()
	ticks <- now.Add(time.Second)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("due deadline did not release fallback wait")
	}
}

// An active-lease wake that changed no planner input keeps waiting, and an
// actionable store event ends the wait so the next pass plans against it.
func TestLeasedWakeKeepsWaitingUntilActionableEvent(t *testing.T) {
	f, l := passFixture(t, "leased-wake-a")
	ctx := context.Background()

	head, err := l.actionableEventHead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := idleStoreRows{}
	l.mu.Lock()
	l.idleWait.planRows = &rows
	l.idleWait.planDocsGen = l.actors.DocsGen.Load()
	l.idleWait.planActionableSeq = head
	l.mu.Unlock()

	if !l.leasedTriggerUnchanged(ctx) {
		t.Fatal("leasedTriggerUnchanged = false for a wake that changed nothing, want keep waiting")
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99996, 'fixture.changed', 'item', 'leased-wake-a', '{}')`)
		return err
	})
	if l.leasedTriggerUnchanged(ctx) {
		t.Fatal("leasedTriggerUnchanged = true after an actionable event, want the pass to run")
	}
}
