package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestSyncActorFirstIndexRetryInvalidatesIdleHold(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	installQuestionGatedDefinition(t, f)
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	writeRepoFile(t, f.root, "briefs/item-a.md", "# Item A\n")
	ready := filepath.Join(t.TempDir(), "ready")
	l.cfg.QuestionsCmd = []string{"sh", "-c", `test -f "$1" && printf '%s' '{"index":{"documents":[{"path":"briefs/item-a.md","questions":[]}]}}'`, "index", ready}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc = 'briefs/item-a.md'`)
		return err
	})
	var result LoopResult
	if _, err := l.refreshDocuments(ctx, &result); err != nil {
		t.Fatal(err)
	}
	if err := l.seedActorCaches(ctx, &result); err != nil {
		t.Fatal(err)
	}
	l.actors.Active.Store(true)
	defer l.actors.Active.Store(false)

	// With notifications disabled the sync actor retries on its fallback timer,
	// even when no document, store row or ref changed.
	tick := make(chan time.Time, 1)
	scanned := make(chan struct{}, 1)
	l.actors.Sync.Timer = func(time.Duration) (<-chan time.Time, func()) {
		scanned <- struct{}{}
		return tick, func() {}
	}
	stop := l.startSyncActor(ctx, &result)
	defer stop()
	waitScan := func() {
		t.Helper()
		select {
		case <-scanned:
		case <-time.After(hangGuard):
			t.Fatal("sync actor did not finish scan")
		}
	}
	waitScan()
	hold := mustPlan(t, l)[0].decision
	if hold.Reason != ReasonQuestionsUnknown {
		t.Fatalf("before retry: %s / %s", hold.Action, hold.Reason)
	}
	now := l.cfg.Now()
	l.setIdleState(l.captureIdleState(ctx, []Decision{hold}, now))
	if !l.idleUnchanged(ctx, now) {
		t.Fatal("unknown hold did not settle into idle")
	}
	if err := os.WriteFile(ready, nil, 0600); err != nil {
		t.Fatal(err)
	}
	tick <- now
	waitScan()
	waitForCondition(t, "the retried question index to publish", func() bool {
		return l.cachedVantageQuestions() != nil
	})
	if changed, err := l.hasNonTelemetryEventAfter(ctx, l.idleState.eventSeq); err != nil || changed {
		t.Fatalf("unexpected store change: %v / %v", changed, err)
	}
	if l.idleUnchanged(ctx, now) {
		t.Fatal("idle still skips planning after the first index became available")
	}
	if d := mustPlan(t, l)[0].decision; d.Action != ActionDispatch {
		t.Fatalf("after retry: %s / %s", d.Action, d.Reason)
	}
	gen := l.actors.DocsGen.Load()
	tick <- now
	waitScan()
	if l.actors.DocsGen.Load() != gen {
		t.Fatal("unchanged index invalidated planning again")
	}
}
