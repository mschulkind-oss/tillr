// Package stallwatch is the single definition of the stall rule: a child process
// group is progressing while its output grows, its CPU accounting changes, or its
// CPU time grows; sixty consecutive silent samples at one-second cadence mark it
// stalled. The gate (tools/tillr-gate) and the drain (tools/tillr-drain) both call
// this package, so the rule cannot drift between them.
package stallwatch

import (
	"io"
	"os"
	"os/exec"
)

// SampleInterval is the sampling cadence; SilentSamples is the stall threshold.
const (
	SampleInterval = WatchdogSampleInterval
	SilentSamples  = WatchdogSilentSamples
)

const (
	DetectorProcessAccounting = StallDetectorProcessAccounting
	DetectorTaskClock         = StallDetectorTaskClock
	DetectorCgroupV2          = StallDetectorCgroupV2
	DefaultDetector           = DefaultStallDetector
	DetectorEnv               = stallDetectorEnv
)

// Sources, Sample and State are the rule's inputs and state, exported for callers.
type (
	Sources = watchSources
	Sample  = watchSample
	State   = watchdogState
)

// Observe folds one sample into the state and reports whether the group is stalled.
func (s *State) Observe(sample Sample, err error) bool {
	return s.observe(sample, err, 0)
}

// ResolveDetector returns the detector named explicitly, or from the environment, or the default.
func ResolveDetector(explicit string) (string, error) {
	return resolveStallDetector(explicit)
}

// Watch waits for cmd (already started) while sampling it under the stall rule.
func Watch(cmd *exec.Cmd, log *os.File, sources *Sources) (error, State) {
	return watchCommand(cmd, log, sources)
}

// StartAccountedCommand starts cmd and returns the sampler for its CPU accounting.
func StartAccountedCommand(cmd *exec.Cmd, detector string) (func(int, *os.File) (Sample, error), io.Closer, error) {
	return startAccountedCommand(cmd, detector)
}

// AccountingContinuity wraps a sampler so that decreasing CPU accounting is an error.
func AccountingContinuity(sample func(int, *os.File) (Sample, error)) func(int, *os.File) (Sample, error) {
	return accountingContinuity(sample)
}

// ClockSampler reads an inherited kernel task-clock counter when configured.
func ClockSampler(counter io.Reader, unavailable error) func(int, *os.File) (Sample, error) {
	return clockSampler(counter, unavailable)
}

// SampleOutput reads the output size and last line of a check's log.
func SampleOutput(log *os.File, cpuNS uint64, cpuError error) (Sample, error) {
	return sampleOutput(log, cpuNS, cpuError)
}

// RealWatchSources returns sources with the real one-second ticker and exec command.
func RealWatchSources() *Sources { return realWatchSources() }

// SourcesFor fills unset fields of watchdog with the real defaults.
func SourcesFor(watchdog *Sources) *Sources { return sourcesFor(watchdog) }
