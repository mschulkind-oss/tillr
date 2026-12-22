package originwatch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// Event is the public subset emitted by tillr-bridge origin-watch.
type Event struct {
	Kind string `json:"kind"`
	SHA  string `json:"sha"`
}

// Telemetry is one diagnostic fact to persist without treating it as a pass trigger.
type Telemetry struct {
	Kind    string
	Entry   string
	Prefix  string
	Exit    int
	Stderr  string
	Payload map[string]any
}

// Options configures supervision. Since and ResolveBranch are re-evaluated at
// every restart so a recovered watcher is seeded from the live local trunk.
type Options struct {
	Root          string
	BridgeBin     string
	Watchers      []settings.OriginWatch
	Since         func(context.Context) (string, error)
	ResolveBranch func(context.Context, string) (string, error)
	Wake          func()
	Record        func(context.Context, Telemetry)
	Report        func(string, ...any)
	Backoff       func(int) time.Duration
}

// Supervisor owns one child per configured entry and the shared coalescing state.
type Supervisor struct {
	opts   Options
	bin    string
	cancel context.CancelFunc
	done   chan struct{}
	wg     sync.WaitGroup
	mu     sync.Mutex
	closed bool
	cmds   map[string]*exec.Cmd
	PendingMachine
}

type contextKey struct{}

// WithContext makes a supervisor visible to pass and idle wiring without adding
// a field or mutex to drain.Loop.
func WithContext(ctx context.Context, s *Supervisor) context.Context {
	return context.WithValue(ctx, contextKey{}, s)
}

// FromContext returns the active origin watcher supervisor, if configured.
func FromContext(ctx context.Context) *Supervisor {
	s, _ := ctx.Value(contextKey{}).(*Supervisor)
	return s
}

// Start validates the binary and starts one supervised child process group per watcher.
func Start(ctx context.Context, opts Options) (*Supervisor, error) {
	if len(opts.Watchers) == 0 {
		return nil, nil
	}
	bin := resolveBridgeBin(opts.BridgeBin)
	if bin == "" {
		return nil, errors.New("originwatch: tillr-bridge binary not found")
	}
	if opts.Since == nil {
		return nil, errors.New("originwatch: missing local trunk resolver")
	}
	if opts.Backoff == nil {
		opts.Backoff = DefaultBackoff
	}
	runCtx, cancel := context.WithCancel(ctx)
	s := &Supervisor{opts: opts, bin: bin, cancel: cancel, done: make(chan struct{}), cmds: make(map[string]*exec.Cmd)}
	for _, watch := range opts.Watchers {
		watch := watch
		s.wg.Add(1)
		go s.runWatcher(runCtx, watch)
	}
	go func() {
		s.wg.Wait()
		close(s.done)
	}()
	return s, nil
}

func (s *Supervisor) runWatcher(ctx context.Context, watch settings.OriginWatch) {
	defer s.wg.Done()
	failures := 0
	for ctx.Err() == nil {
		since, err := s.opts.Since(ctx)
		if err != nil {
			failures++
			s.recordExit(ctx, watch.Name, -1, err.Error())
			if !sleep(ctx, s.opts.Backoff(failures)) {
				return
			}
			continue
		}
		args, err := s.args(ctx, watch, since)
		if err != nil {
			failures++
			s.recordExit(ctx, watch.Name, -1, err.Error())
			if !sleep(ctx, s.opts.Backoff(failures)) {
				return
			}
			continue
		}
		cmd := exec.Command(s.bin, append([]string{"origin-watch"}, args...)...)
		cmd.Dir = s.opts.Root
		subprocenv.Tool(nil).Apply(cmd)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		stdout, stdoutWriter := io.Pipe()
		cmd.Stdout = stdoutWriter
		var stderr boundedTail
		cmd.Stderr = &stderr
		s.mu.Lock()
		if s.closed || ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		startErr := cmd.Start()
		if startErr == nil {
			s.cmds[watch.Name] = cmd
		}
		s.mu.Unlock()
		if startErr != nil {
			failures++
			s.recordExit(ctx, watch.Name, -1, startErr.Error())
			if !sleep(ctx, s.opts.Backoff(failures)) {
				return
			}
			continue
		}
		scanDone := make(chan struct{})
		go func() {
			s.scan(ctx, watch.Name, stdout)
			close(scanDone)
		}()
		waitErr := cmd.Wait()
		_ = stdoutWriter.Close()
		<-scanDone
		s.mu.Lock()
		delete(s.cmds, watch.Name)
		s.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		failures++
		code := exitCode(waitErr)
		tail := stderr.String()
		if tail == "" && waitErr != nil {
			tail = waitErr.Error()
		}
		s.recordExit(ctx, watch.Name, code, tail)
		if !sleep(ctx, s.opts.Backoff(failures)) {
			return
		}
	}
}

func (s *Supervisor) args(ctx context.Context, watch settings.OriginWatch, since string) ([]string, error) {
	branch := watch.Branch
	if s.opts.ResolveBranch != nil && branch == "" {
		var err error
		branch, err = s.opts.ResolveBranch(ctx, watch.Name)
		if err != nil {
			return nil, err
		}
	}
	args := []string{"--mode", watch.Mode, "--branch", branch, "--since-sha", since}
	if watch.Mode == "gh-poll" {
		args = append(args, "--owner", watch.Owner, "--repo", watch.Repo, "--interval", watch.Interval.String())
	} else {
		args = append(args, "--adapter-cmd", watch.Adapter[0])
		for _, arg := range watch.Adapter[1:] {
			args = append(args, "--adapter-arg", arg)
		}
	}
	return args, nil
}

func (s *Supervisor) scan(ctx context.Context, entry string, r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 64*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil || ev.Kind != "origin.pushed" {
			s.record(ctx, Telemetry{Kind: "drain.origin-watch-line-skipped", Entry: entry, Prefix: prefix(string(line))})
			continue
		}
		s.Pushed(entry, ev.SHA)
	}
	if err := scanner.Err(); err != nil {
		s.record(ctx, Telemetry{Kind: "drain.origin-watch-line-skipped", Entry: entry, Prefix: prefix(err.Error())})
	}
}

// Pushed records a valid watcher event and wakes the loop immediately.
func (s *Supervisor) Pushed(entry, sha string) {
	s.PendingMachine.Event(entry, sha)
	if s.opts.Wake != nil {
		s.opts.Wake()
	}
}

func (s *Supervisor) recordExit(ctx context.Context, entry string, code int, stderr string) {
	s.record(ctx, Telemetry{Kind: "drain.origin-watch-exited", Entry: entry, Exit: code, Stderr: stderr})
}

func (s *Supervisor) record(ctx context.Context, tel Telemetry) {
	if s.opts.Record != nil {
		s.opts.Record(ctx, tel)
	}
}

// Close terminates every child process group and joins all restart loops.
func (s *Supervisor) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		<-s.done
		return
	}
	s.closed = true
	s.cancel()
	cmds := make([]*exec.Cmd, 0, len(s.cmds))
	for _, cmd := range s.cmds {
		cmds = append(cmds, cmd)
	}
	s.mu.Unlock()
	for _, cmd := range cmds {
		if cmd.Process != nil {
			_ = procgroup.Signal(cmd.Process.Pid, syscall.SIGTERM)
		}
	}
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		for _, cmd := range cmds {
			if cmd.Process != nil {
				_ = procgroup.Kill(cmd.Process.Pid)
			}
		}
		<-s.done
	}
	// The watcher may have exited promptly while a descendant is still winding
	// down. A final group kill is harmless for an empty group and makes Close's
	// return a process-group teardown boundary, not merely a parent-process join.
	for _, cmd := range cmds {
		if cmd.Process != nil {
			_ = procgroup.Kill(cmd.Process.Pid)
			waitProcessGroupGone(cmd.Process.Pid, 5*time.Second)
		}
	}
}

func waitProcessGroupGone(pgid int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := procgroup.Signal(pgid, 0); err != nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

type boundedTail struct {
	mu sync.Mutex
	b  []byte
}

func (w *boundedTail) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.b = append(w.b, p...)
	if len(w.b) > 2048 {
		w.b = append([]byte(nil), w.b[len(w.b)-2048:]...)
	}
	return len(p), nil
}
func (w *boundedTail) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(bytes.TrimSpace(w.b))
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func prefix(s string) string {
	if len(s) > 512 {
		return s[:512]
	}
	return s
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func resolveBridgeBin(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "tillr-bridge")
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	if p, err := exec.LookPath("tillr-bridge"); err == nil {
		return p
	}
	return ""
}
