package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dutysched"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
)

// Whale duty records are advisory: an idle loop must not treat them as a
// reason to run another pass, or the duty actor keeps waking itself.
func TestWhaleDutyActorDoesNotWakeWaitingIdlePass(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", socketRuntimeDir(t))
	f, l := passFixture(t, "held-a")
	cfgDir := filepath.Join(f.root, "config", "tillr", "loops")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{"version":1,"id":"idle-duty","kind":"meta-loop","charters":["*"],"responsibility":"watch-alerts","responder":"operator-session","cadence":"1h","grace":"0s","completion":"none left","trigger":{"type":"schedule","interval":"1h"},"prose":{"instructions":"idle probe"},"mechanical":{"preconditions":[],"evidence_required":[],"postconditions":[],"on_violation":"refuse-close"}}`
	if err := os.WriteFile(filepath.Join(cfgDir, "idle-duty.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	startInProcessRelay(t, f.storePath)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// startTriggerNotify synchronously completes its initial subscription before
	// returning, so the test cannot race the duty write against relay setup.
	stopNotify := l.startTriggerNotify(ctx)
	defer stopNotify()

	waitReady := make(chan struct{}, 1)
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		waitReady <- struct{}{}
		return make(chan time.Time), func() {}
	}
	woke := make(chan error, 1)
	go func() {
		stop, err := l.waitForTrigger(ctx, nil, l.cfg.Now(), &LoopResult{})
		if err == nil && stop != "" {
			err = errors.New("unexpected stop: " + stop)
		}
		woke <- err
	}()
	select {
	case <-waitReady:
	case <-time.After(hangGuard):
		t.Fatal("waitForTrigger did not reach its notification select")
	}

	stepDone := make(chan struct{}, 1)
	l.actors.Ensure()
	l.actors.BugClassAudit.Timer = func(time.Duration) (<-chan time.Time, func()) {
		stepDone <- struct{}{}
		return make(chan time.Time), func() {}
	}
	stopDuty := l.startWhaleDutyActor(ctx, &LoopResult{})
	defer stopDuty()
	select {
	case <-stepDone:
	case <-time.After(hangGuard):
		t.Fatal("whale duty actor did not complete its first step")
	}
	reader, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var decisions int
	if err := reader.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type='whale-duty' AND object_id='watch-alerts'`, dutysched.EventDutyDecided).Scan(&decisions)
	}); err != nil {
		t.Fatal(err)
	}
	if decisions == 0 {
		t.Fatal("completed whale duty step committed no decision")
	}
	select {
	case err := <-woke:
		t.Fatalf("whale duty record woke waitForTrigger into passMode: %v", err)
	case <-time.After(150 * time.Millisecond):
	}

	writer, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.WriteTx(ctx, func(tx *store.Tx) error {
		id := "watch-alerts"
		_, err := tx.Append(event.Event{Kind: dutysched.EventDutyDelivered, ObjectType: "whale-duty", ObjectID: &id, At: time.Now().UTC(), Payload: []byte(`{}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-woke:
		t.Fatalf("whale duty delivery woke waitForTrigger into passMode: %v", err)
	case <-time.After(150 * time.Millisecond):
	}

	// Prove the still-waiting path and relay subscription can wake on a real
	// queue change after observing both suppressed duty commits.
	seedRefusalItem(t, writer, "item-after-duty")
	if err := notify.PublishContext(ctx, f.storePath, notify.Frame{Topic: notify.TopicQueueChanged}); err != nil {
		t.Fatalf("publish control queue wake: %v", err)
	}
	select {
	case err := <-woke:
		if err != nil {
			t.Fatalf("waitForTrigger after queue change: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("queue change did not wake the same waitForTrigger call")
	}
}

func TestWhaleDutyRecordsAreIdleTelemetry(t *testing.T) {
	for _, kind := range []string{dutysched.EventDutyDecided, dutysched.EventDutyDelivered} {
		if !isIdleTelemetryEvent(kind, "whale-duty") {
			t.Fatalf("isIdleTelemetryEvent(%q, whale-duty) = false, want true", kind)
		}
	}
	if isIdleTelemetryEvent(dutysched.EventDutyDecided, "item") {
		t.Fatal("a whale duty record on a non-whale object must stay a domain event")
	}
	if isIdleTelemetryEvent("item.update", "item") {
		t.Fatal("item.update must remain a non-telemetry event")
	}
}

func TestReconcileWhaleEscalationsPreservesEpisodeUntilDurableDisposition(t *testing.T) {
	f, l := passFixture(t, "breaker-item")
	at := l.cfg.Now()
	id := "breaker-item"
	plan := func() plannedApplication {
		d := Decision{ItemID: id, Action: ActionHold, Reason: ReasonRetryCircuitBreaker + ": retry ceiling", Attempt: 4}
		p := plannedApplication{decision: d}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			r := tx.Reader()
			states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{id})
			if err != nil {
				return err
			}
			generation := states[id].Reset
			p.decision.BreakerGeneration = &generation
			p.version, err = inputVersion(r, p.decision)
			return err
		})
		return p
	}
	reconcile := func(plans ...plannedApplication) {
		t.Helper()
		if err := l.reconcileWhaleEscalations(t.Context(), plans, at); err != nil {
			t.Fatal(err)
		}
	}
	check := func(total, active, closedEvents int) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			var n, a, c int
			r := tx.Reader()
			if err := r.QueryRow(`SELECT count(*),count(*) FILTER (WHERE closed_at IS NULL) FROM whale_escalations`).Scan(&n, &a); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND json_extract(payload,'$.status')='closed'`, whaleEscalationKind).Scan(&c); err != nil {
				return err
			}
			if n != total || a != active || c != closedEvents {
				t.Errorf("episodes total=%d active=%d close events=%d; want %d/%d/%d", n, a, c, total, active, closedEvents)
			}
			return nil
		})
	}
	first := plan()
	reconcile(first)
	reconcile(first)
	check(1, 1, 0)
	// Reopen the store with a fresh loop. A watch acknowledgement and a pass without
	// this item are not dispositions, even after a restart.
	l = f.loop(t, &recordingSteps{}, &itemContentStager{})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, "watch.alert.acknowledged", "alert", "breaker-item", struct{}{}, at)
	})
	reconcile()
	reconcile(first)
	check(1, 1, 0)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO retries(retry_id,item_id,supersedes_run_id,requested_by,reason,requested_at) VALUES ('retry-1',?,'run-1','owner','authorized reset',?)`, id, at.UnixMilli())
		return err
	})
	reconcile(first)
	check(1, 0, 1) // A stale plan may not reopen the old episode or open a new one.
	reconcile(plan())
	check(2, 1, 1)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, id)
		return err
	})
	reconcile()
	check(2, 0, 2)
}

func TestLoopPassPublishesPlannerBreakerDisposition(t *testing.T) {
	f, l := passFixture(t, "breaker-item")
	at := l.cfg.Now()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq,usage_tokens)
 VALUES ('run-breaker-item-a1','breaker-item','lane-1','fixture',?,1,?,?,'[]',1,16000000)`, run.StateExited, at.Add(-2*time.Second).UnixMilli(), at.Add(-time.Second).UnixMilli())
		return err
	})
	if d := decisionFor(t, l, "breaker-item").decision; d.BreakerGeneration == nil {
		t.Fatalf("fixture did not trip the planner breaker: %+v", d)
	}
	if _, err := l.pass(t.Context(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	s, err := store.OpenRead(t.Context(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(t.Context(), func(r *store.Reader) error {
		// The pass publishes its input snapshot, then admits the investigation.
		// That changes the queue and makes the snapshot correctly historical.
		snapshot, err := readiness.ReadQueueDispositionSnapshot(r)
		if err != nil {
			return err
		}
		if snapshot == nil {
			t.Fatal("pass did not publish a planner disposition")
		}
		if d, ok := snapshot.Items["breaker-item"]; !ok || d.Runnable || d.Hold.Reason != ReasonRetryCircuitBreaker {
			t.Errorf("pass did not publish its breaker disposition: %+v", snapshot)
		}
		if current, err := readiness.QueueDispositionCurrent(r, snapshot.InputSeq); err != nil || current {
			t.Errorf("admission did not invalidate the old planner snapshot: current=%v err=%v", current, err)
		}
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM whale_escalations WHERE item_id='breaker-item' AND closed_at IS NULL`).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("pass opened %d duties for the breaker, want 1", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
