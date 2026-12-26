package pprofsock

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestRecorderTriggerCooldownArtifactsAndRetention(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var samples atomic.Int64
	var captures atomic.Int64

	cfg := RecorderConfig{Interval: 5 * time.Millisecond, Cooldown: 35 * time.Millisecond, Retain: 2, CPUPercent: 80, GoroutineLimit: 500, Now: time.Now, Sampler: func() (Sample, error) {
		n := samples.Add(1)
		return Sample{CPU: time.Duration(n) * 10 * time.Millisecond, Goroutines: 1, HeapBytes: 42}, nil
	}, Capture: func(root string, _ *http.Client, reason string, pct float64, s Sample, now func() time.Time) error {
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
