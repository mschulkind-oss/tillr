package drain

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/capacity"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func TestIdleTriggerBacksOffAfterNoStateChange(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	l.cfg.StorePollInterval = time.Minute
	l.actors.Ensure()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := l.cfg.Now().UTC()
	l.setIdleState(l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, now))
	if l.idleState == nil {
		t.Fatal("could not capture an idle state")
	}

	fallback := make(chan time.Time, 1)
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) { return fallback, func() {} }
	done := make(chan error, 1)
	go func() {
		stop, err := l.waitForTrigger(ctx, nil, now, &LoopResult{})
		if err == nil && stop != "" {
			err = fmt.Errorf("unexpected stop %q", stop)
		}
		done <- err
	}()

	l.actors.SignalPass()
	select {
	case err := <-done:
		t.Fatalf("unchanged idle wake bypassed backoff: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	for range 4 {
		fallback <- now.Add(time.Minute)
		select {
		case err := <-done:
			t.Fatalf("unchanged fallback bypassed idle backoff: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		id := "held-a"
		_, err := tx.Append(event.Event{
			Kind: "item.update", ObjectType: "item", ObjectID: &id,
			Payload: []byte(`{"reason":"wake"}`), At: now,
		})
		return err
	})
	fallback <- now.Add(2 * time.Minute)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("real store change did not release the idle wait")
	}
}

func TestDefaultWaitReportsFiveHoldsOnceAcrossTenIdlePasses(t *testing.T) {
	f, l := passFixture(t, "held-0", "held-1", "held-2", "held-3", "held-4", "held-5", "held-6")
	l.cfg.ExitWhenDrained = false
	l.cfg.StorePollInterval = time.Millisecond
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})
	var report bytes.Buffer
	l.cfg.Report = &report
	var result LoopResult
	// Startup is not an idle pass: sync reports once before waiting begins.
	if _, err := l.refreshDocuments(context.Background(), &result); err != nil {
		t.Fatal(err)
	}
	report.Reset()
	pass := func() {
		t.Helper()
		stop, err := l.pass(context.Background(), &result)
		if err != nil || stop != "" {
			t.Fatalf("default idle pass stopped: %s / %v", stop, err)
		}
	}
	pass()
	first := report.String()
	if strings.Count(first, "\n") != 1 || !strings.Contains(first, "7 held item(s)") || !strings.Contains(first, "waiting for a trigger") {
		t.Fatalf("waiting summary: %q", first)
	}
	for i := 0; i < 7; i++ {
		present := strings.Contains(first, fmt.Sprintf("held-%d (%s)", i, ReasonBlocked))
		if present != (i < 5) {
			t.Fatalf("summary must name only the first five holds: %q", first)
		}
	}
	for i := 0; i < emptyPassRepeats; i++ {
		pass()
	}
	if report.String() != first {
		t.Fatalf("%d idle passes added output: %q", emptyPassRepeats, report.String()[len(first):])
	}
	// A reason changing beyond the five printed examples is still a changed queue.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'held-6'`, StateLanded)
		return err
	})
	pass()
	// The idle-skip veto line may also log here; only the hold summary is counted.
	if n := strings.Count(report.String(), "planned nothing dispatchable"); n != 2 {
		t.Fatalf("changed hold produced %d summaries, want 2: %q", n, report.String())
	}
}

func TestIdleLoopDoesNotReplanUnchangedHeldItems(t *testing.T) {
	const heldCount = 60
	ids := make([]string, heldCount)
	for i := range ids {
		ids[i] = fmt.Sprintf("held-%03d", i)
	}
	f, l := passFixture(t, ids...)
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	l.cfg.StorePollInterval = time.Millisecond
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})
	var report bytes.Buffer
	l.cfg.Report = &report
	var result LoopResult
	ctx := context.Background()
	if _, err := l.refreshDocuments(ctx, &result); err != nil {
		t.Fatal(err)
	}
	report.Reset()

	var planCalls atomic.Int64
	planDefinitionCalls.Store(&planCalls)
	t.Cleanup(func() { planDefinitionCalls.Store(nil) })

	pass := func() {
		t.Helper()
		stop, err := l.pass(ctx, &result)
		if err != nil || stop != "" {
			t.Fatalf("idle pass stopped: %s / %v", stop, err)
		}
	}

	// First idle pass plans once and reports the held summary.
	pass()
	if got := planCalls.Load(); got != 1 {
		t.Fatalf("after first idle pass: planDefinition calls = %d, want 1", got)
	}
	if !strings.Contains(report.String(), fmt.Sprintf("%d held item(s)", heldCount)) {
		t.Fatalf("waiting summary = %q, want %d held item(s)", report.String(), heldCount)
	}

	// Repeated idle passes over an unchanged store do not re-plan.
	for i := 0; i < 20; i++ {
		pass()
	}
	if got := planCalls.Load(); got != 1 {
		t.Fatalf("after 20 unchanged idle passes: planDefinition calls = %d, want 1", got)
	}

	// Session telemetry events alone do not trigger a re-plan.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		sess := "sess-idle"
		_, err := tx.Append(event.Event{
			Kind:       LoopPassKind,
			ObjectType: "session",
			ObjectID:   &sess,
			Payload:    []byte(`{"session_id":"sess-idle","wall_ms":1,"phases_ms":{"other":1}}`),
			At:         l.cfg.Now().UTC(),
		})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       CheckpointNotRestartedKind,
			ObjectType: "session",
			ObjectID:   &sess,
			Payload:    []byte(`{"log_frames":10,"log_bytes":40960,"consecutive_cycles":1,"session_id":"sess-idle"}`),
			At:         l.cfg.Now().UTC(),
		})
		return err
	})
	for i := 0; i < 5; i++ {
		pass()
	}
	if got := planCalls.Load(); got != 1 {
		t.Fatalf("after telemetry events: planDefinition calls = %d, want 1", got)
	}

	// A changed hold wakes the loop to plan again, then returns to quiet idle.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, ids[heldCount-1])
		return err
	})
	pass()
	if got := planCalls.Load(); got != 2 {
		t.Fatalf("after changed hold: planDefinition calls = %d, want 2", got)
	}
	pass()
	if got := planCalls.Load(); got != 2 {
		t.Fatalf("after settling post-change: planDefinition calls = %d, want 2", got)
	}

	// A new item wakes the loop to plan again.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		now := l.cfg.Now().UTC().UnixMilli()
		if _, err := tx.Exec(`INSERT INTO items(item_id, state, title, rank, updated_at) VALUES (?, ?, ?, ?, ?)`,
			"held-new", StateInQueue, "new held item", "zzzz", now); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateBlocked, "held-new")
		return err
	})
	pass()
	if got := planCalls.Load(); got != 3 {
		t.Fatalf("after new item: planDefinition calls = %d, want 3", got)
	}

	// A trunk move wakes the loop to plan again.
	writeForkFile(t, filepath.Join(f.root, "idle-move.txt"), "moved\n")
	runGit(t, f.root, "add", "idle-move.txt")
	runGit(t, f.root, "commit", "-qm", "move trunk")
	pass()
	if got := planCalls.Load(); got != 4 {
		t.Fatalf("after trunk move: planDefinition calls = %d, want 4", got)
	}

	// A finished run wakes the loop to plan again.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		now := l.cfg.Now().UTC().UnixMilli()
		_, err := tx.Exec(`INSERT OR IGNORE INTO lanes(lane_id, state) VALUES (?, ?)`, "lane-1", "free")
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			"run-idle-finished", ids[0], "lane-1", "stub", "exited", now-1000, now)
		return err
	})
	pass()
	if got := planCalls.Load(); got != 5 {
		t.Fatalf("after finished run: planDefinition calls = %d, want 5", got)
	}
}

type idleWaitSignal struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	waiting chan struct{}
	once    sync.Once
}

func (s *idleWaitSignal) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.buf.Write(p)
	if strings.Contains(s.buf.String(), "waiting for a trigger") {
		s.once.Do(func() { close(s.waiting) })
	}
	return n, err
}

func TestIdleLoopRunDoesNotReplanUntilChange(t *testing.T) {
	const heldCount = 60
	ids := make([]string, heldCount)
	for i := range ids {
		ids[i] = fmt.Sprintf("held-%03d", i)
	}
	f := newRefusalLoopFixture(t, ids...)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	l.cfg.StorePollInterval = 10 * time.Millisecond
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	sig := &idleWaitSignal{waiting: make(chan struct{})}
	l.cfg.Report = sig

	var planCalls atomic.Int64
	planDefinitionCalls.Store(&planCalls)
	t.Cleanup(func() { planDefinitionCalls.Store(nil) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := l.Run(ctx)
		done <- err
	}()

	select {
	case <-sig.waiting:
	case err := <-done:
		t.Fatalf("loop exited before reaching idle wait: %v", err)
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for loop to enter idle wait")
	}

	// Let the initial pass's deferred cleanup and startup goroutines settle before
	// sampling settledCalls (sig.waiting fires inside pass() before its defers run).
	time.Sleep(50 * time.Millisecond)
	settledCalls := planCalls.Load()
	if settledCalls == 0 {
		t.Fatal("expected at least one planDefinition call before entering idle wait")
	}

	// Across many fallback poll intervals with no store change, planDefinition must not run again.
	time.Sleep(150 * time.Millisecond)
	if got := planCalls.Load(); got != settledCalls {
		t.Fatalf("planDefinition ran while idle with unchanged store: got %d, want %d", got, settledCalls)
	}

	// A changed hold wakes the loop to plan again.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, ids[0])
		return err
	})
	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		if planCalls.Load() > settledCalls {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := planCalls.Load(); got <= settledCalls {
		t.Fatalf("changed hold did not wake idle Loop.Run to re-plan: got %d, want > %d", got, settledCalls)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Loop.Run returned error on cancel: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for Loop.Run to stop")
	}
}

// changeOnIdleReport changes an input synchronously from inside an idle report.
// The report follows the plan read and precedes the idle snapshot.
type changeOnIdleReport struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	change func()
	once   sync.Once
	done   chan struct{}
}

func (s *changeOnIdleReport) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.buf.Write(p)
	if strings.Contains(s.buf.String(), "waiting for a trigger") || strings.Contains(s.buf.String(), "waiting for trunk or store change") {
		s.once.Do(func() {
			s.change()
			close(s.done)
		})
	}
	return n, err
}

// A hold that changes after the pass read its plan but before the loop records
// what it is idle on must still wake the loop: the idle record may not absorb a
// change the plan never saw.
func TestIdleLoopRunReplansAfterChangeBetweenPlanAndIdleRecord(t *testing.T) {
	f := newRefusalLoopFixture(t, "held-a", "held-b")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	l.cfg.StorePollInterval = 10 * time.Millisecond
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	var planCalls atomic.Int64
	var settledCalls int64
	sig := &changeOnIdleReport{done: make(chan struct{})}
	sig.change = func() {
		settledCalls = planCalls.Load()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, "held-a")
			return err
		})
	}
	l.cfg.Report = sig
	planDefinitionCalls.Store(&planCalls)
	t.Cleanup(func() { planDefinitionCalls.Store(nil) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := l.Run(ctx)
		done <- err
	}()

	select {
	case <-sig.done:
	case err := <-done:
		t.Fatalf("loop exited before reaching idle wait: %v", err)
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for loop to enter idle wait")
	}
	if settledCalls == 0 {
		t.Fatal("expected at least one planDefinition call before entering idle wait")
	}
	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) && planCalls.Load() <= settledCalls {
		time.Sleep(10 * time.Millisecond)
	}
	if got := planCalls.Load(); got <= settledCalls {
		t.Fatalf("hold changed before the idle record did not wake Loop.Run to re-plan: got %d, want > %d", got, settledCalls)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Loop.Run returned error on cancel: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for Loop.Run to stop")
	}
}

func TestIdleLoopWithHeldItemsRunsRollingCheckOnIntervalAndTrunkMove(t *testing.T) {
	f, l := passFixture(t, "held-a", "held-b")
	steps := &unknownDocumentRollingSteps{}
	l.cfg.Steps = steps
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})
	at := l.cfg.Now()
	l.cfg.Now = func() time.Time { return at }
	// Each idle poll advances the fixed clock by one fallback replan interval, so
	// the unchanged-frontier backstop can come due; a pinned clock never replans.
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		ch := make(chan time.Time, 1)
		at = at.Add(l.fallbackReplanInterval())
		ch <- at
		return ch, func() {}
	}

	var result LoopResult
	pass := func(wantRolling int) {
		t.Helper()
		if stop, err := l.pass(context.Background(), &result); err != nil || stop != "" {
			t.Fatalf("idle pass: %s / %v", stop, err)
		}
		if steps.rollingCalls != wantRolling {
			t.Fatalf("rolling checks = %d, want %d", steps.rollingCalls, wantRolling)
		}
	}

	// The first pass runs the rolling check; idle polls between intervals do not repeat it.
	pass(1)
	pass(1)
	pass(1)

	// Advancing by RollingEvery runs the rolling check once more, then skips polls between.
	at = at.Add(RollingEvery)
	pass(2)
	pass(2)
	pass(2)

	// Advancing again runs the rolling check once more, then skips polls between.
	at = at.Add(RollingEvery)
	pass(3)
	pass(3)

	// Moving trunk runs one rolling check.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "new tip while idle")
	pass(4)
	pass(4)
}

func TestIdleReplansWhenInitialQuestionIndexArrives(t *testing.T) {
	for _, when := range []string{"before capture", "after capture"} {
		t.Run(when, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			installQuestionGatedDefinition(t, f)
			l.cfg.ExitWhenDrained = false
			l.cfg.NoNotify = true
			l.cfg.StorePollInterval = time.Millisecond
			var stagedBase string
			l.cfg.Stage = stagerFunc(func(_ context.Context, spec StageSpec) error {
				stagedBase = spec.BaseSHA
				return nil
			})
			writeForkFile(t, filepath.Join(f.root, "plan.md"), "# Plan\n")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET design_doc = 'plan.md'`)
				return err
			})
			var result LoopResult
			if _, err := l.refreshDocuments(ctx, &result); err != nil {
				t.Fatal(err)
			}
			if _, err := l.refreshTrunkCache(ctx, l.syncedTrunkSHA()); err != nil {
				t.Fatal(err)
			}
			l.actors.Active.Store(true)
			defer l.actors.Active.Store(false)
			at := l.cfg.Now()
			if !l.actors.BeginIndexRefresh(at) {
				t.Fatal("initial question index refresh already running")
			}

			// Prepare the index outside the report callback: a refresh error there
			// would try to report again while the loop holds its report lock.
			idx := vantage.ParseIndex([]byte(`{"index":{"documents":[{"path":"plan.md","questions":[]}]}}`), "fixture")
			snapshot := bgactors.IndexSnapshot{Questions: vantage.Preloaded(f.root, idx), TrunkSHA: result.SyncedSHA, ReadAt: at}
			publish := func() {
				l.actors.SetLastGoodIndex(snapshot)
				l.actors.EndIndexRefresh()
				l.actors.DocsGen.Add(1)
			}
			report := &changeOnIdleReport{done: make(chan struct{}), change: func() {
				if when == "before capture" {
					publish()
				}
			}}
			l.cfg.Report = report
			pass := func() {
				t.Helper()
				if stop, err := l.pass(ctx, &result); stop != "" || err != nil {
					t.Fatalf("pass: %s / %v", stop, err)
				}
			}
			pass()
			if !strings.Contains(report.buf.String(), ReasonQuestionsUnknown) || result.Dispatched != 0 {
				t.Fatalf("expected questions-unknown during initial refresh: %s", report.buf.String())
			}
			if when == "after capture" {
				if !l.idleUnchanged(ctx, at) {
					t.Fatal("unchanged refresh should stay idle")
				}
				publish()
			}
			// No notification, store edit or ref change to force the next pass.
			pass()
			drainOwned(t, l, &result)
			if result.Dispatched != 1 || stagedBase != result.SyncedSHA || result.SyncedSHA != runGit(t, f.root, "rev-parse", TrunkRef) {
				t.Fatalf("expected one dispatch at synced tip after index publication: staged %q, result %+v\n%s", stagedBase, result, report.buf.String())
			}
		})
	}
}

func TestIdleCaptureRejectsTrunkMoveSinceDocumentSync(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	l.cfg.StorePollInterval = time.Millisecond
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})
	var result LoopResult
	ctx := context.Background()
	synced, err := l.refreshDocuments(ctx, &result)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a commit landing on trunk after refreshDocuments and before
	// planNothing/captureIdleState finishes entering trigger wait.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "commit during enter-wait")
	moved := runGit(t, f.root, "rev-parse", TrunkRef)
	if moved == synced {
		t.Fatalf("expected trunk to advance beyond %s", synced)
	}
	var triggerWaited bool
	at := l.cfg.Now()
	l.cfg.Now = func() time.Time { return at }
	l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
		triggerWaited = true
		// Advance the fixed clock so the unchanged-frontier backstop can come due.
		at = at.Add(l.fallbackReplanInterval())
		ch := make(chan time.Time, 1)
		ch <- at
		return ch, func() {}
	}
	stop, err := l.planNothing(ctx, []Decision{{ItemID: "held-a", Action: ActionHold, Reason: ReasonBlocked}}, nil, l.cfg.Now(), &result)
	if err != nil || stop != "" {
		t.Fatalf("planNothing: stop=%q err=%v", stop, err)
	}
	if l.idleState != nil {
		t.Fatalf("captured idle state for unsynced trunk %s (synced %s)", moved, synced)
	}
	if triggerWaited {
		t.Fatal("planNothing entered trigger wait even though trunk moved since refreshDocuments")
	}
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("next pass: stop=%q err=%v", stop, err)
	}
	if result.SyncedSHA != moved {
		t.Fatalf("next pass SyncedSHA = %s, want %s", result.SyncedSHA, moved)
	}
}

func TestPlanNothingWithActiveActorsWakesSyncAndWaitsWhenTrunkMoved(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	l.cfg.StorePollInterval = DefaultFallbackPollInterval
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})
	var result LoopResult
	ctx := context.Background()
	synced, err := l.refreshDocuments(ctx, &result)
	if err != nil {
		t.Fatal(err)
	}
	l.actors.Ensure()
	l.actors.Active.Store(true)
	t.Cleanup(func() { l.actors.Active.Store(false) })

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "commit after sync")
	moved := runGit(t, f.root, "rev-parse", TrunkRef)
	if moved == synced {
		t.Fatalf("expected trunk to advance beyond %s", synced)
	}
	l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: moved, Valid: true})
	var triggerWaited, syncWokenBeforeWait bool
	l.triggerTimer = func(d time.Duration) (<-chan time.Time, func()) {
		triggerWaited = true
		select {
		case <-l.actors.SyncWakeChan():
			syncWokenBeforeWait = true
		default:
		}
		ch := make(chan time.Time, 1)
		ch <- l.cfg.Now()
		return ch, func() {}
	}
	stop, err := l.planNothing(ctx, []Decision{{ItemID: "held-a", Action: ActionHold, Reason: ReasonBlocked}}, nil, l.cfg.Now(), &result)
	if err != nil || stop != "" {
		t.Fatalf("planNothing: stop=%q err=%v", stop, err)
	}
	if l.idleState != nil {
		t.Fatalf("captured idle state for unsynced trunk %s (synced %s)", moved, synced)
	}
	if !triggerWaited {
		t.Fatal("planNothing returned without waiting while actorsActive; passMode will spin without inline sync")
	}
	if !syncWokenBeforeWait {
		t.Fatal("planNothing did not wake sync actor before waiting when trunk moved since sync")
	}
}

func TestIdleUnchangedIgnoresTelemetryAndWakesOnTrunkOrDocsChange(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})
	l.actors.Active.Store(true)
	t.Cleanup(func() { l.actors.Active.Store(false) })
	l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: "abc", Valid: true})

	ctx := context.Background()
	l.idleState = l.captureIdleState(ctx, nil, l.cfg.Now().UTC())
	if l.idleState == nil {
		t.Fatal("expected non-nil idleState")
	}

	// Recording an idle telemetry event must keep idleUnchanged true.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		sid := "session-1"
		_, err := tx.Append(event.Event{
			Kind:       LoopPassKind,
			ObjectType: "session",
			ObjectID:   &sid,
			Payload:    []byte(`{}`),
			At:         l.cfg.Now().UTC(),
		})
		return err
	})
	if !l.idleUnchanged(ctx, l.cfg.Now().UTC()) {
		t.Fatal("idleUnchanged returned false when only telemetry event was appended")
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, kind := range []string{"watch.alert.escalated", "watch.alert.reopened", "watch.alert.settled", "watch.alert.acknowledged", "watch.alert.investigated"} {
			if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (?,?,'alert','advisory-alert','{}')`, l.cfg.Now().UnixMilli(), kind); err != nil {
				return err
			}
		}
		return nil
	})
	if skip, reason := l.idleUnchangedReason(ctx, l.cfg.Now().UTC()); !skip {
		t.Fatalf("advisory alert lifecycle events vetoed idle skip: %s", reason)
	}

	// Any trunk tip change in trunkCache must wake the idle loop.
	l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: "def", Valid: true})
	if l.idleUnchanged(ctx, l.cfg.Now().UTC()) {
		t.Fatal("idleUnchanged returned true when cached trunk tip changed")
	}
}

func TestSyncActorIgnoresConcurrentIdleTelemetryEvents(t *testing.T) {
	runCase := func(t *testing.T, ev event.Event, wantBump bool) {
		t.Helper()
		f, l := passFixture(t, "held-a")
		l.cfg.ExitWhenDrained = false
		l.cfg.NoNotify = true
		l.cfg.StorePollInterval = time.Hour
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
			return err
		})
		ctx := context.Background()
		var result LoopResult
		if _, err := l.refreshDocuments(ctx, &result); err != nil {
			t.Fatal(err)
		}
		if err := l.seedActorCaches(ctx, &result); err != nil {
			t.Fatal(err)
		}
		l.actors.Active.Store(true)
		t.Cleanup(func() { l.actors.Active.Store(false) })

		now := l.cfg.Now().UTC()
		l.idleState = l.captureIdleState(ctx, nil, now)
		if l.idleState == nil {
			t.Fatal("expected non-nil idleState")
		}
		beforeDocsGen := l.actors.DocsGen.Load()

		var injected atomic.Bool
		ev.At = now
		l.cfg.Now = func() time.Time {
			if injected.CompareAndSwap(false, true) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Append(ev)
					return err
				})
			}
			return now
		}

		scanDone := make(chan struct{})
		var scanOnce sync.Once
		l.actors.Sync.Timer = func(time.Duration) (<-chan time.Time, func()) {
			scanOnce.Do(func() { close(scanDone) })
			return make(chan time.Time), func() {}
		}

		stopSync := l.startSyncActor(ctx, &result)
		select {
		case <-scanDone:
		case <-time.After(hangGuard):
			stopSync()
			t.Fatal("timed out waiting for sync actor scan to finish")
		}
		stopSync()

		if !injected.Load() {
			t.Fatal("sync actor did not invoke runSyncStep")
		}
		gotBump := l.actors.DocsGen.Load() > beforeDocsGen
		if gotBump != wantBump {
			t.Fatalf("DocsGen bumped = %v (before=%d after=%d), want %v", gotBump, beforeDocsGen, l.actors.DocsGen.Load(), wantBump)
		}
		if ev.Kind == quotaUpdatedKind && !l.syncWakeUnchanged(ctx) {
			t.Fatal("backend quota poll changed the sync actor's store frontier")
		}
		if gotUnchanged := l.idleUnchanged(ctx, now); gotUnchanged == wantBump {
			t.Fatalf("idleUnchanged = %v, want %v", gotUnchanged, !wantBump)
		}
	}

	t.Run("telemetry event does not bump DocsGen", func(t *testing.T) {
		sid := "session-1"
		runCase(t, event.Event{
			Kind:       LoopPassKind,
			ObjectType: "session",
			ObjectID:   &sid,
			Payload:    []byte(`{}`),
		}, false)
	})

	t.Run("cgroup-pids telemetry does not bump DocsGen", func(t *testing.T) {
		cid := "cgroup-1"
		runCase(t, event.Event{
			Kind:       CgroupPidsKind,
			ObjectType: "cgroup",
			ObjectID:   &cid,
			Payload:    []byte(`{}`),
		}, false)
	})

	t.Run("capacity telemetry does not bump DocsGen", func(t *testing.T) {
		did := "drain"
		runCase(t, event.Event{
			Kind:       capacity.EventKind,
			ObjectType: "drain",
			ObjectID:   &did,
			Payload:    []byte(`{}`),
		}, false)
	})

	t.Run("read-face-timing telemetry does not bump DocsGen", func(t *testing.T) {
		fid := "drain.why"
		runCase(t, event.Event{
			Kind:       ReadFaceTimingKind,
			ObjectType: "read_face",
			ObjectID:   &fid,
			Payload:    []byte(`{}`),
		}, false)
	})

	t.Run("backend quota poll does not bump DocsGen", func(t *testing.T) {
		id := "fixture"
		runCase(t, event.Event{
			Kind:       quotaUpdatedKind,
			ObjectType: "backend",
			ObjectID:   &id,
			Payload:    []byte(`{}`),
		}, false)
	})

	t.Run("non-telemetry event bumps DocsGen", func(t *testing.T) {
		id := "held-a"
		runCase(t, event.Event{
			Kind:       "item.update",
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    []byte(`{}`),
		}, true)
	})
}

func TestIdleLoopWaitsThroughHeartbeatCPUAndCheckpointUntilStoreOrTrunkChange(t *testing.T) {
	runWakeCase := func(t *testing.T, wake func(t *testing.T, f refusalLoopFixture, ids []string)) {
		t.Helper()
		t.Setenv("XDG_RUNTIME_DIR", socketRuntimeDir(t))
		const heldCount = 8
		ids := make([]string, heldCount)
		for i := range ids {
			ids[i] = fmt.Sprintf("held-%02d", i)
		}
		f := newRefusalLoopFixture(t, ids...)
		startInProcessRelay(t, f.storePath)

		l := f.loop(t, &recordingSteps{}, &itemContentStager{})
		l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
		l.cfg.ExitWhenDrained = false
		l.cfg.NoNotify = false
		l.cfg.StorePollInterval = DefaultFallbackPollInterval
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
			return err
		})

		base := time.Date(2026, 11, 29, 3, 4, 0, 0, time.UTC)
		var offset atomic.Int64
		l.cfg.Now = func() time.Time { return base.Add(time.Duration(offset.Load())) }

		fakeProc := filepath.Join(t.TempDir(), "proc")
		l.procRoot = fakeProc
		l.selfPID = 500
		writeFakeProcEntry(t, fakeProc, 500, "tillr-drain", "S", 10, 10, 1000, "tillr-drain", "loop")

		l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
			return make(chan time.Time), func() {}
		}
		hbTicks := make(chan time.Time)
		l.heartbeatClock = func() heartbeatTicker { return heartbeatTicker{C: hbTicks, Stop: func() {}} }

		var releaseRead func()
		var holdNextCheckpoint atomic.Bool
		holdNextCheckpoint.Store(true)
		checkpointDone := make(chan store.Checkpointed, 8)
		l.beforeCheckpoint = func() {
			if holdNextCheckpoint.CompareAndSwap(true, false) {
				releaseRead = holdReadSnapshot(t, f.storePath)
			}
		}
		l.checkpointed = func(c store.Checkpointed) {
			if releaseRead != nil {
				releaseRead()
				releaseRead = nil
			}
			select {
			case checkpointDone <- c:
			default:
			}
		}

		var framesMu sync.Mutex
		var frames []notify.Frame
		l.notifyFrameObs = func(fr notify.Frame) {
			framesMu.Lock()
			frames = append(frames, fr)
			framesMu.Unlock()
		}

		sig := &idleWaitSignal{waiting: make(chan struct{})}
		l.cfg.Report = sig

		var planCalls atomic.Int64
		planDefinitionCalls.Store(&planCalls)
		t.Cleanup(func() { planDefinitionCalls.Store(nil) })

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := l.Run(ctx)
			done <- err
		}()

		select {
		case <-sig.waiting:
		case err := <-done:
			t.Fatalf("loop exited before reaching idle wait: %v", err)
		case <-time.After(hangGuard):
			t.Fatal("timed out waiting for loop to enter idle wait")
		}

		countEvents := func(kind string) int {
			t.Helper()
			switch kind {
			case LoopPassKind, ProcessCPUKind, TmpUsageKind:
				r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(f.storePath))
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				n, err := r.Count(ctx, kind)
				if err != nil {
					t.Fatal(err)
				}
				return int(n)
			}
			s, err := store.OpenRead(ctx, f.storePath)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var n int
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, kind).Scan(&n)
			}); err != nil {
				t.Fatal(err)
			}
			return n
		}

		// LoopPassKind is recorded after the pass returns from its trigger wait,
		// so the first idle wait need not have recorded any passes yet.
		time.Sleep(100 * time.Millisecond)
		settledPlans := planCalls.Load()
		settledPasses := countEvents(LoopPassKind)
		sig.mu.Lock()
		settledReportLen := sig.buf.Len()
		sig.mu.Unlock()
		framesMu.Lock()
		settledFrames := len(frames)
		framesMu.Unlock()

		// Drive heartbeat, process-CPU, and checkpoint cycles (including a missed
		// checkpoint that records CheckpointNotRestartedKind, followed by a restart).
		for step := 1; step <= 4; step++ {
			d := time.Duration(step) * CheckpointInterval
			offset.Store(int64(d))
			writeFakeProcEntry(t, fakeProc, 500, "tillr-drain", "S", uint64(10+step*60), 10, 1000, "tillr-drain", "loop")
			select {
			case hbTicks <- base.Add(d):
			case err := <-done:
				t.Fatalf("loop exited early at step %d: %v", step, err)
			case <-time.After(hangGuard):
				t.Fatalf("timed out sending heartbeat tick at step %d", step)
			}
			// Give the heartbeat goroutine time to finish beat + checkpoint + process CPU.
			select {
			case <-checkpointDone:
			case <-time.After(hangGuard):
				t.Fatalf("timed out waiting for checkpoint at step %d", step)
			}
			waitUntil(t, func() bool { return countEvents(ProcessCPUKind) >= step })
		}
		// Let any spurious notify wakes settle.
		time.Sleep(100 * time.Millisecond)

		if got := countEvents(CheckpointNotRestartedKind); got == 0 {
			t.Fatal("expected at least one CheckpointNotRestartedKind event in test setup")
		}
		if got := countEvents(ProcessCPUKind); got < 4 {
			t.Fatalf("ProcessCPUKind events = %d, want >= 4", got)
		}

		framesMu.Lock()
		gotFrames := append([]notify.Frame(nil), frames[settledFrames:]...)
		framesMu.Unlock()
		if got := countEvents(LoopPassKind); got != settledPasses {
			t.Fatalf("idle loop recorded %d extra LoopPassKind events during heartbeat/CPU/checkpoint (frames=%+v)", got-settledPasses, gotFrames)
		}
		if got := planCalls.Load(); got != settledPlans {
			t.Fatalf("idle loop ran %d extra plans during heartbeat/CPU/checkpoint (frames=%+v)", got-settledPlans, gotFrames)
		}
		sig.mu.Lock()
		extraReport := sig.buf.String()[settledReportLen:]
		sig.mu.Unlock()
		if strings.Contains(extraReport, "waiting for a trigger") {
			t.Fatalf("idle loop printed extra pass/trigger lines during heartbeat/CPU/checkpoint: %q", extraReport)
		}

		wake(t, f, ids)
		waitUntil(t, func() bool { return planCalls.Load() > settledPlans })

		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Loop.Run returned error on cancel: %v", err)
			}
		case <-time.After(hangGuard):
			t.Fatal("timed out waiting for Loop.Run to stop")
		}
	}

	t.Run("wakes on store change", func(t *testing.T) {
		runWakeCase(t, func(t *testing.T, f refusalLoopFixture, ids []string) {
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, ids[0])
				return err
			})
		})
	})

	t.Run("wakes on trunk change", func(t *testing.T) {
		runWakeCase(t, func(t *testing.T, f refusalLoopFixture, _ []string) {
			writeForkFile(t, filepath.Join(f.root, "idle-trunk-wake.txt"), "moved\n")
			runGit(t, f.root, "add", "idle-trunk-wake.txt")
			runGit(t, f.root, "commit", "-qm", "move trunk while idle")
			_ = notify.Publish(f.storePath, notify.Frame{Topic: notify.TopicTrunkMoved})
		})
	})
}

func TestIdleFallbackSkipsHeavyActorScansAndWakesPromptlyOnStoreEvent(t *testing.T) {
	// Keep the notify socket off the test-name path, which exceeds sun_path.
	socketDir, err := os.MkdirTemp(os.TempDir(), "p")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	dirFD, err := os.Open(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dirFD.Close() })
	notifyDir := filepath.Join("/proc/self/fd", strconv.Itoa(int(dirFD.Fd())))
	t.Setenv("XDG_RUNTIME_DIR", notifyDir)
	t.Setenv("TILLR_NOTIFY_DIR", notifyDir)
	f := newRefusalLoopFixture(t, "held-idle-1")
	startInProcessRelay(t, f.storePath)

	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = false
	// Keep the loop's real fallback timer. Step the three actors independently
	// through their fallback select arms, not their explicit wake channels.
	l.cfg.StorePollInterval = 25 * time.Millisecond
	l.actors.Ensure()
	var ticks []chan time.Time
	actorTimer := func() func(time.Duration) (<-chan time.Time, func()) {
		ch := make(chan time.Time)
		ticks = append(ticks, ch)
		return func(time.Duration) (<-chan time.Time, func()) { return ch, func() {} }
	}
	l.actors.Sync.Timer = actorTimer()
	l.actors.TrunkProof.Timer = actorTimer()
	l.actors.GC.Timer = actorTimer()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	sig := &idleWaitSignal{waiting: make(chan struct{})}
	l.cfg.Report = sig

	var planCalls atomic.Int64
	planDefinitionCalls.Store(&planCalls)
	t.Cleanup(func() { planDefinitionCalls.Store(nil) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := l.Run(ctx)
		done <- err
	}()

	select {
	case <-sig.waiting:
	case err := <-done:
		t.Fatalf("loop exited before reaching idle wait: %v", err)
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for loop to enter idle wait")
	}

	// An unbuffered tick can only be accepted after the previous scan returns.
	waitUntil(t, func() bool { return l.idleWait.active.Load() })
	guard := time.After(hangGuard)
	step := func() {
		t.Helper()
		for i, ch := range ticks {
			select {
			case ch <- time.Now():
			case err := <-done:
				t.Fatalf("loop exited before actor %d fallback: %v", i, err)
			case <-guard:
				t.Fatalf("actor %d never reached its fallback wait", i)
			}
		}
	}
	step()

	settledSync := l.actors.Sync.Runs.Load()
	settledTrunk := l.actors.TrunkProof.Runs.Load()
	settledGC := l.actors.GC.Runs.Load()
	settledPlans := planCalls.Load()

	// Each actor must complete at least six fallback checks while idle.
	for range 6 {
		step()
	}

	if got := l.actors.TrunkProof.Runs.Load(); got != settledTrunk {
		t.Fatalf("idle fallback ran %d extra TrunkProof scans (got=%d, settled=%d)", got-settledTrunk, got, settledTrunk)
	}
	if got := l.actors.GC.Runs.Load(); got != settledGC {
		t.Fatalf("idle fallback ran %d extra GC scans (got=%d, settled=%d)", got-settledGC, got, settledGC)
	}
	if got := l.actors.Sync.Runs.Load(); got != settledSync {
		t.Fatalf("idle fallback ran %d extra Sync scans (got=%d, settled=%d)", got-settledSync, got, settledSync)
	}
	if got := planCalls.Load(); got != settledPlans {
		t.Fatalf("idle fallback ran %d extra full plans (got=%d, settled=%d)", got-settledPlans, got, settledPlans)
	}

	// Start just before commit so opening the store, waiting for the writer
	// lock and updating the row don't count against the wake budget.
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Timestamp the first replan in the planner, not when the test resumes.
	replanned := make(chan time.Time, 1)
	hook := func() {
		select {
		case replanned <- time.Now():
		default:
		}
	}
	defer planItemsHook.Store(nil)
	var wakeStart time.Time
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, "held-idle-1"); err != nil {
			return err
		}
		wakeStart = time.Now()
		planItemsHook.Store(&hook)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case at := <-replanned:
		if got := planCalls.Load(); got <= settledPlans {
			t.Fatalf("expected a full replan after store mutation (got=%d, settled=%d)", got, settledPlans)
		}
		if elapsed := at.Sub(wakeStart); elapsed > 2*time.Second {
			t.Fatalf("idle loop wake took %s, expected prompt wake", elapsed)
		}
	case err := <-done:
		t.Fatalf("loop exited before replanning: %v", err)
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for full replan after store mutation")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Loop.Run returned error on cancel: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for Loop.Run to stop")
	}
}

func TestSyncIdleFallbackUnchangedReturnsFalseWhenTrunkUnsynced(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})
	ctx := context.Background()
	var result LoopResult
	synced, err := l.refreshDocuments(ctx, &result)
	if err != nil {
		t.Fatal(err)
	}
	l.actors.Ensure()
	l.actors.Active.Store(true)
	t.Cleanup(func() { l.actors.Active.Store(false) })
	l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: synced, Valid: true})
	l.setIdleState(l.captureIdleState(ctx, nil, l.cfg.Now()))
	if !l.syncIdleFallbackUnchanged(ctx) {
		t.Fatalf("expected syncIdleFallbackUnchanged=true at settled trunk %s", synced)
	}

	// Case 1: External commit advances main while trunkCache still holds synced.
	// idleFallbackUnchanged(ctx, true) must read live refs so trunkProofActor and
	// syncActor do not self-lock on the stale trunkCache.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "unsynced trunk commit")
	moved := runGit(t, f.root, "rev-parse", TrunkRef)
	if moved == synced {
		t.Fatalf("expected trunk to advance beyond %s", synced)
	}
	if l.idleFallbackUnchanged(ctx, true) {
		t.Fatalf("idleFallbackUnchanged returned true with stale trunkCache=%s after main moved to %s", synced, moved)
	}
	if l.syncIdleFallbackUnchanged(ctx) {
		t.Fatalf("syncIdleFallbackUnchanged returned true with stale trunkCache=%s after main moved to %s", synced, moved)
	}

	// Case 2: trunkCache and idle snapshot catch up to moved before refreshDocuments
	// runs. captureIdleState refuses to snapshot an unsynced trunk, and even if an
	// idle snapshot holds moved while syncedSHA lags, syncIdleFallbackUnchanged must
	// return false.
	l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: moved, Valid: true})
	if snap := l.captureIdleState(ctx, nil, l.cfg.Now()); snap != nil {
		t.Fatalf("captureIdleState unexpectedly captured snapshot for unsynced trunk %s", moved)
	}
	l.idleWait.snapMu.Lock()
	l.idleWait.snap.trunkSHA = moved
	l.idleWait.snapMu.Unlock()
	if l.syncIdleFallbackUnchanged(ctx) {
		t.Fatalf("syncIdleFallbackUnchanged returned true while syncedSHA=%s lagged trunk=%s", l.syncedTrunkSHA(), moved)
	}

	// Once refreshDocuments catches syncedSHA up to moved, fallback skip is safe again.
	if _, err := l.refreshDocuments(ctx, &result); err != nil {
		t.Fatal(err)
	}
	l.setIdleState(l.captureIdleState(ctx, nil, l.cfg.Now()))
	if !l.syncIdleFallbackUnchanged(ctx) {
		t.Fatalf("syncIdleFallbackUnchanged returned false after syncedSHA caught up to %s", moved)
	}
}

func TestIdleStateCapturedWithCommentsSettings(t *testing.T) {
	// Drain no longer polls Vantage HTTP on passes (comments arrive as durable
	// store events), so a non-nil [comments] block in .tillr.toml — whether
	// VantageURL is empty or configured — must not veto idle skip.
	for _, tc := range []struct {
		name     string
		comments *settings.Comments
	}{
		{
			name: "unconfigured-vantage",
			comments: &settings.Comments{
				Paths:        []string{"docs/design"},
				QuietSeconds: 60,
				PollSeconds:  15,
				MaxRunning:   2,
			},
		},
		{
			name: "configured-vantage",
			comments: &settings.Comments{
				VantageURL:   "https://vantage.example.test",
				Repo:         "fixture",
				Paths:        []string{"docs/design"},
				QuietSeconds: 60,
				PollSeconds:  15,
				MaxRunning:   2,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, l := passFixture(t, "held-comments")
			l.cfg.ExitWhenDrained = false
			l.cfg.Comments = tc.comments
			l.actors.Ensure()

			ctx := context.Background()
			now := l.cfg.Now().UTC()
			snap := l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, now)
			if snap == nil {
				t.Fatalf("expected non-nil idle snapshot with comments settings %+v", tc.comments)
			}
			l.setIdleState(snap)
			if !l.idleUnchanged(ctx, now.Add(15*time.Second)) {
				t.Fatalf("expected idleUnchanged=true with comments settings %+v", tc.comments)
			}
			if !l.idleFallbackUnchanged(ctx, false) {
				t.Fatalf("expected idleFallbackUnchanged=true with comments settings %+v", tc.comments)
			}
		})
	}
}

func TestPausedHeavyWaitReplansOnlyOnChangedInputs(t *testing.T) {
	for _, wake := range []string{"heavy completion", "resume", "item change", "GC pass signal"} {
		t.Run(wake, func(t *testing.T) {
			f, l := passFixture(t, "pilot-root")
			l.cfg.ExitWhenDrained = false
			l.cfg.NoNotify = true
			l.cfg.StorePollInterval = time.Second
			now := l.cfg.Now().UTC()
			l.cfg.Now = func() time.Time { return now }
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := heavy.ReplaceRoadmapMilestones(tx, nil, []heavy.RoadmapMilestone{{ID: "ms-pilot", Heading: "Pilot", RoadmapFile: "docs/roadmap.md", Position: 1}}); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET state=?, rank='r-00010', roadmap_file='docs/roadmap.md', roadmap_milestone='Pilot'`, StateBlocked)
				return err
			})
			if _, _, err := SetCutoff(ctx, f.storePath, "ms-pilot"); err != nil {
				t.Fatal(err)
			}
			pilot := &runtimeconfig.DispatchPilot{State: runtimeconfig.PilotPaused, MilestoneID: "ms-pilot", RootIDs: []string{"pilot-root"}}
			if _, err := runtimeconfig.SetDispatchPilot(ctx, f.storePath, pilot, "test", now, false); err != nil {
				t.Fatal(err)
			}
			l.heavyState.Mu.Lock()
			l.heavyState.Running = true
			l.heavyState.Mu.Unlock()
			var plans, polls int
			hook := func() { plans++ }
			planningPassStarted.Store(&hook)
			defer planningPassStarted.Store(nil)
			l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
				polls++
				switch polls {
				case 1, 2, 3:
					fixtureWrite(t, f, func(tx *store.Tx) error {
						if _, err := tx.Exec(`UPDATE items SET title=title WHERE item_id='pilot-root'`); err != nil {
							return err
						}
						_, err := tx.Append(event.Event{Kind: "whale.duty.decided", ObjectType: "whale-duty", Payload: []byte(`{}`), At: now})
						return err
					})
				case 4:
					switch wake {
					case "heavy completion":
						l.heavyState.Mu.Lock()
						l.finishHeavyLocked()
					case "resume":
						pilot.State = runtimeconfig.PilotActive
						if _, err := runtimeconfig.SetDispatchPilot(ctx, f.storePath, pilot, "test", now, false); err != nil {
							t.Fatal(err)
						}
					case "GC pass signal":
						fixtureWrite(t, f, func(tx *store.Tx) error {
							_, err := tx.Append(event.Event{Kind: worktreeCollectedKind, ObjectType: "item", Payload: []byte(`{}`), At: now})
							return err
						})
						l.actors.GCGen.Add(1)
						// Send exactly the pass wake that GC emits, without a relay or timer wake.
						l.actors.SignalPass()
						return make(chan time.Time), func() {}
					case "item change":
						fixtureWrite(t, f, func(tx *store.Tx) error {
							title := "edited during heavy proof"
							_, err := item.EditItem(ctx, tx, item.EditItemInput{ItemID: "pilot-root", Title: &title, By: "test", At: now})
							return err
						})
					}
				default:
					cancel()
				}
				tick := make(chan time.Time, 1)
				tick <- now
				return tick, func() {}
			}
			var result LoopResult
			if stop, err := l.passMode(ctx, &result); err != nil || stop != "" {
				t.Fatalf("first pass: stop=%q err=%v", stop, err)
			}
			if plans != 1 || polls != 4 {
				t.Fatalf("planner reads=%d polls=%d, want one plan and four polls before the actionable wake", plans, polls)
			}
			if _, err := l.passMode(ctx, &result); err != nil && ctx.Err() == nil {
				t.Fatal(err)
			}
			if plans != 2 {
				t.Fatalf("planner reads=%d after %s, want 2", plans, wake)
			}
		})
	}
}
