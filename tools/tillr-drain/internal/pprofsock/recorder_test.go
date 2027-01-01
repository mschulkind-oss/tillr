package pprofsock

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestParseProcIO(t *testing.T) {
	var sample Sample
	input := "rchar: 101\nwchar: 202\nsyscr: 3\nsyscw: 4\nread_bytes: 505\nwrite_bytes: 606\ncancelled_write_bytes: 7\n"
	if err := parseProcIO(strings.NewReader(input), &sample); err != nil {
		t.Fatal(err)
	}
	if sample.IORCharBytes != 101 || sample.IOWCharBytes != 202 || sample.IOReadBytes != 505 || sample.IOWriteBytes != 606 {
		t.Fatalf("parsed counters = %+v", sample)
	}
	if sample.IOSyscallsRead != 3 || sample.IOSyscallsWrite != 4 || sample.IOSyscalls != 7 {
		t.Fatalf("parsed syscall counters = %+v", sample)
	}
}

func TestParseProcStatusVmRSS(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		want        uint64
	}{
		{"rss", "Name:\ttillr-drain\nVmRSS:\t12345 kB\nVmSize: 1 kB\n", 12345 * 1024},
		{"missing", "Name:\ttillr-drain\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sample Sample
			if err := parseProcStatus(strings.NewReader(tc.input), &sample); err != nil {
				t.Fatal(err)
			}
			if sample.RSSBytes != tc.want {
				t.Fatalf("RSS=%d, want %d", sample.RSSBytes, tc.want)
			}
		})
	}
}

func TestParseProcNetDev(t *testing.T) {
	input := "Inter-| Receive                                                | Transmit\n" +
		" face |bytes packets errs drop fifo frame compressed multicast|bytes packets errs drop fifo colls carrier compressed\n" +
		"    lo: 100 2 0 0 0 0 0 0 200 3 0 0 0 0 0 0\n" +
		"  eth0: 300 4 0 0 0 0 0 0 400 5 0 0 0 0 0 0\n"
	var sample Sample
	if err := parseProcNetDev(strings.NewReader(input), &sample); err != nil {
		t.Fatal(err)
	}
	if sample.NetRxBytes != 400 || sample.NetTxBytes != 600 {
		t.Fatalf("network counters = rx %d tx %d, want 400/600", sample.NetRxBytes, sample.NetTxBytes)
	}
}

func TestSampleDeltaRatesAndResets(t *testing.T) {
	before := Sample{CPU: time.Second, TotalAllocBytes: 1 << 20, IOReadBytes: 2 << 20, IOWriteBytes: 3 << 20, IORCharBytes: 4 << 20, IOWCharBytes: 5 << 20, IOSyscalls: 7, NetRxBytes: 8 << 20, NetTxBytes: 9 << 20}
	after := Sample{CPU: 2 * time.Second, TotalAllocBytes: 11 << 20, IOReadBytes: 14 << 20, IOWriteBytes: 19 << 20, IORCharBytes: 24 << 20, IOWCharBytes: 29 << 20, IOSyscalls: 17, NetRxBytes: 38 << 20, NetTxBytes: 49 << 20}
	got := SampleDelta(before, after, 2*time.Second)
	if got.CPUPercent != 50 || got.AllocMBPerSec != 5 || got.IOReadMBPerSec != 6 || got.IOWriteMBPerSec != 8 || got.IORCharMBPerSec != 10 || got.IOWCharMBPerSec != 12 || got.IOSyscallsPerSec != 5 || got.NetRxMBPerSec != 15 || got.NetTxMBPerSec != 20 {
		t.Fatalf("derived rates = %+v", got)
	}
	reset := SampleDelta(after, Sample{CPU: after.CPU - time.Second}, time.Second)
	if reset.CPUPercent != 0 || reset.AllocMBPerSec != 0 || reset.NetRxMBPerSec != 0 {
		t.Fatalf("counter reset rates = %+v", reset)
	}
}

func TestSamplerWithWALReportsConfiguredSize(t *testing.T) {
	wal := filepath.Join(t.TempDir(), "state.db-wal")
	if err := os.WriteFile(wal, []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	sample, err := samplerWithWAL(wal, func() (Sample, error) { return Sample{}, nil })()
	if err != nil {
		t.Fatal(err)
	}
	if sample.WALBytes != 3 {
		t.Fatalf("WALBytes=%d, want 3", sample.WALBytes)
	}
}

func TestAnomalyTriggersForOutwardSignals(t *testing.T) {
	cfg := RecorderConfig{GoroutineLimit: 500, AllocRateMBPerSec: 150, RSSBytes: 1 << 30, IORateMBPerSec: 100, IOSyscallsPerSec: 50_000, NetRateMBPerSec: 50, OpenFDs: 512, WALBytes: 128 << 20}
	for _, tc := range []struct {
		name         string
		sample       Sample
		allocWindows int
		want         string
	}{
		{"allocation first window", Sample{AllocMBPerSec: 151}, 1, ""},
		{"allocation sustained", Sample{AllocMBPerSec: 151}, 2, "alloc-rate"},
		{"rss", Sample{RSSBytes: cfg.RSSBytes}, 0, "rss"},
		{"character io", Sample{IORCharMBPerSec: 60, IOWCharMBPerSec: 40}, 0, "io-rate"},
		{"physical io", Sample{IOReadMBPerSec: 25, IOWriteMBPerSec: 25}, 0, "io-rate"},
		{"io syscalls", Sample{IOSyscallsPerSec: 50_000}, 0, "io-syscalls"},
		{"network", Sample{NetRxMBPerSec: 30, NetTxMBPerSec: 20}, 0, "net-rate"},
		{"fds", Sample{OpenFDs: cfg.OpenFDs}, 0, "open-fds"},
		{"wal", Sample{WALBytes: int64(cfg.WALBytes)}, 0, "wal-size"},
		{"below thresholds", Sample{AllocMBPerSec: 149, RSSBytes: cfg.RSSBytes - 1, IORCharMBPerSec: 99, NetRxMBPerSec: 49, OpenFDs: cfg.OpenFDs - 1, WALBytes: int64(cfg.WALBytes) - 1}, 3, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := anomalyTrigger(cfg, tc.sample, 0, tc.allocWindows); got != tc.want {
				t.Fatalf("trigger=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestRecorderTriggerCooldownArtifactsAndRetention(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var samples atomic.Int64
	var captures atomic.Int64
	cfg := RecorderConfig{Interval: 5 * time.Millisecond, Cooldown: 35 * time.Millisecond, Retain: 2, CPUPercent: 80, GoroutineLimit: 500, Now: time.Now, Sampler: func() (Sample, error) {
		n := samples.Add(1)
		return Sample{CPU: time.Duration(n) * 10 * time.Millisecond, Goroutines: 1}, nil
	}, Capture: func(_ context.Context, root string, _ *http.Client, reason string, s Sample, now func() time.Time) (CaptureResult, error) {
		n := captures.Add(1)
		dir := filepath.Join(root, ".tillr", "loop", "profiles", now().Format("20060102T150405Z")+"-"+reason+"-"+fmt.Sprint(n))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return CaptureResult{}, err
		}
		for _, name := range captureArtifacts() {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("sample"), 0o600); err != nil {
				return CaptureResult{}, err
			}
		}
		return CaptureResult{}, nil
	}}
	StartRecorder(ctx, root, nil, cfg, nil)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && captures.Load() < 3 {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if captures.Load() < 2 {
		t.Fatalf("captures=%d; CPU trigger/cooldown did not recur", captures.Load())
	}
	base := filepath.Join(root, ".tillr", "loop", "profiles")
	prune(base, 2)
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	dirs := 0
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), stagingPrefix) {
			continue
		}
		dirs++
		for _, name := range captureArtifacts() {
			if _, err := os.Stat(filepath.Join(base, entry.Name(), name)); err != nil {
				t.Fatalf("capture artifact %s/%s: %v", entry.Name(), name, err)
			}
		}
	}
	if dirs != 2 {
		t.Fatalf("retained %d captures, want 2", dirs)
	}
}

func TestRecorderWritesSustainedPressureBreachSummary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sample func(int64) Sample
		want   func(PressureBreach) bool
	}{
		{"cpu", func(n int64) Sample { return Sample{CPU: time.Duration(n) * 20 * time.Millisecond} }, func(b PressureBreach) bool { return b.CPUPct >= 300 }},
		{"allocation", func(n int64) Sample { return Sample{TotalAllocBytes: uint64(n) << 29} }, func(b PressureBreach) bool { return b.AllocMBPerSec >= 200 }},
		{"character-io", func(n int64) Sample { return Sample{IORCharBytes: uint64(n) << 29} }, func(b PressureBreach) bool { return b.IORCharMBPerSec >= 300 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			logs := make(chan string, 8)
			var calls atomic.Int64
			cfg := RecorderConfig{
				Interval: 5 * time.Millisecond, Cooldown: time.Hour, CPUPercent: 100_000,
				GoroutineLimit: 10_000, AllocRateMBPerSec: 1_000_000, RSSBytes: 1 << 60,
				IORateMBPerSec: 1_000_000, IOSyscallsPerSec: 1_000_000, NetRateMBPerSec: 1_000_000,
				OpenFDs: 10_000, WALBytes: 1 << 60, PressureCPU: 300, PressureAllocMB: 200, PressureIOMB: 300,
				Sampler: func() (Sample, error) { return tc.sample(calls.Add(1)), nil },
				Capture: func(context.Context, string, *http.Client, string, Sample, func() time.Time) (CaptureResult, error) {
					return CaptureResult{}, nil
				},
			}
			recorder := StartRecorder(context.Background(), root, nil, cfg, func(format string, args ...any) {
				logs <- fmt.Sprintf(format, args...)
			})
			defer recorder.Close()
			deadline := time.After(2 * time.Second)
			for {
				path := filepath.Join(root, ".tillr", "loop", "profiles", activePressureFile)
				if raw, err := os.ReadFile(path); err == nil {
					var breach PressureBreach
					if err := json.Unmarshal(raw, &breach); err != nil {
						t.Fatal(err)
					}
					if breach.Level != "warn" || breach.Event != "perf.pressure.breach" || breach.ConsecutiveCaptures != 3 || breach.ProfileDirectory != filepath.Dir(path) || !tc.want(breach) {
						t.Fatalf("breach summary = %+v", breach)
					}
					select {
					case line := <-logs:
						var logged PressureBreach
						if err := json.Unmarshal([]byte(line), &logged); err != nil || logged.Event != "perf.pressure.breach" {
							t.Fatalf("structured log = %q, err=%v", line, err)
						}
					case <-time.After(time.Second):
						t.Fatal("pressure breach was not logged")
					}
					return
				}
				select {
				case <-deadline:
					t.Fatal("sustained pressure summary was not written")
				case <-time.After(5 * time.Millisecond):
				}
			}
		})
	}
}

func TestRecorderClearsPressureMarkerWhenQuietAndRewritesAfterRebreach(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, ".tillr", "loop", "profiles", activePressureFile)
	cpu := []time.Duration{0, 40 * time.Millisecond, 80 * time.Millisecond, 80 * time.Millisecond, 80 * time.Millisecond, 120 * time.Millisecond, 160 * time.Millisecond}
	var samples atomic.Int64
	cfg := RecorderConfig{
		Interval: 10 * time.Millisecond, CPUPercent: 1_000_000,
		GoroutineLimit: 1_000_000, AllocRateMBPerSec: 1_000_000, RSSBytes: 1 << 60,
		IORateMBPerSec: 1_000_000, IOSyscallsPerSec: 1_000_000, NetRateMBPerSec: 1_000_000,
		OpenFDs: 1_000_000, WALBytes: 1 << 60,
		PressureCPU: 300, PressureAllocMB: 1_000_000, PressureIOMB: 1_000_000, PressureCaptures: 2,
		Sampler: func() (Sample, error) {
			i := samples.Add(1) - 1
			if i >= int64(len(cpu)) {
				i = int64(len(cpu) - 1)
			}
			return Sample{CPU: cpu[i]}, nil
		},
		Capture: func(context.Context, string, *http.Client, string, Sample, func() time.Time) (CaptureResult, error) {
			return CaptureResult{}, nil
		},
	}
	recorder := StartRecorder(context.Background(), root, nil, cfg, nil)
	defer recorder.Close()

	waitActivePressure(t, marker, true)
	waitActivePressure(t, marker, false)
	waitActivePressure(t, marker, true)
}

func TestRecorderClearsInheritedPressureMarkerOnStartup(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, ".tillr", "loop", "profiles", activePressureFile)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(`{"event":"perf.pressure.breach"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	recorder := StartRecorder(context.Background(), root, nil, RecorderConfig{Interval: time.Hour}, nil)
	defer recorder.Close()
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("inherited pressure marker still exists: err=%v", err)
	}
}

func waitActivePressure(t *testing.T, path string, wantExists bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, err := os.Stat(path)
		exists := err == nil
		if exists == wantExists {
			return
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("stat pressure marker: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("pressure marker existence=%t, want %t", fileExists(path), wantExists)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestCaptureWritesCompleteArtifactSetAndMetrics(t *testing.T) {
	root := t.TempDir()
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(req.URL.Path)), Header: make(http.Header), Request: req}, nil
	})}
	now := func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	sample := Sample{CPUPercent: 91, Goroutines: 7, HeapBytes: 42, TotalAllocBytes: 99, GCCPUFraction: .125, RSSBytes: 123, AllocMBPerSec: 180, IORCharMBPerSec: 60, IOWCharMBPerSec: 50, NetRxMBPerSec: 30, NetTxMBPerSec: 25, OpenFDs: 600, WALBytes: 1 << 27}
	captured, err := capture(context.Background(), root, client, "net-rate", sample, now)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".tillr", "loop", "profiles", "20260102T030405Z-net-rate")
	for _, name := range captureArtifacts() {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "metrics.json"))
	if err != nil {
		t.Fatal(err)
	}
	var metrics CaptureMeta
	if err := json.Unmarshal(raw, &metrics); err != nil {
		t.Fatal(err)
	}
	if captured.Path != dir || captured.CapturedAt != metrics.Timestamp {
		t.Fatalf("capture result %+v does not match %s at %s", captured, dir, metrics.Timestamp)
	}
	if metrics.Trigger != "net-rate" || metrics.CPUPercent != 91 || metrics.AllocMBPerSec != 180 || metrics.OpenFDs != 600 || metrics.WALBytes != 1<<27 {
		t.Fatalf("metrics=%+v", metrics)
	}
}

func TestCaptureFailuresStageAndRemoveWithoutDisturbingRetainedCaptures(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, ".tillr", "loop", "profiles")
	const retain = 2
	for _, name := range []string{"20260101T000000Z-cpu", "20260101T000100Z-cpu"} {
		seedCapture(t, filepath.Join(base, name))
	}
	busy := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusInternalServerError, Status: "500 Internal Server Error", Body: io.NopCloser(strings.NewReader("Could not enable CPU profiling: cpu profiling already in use\n")), Header: make(http.Header), Request: req}, nil
	})}
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for attempt := range retain + 1 {
		now := func() time.Time { return start.Add(time.Duration(attempt) * time.Second) }
		if _, err := capture(context.Background(), root, busy, "cpu", Sample{Goroutines: 7}, now); err == nil {
			t.Fatalf("attempt %d: capture succeeded against busy CPU profiler", attempt)
		}
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if want := []string{"20260101T000000Z-cpu", "20260101T000100Z-cpu"}; strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("entries %v; want only retained captures %v", names, want)
	}
}

func TestRecorderCloseCancelsAndJoinsInFlightCapture(t *testing.T) {
	root := t.TempDir()
	entered := make(chan struct{})
	var enteredOnce atomic.Bool
	var handlerExited atomic.Bool
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer handlerExited.Store(true)
		if enteredOnce.CompareAndSwap(false, true) {
			close(entered)
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	cfg := RecorderConfig{Interval: 5 * time.Millisecond, GoroutineLimit: 1, Sampler: func() (Sample, error) { return Sample{Goroutines: 2}, nil }}
	recorder := StartRecorder(context.Background(), root, client, cfg, nil)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("automatic capture never reached the profile request")
	}
	recorder.Close()
	if !handlerExited.Load() {
		t.Fatal("Close returned while the profile request was still in flight")
	}
	entries, err := os.ReadDir(filepath.Join(root, ".tillr", "loop", "profiles"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		t.Fatalf("cancelled capture left %s behind", entry.Name())
	}
}

func TestRecorderPublishesConfirmedIdleBreachOnShutdownDuringCapture(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	capturing := make(chan string, 1)
	release := make(chan struct{})
	published := make(chan PressureBreach, 1)
	var sample Sample
	cfg := RecorderConfig{
		Interval: time.Millisecond, CPUPercent: 1_000_000,
		Sampler: func() (Sample, error) {
			sample.CPU += 1210 * time.Microsecond
			return sample, nil
		},
		ActivitySnapshot: func() ActivitySnapshot { return ActivitySnapshot{OK: true} },
		Capture: func(ctx context.Context, _ string, _ *http.Client, trigger string, _ Sample, _ func() time.Time) (CaptureResult, error) {
			capturing <- trigger
			<-release
			return CaptureResult{}, ctx.Err()
		},
		OnPressure: func(b *PressureBreach) {
			if b != nil && b.BugSignal == idleDrainPressure {
				published <- *b
			}
		},
	}
	r := StartRecorder(ctx, root, nil, cfg, nil)
	defer func() {
		close(release)
		r.Close()
	}()
	select {
	case trigger := <-capturing:
		if trigger != idleDrainPressure {
			t.Fatalf("unexpected capture trigger %q", trigger)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("idle breach capture did not start")
	}
	cancel()
	var breach PressureBreach
	select {
	case breach = <-published:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not publish the breach while capture remained blocked")
	}
	if breach.BugSignal != idleDrainPressure || breach.ConsecutiveCaptures != idlePressureWindows || breach.ProfilePath != "" || breach.ProfileCapturedAt != "" {
		t.Fatalf("unexpected shutdown breach: %+v", breach)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".tillr", "loop", "profiles", activePressureFile))
	if err != nil {
		t.Fatal(err)
	}
	var marker PressureBreach
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatal(err)
	}
	if marker.BugSignal != breach.BugSignal || marker.Timestamp != breach.Timestamp || marker.ProfilePath != "" || marker.ProfileCapturedAt != "" {
		t.Fatalf("unexpected shutdown marker: %+v", marker)
	}
}

func captureArtifacts() []string {
	return []string{"cpu.pprof", "goroutine.txt", "heap.pprof", "allocs.pprof", "block.pprof", "mutex.pprof", "meta.json", "metrics.json"}
}

func seedCapture(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range captureArtifacts() {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("sample"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecorderIdleDrainPressure(t *testing.T) {
	const interval = time.Millisecond
	idle := ActivitySnapshot{OK: true}
	cpu := Sample{CPU: 1210 * time.Microsecond}
	alloc := Sample{TotalAllocBytes: 427 * (1 << 20) / 1000}
	read := Sample{IORCharBytes: 60 * (1 << 20) / 1000}
	busyCPU := Sample{CPU: 2 * time.Millisecond}
	for _, tc := range []struct {
		name      string
		delta     Sample
		activity  func(int) ActivitySnapshot
		want      []string
		interrupt int
	}{
		{name: "121-percent CPU", delta: cpu, want: []string{"idle_drain_pressure"}},
		{name: "427 MB/s allocations", delta: alloc, want: []string{"", "idle_drain_pressure"}},
		{name: "read characters", delta: read, want: []string{"idle_drain_pressure"}},
		{name: "brief spike", delta: cpu, interrupt: 2},
		{name: "missing sample", delta: cpu, interrupt: -3},
		{name: "busy workers", delta: cpu, activity: func(int) ActivitySnapshot { return ActivitySnapshot{Workers: 1, OK: true} }},
		{name: "busy gates", delta: cpu, activity: func(int) ActivitySnapshot { return ActivitySnapshot{Gates: 1, OK: true} }},
		{name: "activity between samples", delta: cpu, activity: func(n int) ActivitySnapshot { return ActivitySnapshot{Generation: uint64(n), OK: true} }},
		{name: "unknown activity", delta: cpu, activity: func(int) ActivitySnapshot { return ActivitySnapshot{} }},
		{name: "busy to idle and back under generic latch", delta: busyCPU, activity: func(n int) ActivitySnapshot {
			if n <= 3 || n == 16 {
				return ActivitySnapshot{Workers: 1, OK: true}
			}
			return idle
		}, want: []string{"", "idle_drain_pressure", "cleared", "idle_drain_pressure"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sample Sample
			var n int // only accessed by the sampling goroutine
			done := make(chan struct{})
			var events []PressureBreach
			cfg := RecorderConfig{
				Interval: interval, CPUPercent: 1_000_000, AllocRateMBPerSec: 1_000_000,
				Sampler: func() (Sample, error) {
					n++
					if n == 40 {
						close(done)
					}
					if n == -tc.interrupt {
						return Sample{}, fmt.Errorf("sample unavailable")
					}
					if (tc.interrupt == 0 || tc.interrupt > 0 && n <= tc.interrupt || tc.interrupt < 0 && n <= 6) && n <= 26 {
						sample.CPU += tc.delta.CPU
						sample.TotalAllocBytes += tc.delta.TotalAllocBytes
						sample.IORCharBytes += tc.delta.IORCharBytes
					}
					return sample, nil
				},
				ActivitySnapshot: func() ActivitySnapshot {
					if tc.activity != nil {
						return tc.activity(n)
					}
					return idle
				},
				OnPressure: func(b *PressureBreach) {
					if b == nil {
						events = append(events, PressureBreach{BugSignal: "cleared"})
					} else {
						events = append(events, *b)
					}
				},
			}
			root := t.TempDir()
			cfg.Capture = func(_ context.Context, _ string, _ *http.Client, trigger string, _ Sample, _ func() time.Time) (CaptureResult, error) {
				return CaptureResult{Path: filepath.Join(root, trigger), CapturedAt: "2027-01-01T00:00:00Z"}, nil
			}
			r := StartRecorder(t.Context(), root, nil, cfg, nil)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				r.Close()
				t.Fatal("recorder did not sample")
			}
			r.Close()
			var got []string
			for _, b := range events {
				got = append(got, b.BugSignal)
				if b.BugSignal == "idle_drain_pressure" && (b.ConsecutiveCaptures != 3 || b.ActiveWorkers == nil || *b.ActiveWorkers != 0 || b.ActiveGates == nil || *b.ActiveGates != 0 || b.ProfilePath != filepath.Join(root, "idle_drain_pressure") || b.ProfileCapturedAt != "2027-01-01T00:00:00Z") {
					t.Errorf("incomplete idle breach: %+v", b)
				}
			}
			// All sustained episodes also clear once sampling goes quiet.
			want := append([]string(nil), tc.want...)
			if len(want) > 0 {
				want = append(want, "cleared")
			}
			if !slices.Equal(got, want) {
				t.Fatalf("pressure events = %q, want %q", got, want)
			}
		})
	}
}
