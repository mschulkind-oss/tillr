package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type recordedTmpUsageEvent struct {
	Kind       string
	ObjectType string
	ObjectID   string
	AtMS       int64
	Fact       TmpUsageFact
}

func readTmpUsageEvents(t *testing.T, storePath string) []recordedTmpUsageEvent {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var out []recordedTmpUsageEvent
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind, object_type, COALESCE(object_id, ''), ts, payload FROM events WHERE kind = ? ORDER BY seq`, TmpUsageKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev recordedTmpUsageEvent
			var payload []byte
			if err := rows.Scan(&ev.Kind, &ev.ObjectType, &ev.ObjectID, &ev.AtMS, &payload); err != nil {
				return err
			}
			if err := json.Unmarshal(payload, &ev.Fact); err != nil {
				return err
			}
			out = append(out, ev)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTmpUsageActivePassCadenceAndIdleExclusion(t *testing.T) {
	if !slices.ContainsFunc(event.Kinds(), func(k event.Kind) bool {
		return k.Name == TmpUsageKind && k.Owner == Utility
	}) {
		t.Fatalf("%s is not registered under owner %q", TmpUsageKind, Utility)
	}
	if !isIdleTelemetryEvent(TmpUsageKind, "session") {
		t.Fatalf("isIdleTelemetryEvent(%q, session) = false, want true", TmpUsageKind)
	}

	f, l := passFixture(t, "item-a")
	l.cfg.Steps = &recordingSteps{}
	l.sessionID = "session-tmp-1"
	l.sessionInitialized = true
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	fakeTmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.MkdirAll(filepath.Join(fakeTmp, "tc-1-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeTmp, "tc-1-1", "data.bin"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	l.cfg.TmpUsagePath = fakeTmp
	l.cfg.TmpUsageStatfs = func(string) (TmpStatfs, error) {
		return TmpStatfs{FSType: "tmpfs", FSUsedBytes: 1 << 20, FSTotalBytes: 4 << 30}, nil
	}

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	l.cfg.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	setNow := func(t time.Time) {
		mu.Lock()
		now = t
		mu.Unlock()
	}

	// Baseline pass at t0: records 0 tmp-usage events.
	if err := l.runPasses(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	l.waitProcessCPU()
	if events := readTmpUsageEvents(t, f.storePath); len(events) != 0 {
		t.Fatalf("expected 0 %s events at baseline t0, got %+v", TmpUsageKind, events)
	}

	// +30s: still under 60s cadence.
	setNow(now.Add(30 * time.Second))
	if err := l.runPasses(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	l.waitProcessCPU()
	if events := readTmpUsageEvents(t, f.storePath); len(events) != 0 {
		t.Fatalf("expected 0 %s events at +30s, got %+v", TmpUsageKind, events)
	}

	// +1m: emits first event.
	setNow(now.Add(30 * time.Second))
	if err := l.runPasses(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	l.waitProcessCPU()
	events := readTmpUsageEvents(t, f.storePath)
	if len(events) != 1 {
		t.Fatalf("expected 1 %s event at +1m, got %d", TmpUsageKind, len(events))
	}
	ev := events[0]
	if ev.ObjectType != "session" || ev.ObjectID != "session-tmp-1" ||
		ev.Fact.WindowMS != 60000 || ev.Fact.FSType != "tmpfs" ||
		ev.Fact.TmpUsedBytes != 1<<20 || ev.Fact.TopWriter != "tc-1-1" {
		t.Fatalf("unexpected first %s event: %+v", TmpUsageKind, ev)
	}

	// +2m: emits second event.
	setNow(now.Add(time.Minute))
	if err := l.runPasses(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	l.waitProcessCPU()
	if events := readTmpUsageEvents(t, f.storePath); len(events) != 2 {
		t.Fatalf("expected 2 %s events at +2m, got %d", TmpUsageKind, len(events))
	}
}

func TestIdleLoopHeartbeatAppendsTmpUsageOnceAMinute(t *testing.T) {
	f, l := passFixture(t, "item-a")
	var offset atomic.Int64
	base := time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(offset.Load())) }

	fakeTmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.MkdirAll(filepath.Join(fakeTmp, "tr-5-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	l.cfg.TmpUsagePath = fakeTmp
	l.cfg.TmpUsageStatfs = func(string) (TmpStatfs, error) {
		return TmpStatfs{FSType: "btrfs", FSUsedBytes: 0, FSTotalBytes: 0}, nil
	}

	if err := l.refreshSession(context.Background(), l.cfg.Now().Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	ticks := make(chan time.Time)
	l.heartbeatClock = func() heartbeatTicker {
		return heartbeatTicker{C: ticks, Stop: func() {}}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := l.keepSessionAlive(ctx, cancel)

	// +59s heartbeat: 0 events.
	offset.Store(int64(59 * time.Second))
	ticks <- l.cfg.Now()
	waitUntil(t, func() bool { return refreshedAt(t, f.storePath, l.sessionID) == l.cfg.Now().UnixMilli() })
	if got := readTmpUsageEvents(t, f.storePath); len(got) != 0 {
		t.Fatalf("expected 0 %s events at +59s heartbeat, got %+v", TmpUsageKind, got)
	}

	// +60s heartbeat: 1 event.
	offset.Store(int64(time.Minute))
	ticks <- l.cfg.Now()
	waitUntil(t, func() bool { return len(readTmpUsageEvents(t, f.storePath)) == 1 })

	if err := stop(); err != nil {
		t.Fatalf("keepSessionAlive returned %v", err)
	}
	got := readTmpUsageEvents(t, f.storePath)
	if len(got) != 1 || got[0].Fact.TopWriter != "tr-5-1" || got[0].Fact.FSType != "btrfs" {
		t.Fatalf("unexpected heartbeat event: %+v", got)
	}
}

type tmpUsageReportWriter struct {
	mu    sync.Mutex
	lines []string
}

func (w *tmpUsageReportWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.lines = append(w.lines, string(p))
	w.mu.Unlock()
	return len(p), nil
}

func TestTmpUsageLogsWriteFailureWithoutStoppingLoop(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Steps = &recordingSteps{}
	l.sessionID = "session-tmp-busy"
	l.sessionInitialized = true
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	fakeTmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.MkdirAll(fakeTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	l.cfg.TmpUsagePath = fakeTmp
	l.cfg.TmpUsageStatfs = func(string) (TmpStatfs, error) {
		return TmpStatfs{FSType: "btrfs"}, nil
	}

	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	l.primeProcessCPU()

	var report tmpUsageReportWriter
	l.cfg.Report = &report
	l.lastLoopPassAt = now

	// Hold an exclusive write transaction so the store is busy when recordTmpUsageIfDue writes.
	holdCtx, holdCancel := context.WithCancel(context.Background())
	defer holdCancel()
	locked := make(chan struct{})
	released := make(chan struct{})
	var busyErr atomic.Bool
	go func() {
		s, err := store.Open(holdCtx, f.storePath, false)
		if err != nil {
			busyErr.Store(true)
			close(locked)
			close(released)
			return
		}
		defer s.Close()
		_ = s.WriteTx(holdCtx, func(tx *store.Tx) error {
			close(locked)
			<-holdCtx.Done()
			return nil
		})
		close(released)
	}()
	<-locked
	if busyErr.Load() {
		t.Fatal("failed to open store for lock")
	}

	// Advance 1 minute while store is busy; should log and not fail.
	now = now.Add(time.Minute)
	l.recordProcessCPUIfDue(context.Background())
	l.waitProcessCPU()

	holdCancel()
	<-released

	report.mu.Lock()
	logged := strings.Join(report.lines, "")
	report.mu.Unlock()
	if !strings.Contains(logged, "tmp usage was not recorded") {
		t.Fatalf("expected busy log for tmp usage, got %q", logged)
	}
	if got := readTmpUsageEvents(t, f.storePath); len(got) != 0 {
		t.Fatalf("expected 0 %s events while store was busy, got %d", TmpUsageKind, len(got))
	}

	// Next call after lock release should succeed.
	l.recordProcessCPUIfDue(context.Background())
	l.waitProcessCPU()
	if got := readTmpUsageEvents(t, f.storePath); len(got) != 1 {
		t.Fatalf("expected 1 %s event after lock release, got %d", TmpUsageKind, len(got))
	}
}

func TestDrainLoopPeriodicallySweepsStaleTmpDirs(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "")
	t.Setenv("TILLR_RUN_TMPDIR", "")
	t.Setenv("TILLR_CONFINED_PID_NS", "")
	t.Setenv("TILLR_NO_TMP_SWEEP", "")
	t.Setenv("TILLR_FAKE_STATE_DIR", "")

	f, l := passFixture(t, "item-a")
	l.cfg.Steps = &recordingSteps{}
	l.sessionID = "session-tmp-sweep-1"
	l.sessionInitialized = true
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	fakeTmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.MkdirAll(fakeTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	liveDir := filepath.Join(fakeTmp, "th-"+strconv.Itoa(os.Getpid())+"-1")
	deadDir1 := filepath.Join(fakeTmp, "tc-99999991-1")
	for _, dir := range []string{liveDir, deadDir1} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(deadDir1, ".tillr-live.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l.cfg.TmpUsagePath = fakeTmp
	l.cfg.TmpUsageStatfs = func(string) (TmpStatfs, error) {
		return TmpStatfs{FSType: "tmpfs", FSUsedBytes: 1 << 20, FSTotalBytes: 4 << 30}, nil
	}

	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	l.cfg.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	setNow := func(ts time.Time) {
		mu.Lock()
		now = ts
		mu.Unlock()
	}

	// Baseline pass at t0: does not sweep yet.
	if err := l.runPasses(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	l.waitProcessCPU()
	if _, err := os.Stat(deadDir1); err != nil {
		t.Fatalf("expected %q to remain at baseline t0, got %v", deadDir1, err)
	}

	// +30s: still under 1m sweep cadence.
	setNow(now.Add(30 * time.Second))
	if err := l.runPasses(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	l.waitProcessCPU()
	if _, err := os.Stat(deadDir1); err != nil {
		t.Fatalf("expected %q to remain at +30s, got %v", deadDir1, err)
	}

	// +1m: sweeps dead-PID dir while leaving live-PID dir untouched.
	setNow(now.Add(30 * time.Second))
	if err := l.runPasses(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	l.waitProcessCPU()
	if _, err := os.Stat(deadDir1); !os.IsNotExist(err) {
		t.Fatalf("expected dead-PID dir %q to be reaped at +1m, got err=%v", deadDir1, err)
	}
	if _, err := os.Stat(liveDir); err != nil {
		t.Fatalf("expected live-PID dir %q to remain untouched, got %v", liveDir, err)
	}

	// +2m: a newly stranded dead-PID dir is also reaped on the next periodic pass.
	deadDir2 := filepath.Join(fakeTmp, "tr-99999992-2")
	if err := os.Mkdir(deadDir2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deadDir2, ".tillr-live.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setNow(now.Add(time.Minute))
	if err := l.runPasses(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	l.waitProcessCPU()
	if _, err := os.Stat(deadDir2); !os.IsNotExist(err) {
		t.Fatalf("expected second dead-PID dir %q to be reaped at +2m, got err=%v", deadDir2, err)
	}
	if _, err := os.Stat(liveDir); err != nil {
		t.Fatalf("expected live-PID dir %q to remain untouched at +2m, got %v", liveDir, err)
	}
}
