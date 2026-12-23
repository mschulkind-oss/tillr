package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dutysched"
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
