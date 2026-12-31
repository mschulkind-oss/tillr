package pprofsock

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// stagingPrefix marks a capture directory that is still being written. Staging
// directories are never counted as retained captures.
const stagingPrefix = ".staging-"

const (
	defaultAllocRateMBPerSec = 150
	defaultRSSBytes          = 1 << 30
	defaultIORateMBPerSec    = 100
	defaultIOSyscallsPerSec  = 50_000
	defaultNetRateMBPerSec   = 50
	defaultOpenFDs           = 512
	defaultWALBytes          = 128 << 20
)

// Sample contains cumulative process counters and rates derived from the previous tick.
type Sample struct {
	CPU             time.Duration `json:"-"`
	CPUPercent      float64       `json:"cpu_pct"`
	Goroutines      int           `json:"goroutines"`
	HeapBytes       uint64        `json:"heap_bytes"`
	TotalAllocBytes uint64        `json:"total_alloc_bytes"`
	GCCPUFraction   float64       `json:"gc_cpu_fraction"`
	RSSBytes        uint64        `json:"rss_bytes"`
	IOReadBytes     uint64        `json:"io_read_bytes"`
	IOWriteBytes    uint64        `json:"io_write_bytes"`
	IORCharBytes    uint64        `json:"io_rchar_bytes"`
	IOWCharBytes    uint64        `json:"io_wchar_bytes"`
	IOSyscalls      uint64        `json:"io_syscalls"`
	IOSyscallsRead  uint64        `json:"io_syscalls_read"`
	IOSyscallsWrite uint64        `json:"io_syscalls_write"`
	NetRxBytes      uint64        `json:"net_rx_bytes"`
	NetTxBytes      uint64        `json:"net_tx_bytes"`
	OpenFDs         int           `json:"open_fds"`
	WALBytes        int64         `json:"wal_bytes"`

	AllocMBPerSec    float64 `json:"alloc_mb_per_sec"`
	IOReadMBPerSec   float64 `json:"io_read_mb_per_sec"`
	IOWriteMBPerSec  float64 `json:"io_write_mb_per_sec"`
	IORCharMBPerSec  float64 `json:"io_rchar_mb_per_sec"`
	IOWCharMBPerSec  float64 `json:"io_wchar_mb_per_sec"`
	IOSyscallsPerSec float64 `json:"io_syscalls_per_sec"`
	NetRxMBPerSec    float64 `json:"net_rx_mb_per_sec"`
	NetTxMBPerSec    float64 `json:"net_tx_mb_per_sec"`
}

type Sampler func() (Sample, error)
type CaptureFunc func(context.Context, string, *http.Client, string, Sample, func() time.Time) error

type RecorderConfig struct {
	Interval          time.Duration
	Cooldown          time.Duration
	Retain            int
	CPUPercent        float64
	GoroutineLimit    int
	AllocRateMBPerSec float64
	RSSBytes          uint64
	IORateMBPerSec    float64
	IOSyscallsPerSec  float64
	NetRateMBPerSec   float64
	OpenFDs           int
	WALBytes          int64
	WALPath           string
	PressureCPU       float64
	PressureAllocMB   float64
	PressureIOMB      float64
	PressureCaptures  int
	OnPressure        func(breach *PressureBreach)
	Sampler           Sampler
	Now               func() time.Time
	Capture           CaptureFunc
}

type CaptureMeta struct {
	Sample
	Trigger   string `json:"trigger"`
	Timestamp string `json:"timestamp"`
}

type PressureBreach struct {
	Level               string  `json:"level"`
	Event               string  `json:"event"`
	Timestamp           string  `json:"timestamp"`
	ConsecutiveCaptures int     `json:"consecutive_captures"`
	ProfileDirectory    string  `json:"profile_directory"`
	CPUPct              float64 `json:"cpu_pct"`
	AllocMBPerSec       float64 `json:"alloc_mb_per_sec"`
	IORCharMBPerSec     float64 `json:"io_rchar_mb_per_sec"`
	CPUThreshold        float64 `json:"cpu_threshold"`
	AllocThreshold      float64 `json:"alloc_threshold_mb_per_sec"`
	IOThreshold         float64 `json:"io_threshold_mb_per_sec"`
}

const activePressureFile = "active-pressure.json"

func defaultSampler() (Sample, error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return Sample{}, err
	}
	cpu := time.Duration(usage.Utime.Sec+usage.Stime.Sec)*time.Second + time.Duration(usage.Utime.Usec+usage.Stime.Usec)*time.Microsecond
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	s := Sample{
		CPU: cpu, Goroutines: runtime.NumGoroutine(), HeapBytes: memory.HeapAlloc,
		TotalAllocBytes: memory.TotalAlloc, GCCPUFraction: memory.GCCPUFraction,
	}
	if f, err := os.Open("/proc/self/io"); err == nil {
		_ = parseProcIO(f, &s)
		_ = f.Close()
	}
	if f, err := os.Open("/proc/self/status"); err == nil {
		_ = parseProcStatus(f, &s)
		_ = f.Close()
	}
	if f, err := os.Open("/proc/self/net/dev"); err == nil {
		_ = parseProcNetDev(f, &s)
		_ = f.Close()
	}
	if entries, err := os.ReadDir("/proc/self/fd"); err == nil {
		s.OpenFDs = len(entries)
	}
	return s, nil
}

func samplerWithWAL(walPath string, sampler Sampler) Sampler {
	return func() (Sample, error) {
		s, err := sampler()
		if err != nil {
			return Sample{}, err
		}
		if walPath != "" {
			if info, statErr := os.Stat(walPath); statErr == nil {
				s.WALBytes = info.Size()
			}
		}
		return s, nil
	}
}

// Recorder is a running flight recorder. Close cancels it and waits for the sampling
// loop and any in-flight capture to exit.
type Recorder struct {
	cancel  context.CancelFunc
	workers sync.WaitGroup
}

func applyRecorderDefaults(cfg *RecorderConfig) {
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
	if cfg.AllocRateMBPerSec <= 0 {
		cfg.AllocRateMBPerSec = defaultAllocRateMBPerSec
	}
	if cfg.RSSBytes == 0 {
		cfg.RSSBytes = defaultRSSBytes
	}
	if cfg.IORateMBPerSec <= 0 {
		cfg.IORateMBPerSec = defaultIORateMBPerSec
	}
	if cfg.IOSyscallsPerSec <= 0 {
		cfg.IOSyscallsPerSec = defaultIOSyscallsPerSec
	}
	if cfg.NetRateMBPerSec <= 0 {
		cfg.NetRateMBPerSec = defaultNetRateMBPerSec
	}
	if cfg.OpenFDs <= 0 {
		cfg.OpenFDs = defaultOpenFDs
	}
	if cfg.WALBytes <= 0 {
		cfg.WALBytes = defaultWALBytes
	}
	if cfg.Sampler == nil {
		cfg.Sampler = defaultSampler
	}
	cfg.Sampler = samplerWithWAL(cfg.WALPath, cfg.Sampler)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Capture == nil {
		cfg.Capture = capture
	}
	if cfg.PressureCPU <= 0 {
		cfg.PressureCPU = 150
	}
	if cfg.PressureAllocMB <= 0 {
		cfg.PressureAllocMB = 200
	}
	if cfg.PressureIOMB <= 0 {
		cfg.PressureIOMB = 300
	}
	if cfg.PressureCaptures <= 0 {
		cfg.PressureCaptures = 3
	}
}

// StartRecorder watches outward process load signals and writes bounded pprof flight
// captures without propagating sampling or capture failures into the loop.
func StartRecorder(parent context.Context, root string, client *http.Client, cfg RecorderConfig, logf func(string, ...any)) *Recorder {
	applyRecorderDefaults(&cfg)
	if logf == nil {
		logf = func(string, ...any) {}
	}
	profiles := filepath.Join(root, ".tillr", "loop", "profiles")
	if err := clearActivePressure(profiles); err != nil {
		logf("warning: could not clear stale pressure marker: %v", err)
	}
	// These rates are intentionally sparse enough for an always-on process while
	// still making the captured block and mutex profiles useful.
	runtime.SetBlockProfileRate(1_000_000_000)
	runtime.SetMutexProfileFraction(100)
	ctx, cancel := context.WithCancel(parent)
	r := &Recorder{cancel: cancel}
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		ticker := time.NewTicker(cfg.Interval)
		defer ticker.Stop()
		prior, havePrior := Sample{}, false
		cpuWindows, allocWindows := 0, 0
		pressureCPU, pressureAlloc, pressureIO := 0, 0, 0
		pressureAlerted := false
		lastCapture := time.Time{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				next, err := cfg.Sampler()
				if err != nil {
					havePrior, cpuWindows, allocWindows = false, 0, 0
					continue
				}
				if !havePrior {
					prior, havePrior = next, true
					continue
				}
				next = SampleDelta(prior, next, cfg.Interval)
				prior = next
				if next.CPUPercent >= cfg.CPUPercent {
					cpuWindows++
				} else {
					cpuWindows = 0
				}
				if next.AllocMBPerSec >= cfg.AllocRateMBPerSec {
					allocWindows++
				} else {
					allocWindows = 0
				}
				pressureCPU = sustainedWindow(next.CPUPercent >= cfg.PressureCPU, pressureCPU)
				pressureAlloc = sustainedWindow(next.AllocMBPerSec >= cfg.PressureAllocMB, pressureAlloc)
				pressureIO = sustainedWindow(next.IORCharMBPerSec >= cfg.PressureIOMB, pressureIO)
				if pressureCPU == 0 && pressureAlloc == 0 && pressureIO == 0 && pressureAlerted {
					pressureAlerted = false
					if err := clearActivePressure(filepath.Join(root, ".tillr", "loop", "profiles")); err != nil {
						logf("warning: could not clear pressure marker: %v", err)
					}
					if cfg.OnPressure != nil {
						cfg.OnPressure(nil)
					}
				}
				windows := max(pressureCPU, max(pressureAlloc, pressureIO))
				if !pressureAlerted && windows >= cfg.PressureCaptures {
					pressureAlerted = true
					recordPressureBreach(root, cfg, next, windows, logf)
				}
				reason := anomalyTrigger(cfg, next, cpuWindows, allocWindows)
				if reason == "" || (!lastCapture.IsZero() && cfg.Now().Sub(lastCapture) < cfg.Cooldown) {
					continue
				}
				lastCapture = cfg.Now()
				cpuWindows, allocWindows = 0, 0
				r.workers.Add(1)
				go func(trigger string, s Sample) {
					defer r.workers.Done()
					if err := cfg.Capture(ctx, root, client, trigger, s, cfg.Now); err != nil {
						logf("warning: automatic pprof capture failed: %v", err)
						return
					}
					logf("automatic pprof capture saved (%s, cpu %.0f%%, goroutines %d)", trigger, s.CPUPercent, s.Goroutines)
					prune(filepath.Join(root, ".tillr", "loop", "profiles"), cfg.Retain)
				}(reason, next)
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

func sustainedWindow(breached bool, windows int) int {
	if breached {
		return windows + 1
	}
	return 0
}

func recordPressureBreach(root string, cfg RecorderConfig, sample Sample, windows int, logf func(string, ...any)) {
	profiles := filepath.Join(root, ".tillr", "loop", "profiles")
	breach := PressureBreach{
		Level: "warn", Event: "perf.pressure.breach", Timestamp: cfg.Now().UTC().Format(time.RFC3339),
		ConsecutiveCaptures: windows, ProfileDirectory: profiles,
		CPUPct: sample.CPUPercent, AllocMBPerSec: sample.AllocMBPerSec, IORCharMBPerSec: sample.IORCharMBPerSec,
		CPUThreshold: cfg.PressureCPU, AllocThreshold: cfg.PressureAllocMB, IOThreshold: cfg.PressureIOMB,
	}
	raw, err := json.Marshal(breach)
	if err != nil {
		logf(`{"level":"warn","event":"perf.pressure.breach","error":%q}`, err)
		return
	}
	if err := writeActivePressure(profiles, raw); err != nil {
		logf(`{"level":"warn","event":"perf.pressure.breach","error":%q}`, err)
	}
	if cfg.OnPressure != nil {
		cp := breach
		cfg.OnPressure(&cp)
	}
	logf("%s", raw)
}

func clearActivePressure(profiles string) error {
	err := os.Remove(filepath.Join(profiles, activePressureFile))
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	return err
}

func writeActivePressure(profiles string, raw []byte) error {
	if err := os.MkdirAll(profiles, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(profiles, ".active-pressure-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(profiles, activePressureFile))
}

// SamplePercent reports process CPU use relative to wall time, where one fully busy core is 100%.
func SamplePercent(before, after Sample, elapsed time.Duration) float64 {
	if elapsed <= 0 || after.CPU < before.CPU {
		return 0
	}
	return float64(after.CPU-before.CPU) / float64(elapsed) * 100
}

// SampleDelta copies the current cumulative counters and adds rates for one interval.
func SampleDelta(before, after Sample, elapsed time.Duration) Sample {
	after.CPUPercent = SamplePercent(before, after, elapsed)
	seconds := elapsed.Seconds()
	if seconds <= 0 {
		return after
	}
	after.AllocMBPerSec = bytesPerSecond(before.TotalAllocBytes, after.TotalAllocBytes, seconds) / (1 << 20)
	after.IOReadMBPerSec = bytesPerSecond(before.IOReadBytes, after.IOReadBytes, seconds) / (1 << 20)
	after.IOWriteMBPerSec = bytesPerSecond(before.IOWriteBytes, after.IOWriteBytes, seconds) / (1 << 20)
	after.IORCharMBPerSec = bytesPerSecond(before.IORCharBytes, after.IORCharBytes, seconds) / (1 << 20)
	after.IOWCharMBPerSec = bytesPerSecond(before.IOWCharBytes, after.IOWCharBytes, seconds) / (1 << 20)
	after.IOSyscallsPerSec = bytesPerSecond(before.IOSyscalls, after.IOSyscalls, seconds)
	after.NetRxMBPerSec = bytesPerSecond(before.NetRxBytes, after.NetRxBytes, seconds) / (1 << 20)
	after.NetTxMBPerSec = bytesPerSecond(before.NetTxBytes, after.NetTxBytes, seconds) / (1 << 20)
	return after
}

func bytesPerSecond(before, after uint64, seconds float64) float64 {
	if after < before || seconds <= 0 {
		return 0
	}
	return float64(after-before) / seconds
}

func anomalyTrigger(cfg RecorderConfig, s Sample, cpuWindows, allocWindows int) string {
	applyRecorderDefaultsForThresholds(&cfg)
	switch {
	case cpuWindows >= 2:
		return "cpu"
	case s.Goroutines >= cfg.GoroutineLimit:
		return "goroutine"
	case allocWindows >= 2 && s.AllocMBPerSec >= cfg.AllocRateMBPerSec:
		return "alloc-rate"
	case s.RSSBytes >= cfg.RSSBytes:
		return "rss"
	case s.IORCharMBPerSec+s.IOWCharMBPerSec >= cfg.IORateMBPerSec || s.IOReadMBPerSec+s.IOWriteMBPerSec >= cfg.IORateMBPerSec/2:
		return "io-rate"
	case s.IOSyscallsPerSec >= cfg.IOSyscallsPerSec:
		return "io-syscalls"
	case s.NetRxMBPerSec+s.NetTxMBPerSec >= cfg.NetRateMBPerSec:
		return "net-rate"
	case s.OpenFDs >= cfg.OpenFDs:
		return "open-fds"
	case s.WALBytes >= cfg.WALBytes:
		return "wal-size"
	}
	return ""
}

func applyRecorderDefaultsForThresholds(cfg *RecorderConfig) {
	if cfg.GoroutineLimit <= 0 {
		cfg.GoroutineLimit = 500
	}
	if cfg.AllocRateMBPerSec <= 0 {
		cfg.AllocRateMBPerSec = defaultAllocRateMBPerSec
	}
	if cfg.RSSBytes == 0 {
		cfg.RSSBytes = defaultRSSBytes
	}
	if cfg.IORateMBPerSec <= 0 {
		cfg.IORateMBPerSec = defaultIORateMBPerSec
	}
	if cfg.IOSyscallsPerSec <= 0 {
		cfg.IOSyscallsPerSec = defaultIOSyscallsPerSec
	}
	if cfg.NetRateMBPerSec <= 0 {
		cfg.NetRateMBPerSec = defaultNetRateMBPerSec
	}
	if cfg.OpenFDs <= 0 {
		cfg.OpenFDs = defaultOpenFDs
	}
	if cfg.WALBytes <= 0 {
		cfg.WALBytes = defaultWALBytes
	}
}

// capture writes one profile set into a staging directory and renames it to its final
// name only after meta.json and metrics.json are written. A retained capture is complete.
func capture(ctx context.Context, root string, client *http.Client, trigger string, s Sample, now func() time.Time) error {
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
	for _, profile := range []struct{ name, path, query string }{
		{"cpu.pprof", "profile", "?seconds=10"},
		{"goroutine.txt", "goroutine", "?debug=2"},
		{"heap.pprof", "heap", ""},
		{"allocs.pprof", "allocs", ""},
		{"block.pprof", "block", ""},
		{"mutex.pprof", "mutex", ""},
	} {
		if err := fetch(profile.name, profile.path, profile.query); err != nil {
			return err
		}
	}
	meta := CaptureMeta{Sample: s, Trigger: trigger, Timestamp: now().UTC().Format(time.RFC3339)}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	for _, name := range []string{"meta.json", "metrics.json"} {
		if err := os.WriteFile(filepath.Join(staging, name), append(raw, '\n'), 0o600); err != nil {
			return err
		}
	}
	if err := os.Rename(staging, filepath.Join(profiles, stamp)); err != nil {
		return err
	}
	committed = true
	return nil
}

func parseProcIO(r io.Reader, s *Sample) error {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		parts := strings.Fields(scanner.Text())
		if len(parts) != 2 || !strings.HasSuffix(parts[0], ":") {
			continue
		}
		value, err := strconv.ParseUint(parts[1], 10, 64)
		if err != nil {
			return err
		}
		switch strings.TrimSuffix(parts[0], ":") {
		case "rchar":
			s.IORCharBytes = value
		case "wchar":
			s.IOWCharBytes = value
		case "syscr":
			s.IOSyscallsRead = value
		case "syscw":
			s.IOSyscallsWrite = value
		case "read_bytes":
			s.IOReadBytes = value
		case "write_bytes":
			s.IOWriteBytes = value
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	s.IOSyscalls = s.IOSyscallsRead + s.IOSyscallsWrite
	return nil
}

func parseProcStatus(r io.Reader, s *Sample) error {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			return fmt.Errorf("invalid VmRSS line")
		}
		value, err := strconv.ParseUint(parts[1], 10, 64)
		if err != nil {
			return err
		}
		s.RSSBytes = value * 1024
		return nil
	}
	return scanner.Err()
}

func parseProcNetDev(r io.Reader, s *Sample) error {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.Contains(line, ":") {
			continue
		}
		parts := strings.Fields(strings.SplitN(line, ":", 2)[1])
		if len(parts) < 9 {
			continue
		}
		rx, err := strconv.ParseUint(parts[0], 10, 64)
		if err != nil {
			return err
		}
		tx, err := strconv.ParseUint(parts[8], 10, 64)
		if err != nil {
			return err
		}
		s.NetRxBytes += rx
		s.NetTxBytes += tx
	}
	return scanner.Err()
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
