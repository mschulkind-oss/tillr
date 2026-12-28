package drain

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func readLoopPassEvents(t *testing.T, storePath string) []event.Event {
	t.Helper()
	r, err := telemetrydb.OpenRead(context.Background(), telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	samples, err := r.ReadByKind(context.Background(), LoopPassKind)
	if err != nil {
		t.Fatal(err)
	}
	events := make([]event.Event, 0, len(samples))
	for _, s := range samples {
		ev := event.Event{
			Kind:       s.Kind,
			ObjectType: s.ObjectType,
			Payload:    s.Payload,
		}
		if s.ObjectID != "" {
			id := s.ObjectID
			ev.ObjectID = &id
		}
		events = append(events, ev)
	}
	return events
}

func TestLoopPassThrottlesToOneMinute(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Steps = &recordingSteps{}
	l.sessionID = "session-pass-1"
	l.sessionInitialized = true
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }

	// First pass writes drain.loop-pass.
	var result LoopResult
	if err := l.runPasses(context.Background(), &result); err != nil {
		t.Fatalf("first runPasses: %v", err)
	}
	if result.Stop != StopQueueDrained {
		t.Fatalf("first pass stop = %q, want %q", result.Stop, StopQueueDrained)
	}

	events := readLoopPassEvents(t, f.storePath)
	if len(events) != 1 {
		t.Fatalf("after first pass: got %d events, want 1", len(events))
	}
	if events[0].ObjectType != "session" {
		t.Fatalf("ObjectType = %q, want %q", events[0].ObjectType, "session")
	}
	if events[0].ObjectID == nil || *events[0].ObjectID == "" {
		t.Fatalf("ObjectID = %v, want non-empty", events[0].ObjectID)
	}
	if *events[0].ObjectID != "session-pass-1" {
		t.Fatalf("ObjectID = %q, want %q", *events[0].ObjectID, "session-pass-1")
	}
	var fact LoopPassFact
	if err := json.Unmarshal(events[0].Payload, &fact); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if fact.SessionID != "session-pass-1" {
		t.Fatalf("payload session_id = %q, want %q", fact.SessionID, "session-pass-1")
	}
	assertLoopPassSum(t, fact)

	// Pass 30 seconds later writes no second drain.loop-pass.
	now = now.Add(30 * time.Second)
	result = LoopResult{}
	if err := l.runPasses(context.Background(), &result); err != nil {
		t.Fatalf("second runPasses: %v", err)
	}
	if events = readLoopPassEvents(t, f.storePath); len(events) != 1 {
		t.Fatalf("after 30s pass: got %d events, want 1", len(events))
	}

	// Pass at 1 minute elapsed writes a second drain.loop-pass.
	now = now.Add(30 * time.Second)
	result = LoopResult{}
	if err := l.runPasses(context.Background(), &result); err != nil {
		t.Fatalf("third runPasses: %v", err)
	}
	if events = readLoopPassEvents(t, f.storePath); len(events) != 2 {
		t.Fatalf("after 1m pass: got %d events, want 2", len(events))
	}
}

type loopPassReportWriter struct {
	buf      *lockedBuffer
	onRecord func()
	once     sync.Once
}

func (w *loopPassReportWriter) Write(p []byte) (int, error) {
	n, err := w.buf.Write(p)
	if w.onRecord != nil && strings.Contains(w.buf.String(), "loop: the loop pass was not recorded:") {
		w.once.Do(w.onRecord)
	}
	return n, err
}

func TestLoopPassLogsWriteFailureWithoutStoppingLoop(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Steps = &recordingSteps{}
	l.sessionID = "session-pass-err"
	l.sessionInitialized = true
	l.sessionOptions = []store.OpenOption{store.WithBusyTimeout(0)}
	report := &lockedBuffer{}
	l.cfg.Report = &loopPassReportWriter{
		buf: report,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }

	// Block telemetry.db creation by placing a directory at its path right before
	// recordLoopPass writes so the telemetry write fails while state.db stays unaffected.
	telPath := telemetrydb.SiblingPath(f.storePath)
	l.beforeRecordLoopPass = func() {
		l.beforeRecordLoopPass = nil
		if err := os.RemoveAll(telPath); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(telPath, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var result LoopResult
	if err := l.runPasses(context.Background(), &result); err != nil {
		t.Fatalf("runPasses during telemetry write failure: %v", err)
	}
	if result.Stop != StopQueueDrained {
		t.Fatalf("stop = %q, want %q", result.Stop, StopQueueDrained)
	}
	if !strings.Contains(report.String(), "loop: the loop pass was not recorded:") {
		t.Fatalf("expected failure log in report, got %q", report.String())
	}

	if err := os.RemoveAll(telPath); err != nil {
		t.Fatal(err)
	}
	if events := readLoopPassEvents(t, f.storePath); len(events) != 0 {
		t.Fatalf("expected 0 events after failed write, got %d", len(events))
	}

	// Because lastLoopPassAt was not updated on failure, the next pass records without waiting 1m.
	result = LoopResult{}
	if err := l.runPasses(context.Background(), &result); err != nil {
		t.Fatalf("runPasses after telemetry recovery: %v", err)
	}
	if events := readLoopPassEvents(t, f.storePath); len(events) != 1 {
		t.Fatalf("expected 1 event after telemetry recovery, got %d", len(events))
	}
}

func assertLoopPassSum(t *testing.T, fact LoopPassFact) {
	t.Helper()
	if fact.WallMS < 0 {
		t.Fatalf("wall_ms = %d, want >= 0", fact.WallMS)
	}
	if fact.PhasesMS == nil {
		t.Fatal("phases_ms is nil, want populated map")
	}
	if _, ok := fact.PhasesMS[LoopPassRemainderPhase]; !ok {
		t.Fatalf("phases_ms missing remainder key %q: %+v", LoopPassRemainderPhase, fact.PhasesMS)
	}
	var sum int64
	for name, ms := range fact.PhasesMS {
		if ms < 0 {
			t.Fatalf("phase %q has negative duration %d", name, ms)
		}
		sum += ms
	}
	if sum != fact.WallMS {
		t.Fatalf("sum(phases_ms) = %d, want wall_ms = %d (phases: %+v)", sum, fact.WallMS, fact.PhasesMS)
	}
}

func TestLoopPassTimerRemainderAndAccumulation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	pt := newLoopPassTimer(func() time.Time { return now })

	// 1.5ms outside any named phase.
	now = now.Add(1500 * time.Microsecond)

	// Repeated phase accumulates sub-millisecond durations before truncating to ms:
	// 1.4ms + 1.4ms = 2.8ms -> 2ms.
	endA := pt.StartPhase("alpha")
	now = now.Add(1400 * time.Microsecond)
	endA()

	// 3.2ms outside any named phase.
	now = now.Add(3200 * time.Microsecond)

	endB := pt.StartPhase("beta")
	now = now.Add(5600 * time.Microsecond)
	endB()

	endA2 := pt.StartPhase("alpha")
	now = now.Add(1400 * time.Microsecond)
	endA2()

	// Total elapsed = 1.5 + 1.4 + 3.2 + 5.6 + 1.4 = 13.1ms -> wallMS = 13.
	// alpha = 2.8ms -> 2, beta = 5.6ms -> 5, other = 13 - (2 + 5) = 6.
	at, wallMS, phasesMS := pt.Finish()
	if !at.Equal(now) {
		t.Fatalf("at = %v, want %v", at, now)
	}
	if wallMS != 13 {
		t.Fatalf("wallMS = %d, want 13", wallMS)
	}
	if phasesMS["alpha"] != 2 {
		t.Fatalf("alpha = %d, want 2", phasesMS["alpha"])
	}
	if phasesMS["beta"] != 5 {
		t.Fatalf("beta = %d, want 5", phasesMS["beta"])
	}
	if phasesMS[LoopPassRemainderPhase] != 6 {
		t.Fatalf("other = %d, want 6", phasesMS[LoopPassRemainderPhase])
	}
	assertLoopPassSum(t, LoopPassFact{SessionID: "test", WallMS: wallMS, PhasesMS: phasesMS})
}

type timedSyncSteps struct {
	recordingSteps
	onSync func()
}

func (s *timedSyncSteps) Sync(ctx context.Context) (SyncOutcome, error) {
	if s.onSync != nil {
		s.onSync()
	}
	return s.recordingSteps.Sync(ctx)
}

func TestLoopPassPayloadCarriesWallAndPhaseTimes(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.sessionID = "session-pass-timing"
	l.sessionInitialized = true
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time {
		// Advance 250µs on each clock read so unattributed gaps exist too.
		now = now.Add(250 * time.Microsecond)
		return now
	}
	l.cfg.Steps = &timedSyncSteps{
		onSync: func() {
			now = now.Add(250 * time.Millisecond)
		},
	}

	var result LoopResult
	if err := l.runPasses(context.Background(), &result); err != nil {
		t.Fatalf("runPasses: %v", err)
	}
	if result.Stop != StopQueueDrained {
		t.Fatalf("stop = %q, want %q", result.Stop, StopQueueDrained)
	}

	events := readLoopPassEvents(t, f.storePath)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(events[0].Payload, &raw); err != nil {
		t.Fatalf("unmarshal raw payload: %v", err)
	}
	for _, key := range []string{"session_id", "wall_ms", "phases_ms"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("payload missing key %q: %s", key, string(events[0].Payload))
		}
	}

	var fact LoopPassFact
	if err := json.Unmarshal(events[0].Payload, &fact); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if fact.SessionID != "session-pass-timing" {
		t.Fatalf("session_id = %q, want %q", fact.SessionID, "session-pass-timing")
	}
	assertLoopPassSum(t, fact)

	if fact.WallMS < 250 {
		t.Fatalf("wall_ms = %d, want >= 250", fact.WallMS)
	}
	if got := fact.PhasesMS["refresh_documents"]; got < 250 {
		t.Fatalf("phases_ms[refresh_documents] = %d, want >= 250 (phases: %+v)", got, fact.PhasesMS)
	}
	for _, phase := range []string{"gate_restart", "observe_trunk", "refresh_documents", "plan", LoopPassRemainderPhase} {
		if _, ok := fact.PhasesMS[phase]; !ok {
			t.Fatalf("phases_ms missing expected phase %q: %+v", phase, fact.PhasesMS)
		}
	}
}

func TestLoopPassRealWallTimeAndWaitForTrigger(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.sessionID = "session-pass-real"
	l.sessionInitialized = true
	l.cfg.Now = time.Now
	l.cfg.ExitWhenDrained = false
	l.cfg.StorePollInterval = 25 * time.Millisecond
	l.cfg.NoNotify = true
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
		calls++
		ch := make(chan time.Time, 1)
		if calls == 1 {
			// Let the first pass wait 25ms and finish cleanly so drain.loop-pass is recorded.
			timer := time.AfterFunc(25*time.Millisecond, func() { ch <- time.Now() })
			return ch, func() { timer.Stop() }
		}
		// Cancel on the second pass so runPasses exits cleanly.
		cancel()
		return ch, func() {}
	}
	l.cfg.Steps = &timedSyncSteps{
		onSync: func() {
			time.Sleep(20 * time.Millisecond)
		},
	}

	var result LoopResult
	if err := l.runPasses(ctx, &result); err != nil {
		t.Fatalf("runPasses: %v", err)
	}

	events := readLoopPassEvents(t, f.storePath)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	var fact LoopPassFact
	if err := json.Unmarshal(events[0].Payload, &fact); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	assertLoopPassSum(t, fact)
	if fact.WallMS < 40 {
		t.Fatalf("wall_ms = %d, want >= 40 (phases: %+v)", fact.WallMS, fact.PhasesMS)
	}
	if fact.PhasesMS["refresh_documents"] < 15 {
		t.Fatalf("phases_ms[refresh_documents] = %d, want >= 15 (phases: %+v)", fact.PhasesMS["refresh_documents"], fact.PhasesMS)
	}
	if fact.PhasesMS["wait_for_trigger"] < 20 {
		t.Fatalf("phases_ms[wait_for_trigger] = %d, want >= 20 (phases: %+v)", fact.PhasesMS["wait_for_trigger"], fact.PhasesMS)
	}
}

func TestWaitForTriggerIdleLoopPassKeepsWatchQuiet(t *testing.T) {
	f, l := passFixture(t, "held-loop-pass")
	l.cfg.NoNotify = true
	l.cfg.ExitWhenDrained = false
	l.cfg.StorePollInterval = time.Minute
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	base := l.cfg.Now()
	var elapsed atomic.Int64
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(elapsed.Load())) }
	l.setIdleState(l.captureIdleState(ctx, nil, base))
	if l.idleState == nil {
		t.Fatal("could not capture idle state")
	}
	l.recordLoopPass(ctx, nil)

	rules, err := watch.LoadRules("../../tillr-watch/rules")
	if err != nil {
		t.Fatal(err)
	}
	var selected []watch.Rule
	for _, rule := range rules {
		if rule.ID == "drain-loop-no-pass" {
			selected = append(selected, rule)
		}
	}
	if len(selected) != 1 {
		t.Fatal("missing drain-loop-no-pass rule")
	}
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := watch.Evaluator{Store: s, Rules: selected, Clock: l.cfg.Now}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	ticks := make(chan time.Time)
	armed := make(chan struct{}, 1)
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		armed <- struct{}{}
		return ticks, func() {}
	}
	done := make(chan error, 1)
	go func() {
		_, err := l.waitForTrigger(ctx, nil, base, &LoopResult{})
		done <- err
	}()
	defer func() { cancel(); <-done }()
	awaitTimer := func() {
		t.Helper()
		select {
		case <-armed:
		case <-time.After(5 * time.Second):
			t.Fatal("idle wait did not rearm without running a pass")
		}
	}
	awaitTimer()
	for minute := 1; minute <= 15; minute++ {
		elapsed.Store(int64(time.Duration(minute) * time.Minute))
		select {
		case ticks <- l.cfg.Now():
		case <-time.After(5 * time.Second):
			t.Fatal("idle wait stopped receiving ticks")
		}
		awaitTimer()
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil || len(notices) != 0 {
			t.Fatalf("watch at idle minute %d: notices=%+v, err=%v", minute, notices, err)
		}
	}
	if got := len(readLoopPassEvents(t, f.storePath)); got != 16 {
		t.Fatalf("loop pass samples = %d, want one per idle minute plus startup", got)
	}
}
