package procguard

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// ProcessCPUKind records the CPU percent over the preceding minute for the drain loop
// itself and each visible tillr watch wait and tillr-view serve process in /proc.
const ProcessCPUKind = "drain.process-cpu"

const (
	ProcessRoleDrainLoop = "drain-loop"
	ProcessRoleWatchWait = "tillr-watch-wait"
	ProcessRoleViewServe = "tillr-view-serve"
)

func init() {
	if err := event.Register(ProcessCPUKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

const (
	processCPUInterval      = time.Minute
	procClockTicksPerSecond = 100
)

// ProcessCPUEntry is one monitored process's CPU percent over the sample window.
type ProcessCPUEntry struct {
	PID        int    `json:"pid"`
	Role       string `json:"role"`
	CPUPercent int    `json:"cpu_percent"`
	ProcessKey string `json:"process_key"`
}

// ProcessCPUFact is the payload of a ProcessCPUKind event.
type ProcessCPUFact struct {
	SessionID           string            `json:"session_id"`
	WindowMS            int64             `json:"window_ms"`
	SelfPID             int               `json:"self_pid"`
	SelfCPUPercent      int               `json:"self_cpu_percent"`
	WatchWaitPID        int               `json:"watch_wait_pid,omitempty"`
	WatchWaitCPUPercent int               `json:"watch_wait_cpu_percent"`
	ViewServePID        int               `json:"view_serve_pid,omitempty"`
	ViewServeCPUPercent int               `json:"view_serve_cpu_percent"`
	MaxCPUPercent       int               `json:"max_cpu_percent"`
	MaxRole             string            `json:"max_role"`
	MaxPID              int               `json:"max_pid"`
	Processes           []ProcessCPUEntry `json:"processes"`
}

type procIdentity struct {
	pid       int
	startTime uint64
}

type procSample struct {
	pid       int
	role      string
	startTime uint64
	ticks     uint64
}

type ProcessCPUSnapshot struct {
	at                  time.Time
	ticks               map[procIdentity]uint64
	hasCPUBaseline      bool
	sampling            bool
	lastCgroupPidsAt    time.Time
	hasCgroupBaseline   bool
	lastForkFailuresMax int64
	lastTmpUsageAt      time.Time
	hasTmpUsageBaseline bool
	lastTmpSweepAt      time.Time
	hasTmpSweepBaseline bool
	lastRunScratchAt    time.Time
	lastRunScratchProbe time.Time
	hasRunScratchScan   bool
	runScratchSeeded    bool
	runScratchSeq       int64
	runScratchGraceEnds time.Time
	runScratchWasBusy   bool
	activeScratchRuns   map[string]scratchRunState
}

func (s *ProcessCPUSnapshot) cloneForSampling() ProcessCPUSnapshot {
	cp := *s
	if s.activeScratchRuns != nil {
		cp.activeScratchRuns = make(map[string]scratchRunState, len(s.activeScratchRuns))
		for k, v := range s.activeScratchRuns {
			cp.activeScratchRuns[k] = v
		}
	}
	return cp
}

// AsyncCPUTracker coordinates non-blocking periodic telemetry sampling so a slow
// sampler, busy store write, or contended mutex never stalls a drain loop pass.
type AsyncCPUTracker struct {
	Mu      sync.Mutex
	Last    *ProcessCPUSnapshot
	running atomic.Bool
	wg      sync.WaitGroup
}

func (a *AsyncCPUTracker) Trigger(ctx context.Context, p CPUTrackerParams) {
	if !a.running.CompareAndSwap(false, true) {
		return
	}
	p.Mu = &a.Mu
	p.Last = &a.Last
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer a.running.Store(false)
		RecordProcessCPUIfDue(ctx, p)
	}()
}

func (a *AsyncCPUTracker) RunSync(ctx context.Context, p CPUTrackerParams) {
	if !a.running.CompareAndSwap(false, true) {
		return
	}
	defer a.running.Store(false)
	p.Mu = &a.Mu
	p.Last = &a.Last
	RecordProcessCPUIfDue(ctx, p)
}

func (a *AsyncCPUTracker) Wait() {
	a.wg.Wait()
}

// CPUTrackerParams provides the loop state and callbacks needed by RecordProcessCPUIfDue.
type CPUTrackerParams struct {
	Mu               *sync.Mutex
	Last             **ProcessCPUSnapshot
	ProcRoot         string
	CgroupRoot       string
	TmpPath          string
	TmpStatfs        func(string) (TmpStatfs, error)
	LaneRoot         string
	InFlightRunIDs   func() map[string]bool
	SelfPID          int
	Now              func() time.Time
	At               time.Time
	StorePath        string
	SessionInfo      func() (id string, initialized bool)
	SessionOptions   []store.OpenOption
	TelemetryOptions []telemetrydb.Option
	Reportf          func(format string, args ...any)
	OnTick           func(ctx context.Context, at time.Time)
}

func resolveProcRoot(procRoot string) string {
	if procRoot != "" {
		return procRoot
	}
	return "/proc"
}

func resolveSelfPID(selfPID int) int {
	if selfPID > 0 {
		return selfPID
	}
	return os.Getpid()
}

func PrimeProcessCPU(mu *sync.Mutex, last **ProcessCPUSnapshot, procRoot string, selfPID int, now time.Time) {
	mu.Lock()
	defer mu.Unlock()
	if *last != nil && (*last).hasCPUBaseline {
		return
	}
	at := now.UTC()
	if samples, ok := readProcessCPUSamples(resolveProcRoot(procRoot), resolveSelfPID(selfPID)); ok {
		snap := snapshotFromSamples(at, samples)
		snap.lastTmpUsageAt = at
		snap.hasTmpUsageBaseline = true
		snap.lastTmpSweepAt = at
		snap.hasTmpSweepBaseline = true
		if *last != nil {
			snap.sampling = (*last).sampling
		}
		*last = snap
	}
}

// RecordProcessCPUIfDue samples /proc once per processCPUInterval and appends one
// ProcessCPUKind event covering the elapsed minute. The first call captures the
// baseline ticks without appending an event; write errors are logged and never stop
// the loop.
func RecordProcessCPUIfDue(ctx context.Context, p CPUTrackerParams) {
	procRoot := resolveProcRoot(p.ProcRoot)
	selfPID := resolveSelfPID(p.SelfPID)
	at := p.At.UTC()
	if p.At.IsZero() {
		at = p.Now().UTC()
	}

	p.Mu.Lock()
	if *p.Last == nil {
		*p.Last = &ProcessCPUSnapshot{}
	}
	if (*p.Last).sampling {
		p.Mu.Unlock()
		return
	}
	(*p.Last).sampling = true
	snap := (*p.Last).cloneForSampling()
	p.Mu.Unlock()

	defer func() {
		p.Mu.Lock()
		snap.lastTmpSweepAt = (*p.Last).lastTmpSweepAt
		snap.hasTmpSweepBaseline = (*p.Last).hasTmpSweepBaseline
		snap.sampling = false
		*(*p.Last) = snap
		p.Mu.Unlock()
	}()

	if !snap.hasCPUBaseline {
		if samples, ok := readProcessCPUSamples(procRoot, selfPID); ok {
			snap.at = at
			snap.ticks = ticksFromSamples(samples)
		} else {
			snap.at = at
		}
		snap.hasCPUBaseline = true
		recordCgroupPidsIfDue(ctx, p, &snap, procRoot, selfPID, at)
		recordTmpUsageIfDue(ctx, p, &snap, at)
		recordRunScratchProcessesIfDue(ctx, p, &snap, procRoot, selfPID, at)
		if p.OnTick != nil {
			p.OnTick(ctx, at)
		}
		return
	}
	recordCgroupPidsIfDue(ctx, p, &snap, procRoot, selfPID, at)
	recordTmpUsageIfDue(ctx, p, &snap, at)
	recordRunScratchProcessesIfDue(ctx, p, &snap, procRoot, selfPID, at)
	if p.OnTick != nil {
		p.OnTick(ctx, at)
	}
	elapsed := at.Sub(snap.at)
	if elapsed < processCPUInterval || p.StorePath == "" {
		return
	}
	samples, ok := readProcessCPUSamples(procRoot, selfPID)
	if !ok {
		return
	}

	id, _ := p.SessionInfo()
	if id == "" {
		id = "loop"
	}

	fact := buildProcessCPUFact(id, elapsed, &snap, samples)
	body, err := json.Marshal(fact)
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: process cpu was not recorded: %v\n", err)
		}
		return
	}

	_, err = telemetrydb.AppendSample(ctx, p.StorePath, telemetrydb.Sample{
		TS:         at.UnixMilli(),
		Kind:       ProcessCPUKind,
		ObjectType: "session",
		ObjectID:   id,
		SubjectKey: id,
		Payload:    body,
	}, p.TelemetryOptions...)
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: process cpu was not recorded: %v\n", err)
		}
		return
	}
	snap.at = at
	snap.ticks = ticksFromSamples(samples)
}

func ticksFromSamples(samples []procSample) map[procIdentity]uint64 {
	ticks := make(map[procIdentity]uint64, len(samples))
	for _, s := range samples {
		ticks[procIdentity{pid: s.pid, startTime: s.startTime}] = s.ticks
	}
	return ticks
}

func snapshotFromSamples(at time.Time, samples []procSample) *ProcessCPUSnapshot {
	return &ProcessCPUSnapshot{at: at, ticks: ticksFromSamples(samples), hasCPUBaseline: true}
}

func buildProcessCPUFact(sessionID string, elapsed time.Duration, prev *ProcessCPUSnapshot, samples []procSample) ProcessCPUFact {
	elapsedSec := elapsed.Seconds()
	processes := make([]ProcessCPUEntry, 0, len(samples))
	fact := ProcessCPUFact{
		SessionID: sessionID,
		WindowMS:  elapsed.Milliseconds(),
	}
	for i, s := range samples {
		id := procIdentity{pid: s.pid, startTime: s.startTime}
		var delta uint64
		if prevTicks, seen := prev.ticks[id]; seen {
			if s.ticks >= prevTicks {
				delta = s.ticks - prevTicks
			}
		} else {
			delta = s.ticks
		}
		pct := 0
		if elapsedSec > 0 {
			pct = int(math.Round(float64(delta) * 100.0 / (float64(procClockTicksPerSecond) * elapsedSec)))
		}
		entry := ProcessCPUEntry{
			PID:        s.pid,
			Role:       s.role,
			CPUPercent: pct,
			ProcessKey: s.role + ":" + strconv.Itoa(s.pid) + ":" + strconv.FormatUint(s.startTime, 10),
		}
		processes = append(processes, entry)

		switch s.role {
		case ProcessRoleDrainLoop:
			fact.SelfPID = s.pid
			fact.SelfCPUPercent = pct
		case ProcessRoleWatchWait:
			if fact.WatchWaitPID == 0 || pct > fact.WatchWaitCPUPercent {
				fact.WatchWaitPID = s.pid
				fact.WatchWaitCPUPercent = pct
			}
		case ProcessRoleViewServe:
			if fact.ViewServePID == 0 || pct > fact.ViewServeCPUPercent {
				fact.ViewServePID = s.pid
				fact.ViewServeCPUPercent = pct
			}
		}
		if i == 0 || pct > fact.MaxCPUPercent {
			fact.MaxCPUPercent = pct
			fact.MaxRole = s.role
			fact.MaxPID = s.pid
		}
	}
	fact.Processes = processes
	return fact
}

func readProcessCPUSamples(procRoot string, selfPID int) ([]procSample, bool) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, false
	}
	_, selfTicks, selfStart, ok := readProcStat(filepath.Join(procRoot, strconv.Itoa(selfPID), "stat"))
	if !ok {
		return nil, false
	}

	var watchSamples, viewSamples []procSample
	var cmdlineBuf [4096]byte
	for _, entry := range entries {
		name := entry.Name()
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 || strconv.Itoa(pid) != name || pid == selfPID {
			continue
		}
		cmdline, err := readCPUCmdline(filepath.Join(procRoot, name, "cmdline"), cmdlineBuf[:])
		if err != nil || len(cmdline) == 0 {
			continue
		}
		role, matched := classifyMonitoredCmdline(cmdline)
		if !matched {
			continue
		}
		state, ticks, startTime, ok := readProcStat(filepath.Join(procRoot, name, "stat"))
		if !ok || state == "Z" || state == "X" {
			continue
		}
		sample := procSample{pid: pid, role: role, startTime: startTime, ticks: ticks}
		if role == ProcessRoleWatchWait {
			watchSamples = append(watchSamples, sample)
		} else {
			viewSamples = append(viewSamples, sample)
		}
	}
	byPID := func(a, b procSample) int { return cmp.Compare(a.pid, b.pid) }
	slices.SortFunc(watchSamples, byPID)
	slices.SortFunc(viewSamples, byPID)

	out := make([]procSample, 0, 1+len(watchSamples)+len(viewSamples))
	out = append(out, procSample{pid: selfPID, role: ProcessRoleDrainLoop, startTime: selfStart, ticks: selfTicks})
	out = append(out, watchSamples...)
	out = append(out, viewSamples...)
	return out, true
}

func readProcStat(path string) (state string, ticks uint64, startTime uint64, ok bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", 0, 0, false
	}
	text := string(raw)
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return "", 0, 0, false
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) <= 19 {
		return "", 0, 0, false
	}
	utime, err1 := strconv.ParseUint(fields[11], 10, 64)
	stime, err2 := strconv.ParseUint(fields[12], 10, 64)
	start, err3 := strconv.ParseUint(fields[19], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return "", 0, 0, false
	}
	return fields[0], utime + stime, start, true
}

// readCPUCmdline reuses the buffer for ordinary argv without truncating
// unusually long command lines.
func readCPUCmdline(path string, buf []byte) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	n, err := io.ReadFull(f, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return buf[:n], nil
	}
	if err != nil {
		return nil, err
	}
	tail, err := io.ReadAll(f)
	return append(buf[:n], tail...), err
}

func classifyMonitoredCmdline(raw []byte) (string, bool) {
	arg0, rest, ok := bytes.Cut(raw, []byte{0})
	if !ok {
		return "", false
	}
	arg1, rest, _ := bytes.Cut(rest, []byte{0})
	arg2, _, _ := bytes.Cut(rest, []byte{0})
	switch {
	case string(arg1) == "wait" && matchesTillrBinary(string(arg0), "tillr-watch"),
		string(arg1) == "watch" && string(arg2) == "wait" && matchesTillrBinary(string(arg0), "tillr"):
		return ProcessRoleWatchWait, true
	case string(arg1) == "serve" && matchesTillrBinary(string(arg0), "tillr-view"),
		string(arg1) == "view" && string(arg2) == "serve" && matchesTillrBinary(string(arg0), "tillr"):
		return ProcessRoleViewServe, true
	default:
		return "", false
	}
}

func matchesTillrBinary(arg0, prog string) bool {
	base := filepath.Base(arg0)
	if base == prog {
		return true
	}
	return hasHexDigestSuffix(base, prog+"-") || hasHexDigestSuffix(base, "current-"+prog+"-")
}

func hasHexDigestSuffix(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok || len(rest) < 8 {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
