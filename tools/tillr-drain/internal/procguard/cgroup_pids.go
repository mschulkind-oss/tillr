package procguard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// CgroupPidsKind records container cgroup v2 task count against pids.max on
// loop startup and every minute thereafter.
const CgroupPidsKind = "drain.cgroup-pids"

const defaultCgroupRoot = "/sys/fs/cgroup"

func init() {
	if err := event.Register(CgroupPidsKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// CgroupPidsFact is the payload of a CgroupPidsKind event.
type CgroupPidsFact struct {
	SessionID            string `json:"session_id"`
	CgroupPath           string `json:"cgroup_path"`
	Limited              bool   `json:"limited"`
	PidsCurrent          int64  `json:"pids_current"`
	PidsMax              int64  `json:"pids_max"`
	PidsPeak             int64  `json:"pids_peak"`
	UtilizationPct       int64  `json:"utilization_pct"`
	UtilizationBps       int64  `json:"utilization_bps"`
	ForkFailuresMax      int64  `json:"fork_failures_max"`
	ForkFailuresMaxDelta int64  `json:"fork_failures_max_delta"`
}

type cgroupPidsSample struct {
	CgroupPath      string
	Limited         bool
	PidsCurrent     int64
	PidsMax         int64
	PidsPeak        int64
	UtilizationPct  int64
	UtilizationBps  int64
	ForkFailuresMax int64
}

func resolveCgroupRoot(cgroupRoot string) string {
	if cgroupRoot != "" {
		return filepath.Clean(cgroupRoot)
	}
	return defaultCgroupRoot
}

func resolveSelfCgroupDir(procRoot string, selfPID int, cgroupRoot string) (string, bool) {
	procCgroupPath := filepath.Join(resolveProcRoot(procRoot), strconv.Itoa(resolveSelfPID(selfPID)), "cgroup")
	raw, err := os.ReadFile(procCgroupPath)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "0::") {
			continue
		}
		rel := strings.TrimSpace(strings.TrimPrefix(line, "0::"))
		if rel == "" {
			rel = "/"
		}
		cleanedRel := filepath.Clean("/" + rel)
		return filepath.Join(resolveCgroupRoot(cgroupRoot), cleanedRel), true
	}
	return "", false
}

func readCgroupInt64(path string) (int64, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func readCgroupPidsEventsMax(path string) int64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "max" {
			v, err := strconv.ParseInt(fields[1], 10, 64)
			if err == nil && v >= 0 {
				return v
			}
		}
	}
	return 0
}

func readCgroupPidsSample(procRoot string, selfPID int, cgroupRoot string) (cgroupPidsSample, bool) {
	dir, ok := resolveSelfCgroupDir(procRoot, selfPID, cgroupRoot)
	if !ok {
		return cgroupPidsSample{}, false
	}
	current, ok := readCgroupInt64(filepath.Join(dir, "pids.current"))
	if !ok || current < 0 {
		return cgroupPidsSample{}, false
	}
	maxRaw, err := os.ReadFile(filepath.Join(dir, "pids.max"))
	if err != nil {
		return cgroupPidsSample{}, false
	}
	maxText := strings.TrimSpace(string(maxRaw))
	sample := cgroupPidsSample{
		CgroupPath:      dir,
		PidsCurrent:     current,
		ForkFailuresMax: readCgroupPidsEventsMax(filepath.Join(dir, "pids.events")),
	}
	if peak, ok := readCgroupInt64(filepath.Join(dir, "pids.peak")); ok && peak >= 0 {
		sample.PidsPeak = peak
	}
	if maxText != "max" {
		limit, err := strconv.ParseInt(maxText, 10, 64)
		if err != nil || limit <= 0 {
			return cgroupPidsSample{}, false
		}
		sample.Limited = true
		sample.PidsMax = limit
		sample.UtilizationPct = (current * 100) / limit
		sample.UtilizationBps = (current * 10000) / limit
	}
	return sample, true
}

func recordCgroupPidsIfDue(ctx context.Context, p CPUTrackerParams, snap *ProcessCPUSnapshot, procRoot string, selfPID int, at time.Time) {
	if snap == nil || p.StorePath == "" {
		return
	}
	if snap.hasCgroupBaseline && at.Sub(snap.lastCgroupPidsAt) < processCPUInterval {
		return
	}
	sample, ok := readCgroupPidsSample(procRoot, selfPID, p.CgroupRoot)
	if !ok {
		return
	}

	var id string
	var initialized bool
	if p.SessionInfo != nil {
		id, initialized = p.SessionInfo()
	}
	if id == "" {
		id = "loop"
	}

	var delta int64
	if snap.hasCgroupBaseline && sample.ForkFailuresMax >= snap.lastForkFailuresMax {
		delta = sample.ForkFailuresMax - snap.lastForkFailuresMax
	}

	fact := CgroupPidsFact{
		SessionID:            id,
		CgroupPath:           sample.CgroupPath,
		Limited:              sample.Limited,
		PidsCurrent:          sample.PidsCurrent,
		PidsMax:              sample.PidsMax,
		PidsPeak:             sample.PidsPeak,
		UtilizationPct:       sample.UtilizationPct,
		UtilizationBps:       sample.UtilizationBps,
		ForkFailuresMax:      sample.ForkFailuresMax,
		ForkFailuresMaxDelta: delta,
	}
	body, err := json.Marshal(fact)
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: cgroup pids was not recorded: %v\n", err)
		}
		return
	}

	s, err := store.Open(ctx, p.StorePath, !initialized, p.SessionOptions...)
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: cgroup pids was not recorded: %v\n", err)
		}
		return
	}
	cgroupPath := sample.CgroupPath
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		tx.SuppressNotify()
		_, err := tx.Append(event.Event{
			Kind:       CgroupPidsKind,
			ObjectType: "cgroup",
			ObjectID:   &cgroupPath,
			Payload:    body,
			At:         at,
		})
		return err
	})
	if closeErr := s.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: cgroup pids was not recorded: %v\n", err)
		}
		return
	}
	snap.lastCgroupPidsAt = at
	snap.hasCgroupBaseline = true
	snap.lastForkFailuresMax = sample.ForkFailuresMax
}
