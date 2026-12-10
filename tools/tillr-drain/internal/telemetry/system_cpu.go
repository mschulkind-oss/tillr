package telemetry

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
)

// SystemCPUKind is the telemetry.db sample kind for host-level /proc/stat CPU utilization.
const SystemCPUKind = "drain.system-cpu"

// DefaultSystemCPUInterval is the default minimum interval between persisted system CPU samples.
const DefaultSystemCPUInterval = time.Minute

// ProcStatCPU holds cumulative CPU jiffies parsed from the aggregate "cpu " line of /proc/stat.
type ProcStatCPU struct {
	User      uint64
	Nice      uint64
	System    uint64
	Idle      uint64
	Iowait    uint64
	IRQ       uint64
	SoftIRQ   uint64
	Steal     uint64
	Guest     uint64
	GuestNice uint64
}

// Total returns total aggregate CPU jiffies. Per Linux /proc/stat semantics, User already
// includes Guest and Nice already includes GuestNice, so Guest and GuestNice are not added again.
func (c ProcStatCPU) Total() uint64 {
	return c.User + c.Nice + c.System + c.Idle + c.Iowait + c.IRQ + c.SoftIRQ + c.Steal
}

// SystemCPUFact is the JSON payload stored in telemetry.db for SystemCPUKind samples.
type SystemCPUFact struct {
	SessionID  string  `json:"session_id,omitempty"`
	WindowMS   int64   `json:"window_ms"`
	CPUBusyPct float64 `json:"cpu_busy_pct"`
	IdleGapPct float64 `json:"idle_gap_pct"`
}

// ParseProcStatCPU parses the aggregate "cpu " line from /proc/stat contents.
func ParseProcStatCPU(data []byte) (ProcStatCPU, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[0] != "cpu" {
			return ProcStatCPU{}, fmt.Errorf("telemetry: malformed /proc/stat cpu line: %q", line)
		}
		vals := make([]uint64, len(fields)-1)
		for i := 1; i < len(fields); i++ {
			v, err := strconv.ParseUint(fields[i], 10, 64)
			if err != nil {
				return ProcStatCPU{}, fmt.Errorf("telemetry: parsing /proc/stat field %d: %w", i, err)
			}
			vals[i-1] = v
		}
		out := ProcStatCPU{
			User:   vals[0],
			Nice:   vals[1],
			System: vals[2],
			Idle:   vals[3],
		}
		if len(vals) > 4 {
			out.Iowait = vals[4]
		}
		if len(vals) > 5 {
			out.IRQ = vals[5]
		}
		if len(vals) > 6 {
			out.SoftIRQ = vals[6]
		}
		if len(vals) > 7 {
			out.Steal = vals[7]
		}
		if len(vals) > 8 {
			out.Guest = vals[8]
		}
		if len(vals) > 9 {
			out.GuestNice = vals[9]
		}
		return out, nil
	}
	if err := scanner.Err(); err != nil {
		return ProcStatCPU{}, fmt.Errorf("telemetry: scanning /proc/stat: %w", err)
	}
	return ProcStatCPU{}, errors.New("telemetry: aggregate cpu line not found in /proc/stat")
}

// ReadProcStatCPU reads and parses the aggregate "cpu " line from <procRoot>/stat
// (defaulting procRoot to "/proc"). Returns an error on non-Linux or unreadable /proc/stat.
func ReadProcStatCPU(procRoot string) (ProcStatCPU, error) {
	if procRoot == "" {
		procRoot = "/proc"
	}
	raw, err := os.ReadFile(filepath.Join(procRoot, "stat"))
	if err != nil {
		return ProcStatCPU{}, err
	}
	return ParseProcStatCPU(raw)
}

// ComputeSystemCPUDelta computes busy_pct and idle_gap_pct from two consecutive ProcStatCPU
// readings:
//
//	busy_pct     = 100 * (1 - (dIdle + dIowait) / dTotal)
//	idle_gap_pct = 100 - busy_pct
//
// Returns ok=false if total jiffies did not advance or counters regressed.
func ComputeSystemCPUDelta(prev, cur ProcStatCPU) (busyPct, idleGapPct float64, ok bool) {
	prevTotal := prev.Total()
	curTotal := cur.Total()
	if curTotal <= prevTotal || cur.Idle < prev.Idle || cur.Iowait < prev.Iowait {
		return 0, 0, false
	}
	dTotal := float64(curTotal - prevTotal)
	dIdle := float64((cur.Idle - prev.Idle) + (cur.Iowait - prev.Iowait))
	rawBusy := 100.0 * (1.0 - dIdle/dTotal)
	if rawBusy < 0 {
		rawBusy = 0
	} else if rawBusy > 100 {
		rawBusy = 100
	}
	busyPct = math.Round(rawBusy*100) / 100
	idleGapPct = math.Round((100.0-busyPct)*100) / 100
	return busyPct, idleGapPct, true
}

// SystemCPUParams configures one periodic tick of SystemCPUTracker.
type SystemCPUParams struct {
	ProcRoot         string
	At               time.Time
	Interval         time.Duration
	StorePath        string
	SessionID        string
	TelemetryOptions []telemetrydb.Option
	Reportf          func(format string, args ...any)
}

// SystemCPUTracker maintains the previous /proc/stat reading and records periodic
// SystemCPUKind delta samples into sibling telemetry.db.
type SystemCPUTracker struct {
	mu          sync.Mutex
	hasBaseline bool
	lastAt      time.Time
	lastCPU     ProcStatCPU
}

// Prime captures an initial /proc/stat baseline if one has not yet been taken.
// On non-Linux or when /proc/stat is unreadable, Prime is a quiet no-op.
func (t *SystemCPUTracker) Prime(procRoot string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hasBaseline {
		return
	}
	cur, err := ReadProcStatCPU(procRoot)
	if err != nil {
		return
	}
	t.lastAt = now.UTC()
	t.lastCPU = cur
	t.hasBaseline = true
}

// RecordIfDue samples /proc/stat once per interval and appends one SystemCPUKind sample
// to sibling telemetry.db. The first readable call captures the baseline without writing.
// Unreadable /proc/stat (e.g. non-Linux) is handled gracefully without logging or failing;
// telemetry.db write errors are logged via Reportf and retried on a later tick.
func (t *SystemCPUTracker) RecordIfDue(ctx context.Context, p SystemCPUParams) {
	at := p.At.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	interval := p.Interval
	if interval <= 0 {
		interval = DefaultSystemCPUInterval
	}

	t.mu.Lock()
	hasBaseline := t.hasBaseline
	lastAt := t.lastAt
	lastCPU := t.lastCPU
	t.mu.Unlock()

	if !hasBaseline {
		cur, err := ReadProcStatCPU(p.ProcRoot)
		if err != nil {
			return
		}
		t.mu.Lock()
		if !t.hasBaseline {
			t.lastAt = at
			t.lastCPU = cur
			t.hasBaseline = true
		}
		t.mu.Unlock()
		return
	}

	elapsed := at.Sub(lastAt)
	if elapsed < interval || p.StorePath == "" {
		return
	}

	cur, err := ReadProcStatCPU(p.ProcRoot)
	if err != nil {
		return
	}

	busyPct, idleGapPct, ok := ComputeSystemCPUDelta(lastCPU, cur)
	if !ok {
		t.mu.Lock()
		t.lastAt = at
		t.lastCPU = cur
		t.mu.Unlock()
		return
	}

	sessionID := p.SessionID
	if sessionID == "" {
		sessionID = "loop"
	}
	fact := SystemCPUFact{
		SessionID:  sessionID,
		WindowMS:   elapsed.Milliseconds(),
		CPUBusyPct: busyPct,
		IdleGapPct: idleGapPct,
	}
	body, err := json.Marshal(fact)
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: system cpu was not recorded: %v\n", err)
		}
		return
	}

	_, err = telemetrydb.AppendSample(ctx, p.StorePath, telemetrydb.Sample{
		TS:         at.UnixMilli(),
		Kind:       SystemCPUKind,
		ObjectType: "system",
		ObjectID:   "cpu",
		SubjectKey: "cpu",
		Payload:    body,
	}, p.TelemetryOptions...)
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: system cpu was not recorded: %v\n", err)
		}
		return
	}

	t.mu.Lock()
	t.lastAt = at
	t.lastCPU = cur
	t.mu.Unlock()
}
