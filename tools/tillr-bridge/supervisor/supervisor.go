// Package supervisor executes tracker adapter subprocesses with process-group
// isolation, env_refs-only credential forwarding, bounded stdout/watch-line I/O,
// and SIGTERM-then-SIGKILL timeout termination (D-ETB2).
package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr/procgroup"
)

const (
	// MaxUnaryStdoutBytes is the 4 MiB stdout cap for unary adapter operations.
	MaxUnaryStdoutBytes = 4 * 1024 * 1024
	// MaxWatchLineBytes is the 1 MiB per-line cap for NDJSON watch streams.
	MaxWatchLineBytes = 1024 * 1024
	// MaxStderrBytes bounds diagnostic stderr capture.
	MaxStderrBytes = 256 * 1024

	// DefaultUnaryTimeout is the default unary wall timeout (30s).
	DefaultUnaryTimeout = 30 * time.Second
	// DefaultWatchSilenceTimeout is the default watch silence timeout (180s).
	DefaultWatchSilenceTimeout = 180 * time.Second
	// DefaultKillGracePeriod is the 5s grace period between SIGTERM and SIGKILL.
	DefaultKillGracePeriod = 5 * time.Second
)

var (
	ErrTimeout                = errors.New("supervisor: adapter unary timeout exceeded")
	ErrWatchSilenceTimeout    = errors.New("supervisor: adapter watch silence timeout exceeded")
	ErrStdoutLimitExceeded    = errors.New("supervisor: adapter stdout exceeded 4 MiB limit")
	ErrWatchLineLimitExceeded = errors.New("supervisor: adapter watch line exceeded 1 MiB limit")
	ErrInvalidEnvelope        = errors.New("supervisor: adapter returned invalid envelope")
)

// AdapterExitError is returned when an adapter exits with a non-zero exit code.
type AdapterExitError struct {
	ExitCode int
	Err      contract.AdapterError
	HasErr   bool
	Stderr   string
}

func (e *AdapterExitError) Error() string {
	cls := contract.ClassifyExit(e.ExitCode)
	if e.HasErr {
		return fmt.Sprintf("adapter exited %d (%s): %s: %s", e.ExitCode, cls.Name, e.Err.Code, e.Err.Message)
	}
	if s := strings.TrimSpace(e.Stderr); s != "" {
		return fmt.Sprintf("adapter exited %d (%s): %s", e.ExitCode, cls.Name, s)
	}
	return fmt.Sprintf("adapter exited %d (%s)", e.ExitCode, cls.Name)
}

// Config configures one supervised adapter invocation.
type Config struct {
	Argv                []string
	WorkDir             string
	EnvRefs             []string
	UnaryTimeout        time.Duration
	WatchSilenceTimeout time.Duration
	KillGracePeriod     time.Duration
	MaxUnaryStdoutBytes int
	MaxWatchLineBytes   int
	LookupEnv           func(string) (string, bool)
}

// Supervisor runs adapter subprocesses under D-ETB2 process hygiene rules.
type Supervisor struct {
	cfg Config
}

// New constructs a Supervisor with defaults applied for zero-valued bounds.
func New(cfg Config) (*Supervisor, error) {
	if len(cfg.Argv) == 0 || strings.TrimSpace(cfg.Argv[0]) == "" {
		return nil, errors.New("supervisor: adapter argv must be non-empty")
	}
	if cfg.UnaryTimeout <= 0 {
		cfg.UnaryTimeout = DefaultUnaryTimeout
	}
	if cfg.WatchSilenceTimeout <= 0 {
		cfg.WatchSilenceTimeout = DefaultWatchSilenceTimeout
	}
	if cfg.KillGracePeriod <= 0 {
		cfg.KillGracePeriod = DefaultKillGracePeriod
	}
	if cfg.MaxUnaryStdoutBytes <= 0 {
		cfg.MaxUnaryStdoutBytes = MaxUnaryStdoutBytes
	}
	if cfg.MaxWatchLineBytes <= 0 {
		cfg.MaxWatchLineBytes = MaxWatchLineBytes
	}
	if cfg.LookupEnv == nil {
		cfg.LookupEnv = os.LookupEnv
	}
	return &Supervisor{cfg: cfg}, nil
}

// safeBaseEnvVars are non-secret locale/path variables forwarded to adapter
// processes. Credentials and tracker tokens are forwarded only via env_refs.
var safeBaseEnvVars = []string{
	"PATH",
	"HOME",
	"TMPDIR",
	"LANG",
	"LC_ALL",
	"TZ",
	"USER",
	"LOGNAME",
	"TERM",
}

// BuildEnv constructs the isolated child environment containing only safe base
// variables and variables explicitly named in envRefs.
func BuildEnv(envRefs []string, lookup func(string) (string, bool)) []string {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	seen := make(map[string]bool, len(safeBaseEnvVars)+len(envRefs))
	env := make([]string, 0, len(safeBaseEnvVars)+len(envRefs))
	add := func(k string) {
		if k == "" || seen[k] {
			return
		}
		if v, ok := lookup(k); ok {
			seen[k] = true
			env = append(env, k+"="+v)
		}
	}
	for _, k := range safeBaseEnvVars {
		add(k)
	}
	for _, k := range envRefs {
		add(k)
	}
	return env
}

func readBoundedAndDrain(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return data, err
	}
	if int64(len(data)) == limit {
		_, _ = io.Copy(io.Discard, r)
	}
	return data, nil
}

// RunUnary executes a unary adapter operation (<adapter...> <op>), sends reqPayload
// wrapped in a record_version=1 envelope on stdin, closes stdin immediately, and
// decodes the expectedKind response envelope into respDst.
func (s *Supervisor) RunUnary(ctx context.Context, op, reqKind string, reqPayload any, respKind string, respDst any) error {
	reqBytes, err := contract.EncodeEnvelope(reqKind, reqPayload, contract.EnvelopeOptions{})
	if err != nil {
		return err
	}
	reqBytes = append(reqBytes, '\n')

	runCtx, cancel := context.WithTimeout(ctx, s.cfg.UnaryTimeout)
	defer cancel()

	args := append(append([]string{}, s.cfg.Argv[1:]...), op)
	cmd := exec.Command(s.cfg.Argv[0], args...)
	cmd.Dir = s.cfg.WorkDir
	cmd.Env = BuildEnv(s.cfg.EnvRefs, s.cfg.LookupEnv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = bytes.NewReader(reqBytes)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("supervisor: stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("supervisor: stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("supervisor: start %s %s: %w", s.cfg.Argv[0], op, err)
	}
	pgid := cmd.Process.Pid

	type readResult struct {
		data []byte
		err  error
	}
	stdoutCh := make(chan readResult, 1)
	stderrCh := make(chan readResult, 1)
	stdoutLimitCh := make(chan struct{}, 1)

	maxOut := int64(s.cfg.MaxUnaryStdoutBytes)
	go func() {
		data, rerr := io.ReadAll(io.LimitReader(stdoutPipe, maxOut+1))
		if int64(len(data)) > maxOut {
			select {
			case stdoutLimitCh <- struct{}{}:
			default:
			}
			_, _ = io.Copy(io.Discard, stdoutPipe)
		}
		stdoutCh <- readResult{data: data, err: rerr}
	}()
	go func() {
		data, rerr := readBoundedAndDrain(stderrPipe, MaxStderrBytes)
		stderrCh <- readResult{data: data, err: rerr}
	}()

	waitCh := make(chan error, 1)
	go func() {
		// Wait for pipes to drain or close before cmd.Wait.
		outRes := <-stdoutCh
		errRes := <-stderrCh
		werr := cmd.Wait()
		// Re-publish pipe results for the caller.
		stdoutCh <- outRes
		stderrCh <- errRes
		waitCh <- werr
	}()

	select {
	case werr := <-waitCh:
		outRes := <-stdoutCh
		errRes := <-stderrCh
		if len(outRes.data) > s.cfg.MaxUnaryStdoutBytes {
			return ErrStdoutLimitExceeded
		}
		if outRes.err != nil && werr == nil {
			return fmt.Errorf("supervisor: read stdout: %w", outRes.err)
		}
		return handleUnaryExit(werr, outRes.data, errRes.data, respKind, respDst)
	case <-stdoutLimitCh:
		terminateProcessGroup(pgid, s.cfg.KillGracePeriod, waitCh)
		<-stdoutCh
		<-stderrCh
		return ErrStdoutLimitExceeded
	case <-runCtx.Done():
		timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
		terminateProcessGroup(pgid, s.cfg.KillGracePeriod, waitCh)
		outRes := <-stdoutCh
		<-stderrCh
		if len(outRes.data) > s.cfg.MaxUnaryStdoutBytes {
			return ErrStdoutLimitExceeded
		}
		if timedOut {
			return ErrTimeout
		}
		return runCtx.Err()
	}
}

func handleUnaryExit(werr error, stdoutData, stderrData []byte, respKind string, respDst any) error {
	if werr == nil {
		trimmed := bytes.TrimSpace(stdoutData)
		if _, err := contract.DecodeEnvelope(trimmed, respKind, respDst); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidEnvelope, err)
		}
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(werr, &exitErr) {
		code := exitErr.ExitCode()
		aeErr := &AdapterExitError{
			ExitCode: code,
			Stderr:   string(stderrData),
		}
		if code == contract.ExitNegative {
			if ae, derr := contract.DecodeError(bytes.TrimSpace(stdoutData)); derr == nil {
				aeErr.Err = ae
				aeErr.HasErr = true
			}
		}
		return aeErr
	}
	return fmt.Errorf("supervisor: wait: %w", werr)
}

// RunWatch executes `<adapter...> watch`, writes ticket.adapter.watch-request on
// stdin and closes it, then streams NDJSON ticket.adapter.event lines up to
// MaxWatchLineBytes per line, enforcing WatchSilenceTimeout with SIGTERM then
// SIGKILL on the process group.
func (s *Supervisor) RunWatch(ctx context.Context, req contract.WatchRequest, onEvent func(contract.WatchEvent) error) error {
	reqBytes, err := contract.EncodeEnvelope(contract.KindWatchRequest, req, contract.EnvelopeOptions{})
	if err != nil {
		return err
	}
	reqBytes = append(reqBytes, '\n')

	args := append(append([]string{}, s.cfg.Argv[1:]...), contract.OpWatch)
	cmd := exec.Command(s.cfg.Argv[0], args...)
	cmd.Dir = s.cfg.WorkDir
	cmd.Env = BuildEnv(s.cfg.EnvRefs, s.cfg.LookupEnv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = bytes.NewReader(reqBytes)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("supervisor: stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("supervisor: stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("supervisor: start %s watch: %w", s.cfg.Argv[0], err)
	}
	pgid := cmd.Process.Pid

	stderrCh := make(chan []byte, 1)
	go func() {
		data, _ := readBoundedAndDrain(stderrPipe, MaxStderrBytes)
		stderrCh <- data
	}()

	type lineItem struct {
		line []byte
		err  error
	}
	lineCh := make(chan lineItem, 16)
	go func() {
		defer close(lineCh)
		reader := bufio.NewReaderSize(stdoutPipe, 64*1024)
		for {
			line, rerr := readBoundedLine(reader, s.cfg.MaxWatchLineBytes)
			if len(line) > 0 || rerr != nil {
				lineCh <- lineItem{line: line, err: rerr}
			}
			if rerr != nil {
				return
			}
		}
	}()

	silenceTimer := time.NewTimer(s.cfg.WatchSilenceTimeout)
	defer silenceTimer.Stop()

	var lastAdapterErr *contract.AdapterError

	waitAndDrain := func() error {
		for range lineCh {
		}
		stderrData := <-stderrCh
		werr := cmd.Wait()
		if werr == nil {
			return nil
		}
		var exitErr *exec.ExitError
		if errors.As(werr, &exitErr) {
			aeErr := &AdapterExitError{
				ExitCode: exitErr.ExitCode(),
				Stderr:   string(stderrData),
			}
			if exitErr.ExitCode() == contract.ExitNegative && lastAdapterErr != nil {
				aeErr.Err = *lastAdapterErr
				aeErr.HasErr = true
			}
			return aeErr
		}
		return werr
	}

	killGroup := func() {
		doneCh := make(chan error, 1)
		go func() {
			for range lineCh {
			}
			<-stderrCh
			doneCh <- cmd.Wait()
		}()
		terminateProcessGroup(pgid, s.cfg.KillGracePeriod, doneCh)
	}

	for {
		select {
		case <-ctx.Done():
			killGroup()
			return ctx.Err()
		case <-silenceTimer.C:
			killGroup()
			return ErrWatchSilenceTimeout
		case item, ok := <-lineCh:
			if !ok {
				return waitAndDrain()
			}
			if item.err != nil && !errors.Is(item.err, io.EOF) {
				if errors.Is(item.err, ErrWatchLineLimitExceeded) {
					killGroup()
					return ErrWatchLineLimitExceeded
				}
				killGroup()
				return fmt.Errorf("supervisor: read watch stream: %w", item.err)
			}
			trimmed := bytes.TrimSpace(item.line)
			if len(trimmed) > 0 {
				if !silenceTimer.Stop() {
					select {
					case <-silenceTimer.C:
					default:
					}
				}
				silenceTimer.Reset(s.cfg.WatchSilenceTimeout)

				var evt contract.WatchEvent
				if _, derr := contract.DecodeEnvelope(trimmed, contract.KindEvent, &evt); derr == nil {
					if onEvent != nil {
						if cbErr := onEvent(evt); cbErr != nil {
							killGroup()
							return cbErr
						}
					}
				} else if ae, aerr := contract.DecodeError(trimmed); aerr == nil {
					lastAdapterErr = &ae
				} else {
					killGroup()
					return fmt.Errorf("%w: %v", ErrInvalidEnvelope, derr)
				}
			}
			if errors.Is(item.err, io.EOF) {
				return waitAndDrain()
			}
		}
	}
}

func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		buf = append(buf, frag...)
		if len(buf) > maxBytes {
			return nil, ErrWatchLineLimitExceeded
		}
		if err == nil {
			return buf, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

func terminateProcessGroup(pgid int, grace time.Duration, waitCh <-chan error) {
	if pgid <= 0 {
		return
	}
	_ = procgroup.Signal(pgid, syscall.SIGTERM)
	if grace <= 0 {
		grace = DefaultKillGracePeriod
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	leaderDone := false
	for {
		if processGroupGone(pgid) {
			if !leaderDone {
				<-waitCh
			}
			return
		}
		var leaderWait <-chan error
		if !leaderDone {
			leaderWait = waitCh
		}
		select {
		case <-leaderWait:
			leaderDone = true
		case <-ticker.C:
		case <-timer.C:
			_ = procgroup.Kill(pgid)
			if !leaderDone {
				<-waitCh
			}
			return
		}
	}
}

func processGroupGone(pgid int) bool {
	return errors.Is(procgroup.Signal(pgid, 0), syscall.ESRCH)
}
