package drain

import (
	"testing"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestIdleEventSeqSharedWithFallback(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	ctx := t.Context()
	now := l.cfg.Now().UTC()
	l.setIdleState(l.captureIdleState(ctx, nil, now))
	if l.idleState == nil {
		t.Fatal("could not capture idle state")
	}
	appendEvent := func(kind, objectType, id string) int64 {
		t.Helper()
		var seq int64
		fixtureWrite(t, f, func(tx *store.Tx) error {
			var err error
			seq, err = tx.Append(event.Event{
				Kind: kind, ObjectType: objectType, ObjectID: &id, Payload: []byte(`{}`), At: now,
			})
			return err
		})
		return seq
	}

	before := l.idleState.eventSeq
	telemetry := appendEvent(LoopPassKind, "session", "session-1")
	// Take the same read lock as idleFallbackUnchanged. Reading after the
	// goroutine starts leaves an unlocked pass write unordered under -race,
	// even on one CPU. A locked write must wait for the reader to finish.
	done := make(chan bool)
	l.idleWait.snapMu.RLock()
	go func() { done <- l.idleUnchanged(ctx, now) }()
	observed := l.idleWait.snap.eventSeq
	l.idleWait.snapMu.RUnlock()
	if !<-done || observed != before || l.idleWait.snap.eventSeq != telemetry {
		t.Fatalf("pass handling telemetry: fallback saw %d, now %d; want %d then %d", observed, l.idleWait.snap.eventSeq, before, telemetry)
	}

	// Now model the fallback publishing telemetry while the pass starts its
	// read. The pass must load the sequence under the same lock.
	telemetry = appendEvent(LoopPassKind, "session", "session-1")
	l.idleWait.snapMu.Lock()
	go func() { done <- l.idleUnchanged(ctx, now) }()
	l.idleWait.snap.eventSeq = telemetry
	l.idleWait.snapMu.Unlock()
	if !<-done {
		t.Fatal("a fallback telemetry update woke the pass")
	}

	telemetry = appendEvent(LoopPassKind, "session", "session-1")
	if !l.idleFallbackUnchanged(ctx, false) || l.idleState.eventSeq != telemetry {
		t.Fatalf("fallback handling telemetry: pass sees %d, want %d", l.idleState.eventSeq, telemetry)
	}
	appendEvent("item.update", "item", "held-a")
	if l.idleUnchanged(ctx, now) || l.idleFallbackUnchanged(ctx, false) || l.idleState.eventSeq != telemetry {
		t.Fatal("idle checks must wake without advancing past an item update")
	}
}

// A heavy fault is telemetry for idle wakes: it records one failed attempt and
// changes no plan input, so an idle loop stays asleep, while an item update still wakes it.
func TestIdleEventSeqIgnoresHeavyFaultButWakesOnItemUpdate(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	ctx := t.Context()
	now := l.cfg.Now().UTC()
	l.setIdleState(l.captureIdleState(ctx, nil, now))
	if l.idleState == nil {
		t.Fatal("could not capture idle state")
	}
	appendEvent := func(kind, objectType, id string) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind: kind, ObjectType: objectType, ObjectID: &id, Payload: []byte(`{}`), At: now,
			})
			return err
		})
	}

	appendEvent(HeavyFaultKind, "commit", "tip-1")
	if !l.idleFallbackUnchanged(ctx, false) || !l.idleUnchanged(ctx, now) {
		t.Fatal("a heavy fault woke an idle loop")
	}
	appendEvent("item.update", "item", "held-a")
	if l.idleUnchanged(ctx, now) || l.idleFallbackUnchanged(ctx, false) {
		t.Fatal("an item update did not wake the idle loop after a heavy fault")
	}
}
