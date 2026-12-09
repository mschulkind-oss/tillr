package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

// lineNotifyWriter captures raw bytes written by watchRunningJSON and signals
// whenever a newline-terminated line is written.
type lineNotifyWriter struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	lines chan string
}

func newLineNotifyWriter() *lineNotifyWriter {
	return &lineNotifyWriter{lines: make(chan string, 64)}
}

func (w *lineNotifyWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	prevLen := w.buf.Len()
	n, err := w.buf.Write(p)
	data := w.buf.Bytes()[prevLen:]
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			select {
			case w.lines <- line:
			default:
			}
		}
	}
	return n, err
}

func (w *lineNotifyWriter) rawString() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *lineNotifyWriter) lineCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := strings.TrimRight(w.buf.String(), "\n")
	if s == "" {
		return 0
	}
	return len(strings.Split(s, "\n"))
}

func newIdleRunningHarness(t *testing.T) *runningHarness {
	t.Helper()
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE lanes SET state = 'idle', run_id = NULL, leased_until = NULL`); err != nil {
		t.Fatalf("clearing leases: %v", err)
	}
	return h
}

func decodeRunningLine(t *testing.T, line string) (record.Envelope, runningPayload) {
	t.Helper()
	if strings.Contains(line, "\033") {
		t.Fatalf("NDJSON line contains ANSI escape sequence: %q", line)
	}
	var env record.Envelope
	if err := json.Unmarshal([]byte(line), &env); err != nil {
		t.Fatalf("line is not valid JSON envelope: %v\nline=%q", err, line)
	}
	if env.Kind != "view.running" {
		t.Fatalf("envelope kind = %q, want view.running", env.Kind)
	}
	var payload runningPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("envelope payload is not runningPayload: %v", err)
	}
	return env, payload
}

// TestWatchRunningJSONEmitsInitialAndSuppressesIdleDuplicates verifies that
// `running --json --watch` emits an initial compact NDJSON line immediately without
// ANSI escapes, and suppresses redundant snapshots while the board is idle — even
// when SQLite data_version advances from a drain session heartbeat refresh.
func TestWatchRunningJSONEmitsInitialAndSuppressesIdleDuplicates(t *testing.T) {
	h := newIdleRunningHarness(t)
	// Seed an active drain_sessions row so we can simulate 1s heartbeat writes.
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer db.Close()
	nowMS := time.Now().UTC().UnixMilli()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions(
		session_id TEXT PRIMARY KEY,
		started_at INTEGER,
		refreshed_at INTEGER,
		next_pass_at INTEGER,
		ended_at INTEGER
	)`); err != nil {
		t.Fatalf("creating drain_sessions: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, ended_at)
		VALUES ('sess-1', ?, ?, ?, NULL)`, nowMS-5000, nowMS, nowMS+60_000); err != nil {
		t.Fatalf("seeding drain_sessions: %v", err)
	}

	out := newLineNotifyWriter()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- watchRunningJSON(ctx, runningWatchOptions{
			storePath:       h.store,
			loopDir:         h.loopDir,
			laneRoot:        h.laneRoot,
			out:             out,
			probeInterval:   15 * time.Millisecond,
			activeHeartbeat: 40 * time.Millisecond,
		})
	}()

	// 1. Initial NDJSON line must arrive immediately.
	select {
	case line := <-out.lines:
		_, payload := decodeRunningLine(t, line)
		if len(payload.Active) != 0 {
			t.Fatalf("expected idle board (0 active), got %d", len(payload.Active))
		}
	case <-time.After(time.Second):
		cancel()
		t.Fatal("timed out waiting for initial NDJSON snapshot")
	}

	// 2. Wait across multiple probe and heartbeat intervals with no state change.
	time.Sleep(120 * time.Millisecond)

	// 3. Simulate a drain session heartbeat refresh (bumps SQLite data_version only).
	laterMS := time.Now().UTC().UnixMilli() + 1000
	if _, err := db.Exec(`UPDATE drain_sessions SET refreshed_at = ?, next_pass_at = ? WHERE session_id = 'sess-1'`,
		laterMS, laterMS+60_000); err != nil {
		t.Fatalf("updating drain_sessions heartbeat: %v", err)
	}
	time.Sleep(100 * time.Millisecond)

	cancel()
	if code := <-done; code != record.ExitOK {
		t.Fatalf("watchRunningJSON exited %d, want %d", code, record.ExitOK)
	}

	if got := out.lineCount(); got != 1 {
		t.Fatalf("idle watch emitted %d NDJSON lines, want 1 (initial only)\nraw=%q", got, out.rawString())
	}
	if strings.Contains(out.rawString(), "\033") {
		t.Fatalf("output contains ANSI escapes: %q", out.rawString())
	}
}

// TestWatchRunningJSONEmitsPromptlyOnStoreChange verifies that when event_head_seq
// or lane state changes in the store, `running --json --watch` emits a new compact
// NDJSON snapshot promptly without waiting for a slow timer.
func TestWatchRunningJSONEmitsPromptlyOnStoreChange(t *testing.T) {
	h := newIdleRunningHarness(t)
	out := newLineNotifyWriter()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- watchRunningJSON(ctx, runningWatchOptions{
			storePath:       h.store,
			loopDir:         h.loopDir,
			laneRoot:        h.laneRoot,
			out:             out,
			probeInterval:   20 * time.Millisecond,
			activeHeartbeat: time.Hour,
		})
	}()

	var initialHead int64
	select {
	case line := <-out.lines:
		_, payload := decodeRunningLine(t, line)
		initialHead = payload.Snapshot.EventHeadSeq
	case <-time.After(time.Second):
		cancel()
		t.Fatal("timed out waiting for initial NDJSON snapshot")
	}

	// Mutate store: append a new event and lease lane-1.
	start := time.Now()
	newSeq := h.addEvent(time.Now().UTC(), "run.allocate", "run-live-2",
		`{"run_id":"run-live-2","item_id":"item-live","backend":"pi","lane_id":"lane-1"}`)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE lanes SET state = 'leased', run_id = 'run-live-2', leased_until = ? WHERE lane_id = 'lane-1'`,
		time.Now().UTC().Add(time.Minute).UnixMilli()); err != nil {
		t.Fatalf("leasing lane-1: %v", err)
	}

	select {
	case line := <-out.lines:
		elapsed := time.Since(start)
		_, payload := decodeRunningLine(t, line)
		if payload.Snapshot.EventHeadSeq <= initialHead || payload.Snapshot.EventHeadSeq < newSeq {
			t.Fatalf("event_head_seq = %d, want >= %d (initial %d)", payload.Snapshot.EventHeadSeq, newSeq, initialHead)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("store change emission took %v, want sub-second (<500ms)", elapsed)
		}
	case <-time.After(time.Second):
		cancel()
		t.Fatal("timed out waiting for NDJSON update after store change")
	}

	cancel()
	if code := <-done; code != record.ExitOK {
		t.Fatalf("watchRunningJSON exited %d, want %d", code, record.ExitOK)
	}
	if strings.Contains(out.rawString(), "\033") {
		t.Fatalf("output contains ANSI escapes: %q", out.rawString())
	}
}

// TestWatchRunningJSONActiveHeartbeatRefreshesLiveRuns verifies that when at least one
// run is active, `running --json --watch` emits periodic heartbeats so live elapsed
// timers stay fresh even when the store itself is quiet.
func TestWatchRunningJSONActiveHeartbeatRefreshesLiveRuns(t *testing.T) {
	h := newRunningHarness(t) // seeds 1 active run (run-live)
	out := newLineNotifyWriter()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- watchRunningJSON(ctx, runningWatchOptions{
			storePath:       h.store,
			loopDir:         h.loopDir,
			laneRoot:        h.laneRoot,
			out:             out,
			probeInterval:   15 * time.Millisecond,
			activeHeartbeat: 50 * time.Millisecond,
		})
	}()

	// Initial snapshot.
	select {
	case line := <-out.lines:
		_, payload := decodeRunningLine(t, line)
		if len(payload.Active) != 1 {
			t.Fatalf("expected 1 active run, got %d", len(payload.Active))
		}
	case <-time.After(time.Second):
		cancel()
		t.Fatal("timed out waiting for initial active NDJSON snapshot")
	}

	// Second snapshot must arrive from active heartbeat without any store write.
	select {
	case line := <-out.lines:
		_, payload := decodeRunningLine(t, line)
		if len(payload.Active) != 1 {
			t.Fatalf("expected 1 active run on heartbeat, got %d", len(payload.Active))
		}
	case <-time.After(time.Second):
		cancel()
		t.Fatal("timed out waiting for active heartbeat NDJSON snapshot")
	}

	cancel()
	if code := <-done; code != record.ExitOK {
		t.Fatalf("watchRunningJSON exited %d, want %d", code, record.ExitOK)
	}
	if strings.Contains(out.rawString(), "\033") {
		t.Fatalf("output contains ANSI escapes: %q", out.rawString())
	}
}

// TestWatchRunningJSONNeverEmitsANSIEvenOnCharDevice verifies that even when writing to
// a character device (like a TTY), watchRunningJSON emits only pure NDJSON and never
// writes terminal screen-clear escape sequences (\033[H\033[2J).
func TestWatchRunningJSONNeverEmitsANSIEvenOnCharDevice(t *testing.T) {
	// Open /dev/null (a real os.ModeCharDevice on Unix) only to confirm isCharDevice is true,
	// and verify watchRunningJSON itself never inspects or emits ANSI escapes regardless of
	// os.Stdout or output writer type.
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("cannot open %s: %v", os.DevNull, err)
	}
	defer devNull.Close()
	if !isCharDevice(devNull) {
		t.Skipf("%s is not a char device on this platform", os.DevNull)
	}

	h := newRunningHarness(t)
	out := newLineNotifyWriter()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)

	// Temporarily point os.Stdout at a char device while capturing watchRunningJSON's output.
	origStdout := os.Stdout
	os.Stdout = devNull
	defer func() { os.Stdout = origStdout }()

	go func() {
		done <- watchRunningJSON(ctx, runningWatchOptions{
			storePath:       h.store,
			loopDir:         h.loopDir,
			laneRoot:        h.laneRoot,
			out:             out,
			probeInterval:   15 * time.Millisecond,
			activeHeartbeat: 30 * time.Millisecond,
		})
	}()

	// Wait for two lines (initial + heartbeat) to ensure repeated renders also emit no ANSI.
	for i := 0; i < 2; i++ {
		select {
		case line := <-out.lines:
			decodeRunningLine(t, line)
		case <-time.After(time.Second):
			cancel()
			t.Fatalf("timed out waiting for NDJSON line %d", i+1)
		}
	}

	cancel()
	if code := <-done; code != record.ExitOK {
		t.Fatalf("watchRunningJSON exited %d, want %d", code, record.ExitOK)
	}
	raw := out.rawString()
	if strings.Contains(raw, "\033") {
		t.Fatalf("watchRunningJSON emitted ANSI escape sequence: %q", raw)
	}
}
