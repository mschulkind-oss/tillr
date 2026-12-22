package gatespans

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/stallwatch"
)

// replayCheckGroupGrace bounds how long a replay's process group may take to exit
// after it is signalled, as heavyrun.CheckGroupGrace does for unsupervised checks.
const replayCheckGroupGrace = 5 * time.Second

// ReplayStallError reports a scoped replay child whose process group made no output
// and no CPU progress for stallwatch.SilentSamples consecutive samples, and was killed.
// It is a judgement that the replay could not run to completion, never a red verdict.
type ReplayStallError struct {
	Command string
	Silent  int
}

func (e *ReplayStallError) Error() string {
	return fmt.Sprintf("replay stalled: %s made no output or CPU progress for %d consecutive samples; its process group was killed",
		e.Command, e.Silent)
}

// replayStall returns the stall error carried by err, or nil when err is not a stall.
func replayStall(err error) error {
	var stall *ReplayStallError
	if errors.As(err, &stall) {
		return stall
	}
	return nil
}

// runSupervisedGroupStarted starts cmd in its own process group under the gate's stall
// rule (stallwatch) and reports the pid through started. Output goes to cmd's writers
// and to a sampled log; a sampling error is written to notes and disables only the
// stall kill for this run. Context cancellation signals the whole group, and the
// group is ended before return. No elapsed-time limit is applied here.
func runSupervisedGroupStarted(ctx context.Context, cmd *exec.Cmd, started func(pid int), notes io.Writer) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := procgroup.Signal(cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err != nil {
			return cmd.Process.Signal(syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = replayCheckGroupGrace

	log, err := os.CreateTemp("", "replay-supervised-*.log")
	if err != nil {
		return err
	}
	defer func() {
		log.Close()
		os.Remove(log.Name())
	}()
	if cmd.Stdout != nil {
		cmd.Stdout = io.MultiWriter(cmd.Stdout, log)
	} else {
		cmd.Stdout = log
	}
	if cmd.Stderr != nil {
		cmd.Stderr = io.MultiWriter(cmd.Stderr, log)
	} else {
		cmd.Stderr = log
	}

	// StartAccountedCommand starts cmd, as the gate's launch does, and returns its sampler.
	sample, cpu, err := stallwatch.StartAccountedCommand(cmd, stallwatch.DefaultDetector)
	if cpu != nil {
		defer cpu.Close()
	}
	if err != nil {
		return err
	}
	pid := cmd.Process.Pid
	if started != nil {
		started(pid)
	}
	runErr, state := stallwatch.Watch(cmd, log, replaySupervisedSources(ctx, sample))
	endReplayProcessGroup(pid)
	if state.Unavailable != "" && notes != nil {
		fmt.Fprintln(notes, state.Unavailable)
	}
	if state.SilentSamples >= stallwatch.SilentSamples {
		return &ReplayStallError{Command: strings.Join(cmd.Args, " "), Silent: state.SilentSamples}
	}
	return runErr
}

// replaySupervisedSources builds the watch sources for a supervised replay group. Tests
// replace it to shorten the sampling cadence; production uses the stall rule's defaults.
var replaySupervisedSources = func(ctx context.Context, sample func(int, *os.File) (stallwatch.Sample, error)) *stallwatch.Sources {
	return stallwatch.SourcesFor(&stallwatch.Sources{Context: ctx, Sample: sample})
}

// endReplayProcessGroup kills every process left in group pgid and waits, up to
// replayCheckGroupGrace, until none is left.
func endReplayProcessGroup(pgid int) {
	if pgid <= 0 {
		return
	}
	_ = procgroup.Signal(pgid, syscall.SIGKILL)
	deadline := time.Now().Add(replayCheckGroupGrace)
	for time.Now().Before(deadline) {
		if err := procgroup.Signal(pgid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
