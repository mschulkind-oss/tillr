package readfacetiming

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
)

const hangGuard = 5 * time.Minute

func openTestStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	return path
}

type readTimingEvent struct {
	Seq        int64
	ObjectType string
	ObjectID   string
	Payload    Payload
	RawPayload string
}

func readTimingEvents(t *testing.T, storePath string) []readTimingEvent {
	t.Helper()
	r, err := telemetrydb.OpenRead(context.Background(), telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatalf("open telemetry database: %v", err)
	}
	defer r.Close()
	samples, err := r.ReadByKind(context.Background(), storelog.ReadFaceTimingKind)
	if err != nil {
		t.Fatalf("query timing samples: %v", err)
	}
	out := make([]readTimingEvent, 0, len(samples))
	for _, sample := range samples {
		ev := readTimingEvent{Seq: sample.Seq, ObjectType: sample.ObjectType, ObjectID: sample.ObjectID, RawPayload: string(sample.Payload)}
		if err := json.Unmarshal(sample.Payload, &ev.Payload); err != nil {
			t.Fatalf("decode timing payload: %v", err)
		}
		out = append(out, ev)
	}
	return out
}

func TestResolveFaceCommand(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "tillr-drain")
	if err := os.WriteFile(self, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	view := filepath.Join(dir, "tillr-view")
	if err := os.WriteFile(view, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Put another tillr-watch in PATH to prove there is no PATH fallback.
	pathDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pathDir, "tillr-watch"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)

	cfg := Config{
		StorePath:  "/tmp/s.db",
		Root:       "/tmp/repo",
		PolicyRef:  "/tmp/policy.json",
		Executable: func() (string, error) { return self, nil },
	}

	bin, args, err := resolveFaceCommand("drain.why", cfg)
	if err != nil {
		t.Fatalf("drain.why resolve failed: %v", err)
	}
	if bin != self {
		t.Fatalf("bin = %q, want %q", bin, self)
	}
	wantArgs := "why --store /tmp/s.db --root /tmp/repo --policy /tmp/policy.json --json"
	if strings.Join(args, " ") != wantArgs {
		t.Fatalf("args = %q, want %q", strings.Join(args, " "), wantArgs)
	}

	// Without policy, --policy is omitted; --lanes, --questions-cmd, --questions-index are never passed.
	cfgNoPolicy := cfg
	cfgNoPolicy.PolicyRef = ""
	_, argsNoPolicy, err := resolveFaceCommand("drain.why", cfgNoPolicy)
	if err != nil {
		t.Fatalf("drain.why without policy failed: %v", err)
	}
	wantNoPolicy := "why --store /tmp/s.db --root /tmp/repo --json"
	if strings.Join(argsNoPolicy, " ") != wantNoPolicy {
		t.Fatalf("args = %q, want %q", strings.Join(argsNoPolicy, " "), wantNoPolicy)
	}

	// Sibling binary resolution.
	viewBin, viewArgs, err := resolveFaceCommand("view.waiting", cfg)
	if err != nil {
		t.Fatalf("view.waiting resolve failed: %v", err)
	}
	if viewBin != view {
		t.Fatalf("viewBin = %q, want %q", viewBin, view)
	}
	if len(viewArgs) == 0 || viewArgs[0] != "waiting" {
		t.Fatalf("viewArgs = %v, want waiting ...", viewArgs)
	}

	// Missing sibling in executable dir must fail even though tillr-watch is in PATH.
	if _, _, err := resolveFaceCommand("watch.status", cfg); err == nil {
		t.Fatalf("expected watch.status to fail without PATH fallback")
	}
}

func TestEmptyFaceListExitsCleanlyWithoutArmingTimer(t *testing.T) {
	t.Parallel()
	storePath := openTestStore(t)
	var timerCalls atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(context.Background(), Config{
			StorePath: storePath,
			Faces:     []string{},
			Timer: func(d time.Duration) (<-chan time.Time, func()) {
				timerCalls.Add(1)
				ch := make(chan time.Time)
				return ch, func() {}
			},
		})
	}()

	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("Run did not return immediately for empty face list")
	}
	if got := timerCalls.Load(); got != 0 {
		t.Fatalf("timerCalls = %d, want 0", got)
	}
}

func TestSlowChildNeverOverlapsNextSample(t *testing.T) {
	t.Parallel()
	storePath := openTestStore(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "tillr-drain")
	activeFile := filepath.Join(dir, "active")
	overlapFile := filepath.Join(dir, "overlap")
	script := fmt.Sprintf(`#!/bin/sh
if [ -e %q ]; then
  echo overlap > %q
fi
touch %q
sleep 0.08
rm -f %q
echo '{"ok":true}'
`, activeFile, overlapFile, activeFile, activeFile)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var delays []time.Duration
	sampled := make(chan struct{}, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go Run(ctx, Config{
		StorePath:  storePath,
		Root:       dir,
		Executable: func() (string, error) { return bin, nil },
		Timer: func(d time.Duration) (<-chan time.Time, func()) {
			mu.Lock()
			delays = append(delays, d)
			mu.Unlock()
			ch := make(chan time.Time, 1)
			ch <- time.Now()
			return ch, func() {}
		},
		OnSample: func(face string) {
			sampled <- struct{}{}
		},
	})

	for i := 0; i < 3; i++ {
		select {
		case <-sampled:
		case <-time.After(hangGuard):
			t.Fatalf("timed out waiting for sample %d", i+1)
		}
	}
	cancel()

	if _, err := os.Stat(overlapFile); err == nil {
		t.Fatal("overlapping sample execution detected")
	}
	mu.Lock()
	gotDelays := append([]time.Duration(nil), delays...)
	mu.Unlock()
	if len(gotDelays) < 3 {
		t.Fatalf("expected at least 3 timer calls, got %v", gotDelays)
	}
	if gotDelays[0] != DefaultInitialDelay {
		t.Fatalf("first delay = %v, want %v", gotDelays[0], DefaultInitialDelay)
	}
	if gotDelays[1] != DefaultCycleInterval {
		t.Fatalf("second delay = %v, want %v", gotDelays[1], DefaultCycleInterval)
	}
}

func TestStdoutCountedAndStderrCappedAndErrorTrimmed(t *testing.T) {
	t.Parallel()
	storePath := openTestStore(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "tillr-drain")
	// Write 10000 bytes to stdout, 6000 bytes to stderr, exit 2.
	script := `#!/bin/sh
python3 -c 'import sys; sys.stdout.write("a"*10000); sys.stderr.write("  " + "e"*6000 + "  ")'
exit 2
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sampled := make(chan struct{}, 1)

	go Run(ctx, Config{
		StorePath:  storePath,
		Root:       dir,
		Executable: func() (string, error) { return bin, nil },
		Timer: func(d time.Duration) (<-chan time.Time, func()) {
			ch := make(chan time.Time, 1)
			ch <- time.Now()
			return ch, func() {}
		},
		OnSample: func(string) {
			select {
			case sampled <- struct{}{}:
			default:
			}
			cancel()
		},
	})

	select {
	case <-sampled:
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for sample")
	}

	evs := readTimingEvents(t, storePath)
	if len(evs) != 1 {
		t.Fatalf("got %d events, want 1", len(evs))
	}
	ev := evs[0]
	if ev.ObjectType != ObjectType || ev.ObjectID != "drain.why" {
		t.Fatalf("object = %s/%s, want read_face/drain.why", ev.ObjectType, ev.ObjectID)
	}
	if ev.Payload.OutputBytes != 10000 {
		t.Fatalf("output_bytes = %d, want 10000", ev.Payload.OutputBytes)
	}
	if ev.Payload.ExitCode != 2 {
		t.Fatalf("exit_code = %d, want 2", ev.Payload.ExitCode)
	}
	if ev.Payload.TimedOut {
		t.Fatal("timed_out = true, want false")
	}
	if len(ev.Payload.Error) != MaxErrorBytes {
		t.Fatalf("len(error) = %d, want %d", len(ev.Payload.Error), MaxErrorBytes)
	}
	if strings.Contains(ev.Payload.Error, " ") {
		t.Fatal("error was not trimmed")
	}
}

func TestTimeoutCeilingKillsProcessGroupAndSets124(t *testing.T) {
	t.Parallel()
	storePath := openTestStore(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "tillr-drain")
	pidFile := filepath.Join(dir, "grandchild.pid")
	script := fmt.Sprintf(`#!/bin/sh
sh -c 'echo $$ > "$1"; exec sleep 600' sh %q &
wait
`, pidFile)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sampled := make(chan struct{}, 1)

	go Run(ctx, Config{
		StorePath:  storePath,
		Root:       dir,
		Ceiling:    3 * time.Second,
		Executable: func() (string, error) { return bin, nil },
		Timer: func(d time.Duration) (<-chan time.Time, func()) {
			ch := make(chan time.Time, 1)
			ch <- time.Now()
			return ch, func() {}
		},
		OnSample: func(string) {
			select {
			case sampled <- struct{}{}:
			default:
			}
			cancel()
		},
	})

	// The real ceiling includes process startup. Require the grandchild itself
	// to report its PID while alive, before accepting the timeout event.
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	startup := time.After(hangGuard)
	var pid int
	for pid == 0 {
		select {
		case <-poll.C:
			raw, err := os.ReadFile(pidFile)
			if os.IsNotExist(err) || (err == nil && len(raw) == 0) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil || !processAlive(pid) {
				t.Fatalf("expected a live grandchild, got PID file %q", raw)
			}
		case <-sampled:
			t.Fatal("sample ended before the grandchild reported readiness")
		case <-startup:
			t.Fatal("timed out waiting for grandchild startup")
		}
	}

	select {
	case <-sampled:
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for ceiling sample")
	}

	evs := readTimingEvents(t, storePath)
	if len(evs) != 1 {
		t.Fatalf("got %d events, want 1", len(evs))
	}
	p := evs[0].Payload
	if p.ExitCode != TimeoutExitCode || !p.TimedOut {
		t.Fatalf("got exit_code=%d timed_out=%v, want 124 / true", p.ExitCode, p.TimedOut)
	}
	if p.Error == "" {
		t.Fatal("expected non-empty error on timeout")
	}

	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		<-poll.C
	}
	t.Fatalf("grandchild pid %d still alive after timeout ceiling", pid)
}

func TestShutdownDuringSampleKillsProcessGroupAndWritesNoEvent(t *testing.T) {
	t.Parallel()
	storePath := openTestStore(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "tillr-drain")
	pidFile := filepath.Join(dir, "grandchild.pid")
	script := fmt.Sprintf(`#!/bin/sh
sleep 30 &
echo $! > %q
wait
`, pidFile)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, Config{
			StorePath:  storePath,
			Root:       dir,
			Ceiling:    10 * time.Second,
			Executable: func() (string, error) { return bin, nil },
			Timer: func(d time.Duration) (<-chan time.Time, func()) {
				ch := make(chan time.Time, 1)
				ch <- time.Now()
				return ch, func() {}
			},
		})
	}()

	// Wait for grandchild to be spawned.
	deadline := time.Now().Add(hangGuard)
	var pid int
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if p, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && p > 0 {
				pid = p
				break
			}
		}
		runtime.Gosched()
	}
	if pid == 0 {
		cancel()
		t.Fatal("grandchild was never spawned")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("Run did not exit after cancel")
	}

	evs := readTimingEvents(t, storePath)
	if len(evs) != 0 {
		t.Fatalf("got %d events on shutdown, want 0", len(evs))
	}

	killDeadline := time.Now().Add(hangGuard)
	for time.Now().Before(killDeadline) {
		if !processAlive(pid) {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("grandchild pid %d still alive after shutdown", pid)
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		if rparen := strings.LastIndex(string(stat), ")"); rparen >= 0 && rparen+2 < len(stat) {
			state := stat[rparen+2]
			return state != 'Z' && state != 'X'
		}
	}
	return syscall.Kill(pid, 0) == nil
}

func TestMedian12AppearsOn12thSuccessAndIgnoresFailures(t *testing.T) {
	t.Parallel()
	storePath := openTestStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

	// 11 successful samples with wall_ms: 10, 20, ..., 110.
	for i := 1; i <= 11; i++ {
		err := AppendTiming(ctx, storePath, Payload{
			Face:     "drain.why",
			WallMS:   int64(i * 10),
			ExitCode: 0,
		}, base.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}

	// Interleave failed and timed-out samples; they must be ignored by the median.
	for i, fail := range []Payload{
		{Face: "drain.why", WallMS: 1, ExitCode: 1, Error: "boom"},
		{Face: "drain.why", WallMS: 600000, ExitCode: 124, TimedOut: true, Error: "timeout"},
		// Another face must not affect drain.why.
		{Face: "view.waiting", WallMS: 999, ExitCode: 0},
	} {
		if err := AppendTiming(ctx, storePath, fail, base.Add(time.Duration(20+i)*time.Minute)); err != nil {
			t.Fatalf("append fail %d: %v", i, err)
		}
	}

	// 12th successful sample for drain.why: wall_ms = 120.
	// Sorted 12 values: 10,20,30,40,50,60,70,80,90,100,110,120 -> floor((60+70)/2) = 65.
	if err := AppendTiming(ctx, storePath, Payload{
		Face:     "drain.why",
		WallMS:   120,
		ExitCode: 0,
	}, base.Add(30*time.Minute)); err != nil {
		t.Fatalf("append 12th: %v", err)
	}

	evs := readTimingEvents(t, storePath)
	var whyEvs []readTimingEvent
	for _, ev := range evs {
		if ev.ObjectID == "drain.why" {
			whyEvs = append(whyEvs, ev)
		}
	}
	if len(whyEvs) != 14 {
		t.Fatalf("got %d drain.why events, want 14", len(whyEvs))
	}
	for i := 0; i < 13; i++ {
		if whyEvs[i].Payload.Median12WallMS != nil {
			t.Fatalf("event %d unexpectedly has median12_wall_ms=%d", i, *whyEvs[i].Payload.Median12WallMS)
		}
	}
	got12 := whyEvs[13].Payload.Median12WallMS
	if got12 == nil || *got12 != 65 {
		t.Fatalf("12th successful sample median12_wall_ms = %v, want 65", got12)
	}
}

func TestMedianQueryPlanSeeksObjectAndKind(t *testing.T) {
	t.Parallel()
	storePath := openTestStore(t)
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer s.Close()

	var plan string
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query("EXPLAIN QUERY PLAN "+MedianQuery, "drain.why", storelog.ReadFaceTimingKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				return err
			}
			details = append(details, detail)
		}
		plan = strings.Join(details, " | ")
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("explain query plan: %v", err)
	}
	if !strings.Contains(plan, "SEARCH events USING INDEX idx_events_object_kind_seq (object_id=? AND kind=?)") ||
		strings.Contains(plan, "USE TEMP B-TREE") {
		t.Fatalf("median query should seek by object and kind without sorting: %s", plan)
	}
}

func TestAppendFailurePrintsStderrMessage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "tillr-drain")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '{}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Non-existent parent directory so store.Open fails.
	badStore := filepath.Join(dir, "missing-dir", "state.db")
	var stderrBuf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sampled := make(chan struct{}, 1)

	go Run(ctx, Config{
		StorePath:  badStore,
		Root:       dir,
		Executable: func() (string, error) { return bin, nil },
		Stderr:     &stderrBuf,
		Timer: func(d time.Duration) (<-chan time.Time, func()) {
			ch := make(chan time.Time, 1)
			ch <- time.Now()
			return ch, func() {}
		},
		OnSample: func(string) {
			select {
			case sampled <- struct{}{}:
			default:
			}
			cancel()
		},
	})

	select {
	case <-sampled:
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for sample")
	}

	got := stderrBuf.String()
	if !strings.Contains(got, "drain: could not publish read-face timing for drain.why:") {
		t.Fatalf("stderr = %q, want prefix 'drain: could not publish read-face timing for drain.why:'", got)
	}
}
