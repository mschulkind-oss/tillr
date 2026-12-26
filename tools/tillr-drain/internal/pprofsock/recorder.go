package pprofsock

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// stagingPrefix marks a capture directory that is still being written. Staging
// directories are never counted as retained captures.
const stagingPrefix = ".staging-"

type Sample struct {
	CPU        time.Duration
	Goroutines int
	HeapBytes  uint64
}
type Sampler func() (Sample, error)
type CaptureFunc func(context.Context, string, *http.Client, string, float64, Sample, func() time.Time) error
type RecorderConfig struct {
	Interval       time.Duration
	Cooldown       time.Duration
	Retain         int
	CPUPercent     float64
	GoroutineLimit int
	Sampler        Sampler
	Now            func() time.Time
	Capture        CaptureFunc
}
type CaptureMeta struct {
	Trigger    string  `json:"trigger"`
	CPUPercent float64 `json:"cpu_pct"`
	Goroutines int     `json:"goroutines"`
	HeapBytes  uint64  `json:"heap_bytes"`
	Timestamp  string  `json:"timestamp"`
}

func defaultSampler() (Sample, error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return Sample{}, err
	}
	cpu := time.Duration(usage.Utime.Sec+usage.Stime.Sec)*time.Second + time.Duration(usage.Utime.Usec+usage.Stime.Usec)*time.Microsecond
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	return Sample{CPU: cpu, Goroutines: runtime.NumGoroutine(), HeapBytes: memory.HeapAlloc}, nil
}

// Recorder is a running flight recorder. Close cancels it and waits for the sampling
// loop and any in-flight capture to exit.
type Recorder struct {
	cancel  context.CancelFunc
	workers sync.WaitGroup
}

// StartRecorder watches process load and writes bounded pprof flight captures without
// propagating sampling or capture failures into the loop.
func StartRecorder(parent context.Context, root string, client *http.Client, cfg RecorderConfig, logf func(string, ...any)) *Recorder {
	if cfg.Interval <= 0 {
		cfg.Interval = 5 * time.Second
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = 5 * time.Minute
	}
	if cfg.Retain <= 0 {
		cfg.Retain = 10
	}
	if cfg.CPUPercent <= 0 {
		cfg.CPUPercent = 80
	}
	if cfg.GoroutineLimit <= 0 {
		cfg.GoroutineLimit = 500
	}
	if cfg.Sampler == nil {
		cfg.Sampler = defaultSampler
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Capture == nil {
		cfg.Capture = capture
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ctx, cancel := context.WithCancel(parent)
	r := &Recorder{cancel: cancel}
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		ticker := time.NewTicker(cfg.Interval)
		defer ticker.Stop()
		prior, havePrior := Sample{}, false
		cpuWindows := 0
		lastCapture := time.Time{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				next, e := cfg.Sampler()
				if e != nil {
					havePrior = false
					cpuWindows = 0
					continue
				}
				if !havePrior {
					prior, havePrior = next, true
					continue
				}
				pct := SamplePercent(prior, next, cfg.Interval)
				prior = next
				if pct >= cfg.CPUPercent {
					cpuWindows++
				} else {
					cpuWindows = 0
				}
				reason := ""
				if cpuWindows >= 2 {
					reason = "cpu"
				} else if next.Goroutines >= cfg.GoroutineLimit {
					reason = "goroutine"
				}
				if reason == "" || (!lastCapture.IsZero() && cfg.Now().Sub(lastCapture) < cfg.Cooldown) {
					continue
				}
				lastCapture = cfg.Now()
				cpuWindows = 0
				r.workers.Add(1)
				go func(trigger string, p float64, s Sample) {
					defer r.workers.Done()
					if err := cfg.Capture(ctx, root, client, trigger, p, s, cfg.Now); err != nil {
						logf("warning: automatic pprof capture failed: %v", err)
						return
					}
					logf("automatic pprof capture saved (%s, cpu %.0f%%, goroutines %d)", trigger, p, s.Goroutines)
					prune(filepath.Join(root, ".tillr", "loop", "profiles"), cfg.Retain)
				}(reason, pct, next)
			}
		}
	}()
	return r
}

// Close stops the recorder, cancels any in-flight capture request, and returns only
// after every recorder goroutine has exited.
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	r.cancel()
	r.workers.Wait()
}

// SamplePercent reports process CPU use relative to wall time, where one fully busy core is 100%.
func SamplePercent(before, after Sample, elapsed time.Duration) float64 {
	if elapsed <= 0 {
		return 0
	}
	return float64(after.CPU-before.CPU) / float64(elapsed) * 100
}

// capture writes one profile set into a staging directory and renames it to its final
// name only after meta.json is written. Any failure or cancellation removes the staging
// directory, so a retained capture is always complete.
func capture(ctx context.Context, root string, client *http.Client, trigger string, pct float64, s Sample, now func() time.Time) error {
	profiles := filepath.Join(root, ".tillr", "loop", "profiles")
	if err := os.MkdirAll(profiles, 0o700); err != nil {
		return err
	}
	stamp := now().UTC().Format("20060102T150405Z") + "-" + trigger
	staging, err := os.MkdirTemp(profiles, stagingPrefix+stamp+"-")
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(staging)
		}
	}()
	fetch := func(name, path, query string) error {
		req, err := http.NewRequestWithContext(ctx, "GET", "http://localhost/debug/pprof/"+path+query, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: %s", path, resp.Status)
		}
		f, err := os.OpenFile(filepath.Join(staging, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(f, resp.Body)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	}
	if err := fetch("cpu.pprof", "profile", "?seconds=10"); err != nil {
		return err
	}
	if err := fetch("goroutine.txt", "goroutine", "?debug=2"); err != nil {
		return err
	}
	if err := fetch("heap.pprof", "heap", ""); err != nil {
		return err
	}
	meta := CaptureMeta{Trigger: trigger, CPUPercent: pct, Goroutines: s.Goroutines, HeapBytes: s.HeapBytes, Timestamp: now().UTC().Format(time.RFC3339)}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, "meta.json"), append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(staging, filepath.Join(profiles, stamp)); err != nil {
		return err
	}
	committed = true
	return nil
}

func prune(root string, retain int) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	var dirs []os.DirEntry
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), stagingPrefix) {
			dirs = append(dirs, e)
		}
	}
	for len(dirs) > retain {
		_ = os.RemoveAll(filepath.Join(root, dirs[0].Name()))
		dirs = dirs[1:]
	}
}
