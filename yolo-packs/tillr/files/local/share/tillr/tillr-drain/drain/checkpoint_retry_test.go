package drain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/aimd"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// lockedBuffer is a Report sink a test reads after Run while the loop's goroutines wrote it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// cyclesWaitingSteps holds the Loop's startup sync open until done is closed, moving the
// Loop's clock past one checkpoint interval first.
type cyclesWaitingSteps struct {
	recordingSteps
	advance func()
	done    <-chan struct{}
	t       *testing.T
}

func (s *cyclesWaitingSteps) Sync(ctx context.Context) (SyncOutcome, error) {
	s.advance()
	select {
	case <-s.done:
	case <-ctx.Done():
		return SyncOutcome{}, ctx.Err()
	case <-time.After(hangGuard):
		s.t.Error("the running loop never reached the checkpoint cycle the test waits for")
	}
	return SyncOutcome{Skipped: "a cycle-waiting step set reads no documents"}, nil
}

// checkpointCycleLoop is a Loop whose clock passes one checkpoint interval during its startup
// sync and then stands still, so any checkpoint after the first is a retry, not a new
// interval. first runs before the first cycle; each cycle's answer goes to cycles.
func checkpointCycleLoop(t *testing.T, done chan struct{}, first func(), cycles func(store.Checkpointed)) (*Loop, *lockedBuffer) {
	t.Helper()
	f := newRefusalLoopFixture(t)
	var offset atomic.Int64
	base := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	ticks := make(chan time.Time, 1)
	steps := &cyclesWaitingSteps{
		advance: func() { offset.Add(int64(CheckpointInterval)); ticks <- base.Add(time.Duration(offset.Load())) },
		done:    done,
		t:       t,
	}
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(offset.Load())) }
	report := &lockedBuffer{}
	l.cfg.Report = report
	var once sync.Once
	l.beforeCheckpoint = func() { once.Do(first) }
	l.heartbeatClock = func() heartbeatTicker { return heartbeatTicker{C: ticks, Stop: func() {}} }
	l.checkpointed = func(c store.Checkpointed) {
		cycles(c)
		select {
		case <-done:
		default:
			ticks <- l.cfg.Now()
		}
	}
	return l, report
}

// A cycle that did not restart the log is tried again at the next heartbeat, not a whole
// interval later, and the loop says so with the log's length. Here a reader's older snapshot
// keeps the first checkpoint from copying the owner's newest frame, so its write cannot
// restart the log; once the reader is gone, the next heartbeat's cycle restarts it.
func TestAMissedRestartIsReportedAndRetriedAtTheNextHeartbeat(t *testing.T) {
	done := make(chan struct{})
	release := make(chan struct{})
	released := make(chan struct{})
	var answers []store.Checkpointed
	var storePath string
	var l *Loop
	var report *lockedBuffer
	l, report = checkpointCycleLoop(t, done,
		func() {
			started := make(chan struct{})
			go func() {
				defer close(released)
				r, err := store.OpenRead(context.Background(), storePath)
				if err != nil {
					t.Error(err)
					close(started)
					return
				}
				defer r.Close()
				r.ReadTx(context.Background(), func(rd *store.Reader) error {
					var n int
					err := rd.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
					close(started)
					<-release
					return err
				})
			}()
			<-started
		},
		func(c store.Checkpointed) {
			answers = append(answers, c)
			if len(answers) == 1 {
				close(release)
				<-released
			}
			if c.Restarted {
				select {
				case <-done:
				default:
					close(done)
				}
			}
		})
	storePath = l.cfg.Store
	if _, err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(answers) < 2 {
		t.Fatalf("expected a missed cycle and a retry, saw %d cycles: %+v", len(answers), answers)
	}
	if answers[0].Restarted {
		t.Fatalf("the first cycle restarted the log although a reader held a frame back: %+v", answers[0])
	}
	if !answers[len(answers)-1].Restarted {
		t.Errorf("no retry restarted the log: %+v", answers)
	}
	out := report.String()
	if !strings.Contains(out, "did not restart") || !strings.Contains(out, "log frames") {
		t.Errorf("the loop did not report the missed restart with the log's length:\n%s", out)
	}
}

// When the owner's write waits out SQLite's busy timeout behind another writer, the loop
// skips that cycle, says so, and goes on: a checkpoint is maintenance, and a busy one is not
// a fault.
func TestABusyCheckpointWriteDoesNotFaultTheLoop(t *testing.T) {
	done := make(chan struct{})
	var holder *sql.Conn
	var holderDB *sql.DB
	var storePath string
	var cycles []store.Checkpointed
	l, report := checkpointCycleLoop(t, done,
		func() {
			var err error
			if holderDB, err = sql.Open("sqlite", "file:"+storePath+"?_pragma=busy_timeout(5000)"); err != nil {
				t.Error(err)
				return
			}
			if holder, err = holderDB.Conn(context.Background()); err != nil {
				t.Error(err)
				return
			}
			if _, err := holder.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
				t.Error(err)
			}
		},
		func(c store.Checkpointed) {
			cycles = append(cycles, c)
			if len(cycles) == 1 && holder != nil {
				holder.ExecContext(context.Background(), `ROLLBACK`)
				holder.Close()
				holderDB.Close()
			}
			if c.Restarted {
				select {
				case <-done:
				default:
					close(done)
				}
			}
		})
	storePath = l.cfg.Store
	l.keeperOpen = func(ctx context.Context, path string) (*store.CheckpointOwner, error) {
		return store.CreateAndOwnCheckpoints(ctx, path, store.WithBusyTimeout(time.Millisecond))
	}
	if _, err := l.Run(context.Background()); err != nil {
		t.Fatalf("a busy checkpoint write faulted the loop: %v", err)
	}
	if len(cycles) == 0 || !cycles[0].WriterBusy {
		t.Fatalf("the first cycle did not read as a busy writer: %+v", cycles)
	}
	if out := report.String(); !strings.Contains(out, "busy timeout") {
		t.Errorf("the loop did not report the skipped cycle:\n%s", out)
	}
}

// When the owner's pin waits out SQLite's busy timeout (another connection held the store's
// exclusive lock), the store answers PinBusy and no error (the store package's
// TestABusyPinSkipsTheCycleWithoutAnError), so nothing faults the loop; the loop says why it
// skipped and counts the cycle as a missed restart, and the next heartbeat tries again,
// because restartPending is !Restarted.
func TestABusyPinIsReportedAsASkippedCycle(t *testing.T) {
	t.Parallel()
	report := &lockedBuffer{}
	l := &Loop{}
	l.cfg.Report = report
	l.reportCheckpoint(store.Checkpointed{PinBusy: true})
	if out := report.String(); !strings.Contains(out, "read pin") || !strings.Contains(out, "tried again at the next heartbeat") {
		t.Errorf("the loop did not report the busy pin as a skipped cycle:\n%s", out)
	}
	if l.missedRestarts != 1 {
		t.Errorf("a busy pin counted %d missed restarts, want 1", l.missedRestarts)
	}
}

type recordedCheckpointCycle struct {
	at         time.Time
	checkpoint store.Checkpointed
}

func holdReadSnapshot(t *testing.T, storePath string) func() {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	released := make(chan struct{})
	go func() {
		defer close(released)
		r, err := store.OpenRead(context.Background(), storePath)
		if err != nil {
			t.Error(err)
			close(started)
			return
		}
		defer r.Close()
		r.ReadTx(context.Background(), func(rd *store.Reader) error {
			var n int
			err := rd.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
			close(started)
			<-release
			return err
		})
	}()
	<-started
	var once sync.Once
	return func() {
		once.Do(func() {
			close(release)
			<-released
		})
	}
}

// When log.not-restarted persists across heartbeats, checkpointIfDue tries once at the next
// heartbeat and then backs off exponentially (2s, 4s, 8s, 16s, 32s) up to CheckpointInterval
// instead of checkpointing on every 1-second heartbeat tick; once a cycle restarts the log,
// the backoff resets.
func TestRepeatedNotRestartedCheckpointsBackOffUpToCheckpointInterval(t *testing.T) {
	f := newRefusalLoopFixture(t)
	base := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	now := base

	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()

	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}

	var cycles []recordedCheckpointCycle
	var releaseFirst func()
	defer func() {
		if releaseFirst != nil {
			releaseFirst()
		}
	}()
	var firstOnce sync.Once
	l.beforeCheckpoint = func() {
		firstOnce.Do(func() {
			releaseFirst = holdReadSnapshot(t, f.storePath)
		})
	}
	l.checkpointed = func(c store.Checkpointed) {
		cycles = append(cycles, recordedCheckpointCycle{at: now, checkpoint: c})
	}

	step := func(d time.Duration) {
		t.Helper()
		now = now.Add(d)
		if err := l.checkpointIfDue(ctx); err != nil {
			t.Fatalf("checkpointIfDue at +%s: %v", now.Sub(base), err)
		}
	}

	// First scheduled checkpoint at +60s, then 185 consecutive 1-second heartbeat checks
	// (+61s through +245s) while the reader snapshot pins the WAL.
	step(CheckpointInterval)
	for range 185 {
		step(PassInterval)
	}

	// Release the reader and continue 1-second heartbeat checks through +303s (60s + 243s),
	// when the next capped retry is due and restarts the log.
	releaseFirst()
	for range 58 {
		step(PassInterval)
	}

	// After that restart at +303s, normal 60s CheckpointInterval resumes: ticks +304s..+362s
	// do not checkpoint. Hold a new reader only when +363s's cycle starts so +363s misses
	// once, then release it so the immediate next-heartbeat retry at +364s restarts the log.
	var releaseSecond func()
	defer func() {
		if releaseSecond != nil {
			releaseSecond()
		}
	}()
	l.beforeCheckpoint = func() {
		if now.Equal(base.Add(363 * time.Second)) {
			releaseSecond = holdReadSnapshot(t, f.storePath)
		}
	}
	for range 59 {
		step(PassInterval)
	}
	// +363s triggers the scheduled checkpoint (misses once because releaseSecond is held).
	step(PassInterval)
	if releaseSecond != nil {
		releaseSecond()
	}
	// +364s (+1s later) retries immediately because the earlier restart reset the backoff.
	step(PassInterval)

	// Expected cycle timestamps relative to the first checkpoint at +60s:
	//   0s   (+60s):  initial scheduled checkpoint -> log.not-restarted
	//   1s   (+61s):  immediate next-heartbeat retry -> log.not-restarted
	//   3s   (+63s):  +2s backoff -> log.not-restarted
	//   7s   (+67s):  +4s backoff -> log.not-restarted
	//   15s  (+75s):  +8s backoff -> log.not-restarted
	//   31s  (+91s):  +16s backoff -> log.not-restarted
	//   63s  (+123s): +32s backoff -> log.not-restarted
	//   123s (+183s): +60s capped backoff -> log.not-restarted
	//   183s (+243s): +60s capped backoff -> log.not-restarted
	//   243s (+303s): +60s capped backoff (reader released) -> log.restarted
	//   303s (+363s): +60s normal CheckpointInterval -> log.not-restarted
	//   304s (+364s): +1s immediate next-heartbeat retry (backoff reset) -> log.restarted
	firstAt := base.Add(CheckpointInterval)
	wantOffsets := []time.Duration{
		0,
		1 * time.Second,
		3 * time.Second,
		7 * time.Second,
		15 * time.Second,
		31 * time.Second,
		63 * time.Second,
		123 * time.Second,
		183 * time.Second,
		243 * time.Second,
		303 * time.Second,
		304 * time.Second,
	}
	wantRestarted := []bool{
		false, false, false, false, false, false, false, false, false,
		true,
		false,
		true,
	}

	if len(cycles) != len(wantOffsets) {
		var offsets []time.Duration
		for _, c := range cycles {
			offsets = append(offsets, c.at.Sub(firstAt))
		}
		t.Fatalf("ran %d checkpoint cycles at offsets %v from first checkpoint, want %d cycles at %v",
			len(cycles), offsets, len(wantOffsets), wantOffsets)
	}
	for i := range wantOffsets {
		gotOffset := cycles[i].at.Sub(firstAt)
		if gotOffset != wantOffsets[i] {
			t.Errorf("cycle %d ran at +%s from first checkpoint, want +%s", i+1, gotOffset, wantOffsets[i])
		}
		if cycles[i].checkpoint.Restarted != wantRestarted[i] {
			t.Errorf("cycle %d (+%s) Restarted = %v, want %v (%+v)",
				i+1, gotOffset, cycles[i].checkpoint.Restarted, wantRestarted[i], cycles[i].checkpoint)
		}
	}
}

func TestCheckpointRetryDelay(t *testing.T) {
	t.Parallel()
	cases := []struct {
		notRestarted int
		want         time.Duration
	}{
		{0, 0},
		{1, 0},
		{2, 2 * time.Second},
		{3, 4 * time.Second},
		{4, 8 * time.Second},
		{5, 16 * time.Second},
		{6, 32 * time.Second},
		{7, CheckpointInterval},
		{34, CheckpointInterval},
		{35, CheckpointInterval},
		{64, CheckpointInterval},
		{58694, CheckpointInterval},
	}
	for _, tc := range cases {
		if got := checkpointRetryDelay(tc.notRestarted); got != tc.want {
			t.Errorf("checkpointRetryDelay(%d) = %s, want %s", tc.notRestarted, got, tc.want)
		}
	}
}

func TestBusyCycleDuringBackoffRetriesAtNextHeartbeat(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	l := &Loop{walKeeper: &store.CheckpointOwner{}}

	// Three consecutive log.not-restarted cycles reach a 4s backoff.
	l.recordCheckpointLocked(base, store.Checkpointed{})
	l.recordCheckpointLocked(base.Add(1*time.Second), store.Checkpointed{})
	l.recordCheckpointLocked(base.Add(3*time.Second), store.Checkpointed{})
	if l.retryWait != 4*time.Second {
		t.Fatalf("retryWait after 3 misses = %s, want 4s", l.retryWait)
	}
	if l.checkpointDueLocked(base.Add(6 * time.Second)) {
		t.Fatal("checkpoint became due after 3s during a 4s backoff")
	}

	// When the 4s retry hits WriterBusy or PinBusy, the next 1s heartbeat retries at once,
	// without losing the consecutive log.not-restarted count if misses resume.
	l.recordCheckpointLocked(base.Add(7*time.Second), store.Checkpointed{WriterBusy: true})
	if !l.checkpointDueLocked(base.Add(8 * time.Second)) {
		t.Fatal("WriterBusy cycle was not due at the next heartbeat")
	}
	l.recordCheckpointLocked(base.Add(8*time.Second), store.Checkpointed{PinBusy: true})
	if !l.checkpointDueLocked(base.Add(9 * time.Second)) {
		t.Fatal("PinBusy cycle was not due at the next heartbeat")
	}
	l.recordCheckpointLocked(base.Add(9*time.Second), store.Checkpointed{})
	if l.retryWait != 8*time.Second {
		t.Fatalf("retryWait after resumed log.not-restarted = %s, want 8s", l.retryWait)
	}
}

// Each checkpoint cycle that ends log.not-restarted appends one registered
// CheckpointNotRestartedKind event carrying log frames, log bytes and the count of
// consecutive cycles without a restart; a cycle that restarts the log appends nothing new
// and resets the consecutive-cycle count.
func TestNotRestartedCheckpointAppendsRegisteredEvent(t *testing.T) {
	kind, err := event.Lookup(CheckpointNotRestartedKind)
	if err != nil {
		t.Fatalf("event.Lookup(%q): %v", CheckpointNotRestartedKind, err)
	}
	if kind.Owner != Utility {
		t.Fatalf("event kind %q owner = %q, want %q", CheckpointNotRestartedKind, kind.Owner, Utility)
	}

	f := newRefusalLoopFixture(t)
	base := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	now := base

	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()

	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}

	var cycles []store.Checkpointed
	var releaseFirst func()
	defer func() {
		if releaseFirst != nil {
			releaseFirst()
		}
	}()
	var firstOnce sync.Once
	l.beforeCheckpoint = func() {
		firstOnce.Do(func() {
			releaseFirst = holdReadSnapshot(t, f.storePath)
		})
	}
	l.checkpointed = func(c store.Checkpointed) {
		cycles = append(cycles, c)
	}

	step := func(d time.Duration) {
		t.Helper()
		now = now.Add(d)
		if err := l.checkpointIfDue(ctx); err != nil {
			t.Fatalf("checkpointIfDue at +%s: %v", now.Sub(base), err)
		}
	}

	// Cycle 1 (+60s) and Cycle 2 (+61s): log.not-restarted while reader holds snapshot.
	step(CheckpointInterval)
	step(PassInterval)

	// Release reader; Cycle 3 (+63s, after 2s backoff) restarts the log and appends nothing new.
	releaseFirst()
	step(2 * time.Second)

	// Hold a fresh reader for Cycle 4 (+123s, normal interval): log.not-restarted with reset count 1.
	var releaseSecond func()
	defer func() {
		if releaseSecond != nil {
			releaseSecond()
		}
	}()
	var secondOnce sync.Once
	l.beforeCheckpoint = func() {
		secondOnce.Do(func() {
			releaseSecond = holdReadSnapshot(t, f.storePath)
		})
	}
	step(CheckpointInterval)
	releaseSecond()

	if len(cycles) != 4 {
		t.Fatalf("ran %d checkpoint cycles, want 4: %+v", len(cycles), cycles)
	}
	if cycles[0].Restarted || cycles[1].Restarted || !cycles[2].Restarted || cycles[3].Restarted {
		t.Fatalf("unexpected Restarted outcomes: %+v", cycles)
	}

	type recordedEvent struct {
		objectType string
		objectID   string
		ts         int64
		fact       CheckpointNotRestartedFact
	}
	var got []recordedEvent
	r, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		rows, err := rd.Query(`SELECT ts, COALESCE(object_type, ''), COALESCE(object_id, ''), payload FROM events WHERE kind = ? ORDER BY seq`, CheckpointNotRestartedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev recordedEvent
			var raw string
			if err := rows.Scan(&ev.ts, &ev.objectType, &ev.objectID, &raw); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(raw), &ev.fact); err != nil {
				return err
			}
			got = append(got, ev)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}

	if len(got) != 3 {
		t.Fatalf("recorded %d %s events, want 3 (none for the restarted cycle): %+v", len(got), CheckpointNotRestartedKind, got)
	}

	wantCycles := []store.Checkpointed{cycles[0], cycles[1], cycles[3]}
	wantConsecutive := []int{1, 2, 1}
	wantTimes := []time.Time{
		base.Add(CheckpointInterval),
		base.Add(CheckpointInterval + PassInterval),
		base.Add(2*CheckpointInterval + 3*time.Second),
	}
	for i := range got {
		if got[i].objectType != "session" || got[i].objectID != l.sessionID {
			t.Errorf("event %d object = (%q, %q), want (%q, %q)", i+1, got[i].objectType, got[i].objectID, "session", l.sessionID)
		}
		if got[i].ts != wantTimes[i].UnixMilli() {
			t.Errorf("event %d ts = %d, want %d", i+1, got[i].ts, wantTimes[i].UnixMilli())
		}
		fact := got[i].fact
		if fact.LogFrames != wantCycles[i].LogFrames || fact.LogFrames <= 0 {
			t.Errorf("event %d log_frames = %d, want %d (> 0)", i+1, fact.LogFrames, wantCycles[i].LogFrames)
		}
		if fact.LogBytes != wantCycles[i].LogBytes || fact.LogBytes <= 0 {
			t.Errorf("event %d log_bytes = %d, want %d (> 0)", i+1, fact.LogBytes, wantCycles[i].LogBytes)
		}
		if fact.ConsecutiveCycles != wantConsecutive[i] {
			t.Errorf("event %d consecutive_cycles = %d, want %d", i+1, fact.ConsecutiveCycles, wantConsecutive[i])
		}
		if fact.SessionID != l.sessionID {
			t.Errorf("event %d session_id = %q, want %q", i+1, fact.SessionID, l.sessionID)
		}
	}
}

// SQLite does not shrink the -wal file when it restarts the log, so after a restart with few
// frames the file size can still reflect an earlier peak. Missed checkpoint cycles with a
// small frame count must not raise a growth warning just because the file is large; the
// warning fires only once frames since the last restart reach LogReportFrames, and again
// each time the frame count doubles, resetting on a restart.
func TestGrowthWarningJudgesFramesNotHistoricalFileSize(t *testing.T) {
	t.Parallel()
	report := &lockedBuffer{}
	l := &Loop{}
	l.cfg.Report = report

	const peakFileBytes int64 = 724304272
	// A restart leaves the file at its historical peak size.
	l.reportCheckpoint(store.Checkpointed{Restarted: true, LogBytes: peakFileBytes})

	// Four missed cycles with few active frames must not trigger a growth warning.
	for range 4 {
		l.reportCheckpoint(store.Checkpointed{
			LogFrames:    191,
			CopiedFrames: 190,
			LogBytes:     peakFileBytes,
		})
	}
	if out := report.String(); strings.Contains(out, "has grown to") {
		t.Fatalf("a large historical WAL file with 191 frames raised a false growth warning:\n%s", out)
	}

	// Crossing LogReportFrames triggers the first growth warning.
	l.reportCheckpoint(store.Checkpointed{
		LogFrames:    LogReportFrames,
		CopiedFrames: LogReportFrames - 1,
		LogBytes:     peakFileBytes,
	})
	if got := strings.Count(report.String(), "has grown to"); got != 1 {
		t.Fatalf("expected 1 growth warning at %d frames, got %d:\n%s", LogReportFrames, got, report.String())
	}

	// Below double the reported frame count, another miss does not warn again.
	l.reportCheckpoint(store.Checkpointed{
		LogFrames:    LogReportFrames*2 - 1,
		CopiedFrames: LogReportFrames*2 - 2,
		LogBytes:     peakFileBytes,
	})
	if got := strings.Count(report.String(), "has grown to"); got != 1 {
		t.Fatalf("expected still 1 growth warning below doubling, got %d:\n%s", got, report.String())
	}

	// Doubling the frame count triggers a second growth warning.
	l.reportCheckpoint(store.Checkpointed{
		LogFrames:    LogReportFrames * 2,
		CopiedFrames: LogReportFrames*2 - 1,
		LogBytes:     peakFileBytes,
	})
	if got := strings.Count(report.String(), "has grown to"); got != 2 {
		t.Fatalf("expected 2 growth warnings after doubling to %d frames, got %d:\n%s", LogReportFrames*2, got, report.String())
	}

	// A restart resets the threshold: a later miss with few frames stays quiet, and
	// reaching LogReportFrames again raises a new warning.
	l.reportCheckpoint(store.Checkpointed{Restarted: true, LogBytes: peakFileBytes})
	l.reportCheckpoint(store.Checkpointed{
		LogFrames:    177,
		CopiedFrames: 176,
		LogBytes:     peakFileBytes,
	})
	if got := strings.Count(report.String(), "has grown to"); got != 2 {
		t.Fatalf("expected no growth warning after restart with 177 frames, got %d:\n%s", got, report.String())
	}
	l.reportCheckpoint(store.Checkpointed{
		LogFrames:    LogReportFrames,
		CopiedFrames: LogReportFrames - 1,
		LogBytes:     peakFileBytes,
	})
	if got := strings.Count(report.String(), "has grown to"); got != 3 {
		t.Fatalf("expected 3 growth warnings after post-restart growth to %d frames, got %d:\n%s", LogReportFrames, got, report.String())
	}
}

// checkpointNotRestartedPayloads answers the raw payloads of every recorded
// CheckpointNotRestartedKind event, in order.
func checkpointNotRestartedPayloads(t *testing.T, storePath string) []string {
	t.Helper()
	ctx := context.Background()
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var payloads []string
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		rows, err := rd.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq`, CheckpointNotRestartedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			payloads = append(payloads, raw)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return payloads
}

// A missed cycle's event carries the cycle's read attribution
// (docs/reference/store-checkpoint-restart.md, section 3) under its exact keys, and a cycle that
// named no read records both lists as empty arrays rather than leaving them out.
func TestCheckpointNotRestartedPayloadCarriesReadAttribution(t *testing.T) {
	f := newRefusalLoopFixture(t)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.sessionID = "session-attribution"
	ctx := context.Background()
	at := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	l.recordCheckpointNotRestarted(ctx, store.Checkpointed{
		LogFrames:       1200,
		LogBytes:        4096,
		FenceTimedOut:   true,
		ReadStartsTotal: 7,
		ReadStarts:      []store.ReadStartSite{{Site: "pkg.Reads (a.go:3)", Starts: 7}},
		OpenReads:       []store.OpenReadSite{{Site: "pkg.Stuck (b.go:9)", Kind: "read_tx", Count: 1, MaxAgeMs: 300}},
	}, 2, at)
	l.recordCheckpointNotRestarted(ctx, store.Checkpointed{LogFrames: 1300, LogBytes: 8192}, 3, at)

	got := checkpointNotRestartedPayloads(t, f.storePath)
	want := []string{
		`{"log_frames":1200,"log_bytes":4096,"consecutive_cycles":2,"session_id":"session-attribution",` +
			`"fence_timed_out":true,"read_starts_total":7,` +
			`"read_starts":[{"site":"pkg.Reads (a.go:3)","starts":7}],` +
			`"open_reads":[{"site":"pkg.Stuck (b.go:9)","kind":"read_tx","count":1,"max_age_ms":300}]}`,
		`{"log_frames":1300,"log_bytes":8192,"consecutive_cycles":3,"session_id":"session-attribution",` +
			`"fence_timed_out":false,"read_starts_total":0,"read_starts":[],"open_reads":[]}`,
	}
	if len(got) != len(want) {
		t.Fatalf("recorded %d payloads, want %d: %q", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("payload %d =\n%s\nwant\n%s", i+1, got[i], want[i])
		}
	}
}

// A loop whose checkpoint cycle misses the restart behind a read it holds open itself records
// that read's call site: the event names holdReadSnapshot's read transaction, open for at
// least the fence's budget, and says the fence timed out.
func TestAMissedRestartRecordsTheOpenReadInItsWay(t *testing.T) {
	f := newRefusalLoopFixture(t)
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	l.beforeCheckpoint = func() {
		if release == nil {
			release = holdReadSnapshot(t, f.storePath)
		}
	}
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }
	now = now.Add(CheckpointInterval)
	if err := l.checkpointIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	release()
	if len(cycles) != 1 || cycles[0].Restarted || !cycles[0].FenceTimedOut {
		t.Fatalf("cycles = %+v, want one missed cycle whose fence timed out", cycles)
	}

	payloads := checkpointNotRestartedPayloads(t, f.storePath)
	if len(payloads) != 1 {
		t.Fatalf("recorded %d %s events, want 1: %q", len(payloads), CheckpointNotRestartedKind, payloads)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payloads[0]), &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"fence_timed_out", "read_starts_total", "read_starts", "open_reads"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("payload %s has no %q", payloads[0], k)
		}
	}
	var fact CheckpointNotRestartedFact
	if err := json.Unmarshal([]byte(payloads[0]), &fact); err != nil {
		t.Fatal(err)
	}
	if !fact.FenceTimedOut {
		t.Errorf("fence_timed_out = false, want true: %s", payloads[0])
	}
	if fact.ReadStartsTotal != cycles[0].ReadStartsTotal || len(fact.ReadStarts) != len(cycles[0].ReadStarts) {
		t.Errorf("read starts = %d %+v, want the cycle's %d %+v", fact.ReadStartsTotal, fact.ReadStarts, cycles[0].ReadStartsTotal, cycles[0].ReadStarts)
	}
	if len(fact.OpenReads) != 1 {
		t.Fatalf("open_reads = %+v, want the one read held open", fact.OpenReads)
	}
	o := fact.OpenReads[0]
	if !strings.Contains(o.Site, "drain.holdReadSnapshot.func1 (checkpoint_retry_test.go:") || o.Kind != "read_tx" || o.Count != 1 || o.MaxAgeMs < 250 {
		t.Errorf("open_reads[0] = %+v, want one read_tx at holdReadSnapshot open at least 250 ms", o)
	}
}

// denseLoopWorkers starts n goroutines that read the loop's store as the loop itself does,
// through its poll readers and through fresh read handles that hold a snapshot for a few
// milliseconds, each looping at once until stop closes. It answers once every worker has
// finished a read, and the function that stops them and waits.
func denseLoopWorkers(t *testing.T, l *Loop, n int) func() {
	t.Helper()
	ctx := context.Background()
	stop := make(chan struct{})
	ready := make(chan struct{}, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			first := true
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := l.stopRequested(ctx); err != nil {
					t.Error(err)
					return
				}
				if _, err := l.restarterPendingWith(ctx, nil); err != nil {
					t.Error(err)
					return
				}
				r, err := store.OpenRead(ctx, l.cfg.Store)
				if err != nil {
					t.Error(err)
					return
				}
				err = r.ReadTx(ctx, func(rd *store.Reader) error {
					var c int
					err := rd.QueryRow(`SELECT count(*) FROM meta`).Scan(&c)
					time.Sleep(4 * time.Millisecond)
					return err
				})
				if cerr := r.Close(); err == nil {
					err = cerr
				}
				if err != nil {
					t.Error(err)
					return
				}
				if first {
					first = false
					ready <- struct{}{}
				}
			}
		}()
	}
	for i := 0; i < n; i++ {
		<-ready
	}
	return func() { close(stop); wg.Wait() }
}

// A loop whose own goroutines read its store densely, with no other program's handle open,
// still restarts the log at every checkpoint cycle: the read fence drains the reads in
// flight, the cycle catches up the loop's concurrent writes, and no missed-restart event is
// recorded (docs/reference/store-checkpoint-restart.md, section 4).
func TestDenseInProcessLoopReadsDoNotPreventCheckpointRestart(t *testing.T) {
	f := newRefusalLoopFixture(t)
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }

	writer, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	write := func(key string) {
		t.Helper()
		if err := writer.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, 'v')`, key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	stopReaders := denseLoopWorkers(t, l, 8)
	stopWriter := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for i := 0; ; i++ {
			select {
			case <-stopWriter:
				return
			default:
			}
			write(fmt.Sprintf("dense-loop-%d", i%50))
			time.Sleep(5 * time.Millisecond)
		}
	}()
	const rounds = 3
	for i := 0; i < rounds; i++ {
		now = now.Add(CheckpointInterval)
		if err := l.checkpointIfDue(ctx); err != nil {
			t.Fatalf("checkpointIfDue, cycle %d: %v", i+1, err)
		}
	}
	close(stopWriter)
	<-writerDone
	stopReaders()

	if len(cycles) != rounds {
		t.Fatalf("recorded %d cycles, want %d: %+v", len(cycles), rounds, cycles)
	}
	for i, c := range cycles {
		if !c.Restarted || c.FenceTimedOut {
			t.Errorf("cycle %d under dense in-process reads: %+v, want the log restarted with no fence timeout", i+1, c)
		}
	}
	if got := checkpointNotRestartedPayloads(t, f.storePath); len(got) != 0 {
		t.Errorf("recorded %d %s events, want none: %q", len(got), CheckpointNotRestartedKind, got)
	}
}

func TestWithPollReaderModeYieldsToWALCheckpoint(t *testing.T) {
	f := newRefusalLoopFixture(t)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	l.enablePollReader()
	defer l.disableAndClosePollReader()
	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}

	poll := func(ctx context.Context) error {
		return l.withPollReaderMode(ctx, nil, func(r *store.Reader, _ *store.Store) error {
			var n int
			return r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
		})
	}
	if err := poll(ctx); err != nil {
		t.Fatal(err)
	}
	writeMetaFrameForTest(t, f.storePath, "poll-reader-restart")
	l.beforeCheckpoint = func() {
		// The drain's fence is already closed, but SQLite's first beat has not started.
		pollCtx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
		defer cancel()
		if err := poll(pollCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("poll during the checkpoint window: %v, want it to wait at the fence", err)
		}
	}
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }
	now = now.Add(CheckpointInterval)
	if err := l.checkpointIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	if len(cycles) != 1 || !cycles[0].Restarted || cycles[0].FenceTimedOut {
		t.Fatalf("cycles = %+v, want one restart without a fence timeout", cycles)
	}
	pollCtx, cancel := context.WithTimeout(ctx, hangGuard)
	defer cancel()
	if err := poll(pollCtx); err != nil {
		t.Fatalf("poll did not resume after checkpoint: %v", err)
	}
}

// holdStuckReadForTest opens a read transaction on the loop's store and keeps it open until
// release closes, standing for a defective caller that never ends a read. Once the cycle
// begins (cycleBegan closed) it runs short reads on its own goroutine until the cycle
// ends (cycleDone closed): a goroutine that already holds a read passes a closed fence, so
// those reads reach the fence's record deterministically. started closes once the read holds
// its snapshot; the returned channel closes when the goroutine has finished.
func holdStuckReadForTest(t *testing.T, l *Loop, started chan<- struct{}, cycleBegan, cycleDone, release <-chan struct{}) <-chan struct{} {
	t.Helper()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ctx := context.Background()
		r, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			t.Error(err)
			close(started)
			return
		}
		defer r.Close()
		short, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			t.Error(err)
			close(started)
			return
		}
		defer short.Close()
		err = r.ReadTx(ctx, func(rd *store.Reader) error {
			var n int
			if err := rd.QueryRow(`SELECT count(*) FROM meta`).Scan(&n); err != nil {
				return err
			}
			close(started)
			<-cycleBegan
			for reads := 0; ; reads++ {
				select {
				case <-cycleDone:
					if reads >= 5 {
						<-release
						return nil
					}
				default:
				}
				if err := short.ReadTx(ctx, func(r *store.Reader) error {
					return r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
				}); err != nil {
					return err
				}
			}
		})
		if err != nil {
			t.Error(err)
		}
	}()
	return finished
}

// A read a caller never ends costs a checkpoint cycle its fence's bound and nothing more: the
// cycle returns while the read is open, the heartbeat keeps refreshing the session, the one
// missed-restart event names the read and the loop's reads that started in the cycle, and
// the next cycle after the read ends restarts the log. Nothing here asserts how long
// anything took (docs/reference/store-checkpoint-restart.md, section 4).
func TestOpenInProcessReadDoesNotStallHeartbeatOrCheckpoint(t *testing.T) {
	f := newRefusalLoopFixture(t)
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}

	cycleBegan, cycleDone, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var beganOnce, doneOnce, releaseOnce sync.Once
	l.beforeCheckpoint = func() { beganOnce.Do(func() { close(cycleBegan) }) }
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) {
		cycles = append(cycles, c)
		doneOnce.Do(func() { close(cycleDone) })
	}
	started := make(chan struct{})
	finished := holdStuckReadForTest(t, l, started, cycleBegan, cycleDone, release)
	defer func() {
		releaseOnce.Do(func() { close(release) })
		<-finished
	}()
	<-started

	now = now.Add(CheckpointInterval)
	if err := l.checkpointIfDue(ctx); err != nil {
		t.Fatalf("checkpointIfDue with a read open: %v", err)
	}
	if len(cycles) != 1 || cycles[0].Restarted || !cycles[0].FenceTimedOut {
		t.Fatalf("cycles = %+v, want one missed cycle whose fence timed out", cycles)
	}
	for i := 0; i < 2; i++ {
		before := refreshedAt(t, f.storePath, l.sessionID)
		now = now.Add(PassInterval)
		if err := l.beat(ctx, now.Add(PassInterval)); err != nil {
			t.Fatalf("beat %d with a read open: %v", i+1, err)
		}
		if after := refreshedAt(t, f.storePath, l.sessionID); after <= before {
			t.Errorf("beat %d left refreshed_at at %d, want it past %d", i+1, after, before)
		}
	}

	payloads := checkpointNotRestartedPayloads(t, f.storePath)
	if len(payloads) != 1 {
		t.Fatalf("recorded %d %s events, want 1: %q", len(payloads), CheckpointNotRestartedKind, payloads)
	}
	var fact CheckpointNotRestartedFact
	if err := json.Unmarshal([]byte(payloads[0]), &fact); err != nil {
		t.Fatal(err)
	}
	if !fact.FenceTimedOut {
		t.Errorf("fence_timed_out = false, want true: %s", payloads[0])
	}
	var stuck *store.OpenReadSite
	for i := range fact.OpenReads {
		if strings.Contains(fact.OpenReads[i].Site, "holdStuckReadForTest") {
			stuck = &fact.OpenReads[i]
		}
	}
	if stuck == nil || stuck.Kind != "read_tx" || stuck.Count != 1 {
		t.Fatalf("open_reads = %+v, want one read_tx at holdStuckReadForTest", fact.OpenReads)
	}
	var shortReads *store.ReadStartSite
	for i := range fact.ReadStarts {
		if strings.Contains(fact.ReadStarts[i].Site, "holdStuckReadForTest") {
			shortReads = &fact.ReadStarts[i]
		}
	}
	if shortReads == nil || shortReads.Starts < 5 || fact.ReadStartsTotal < 5 {
		t.Errorf("read_starts = %+v (total %d), want at least 5 short reads from holdStuckReadForTest", fact.ReadStarts, fact.ReadStartsTotal)
	}

	releaseOnce.Do(func() { close(release) })
	<-finished
	now = now.Add(2 * PassInterval)
	if err := l.checkpointIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	if len(cycles) != 2 || !cycles[1].Restarted {
		t.Errorf("cycles = %+v, want the cycle after the read ended to restart the log", cycles)
	}
}

// On a heartbeat tick where the checkpoint and the process-CPU record are both due, the
// checkpoint runs first: no process-CPU event exists when the cycle begins or ends, and the
// event is appended afterwards.
func TestHeartbeatCheckpointsBeforeRecordingProcessCPU(t *testing.T) {
	f, l := passFixture(t, "item-a")
	var offset atomic.Int64
	passReachedHousekeeping := make(chan struct{})
	var passReachedOnce sync.Once
	base := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time {
		if callerHasFrame("(*Loop).sweepStaleLoopPresenceIfDue") && callerHasFrame("(*Loop).runPasses") {
			passReachedOnce.Do(func() { close(passReachedHousekeeping) })
		}
		return base.Add(time.Duration(offset.Load()))
	}
	fakeProc := filepath.Join(t.TempDir(), "proc")
	l.procRoot = fakeProc
	l.selfPID = 500
	writeFakeProcEntry(t, fakeProc, 500, "tillr-drain", "S", 10, 10, 1000, "tillr-drain", "loop")
	writeFakeProcEntry(t, fakeProc, 600, "tillr-watch", "R", 0, 0, 2000, "tillr-watch", "wait")
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	if err := l.refreshSession(ctx, l.cfg.Now().Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	checkpointEntered := make(chan struct{})
	var cpuAtBegin, cpuAtEnd atomic.Int64
	var restarted atomic.Bool
	cpuAtBegin.Store(-1)
	cpuAtEnd.Store(-1)
	l.beforeCheckpoint = func() {
		close(checkpointEntered)
		select {
		case <-passReachedHousekeeping:
		case <-ctx.Done():
			return
		}
		// Join any sample launched by the pass before allowing the checkpoint to run.
		l.processCPUTelemetry.Wait()
		cpuAtBegin.Store(int64(len(readProcessCPUEvents(t, f.storePath))))
	}
	l.checkpointed = func(c store.Checkpointed) {
		restarted.Store(c.Restarted)
		cpuAtEnd.Store(int64(len(readProcessCPUEvents(t, f.storePath))))
	}
	ticks := make(chan time.Time)
	l.heartbeatClock = func() heartbeatTicker { return heartbeatTicker{C: ticks, Stop: func() {}} }
	stop := l.keepSessionAlive(ctx, cancel)

	writeFakeProcEntry(t, fakeProc, 600, "tillr-watch", "R", 6000, 0, 2000, "tillr-watch", "wait")
	offset.Store(int64(CheckpointInterval))
	ticks <- l.cfg.Now()
	select {
	case <-checkpointEntered:
	case <-ctx.Done():
		t.Fatal("heartbeat did not enter the due checkpoint")
	}
	passDone := make(chan error, 1)
	go func() { passDone <- l.runPasses(ctx, &LoopResult{}) }()
	waitUntil(t, func() bool { return len(readProcessCPUEvents(t, f.storePath)) >= 1 })
	if err := stop(); err != nil {
		t.Fatalf("keepSessionAlive returned %v", err)
	}
	cancel()
	if err := <-passDone; err != nil {
		t.Fatalf("concurrent pass: %v", err)
	}
	l.tmpSweep.Wait()
	if !restarted.Load() {
		t.Error("due heartbeat did not restart the WAL")
	}
	if got := len(readProcessCPUEvents(t, f.storePath)); got != 1 {
		t.Errorf("recorded %d process-CPU samples, want 1", got)
	}
	if cpuAtBegin.Load() != 0 || cpuAtEnd.Load() != 0 {
		t.Errorf("process-CPU events seen at the cycle's begin and end = %d and %d, want 0 and 0: the record came before the checkpoint", cpuAtBegin.Load(), cpuAtEnd.Load())
	}
}

type blockingQuestionSource struct {
	once    sync.Once
	entered chan struct{}
	release <-chan struct{}
}

func (b *blockingQuestionSource) Document(string) (DocumentQuestions, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return DocumentQuestions{Present: true}, nil
}

func setItemDesignDocForTest(t *testing.T, storePath, itemID, doc string) {
	t.Helper()
	ctx := context.Background()
	w, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, doc, itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func writeMetaFrameForTest(t *testing.T, storePath, key string) {
	t.Helper()
	ctx := context.Background()
	w, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, 'v')`, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPassPlansModeAllowsCheckpointRestartWhilePlanning(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	setItemDesignDocForTest(t, f.storePath, "item-1", "docs/d.md")
	installQuestionGatedDefinition(t, f)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Now = func() time.Time { return now }
	entered := make(chan struct{})
	release := make(chan struct{})
	l.questions = &blockingQuestionSource{entered: entered, release: release}
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }

	done := make(chan error, 1)
	go func() {
		_, _, err := l.passPlansMode(ctx, now, nil)
		done <- err
	}()
	<-entered
	writeMetaFrameForTest(t, f.storePath, "pass-plans-restart")
	now = now.Add(CheckpointInterval)
	if err := l.checkpointIfDue(ctx); err != nil {
		close(release)
		t.Fatalf("checkpointIfDue: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("passPlansMode: %v", err)
	}
	if len(cycles) != 1 || !cycles[0].Restarted || cycles[0].FenceTimedOut {
		t.Fatalf("cycles = %+v, want 1 restarted cycle with no fence timeout", cycles)
	}
}

func TestReadPassPlansStore650ItemsReleasesFenceForCheckpoint(t *testing.T) {
	ids := make([]string, 650)
	for i := range ids {
		ids[i] = fmt.Sprintf("item-plan-%04d", i)
	}
	f := newRefusalLoopFixtureWithLanes(t, 2, ids...)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Now = func() time.Time { return now }
	ctx := context.Background()
	s, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var versions map[string]string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		schema, err := readVersionSchema(r)
		if err != nil {
			return err
		}
		versions, err = readAllItemContentVersions(r, schema)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	for _, id := range ids {
		l.held[id] = heldItem{reason: ReasonStagingFailed, at: now, contentVersion: versions[id]}
	}
	l.mu.Unlock()

	entered := make(chan struct{})
	release := make(chan struct{})
	startedHook := func() {
		select {
		case <-entered:
			return
		default:
			close(entered)
			<-release
		}
	}
	readPassPlansReadStarted.Store(&startedHook)
	defer readPassPlansReadStarted.Store(nil)
	var durationMu sync.Mutex
	var durations []time.Duration
	finishedHook := func(d time.Duration) {
		durationMu.Lock()
		durations = append(durations, d)
		durationMu.Unlock()
	}
	readPassPlansReadFinished.Store(&finishedHook)
	defer readPassPlansReadFinished.Store(nil)

	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }
	checkpointDone := make(chan error, 1)
	planDone := make(chan error, 1)
	go func() {
		var plans []plannedApplication
		var leases []LaneLease
		planDone <- l.readPassPlansStore(ctx, s, now, "", nil, &plans, &leases, nil, nil)
	}()
	<-entered
	writeMetaFrameForTest(t, f.storePath, "pass-plans-650-restart")
	now = now.Add(CheckpointInterval)
	go func() { checkpointDone <- l.checkpointIfDue(ctx) }()
	// Let the keeper close its fence while the planner's first read still owns a lease.
	time.Sleep(20 * time.Millisecond)
	close(release)
	if err := <-checkpointDone; err != nil {
		t.Fatal(err)
	}
	if err := <-planDone; err != nil {
		t.Fatal(err)
	}
	if len(cycles) != 1 || !cycles[0].Restarted || cycles[0].FenceTimedOut {
		t.Fatalf("checkpoint cycles = %+v, want one restarted cycle with no fence timeout", cycles)
	}
	durationMu.Lock()
	defer durationMu.Unlock()
	if len(durations) == 0 {
		t.Fatal("readPassPlansStore recorded no read transactions")
	}
	for i, d := range durations {
		if d >= 200*time.Millisecond {
			t.Errorf("read transaction %d held the read fence for %v, want < 200ms; all %v", i+1, d, durations)
		}
	}
}

func TestCollectIdleWorktreesAllowsCheckpointRestartWhileScanning(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	if err := os.MkdirAll(filepath.Join(f.laneRoot, "item-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.ItemWorktrees = true
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	hook := func() {
		once.Do(func() { close(entered) })
		<-release
	}
	collectIdleWorktreesScanHook.Store(&hook)
	defer collectIdleWorktreesScanHook.Store(nil)

	done := make(chan error, 1)
	go func() {
		_, err := l.collectIdleWorktrees(ctx)
		done <- err
	}()
	<-entered
	writeMetaFrameForTest(t, f.storePath, "collect-worktrees-restart")
	now = now.Add(CheckpointInterval)
	if err := l.checkpointIfDue(ctx); err != nil {
		close(release)
		t.Fatalf("checkpointIfDue: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if len(cycles) != 1 || !cycles[0].Restarted || cycles[0].FenceTimedOut {
		t.Fatalf("cycles = %+v, want 1 restarted cycle with no fence timeout", cycles)
	}
}

func TestFinishRunStepAllowsCheckpointRestartWhilePlanning(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(ctx, p, runGit(t, f.root, "rev-parse", TrunkRef), now); err != nil || !ok {
		t.Fatalf("applyPlan = (%v, %v), want (true, nil)", ok, err)
	}
	itemID := p.decision.ItemID

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	hook := func() {
		once.Do(func() { close(entered) })
		<-release
	}
	planItemsHook.Store(&hook)
	defer planItemsHook.Store(nil)
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }

	done := make(chan error, 1)
	go func() {
		_, err := l.finishRunStep(ctx, runCompletion{itemID: itemID}, &LoopResult{})
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("finishRunStep returned (%v) before entering planning computation", err)
	}
	writeMetaFrameForTest(t, f.storePath, "finish-run-step-restart")
	now = now.Add(CheckpointInterval)
	if err := l.checkpointIfDue(ctx); err != nil {
		close(release)
		t.Fatalf("checkpointIfDue: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("finishRunStep: %v", err)
	}
	if len(cycles) != 1 || !cycles[0].Restarted || cycles[0].FenceTimedOut {
		t.Fatalf("cycles = %+v, want 1 restarted cycle with no fence timeout", cycles)
	}
}

func TestLoopPassesAndWorktreeCollectionRecordZeroMissedRestarts(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1", "item-2")
	setItemDesignDocForTest(t, f.storePath, "item-1", "docs/d.md")
	if err := os.MkdirAll(filepath.Join(f.laneRoot, "item-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.ItemWorktrees = true
	l.cfg.Now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	l.questions = guardSource{doc: DocumentQuestions{Present: true}}
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	ctx := context.Background()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }

	stopWork := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopWork:
				return
			default:
			}
			_, _, _ = l.passPlansMode(ctx, l.cfg.Now(), nil)
			_, _ = l.collectIdleWorktrees(ctx)
			_, _ = l.finishRunStep(ctx, runCompletion{itemID: "item-1"}, &LoopResult{})
		}
	}()
	writer, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stopWork:
				return
			default:
			}
			if err := writer.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, 'v')`, fmt.Sprintf("loop-pass-%d", i%50))
				return err
			}); err != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	const rounds = 5
	for i := 0; i < rounds; i++ {
		nowMu.Lock()
		now = now.Add(CheckpointInterval)
		nowMu.Unlock()
		if err := l.checkpointIfDue(ctx); err != nil {
			close(stopWork)
			wg.Wait()
			t.Fatalf("checkpointIfDue, cycle %d: %v", i+1, err)
		}
	}
	close(stopWork)
	wg.Wait()

	if len(cycles) != rounds {
		t.Fatalf("recorded %d cycles, want %d: %+v", len(cycles), rounds, cycles)
	}
	for i, c := range cycles {
		if !c.Restarted || c.FenceTimedOut {
			t.Errorf("cycle %d: %+v, want restarted with no fence timeout", i+1, c)
		}
	}
	if got := checkpointNotRestartedPayloads(t, f.storePath); len(got) != 0 {
		t.Errorf("recorded %d %s events, want none: %q", len(got), CheckpointNotRestartedKind, got)
	}
}

func TestEvaluateAIMDWithDoesNotHoldReadTxAcrossPSIObservation(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var inReadTx atomic.Bool
	var psiSawOpenReadTx atomic.Bool
	l.scale.mu.Lock()
	l.scale.aimdLastEval = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	l.scale.aimdReadPSI = func() aimd.PSIReadings {
		psiSawOpenReadTx.Store(inReadTx.Load())
		return aimd.PSIReadings{Available: true}
	}
	l.scale.mu.Unlock()

	readTx := func(fn func(*store.Reader) error) error {
		return s.ReadTx(ctx, func(r *store.Reader) error {
			inReadTx.Store(true)
			defer inReadTx.Store(false)
			return fn(r)
		})
	}
	l.evaluateAIMDWith(readTx, time.Date(2026, 12, 10, 0, 5, 0, 0, time.UTC))
	if psiSawOpenReadTx.Load() {
		t.Fatalf("evaluateAIMDWith called aimdReadPSI while holding a store ReadTx open")
	}
}

func TestReadAndPopulateWhyDocPrereqs(t *testing.T) {
	f, l := passFixture(t, "item-doc", "item-unshared")
	rawDef, err := json.Marshal(questionGatedFixtureDefinition(t))
	if err != nil {
		t.Fatal(err)
	}
	defStore, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), defStore, rawDef); err != nil {
		_ = defStore.Close()
		t.Fatal(err)
	}
	if err := defStore.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET intake_source = 'sync-block' WHERE item_id = 'item-unshared'`)
		return err
	}); err != nil {
		_ = defStore.Close()
		t.Fatal(err)
	}
	_ = defStore.Close()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "roadmap.md"), []byte("# Roadmap\n\n[D](design/d.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	docBody := "# D\n\n### Do thing\n\n<!-- tillr: item id=\"item-doc\" paths=\"candidate.txt\" -->\n- **c1:** do thing\n"
	if err := os.WriteFile(filepath.Join(root, "docs", "design", "d.md"), []byte(docBody), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", "docs")
	runGit(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "init")

	ctx := context.Background()
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var inputs WhyDocPrereqInputs
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		inputs, err = ReadWhyDocPrereqInputs(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var tick Pass
	if err := PopulateWhyDocPrereqs(root, &tick, inputs); err != nil {
		t.Fatalf("PopulateWhyDocPrereqs: %v", err)
	}
	if tick.DocPrereqs == nil || !tick.DocPrereqs.Valid {
		t.Fatalf("tick.DocPrereqs = %+v, want Valid == true", tick.DocPrereqs)
	}
	if !tick.DocPrereqs.Unshared["item-unshared"] {
		t.Fatalf("expected item-unshared to be marked unshared, got %+v", tick.DocPrereqs.Unshared)
	}

	// Also verify refreshSyncPlannerCaches produces the same snapshot-and-release result.
	l.cfg.Root = root
	if _, err := l.refreshSyncPlannerCaches(ctx); err != nil {
		t.Fatalf("refreshSyncPlannerCaches: %v", err)
	}
	cached := l.cachedDocPrereqs()
	if cached == nil || !cached.Valid || !cached.Unshared["item-unshared"] {
		t.Fatalf("cachedDocPrereqs = %+v, want Valid with item-unshared", cached)
	}
}
