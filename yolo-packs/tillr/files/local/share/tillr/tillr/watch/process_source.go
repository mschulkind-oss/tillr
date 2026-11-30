package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ProcessProjection is the reads.projections name that exposes process.alive
// and process.pid for a process source.
const ProcessProjection = "process"

// Process source polling bounds: poll_every defaults to 2s and anything under
// 500ms is refused when the rule loads.
const (
	DefaultProcessPollEvery = 2 * time.Second
	MinProcessPollEvery     = 500 * time.Millisecond
)

const maxProcessObservations = 256

// procIdentity is the process a ProcessSource is tracking: its PID plus the
// kernel start time, which tells a PID's original process from a newer one
// that reused the number.
type procIdentity struct {
	Pid   int    `json:"pid"`
	Start string `json:"start"`
	Alive bool   `json:"alive"`
	Known bool   `json:"known"`
}

// ProcessSource observes one process by `pid`, `pid_file` or an fcntl
// `lock_file` for `[rule.source] type = "process"`. Each change between alive
// and exited is a `process.alive` or `process.exited` observation. The tracked
// identity is persisted in the cursor's Extra, so a PID reused by a newer
// process while nobody was watching still reports `process.exited`.
type ProcessSource struct {
	pid      int
	pidFile  string
	lockFile string
	every    time.Duration

	// startTime answers a process's kernel start-time identity and whether the
	// process is running; tests replace it to simulate PID reuse.
	startTime func(pid int) (string, bool)
	// lockHolder answers the PID holding an fcntl lock on a file.
	lockHolder func(path string) (int, bool, error)

	mu          sync.Mutex
	initialized bool
	seq         int64
	state       procIdentity
	records     []Observation
}

// NewProcessSource builds a source for `[rule.source] type = "process"`;
// relative pid_file and lock_file paths resolve against root.
func NewProcessSource(root string, cfg map[string]any) (*ProcessSource, error) {
	s := &ProcessSource{every: DefaultProcessPollEvery, startTime: kernelStartTime, lockHolder: fcntlLockHolder}
	if n, ok := cfg["pid"].(int64); ok {
		s.pid = int(n)
	}
	for key, dst := range map[string]*string{"pid_file": &s.pidFile, "lock_file": &s.lockFile} {
		if p, _ := cfg[key].(string); p != "" {
			if !filepath.IsAbs(p) && root != "" {
				p = filepath.Join(root, p)
			}
			*dst = filepath.Clean(p)
		}
	}
	if s.pid == 0 && s.pidFile == "" && s.lockFile == "" {
		return nil, fmt.Errorf("pid: a process source names one of pid, pid_file or lock_file")
	}
	if text, ok := cfg["poll_every"].(string); ok {
		d, err := time.ParseDuration(text)
		if err != nil {
			return nil, fmt.Errorf("poll_every: %w", err)
		}
		if d < MinProcessPollEvery {
			return nil, fmt.Errorf("poll_every: %s is below the %s minimum", d, MinProcessPollEvery)
		}
		s.every = d
	}
	return s, nil
}

func (s *ProcessSource) dynamic() bool { return s.pid == 0 }

// NotReady reports a missing pid_file or lock_file.
func (s *ProcessSource) NotReady() string {
	for _, p := range []string{s.pidFile, s.lockFile} {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			if os.IsNotExist(err) {
				return "source not ready: missing " + p
			}
			return "source not ready: " + err.Error()
		}
	}
	return ""
}

// WatchTargets names the pid_file or lock_file and the poll interval.
func (s *ProcessSource) WatchTargets() ([]string, time.Duration) {
	var paths []string
	for _, p := range []string{s.pidFile, s.lockFile} {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, s.every
}

// Project exposes process.alive and process.pid for the process projection.
func (s *ProcessSource) Project(_ context.Context, names []string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.initialized {
		s.scan(time.Now())
	}
	out := map[string]any{}
	for _, n := range names {
		if n == ProcessProjection {
			out["process.alive"] = s.state.Alive
			out["process.pid"] = int64(s.state.Pid)
		}
	}
	return out, nil
}

// BeginPass checks the process once for the pass, resuming from the persisted
// identity when another process moved the cursor.
func (s *ProcessSource) BeginPass(restored SourceCursor, has bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if has && (!s.initialized || restored.Seq != s.seq) {
		s.initialized = true
		s.seq = restored.Seq
		s.records = nil
		s.state = procIdentity{}
		if restored.Extra != "" {
			var id procIdentity
			if json.Unmarshal([]byte(restored.Extra), &id) == nil {
				s.state = id
			}
		}
	}
	s.scan(now)
}

// PassCursor answers the cursor as of the latest scan.
func (s *ProcessSource) PassCursor() SourceCursor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursorLocked()
}

func (s *ProcessSource) cursorLocked() SourceCursor {
	raw, _ := json.Marshal(s.state)
	return SourceCursor{Epoch: 1, Seq: s.seq, Extra: string(raw)}
}

// ReadWindow returns the retained transition observations.
func (s *ProcessSource) ReadWindow(_ context.Context, _ int64, kinds []string) ([]Observation, SourceCursor, SkippedLines, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.initialized {
		s.scan(time.Now())
	}
	var out []Observation
	for _, o := range s.records {
		if len(kinds) == 0 || containsString(kinds, o.Kind) {
			out = append(out, o)
		}
	}
	return out, s.cursorLocked(), 0, nil
}

// resolve answers the PID the source currently names, if any.
func (s *ProcessSource) resolve() (int, bool) {
	switch {
	case s.pid != 0:
		return s.pid, true
	case s.pidFile != "":
		raw, err := os.ReadFile(s.pidFile)
		if err != nil {
			return 0, false
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || n <= 0 {
			return 0, false
		}
		return n, true
	default:
		pid, held, err := s.lockHolder(s.lockFile)
		if err != nil || !held {
			return 0, false
		}
		return pid, true
	}
}

func (s *ProcessSource) emit(kind string, id procIdentity, reason string, now time.Time) {
	s.seq++
	fields := map[string]any{"pid": int64(id.Pid), "start_time": id.Start}
	if reason != "" {
		fields["reason"] = reason
	}
	s.records = append(s.records, Observation{Seq: s.seq, TS: now.UnixMilli(), Kind: kind, Fields: fields})
	if over := len(s.records) - maxProcessObservations; over > 0 {
		s.records = s.records[over:]
	}
}

// scan compares the process against the tracked identity. The first scan with
// no identity is the baseline and reports nothing. Callers hold mu.
func (s *ProcessSource) scan(now time.Time) {
	s.initialized = true
	pid, resolved := s.resolve()
	var start string
	alive := false
	if resolved {
		start, alive = s.startTime(pid)
	}
	old := s.state
	if !old.Known {
		s.state = procIdentity{Pid: pid, Start: start, Alive: alive, Known: true}
		return
	}
	same := resolved && alive && pid == old.Pid && start == old.Start
	if old.Alive {
		if same {
			return
		}
		reason := "exited"
		if resolved && alive && pid == old.Pid {
			reason = "pid-reused"
		}
		s.emit("process.exited", old, reason, now)
		old.Alive = false
		s.state = old
	}
	if !s.dynamic() || !alive {
		if s.dynamic() && resolved {
			s.state.Pid = pid
		}
		return
	}
	// A pid_file or lock_file now names a running process: track it.
	s.state = procIdentity{Pid: pid, Start: start, Alive: true, Known: true}
	s.emit("process.alive", s.state, "", now)
}

// kernelStartTime answers the kernel start-time identity of a running
// process: /proc/<pid>/stat's starttime on Linux, `ps -o lstart=` elsewhere.
// A zombie counts as exited.
func kernelStartTime(pid int) (string, bool) {
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err == nil {
			return parseProcStat(string(raw))
		}
		if _, statErr := os.Stat("/proc/self/stat"); statErr == nil {
			return "", false // /proc works, so the process is gone
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	start := strings.Join(strings.Fields(string(out)), " ")
	if err != nil || start == "" {
		return "", false
	}
	return start, true
}

// parseProcStat reads the start time from a /proc/<pid>/stat line: the 22nd
// field, counted after the command name, which may itself hold spaces and
// parentheses.
func parseProcStat(line string) (string, bool) {
	i := strings.LastIndexByte(line, ')')
	if i < 0 {
		return "", false
	}
	fields := strings.Fields(line[i+1:])
	if len(fields) < 20 {
		return "", false
	}
	if state := fields[0]; state == "Z" || state == "X" {
		return "", false
	}
	return fields[19], true
}

// fcntlLockHolder asks the kernel (F_GETLK) which process holds a POSIX
// record lock on path. A lock the calling process holds itself is not
// reported, as fcntl defines.
func fcntlLockHolder(path string) (int, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil {
		return 0, false, err
	}
	if lk.Type == syscall.F_UNLCK {
		return 0, false, nil
	}
	return int(lk.Pid), true, nil
}
