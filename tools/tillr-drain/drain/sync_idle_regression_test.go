package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type recordingDocsWatcher struct {
	dirs  map[string]bool
	calls int
}

func (w *recordingDocsWatcher) Events() <-chan struct{} { return make(chan struct{}) }
func (w *recordingDocsWatcher) Close()                  {}
func (w *recordingDocsWatcher) UpdateDocs(dirs map[string]bool) {
	w.calls++
	w.dirs = dirs
}

func TestSyncActorQuotaOnlyWakeSkipsFullSync(t *testing.T) {
	ctx := context.Background()
	f, l, q, clock := idleQuotaFixture(t)
	q.set(t, 0.1)
	if err := l.refreshQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	fire, stop := idleFallbackLoop(t, ctx, l)
	defer stop()

	*clock = clock.Add(policy.QuotaProbeInterval + time.Second)
	beforeRuns := l.actors.Sync.Runs.Load()
	beforeEvent := maxEventSeq(t, f)
	fire()
	if got := l.actors.Sync.Runs.Load(); got != beforeRuns {
		t.Fatalf("quota-only wake ran runSyncStep (runs %d -> %d)", beforeRuns, got)
	}
	if got := quotaUpdatedSince(t, f, beforeEvent); got == 0 {
		t.Fatal("quota-only wake did not refresh quota")
	}
}

func TestDocsWatcherProjectionSkipsUnchangedStoreAndAddsNewBodyRef(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref='' WHERE item_id='item-a'`)
		return err
	})

	watcher := &recordingDocsWatcher{}
	l.updateDocsWatcherDirs(ctx, watcher)
	if watcher.calls != 1 {
		t.Fatalf("initial watcher update calls = %d, want 1", watcher.calls)
	}

	l.updateDocsWatcherDirs(ctx, watcher)
	if watcher.calls != 1 {
		t.Fatalf("unchanged store reran watcher update (calls %d)", watcher.calls)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET body_ref='docs/design/new.md#spec' WHERE item_id='item-a'`); err != nil {
			return err
		}
		id := "item-a"
		_, err := tx.Append(event.Event{Kind: "item.update", ObjectType: "item", ObjectID: &id, Payload: []byte(`{"body_ref":"docs/design/new.md#spec"}`), At: l.cfg.Now()})
		return err
	})

	l.updateDocsWatcherDirs(ctx, watcher)
	if watcher.calls != 2 {
		t.Fatalf("new body_ref did not rerun watcher update (calls %d)", watcher.calls)
	}
	if !watcher.dirs["docs/design"] && !watcher.dirs[l.cfg.Root+"/docs/design"] {
		t.Fatalf("watcher dirs missing new body_ref directory: %#v", watcher.dirs)
	}
}

func TestSyncActorFallbackIgnoresIdleActorNoise(t *testing.T) {
	f, l := passFixture(t, "idle-sync-noise")
	l.cfg.ExitWhenDrained = false
	ctx := t.Context()
	tick := make(chan time.Time, 1)
	armed := make(chan struct{}, 1)
	l.actors.Sync.Timer = func(time.Duration) (<-chan time.Time, func()) {
		armed <- struct{}{}
		return tick, func() {}
	}
	awaitTimer := func() {
		t.Helper()
		select {
		case <-armed:
		case <-time.After(5 * time.Second):
			t.Fatal("sync actor did not arm its timer")
		}
	}
	stop := l.startSyncActor(ctx, &LoopResult{})
	defer stop()
	awaitTimer()
	l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: l.syncedTrunkSHA(), Valid: true})
	l.setIdleState(l.captureIdleState(ctx, nil, l.cfg.Now()))
	if !l.syncIdleFallbackUnchanged(ctx) {
		t.Fatal("fixture did not settle into the sync idle state")
	}
	before := l.actors.Sync.Runs.Load()
	appendIdleActorNoise(t, f)
	tick <- l.cfg.Now()
	awaitTimer()
	if got := l.actors.Sync.Runs.Load(); got != before {
		t.Fatalf("idle actor noise ran a full sync (runs %d -> %d)", before, got)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999,'item.update','item','idle-sync-noise','{}')`)
		return err
	})
	tick <- l.cfg.Now()
	awaitTimer()
	if got := l.actors.Sync.Runs.Load(); got != before+1 {
		t.Fatalf("item update did not run sync (runs %d -> %d)", before, got)
	}
}
