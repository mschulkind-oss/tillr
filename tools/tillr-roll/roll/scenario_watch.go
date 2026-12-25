package roll

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/stallwatch"
)

// Backend calls can make real progress without changing the local process tree
// or Go test output. Keep a generous, hang-only silence budget aligned with the
// nine-minute per-case guard, and above the fifteen-minute minimum for such
// operational waits.
const scenarioSilentSamples = 15 * 60

type scenarioWatchState struct {
	stallwatch.State
}

func (s scenarioWatchState) Stalled() bool {
	return s.SilentSamples >= scenarioSilentSamples
}

// runScenarioCommand runs the suite with Go's suite alarm disabled. A quiet
// scenario is allowed to outlive the shared gate's one-minute watchdog, while a
// full fifteen minutes without output or process CPU progress still refuses it.
func runScenarioCommand(args []string, opts RunOpts, work string, sources *stallwatch.Sources, deps *Deps) (CmdResult, scenarioWatchState, error) {
	if len(args) == 0 {
		return CmdResult{}, scenarioWatchState{}, errors.New("scenario command: empty command")
	}
	if work == "" {
		work = os.TempDir()
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return CmdResult{}, scenarioWatchState{}, fmt.Errorf("scenario command work directory: %w", err)
	}
	logPath := filepath.Join(work, "scenario-suite.log")
	log, err := os.Create(logPath)
	if err != nil {
		return CmdResult{}, scenarioWatchState{}, fmt.Errorf("scenario command log: %w", err)
	}
	defer log.Close()

	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = opts.Dir
	cmd.Env = opts.Env
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	sample, closer, err := stallwatch.StartAccountedCommand(cmd, stallwatch.DefaultDetector)
	if err != nil {
		return CmdResult{}, scenarioWatchState{}, fmt.Errorf("start scenario watchdog: %w", err)
	}
	if closer != nil {
		defer closer.Close()
	}
	watch := stallwatch.SourcesFor(sources)
	watch.SilentSamples = scenarioSilentSamples
	if watch.Sample == nil {
		watch.Sample = sample
	}
	observe := watch.Sample
	watch.Sample = func(pid int, watchedLog *os.File) (stallwatch.Sample, error) {
		reading, sampleErr := observe(pid, watchedLog)
		if sampleErr != nil {
			// Losing process accounting must refuse the roll rather than leaving
			// it with no stall detector for an unbounded amount of time.
			procgroup.Signal(pid, syscall.SIGKILL)
		}
		return reading, sampleErr
	}
	watchErr, state := stallwatch.Watch(cmd, log, watch)
	if err := log.Sync(); err != nil {
		return CmdResult{}, scenarioWatchState{State: state}, fmt.Errorf("flush scenario command log: %w", err)
	}
	body, err := os.ReadFile(logPath)
	if err != nil {
		return CmdResult{}, scenarioWatchState{State: state}, fmt.Errorf("read scenario command log: %w", err)
	}
	result := CmdResult{Stdout: string(body)}
	if len(body) > 0 && deps != nil && !opts.DiscardStdout {
		_, _ = io.WriteString(deps.stdout(), result.Stdout)
		_ = flushWriter(deps.stdout())
	}
	observed := scenarioWatchState{State: state}
	if watchErr != nil {
		var exitErr *exec.ExitError
		if errors.As(watchErr, &exitErr) {
			return result, observed, &ExitError{
				Cause:    watchErr,
				ExitCode: exitErr.ExitCode(),
				Stdout:   result.Stdout,
			}
		}
		return result, observed, watchErr
	}
	if state.Unavailable != "" {
		return result, observed, errors.New(state.Unavailable)
	}
	return result, observed, nil
}
