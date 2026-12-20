package run

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// ActivityKind is appended by a live run's face when it observes the run doing work. The
// drain reads it to re-arm drain.run-committed, so a committed worker running a long
// verification is not reported as a run that stopped ending.
const ActivityKind = "run.activity"

const (
	// ActivityRecordStep is the least time between two run.activity appends.
	ActivityRecordStep = time.Minute
	// activitySampleInterval is how often the harness's process group is sampled.
	activitySampleInterval = 15 * time.Second
	// activityMinTicks is the CPU growth, in clock ticks (100 per CPU-second), that
	// counts as activity between two samples of the same processes.
	activityMinTicks = 10
)

// activityRecorder watches a run's output files and its harness process group, and
// records the newest time it saw the run working.
type activityRecorder struct {
	logPath, errPath string
	logSize, errSize int64
	sized            bool
	cpu              func() (string, error)
	procs            map[string]int64
	sampled          bool
	nextSample       time.Time
	lastObserved     time.Time
	recorded         time.Time
	lastAppend       time.Time
	appendAt         func(at time.Time) error
	// reportErr records one run.observation-error when process sampling fails; cpuErr
	// is the last message reported, so a repeated failure is recorded once.
	reportErr func(message string) error
	cpuErr    string
}

func newActivityRecorder(logPath, errPath string, cpu func() (string, error), appendAt func(at time.Time) error) *activityRecorder {
	return &activityRecorder{logPath: logPath, errPath: errPath, cpu: cpu, appendAt: appendAt}
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// observe stamps now when the output grew since the last tick, or when a process sample
// shows a new process or enough CPU growth in processes present in both samples. The first
// process sample and the first output size only establish a baseline.
func (a *activityRecorder) observe(now time.Time) {
	logSize, errSize := fileSize(a.logPath), fileSize(a.errPath)
	if a.sized && (logSize > a.logSize || errSize > a.errSize) {
		a.lastObserved = now
	}
	a.logSize, a.errSize, a.sized = logSize, errSize, true

	if !a.nextSample.IsZero() && now.Before(a.nextSample) {
		return
	}
	a.nextSample = now.Add(activitySampleInterval)
	raw, err := a.cpu()
	if err != nil {
		// The group is unreadable; output and progress still count and the run stays live.
		// The CPU baseline is dropped too, so the next readable sample only re-establishes
		// it and cannot count growth across the failed interval.
		a.procs, a.sampled = nil, false
		a.reportCPUError(err)
		return
	}
	a.cpuErr = ""
	cur := parseProcTicks(raw)
	if a.sampled {
		var grown int64
		for key, ticks := range cur {
			prev, ok := a.procs[key]
			if !ok {
				a.lastObserved = now
				continue
			}
			if ticks > prev {
				grown += ticks - prev
			}
		}
		if grown >= activityMinTicks {
			a.lastObserved = now
		}
	}
	a.procs, a.sampled = cur, true
}

// reportCPUError appends one run.observation-error for a run of identical failures. A
// failed append is retried on the next sample.
func (a *activityRecorder) reportCPUError(err error) {
	if a.reportErr == nil {
		return
	}
	message := "process sampling: " + err.Error()
	if message == a.cpuErr {
		return
	}
	if appendErr := a.reportErr(message); appendErr != nil {
		return
	}
	a.cpuErr = message
}

// flush appends the newest observed activity unless one was recorded less than
// ActivityRecordStep ago. A failed append is retried on the next tick.
func (a *activityRecorder) flush(now time.Time) {
	if a.lastObserved.IsZero() || !a.lastObserved.After(a.recorded) {
		return
	}
	if !a.lastAppend.IsZero() && now.Sub(a.lastAppend) < ActivityRecordStep {
		return
	}
	if err := a.appendAt(a.lastObserved); err != nil {
		return
	}
	a.recorded = a.lastObserved
	a.lastAppend = now
}

// parseProcTicks reads the "pid:starttime:utime:stime:cutime:cstime;" list that groupCPU
// returns, keyed by pid and start time, with each process's total clock ticks.
func parseProcTicks(raw string) map[string]int64 {
	out := map[string]int64{}
	for _, rec := range strings.Split(raw, ";") {
		fields := strings.Split(rec, ":")
		if len(fields) != 6 {
			continue
		}
		var total int64
		for _, f := range fields[2:] {
			n, err := strconv.ParseInt(f, 10, 64)
			if err != nil {
				total = -1
				break
			}
			total += n
		}
		if total < 0 {
			continue
		}
		out[fields[0]+":"+fields[1]] = total
	}
	return out
}

// observeActivity runs once per wait-loop tick. Errors are not run failures: a run stays
// live, and the record is attempted again on a later tick.
func (m *settledMonitor) observeActivity(now time.Time) {
	if m.recorder == nil {
		return
	}
	m.recorder.observe(now)
	m.recorder.flush(now)
}
