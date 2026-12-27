package drain

import (
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestIdleFingerprintAndRestartCacheSkipUnchangedDataVersion(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	ctx := t.Context()
	now := l.cfg.Now().UTC()
	l.enablePollReader()
	defer func() {
		l.disableAndClosePollReader()
		l.closeIdleReader()
	}()

	l.setIdleState(l.captureIdleState(ctx, nil, now))
	if l.idleState == nil {
		t.Fatal("could not capture idle state")
	}

	queriesAfterCapture := l.idleWait.fpQueries.Load()
	if queriesAfterCapture != 1 {
		t.Fatalf("fpQueries after captureIdleState = %d, want 1", queriesAfterCapture)
	}

	for i := 0; i < 5; i++ {
		if !l.idleUnchanged(ctx, now) {
			t.Fatalf("tick %d: idleUnchanged = false, want true", i)
		}
		if !l.idleFallbackUnchanged(ctx, false) {
			t.Fatalf("tick %d: idleFallbackUnchanged = false, want true", i)
		}
	}
	if got := l.idleWait.fpQueries.Load(); got != 1 {
		t.Fatalf("fpQueries after 5 idle ticks = %d, want 1 (should hit data_version cache)", got)
	}
	// idleUnchanged reads the fingerprint each tick, so it alone hits the cache.
	// idleFallbackUnchanged returns early on the cheap actionable-event-head
	// frontier check and never reaches the fingerprint cache.
	if hits := l.idleWait.fpCacheHits.Load(); hits != 5 {
		t.Fatalf("fpCacheHits = %d, want 5 (one per idleUnchanged tick)", hits)
	}

	// Appending a non-telemetry event from another connection bumps data_version and wakes idleUnchanged.
	itemID := "held-a"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind: "item.update", ObjectType: "item", ObjectID: &itemID, Payload: []byte(`{}`), At: now,
		})
		return err
	})
	if l.idleUnchanged(ctx, now) {
		t.Fatal("idleUnchanged = true after external item.update write, want false")
	}
	if got := l.idleWait.fpQueries.Load(); got != 2 {
		t.Fatalf("fpQueries after write = %d, want 2", got)
	}

	// Verify restarterPendingWith caches on data_version and EventHeadSeq.
	pending, err := l.restarterPendingWith(ctx, nil)
	if err != nil || pending {
		t.Fatalf("initial restarterPendingWith = (%v, %v), want (false, nil)", pending, err)
	}
	for i := 0; i < 5; i++ {
		pending, err = l.restarterPendingWith(ctx, nil)
		if err != nil || pending {
			t.Fatalf("cached restarterPendingWith[%d] = (%v, %v), want (false, nil)", i, pending, err)
		}
	}
	if got := l.restartCache.queries.Load(); got != 1 {
		t.Fatalf("restartCacheQueries = %d, want 1", got)
	}
	if hits := l.restartCache.hits.Load(); hits < 5 {
		t.Fatalf("restartCacheHits = %d, want >= 5", hits)
	}

	// A non-event write bumps data_version without advancing EventHeadSeq; ReadState must still be skipped.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET updated_at = updated_at + 1 WHERE item_id = ?`, itemID)
		return err
	})
	pending, err = l.restarterPendingWith(ctx, nil)
	if err != nil || pending {
		t.Fatalf("restarterPendingWith after non-event write = (%v, %v), want (false, nil)", pending, err)
	}
	if got := l.restartCache.queries.Load(); got != 1 {
		t.Fatalf("restartCacheQueries after non-event write = %d, want 1", got)
	}

	// Appending a restart request advances EventHeadSeq and triggers a fresh ReadState.
	reqPayload, err := json.Marshal(restart.Request{
		ID:   "req-1",
		Role: restart.RoleDrain,
	})
	if err != nil {
		t.Fatal(err)
	}
	reqID := "req-1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind: restart.RequestKind, ObjectType: "restart", ObjectID: &reqID, Payload: reqPayload, At: now,
		})
		return err
	})
	pending, err = l.restarterPendingWith(ctx, nil)
	if err != nil || !pending {
		t.Fatalf("restarterPendingWith after restart request = (%v, %v), want (true, nil)", pending, err)
	}
	if got := l.restartCache.queries.Load(); got != 2 {
		t.Fatalf("restartCacheQueries after restart request = %d, want 2", got)
	}
}
