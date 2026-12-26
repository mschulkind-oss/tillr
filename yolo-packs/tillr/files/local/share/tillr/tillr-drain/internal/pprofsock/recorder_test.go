package pprofsock

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRecorderTriggerCooldownArtifactsAndRetention(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var samples atomic.Int64
	var captures atomic.Int64

	cfg := RecorderConfig{Interval: 5 * time.Millisecond, Cooldown: 35 * time.Millisecond, Retain: 2, CPUPercent: 80, GoroutineLimit: 500, Now: time.Now, Sampler: func() (Sample, error) {
		n := samples.Add(1)
		return Sample{CPU: time.Duration(n) * 10 * time.Millisecond, Goroutines: 1, HeapBytes: 42}, nil
	}, Capture: func(_ context.Context, root string, _ *http.Client, reason string, pct float64, s Sample, now func() time.Time) error {
		n := captures.Add(1)
		dir := filepath.Join(root, ".tillr", "loop", "profiles", now().Format("20060102T150405Z")+"-"+reason+"-"+fmt.Sprint(n))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		for _, name := range []string{"cpu.pprof", "goroutine.txt", "heap.pprof", "meta.json"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("sample"), 0o600); err != nil {
				return err
			}
		}
		return nil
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
	if len(entries) != 2 {
		t.Fatalf("retained %d captures, want 2", len(entries))
	}
	for _, entry := range entries {
		for _, name := range []string{"cpu.pprof", "goroutine.txt", "heap.pprof", "meta.json"} {
			if _, err := os.Stat(filepath.Join(base, entry.Name(), name)); err != nil {
				t.Fatalf("capture artifact %s/%s: %v", entry.Name(), name, err)
			}
		}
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
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Status:     "500 Internal Server Error",
			Body:       io.NopCloser(strings.NewReader("Could not enable CPU profiling: cpu profiling already in use\n")),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})}
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for attempt := range retain + 1 {
		now := func() time.Time { return start.Add(time.Duration(attempt) * time.Second) }
		err := capture(context.Background(), root, busy, "cpu", 95, Sample{Goroutines: 7}, now)
		if err == nil {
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
		t.Fatalf("profile dir entries %v; want only retained captures %v", names, want)
	}
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(base, name, "meta.json")); err != nil {
			t.Fatalf("retained capture %s lost meta.json: %v", name, err)
		}
	}
}

func seedCapture(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cpu.pprof", "goroutine.txt", "heap.pprof", "meta.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("sample"), 0o600); err != nil {
			t.Fatal(err)
		}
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
	cfg := RecorderConfig{Interval: 5 * time.Millisecond, GoroutineLimit: 1, Sampler: func() (Sample, error) {
		return Sample{Goroutines: 2}, nil
	}}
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
