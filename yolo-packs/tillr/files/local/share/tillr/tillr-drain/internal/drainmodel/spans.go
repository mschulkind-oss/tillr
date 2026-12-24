package drainmodel

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

// Record layout constants for .tillr/loop.
const (
	// TillrDir is the repository's state directory.
	TillrDir = ".tillr"
	// LoopDirName is the directory under it that holds the loop's records.
	LoopDirName = "loop"
	// StepsFile is one run's step spans: one JSON object per line, in the order the steps
	// finished.
	StepsFile = "steps.jsonl"
)

// LoopDir is where the loop's records live. A configured Tier-2 scratch root
// isolates them under <scratch>/<repo-scope>/loop; otherwise the historical
// <root>/.tillr/loop path is preserved.
func LoopDir(root string) string { return settings.EffectiveLoopDir(root) }

// RunDir is one run's own record directory: <root>/.tillr/loop/<run-id>.
func RunDir(root, runID string) string { return filepath.Join(LoopDir(root), runID) }

// LoopResultFile names an applied loop's inclusive generation range.
// Zero endpoints identify a startup fault that allocated no generation.
func LoopResultFile(root, first, last string) string {
	if first == "" {
		first = "0"
	}
	if last == "" {
		last = "0"
	}
	return filepath.Join(LoopDir(root), "drain-"+first+"-"+last+".json")
}

// TraceLinePrefixes begin the lines of the opt-in trace (TILLR_SQLITE_TRACE=1) a tillr
// program writes on stderr.
var TraceLinePrefixes = [][]byte{[]byte("tillr-sqlite "), []byte("tillr-sqlite-stack "), []byte("tillr-git ")}

// TraceLinePrefixLen is the longest trace prefix.
var TraceLinePrefixLen = func() int {
	n := 0
	for _, prefix := range TraceLinePrefixes {
		n = max(n, len(prefix))
	}
	return n
}()

// IsTraceLine reports whether line begins with an opt-in trace prefix.
func IsTraceLine(line []byte) bool {
	for _, prefix := range TraceLinePrefixes {
		if bytes.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

// StderrTailBytes bounds how much of a step's stderr a span keeps. A step is free to print a
// whole test run; the design asks for a tail, which is what makes a failing step diagnosable
// without a second copy of a log the run already has.
const StderrTailBytes = 4096

// StepSpan is one step invocation as the loop observed it: the design's step-span row,
// written as one JSON object per line to <root>/.tillr/loop/<run-id>/steps.jsonl.
//
// The span is the observation and never the judgment. ExitCode is nil when the step never
// started — a program that is not installed made no exit, and 0 would read as a clean pass it
// never had — and StartedAtMS/FinishedAtMS are read from the wall clock rather than from the
// loop's injected clock: the span exists to say how long a step held the tick, which an
// injected clock (fixed in every test) cannot answer.
type StepSpan struct {
	// Step is the loop's own name for the step: run, gate, land, verdict or item-state.
	Step string `json:"step"`
	// Argv is the program and its words, exactly as executed.
	Argv []string `json:"argv"`
	// Cwd is the directory the step ran in.
	Cwd string `json:"cwd"`
	// StartedAtMS and FinishedAtMS are the step's bounds, in Unix milliseconds.
	StartedAtMS  int64 `json:"started_at_ms"`
	FinishedAtMS int64 `json:"finished_at_ms"`
	// ExitCode is the step's exit status, or null when the program could not be started.
	ExitCode *int `json:"exit_code"`
	// StderrTail is the end of what the step wrote on stderr, at most StderrTailBytes with
	// a leading ellipsis when more was dropped.
	StderrTail string `json:"stderr_tail"`
	// CPUTimeMS is the kernel-measured process-tree CPU time for this step in milliseconds.
	CPUTimeMS *int64 `json:"cpu_time_ms,omitempty"`
	// CPUSource identifies the measurement source (e.g., "process rusage").
	CPUSource string `json:"cpu_source,omitempty"`
	// Category is the rough activity category for this step: agent, build, pre-gate,
	// post-gate, or staging/git.
	Category string `json:"category,omitempty"`
	// QueueWaitMS is the time spent waiting in the gate semaphore before the step started.
	QueueWaitMS *int64 `json:"queue_wait_ms,omitempty"`
}

// appendStepSpan adds one span to a run's step file. It appends because one run's steps are
// written by both writers the design names — the drain's own ProcessSteps, and the adapters
// `tillr-loop` starts for the gate, the land and the verdict — into one file, one line per
// invocation, in the order the steps finished. The run's directory is created if the adapter
// has not written a record there yet.
func AppendStepSpan(root, runID string, span StepSpan) error {
	return AppendRunLine(root, runID, StepsFile, span)
}

func AppendRunLine(root, runID, name string, value any) error {
	dir := RunDir(root, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Externalf("creating the run's record directory %s: %v", dir, err)
	}
	line, err := json.Marshal(value)
	if err != nil {
		return Internalf("encoding the step span for %s: %v", runID, err)
	}
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return Externalf("opening the run's step file %s: %v", path, err)
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		file.Close()
		return Externalf("writing the step span to %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		return Externalf("closing the run's step file %s: %v", path, err)
	}
	return nil
}

// cwdOf is the directory a step ran in, as a span records it: the command's own directory
// where it names one, and this process's where the step inherits it.
func CwdOf(cmd *exec.Cmd) string {
	if cmd.Dir != "" {
		return cmd.Dir
	}
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	return dir
}

// exitCodeOf answers a finished command's exit code, and nil for one that never started. A
// program that is not installed, or a process the kernel refused, produced no exit status,
// and reporting 0 for it would be the missing-measurement-read-as-zero defect.
func ExitCodeOf(cmd *exec.Cmd) *int {
	if cmd.ProcessState == nil {
		return nil
	}
	code := cmd.ProcessState.ExitCode()
	return &code
}

// stderrTail is a bounded sink for one step's stderr: it keeps the last StderrTailBytes and
// drops what came before, so a chatty step cannot grow the loop's memory. The error a step
// fails with quotes the same tail the span records, so the two cannot disagree about what the
// step said.
//
// The tail is what the step said, not the store's and git's trace (traceLinePrefixes): with
// TILLR_SQLITE_TRACE=1 a step writes hundreds of trace lines for each line of its own, and on
// 2026-11-19 a landing's hold read "…x39e6df37c190})" — the cut end of a stack frame — with
// the lander's reason buried under the trace that followed it. Trace lines are left out of
// the tail; a step that runs with tracing on forwards them to the loop's stderr instead
// (sqliteTraceForwarder), where every other process's trace already is.
type StderrTail struct {
	buf []byte
	// Dropped is whether anything was cut from the front, and it is what the ellipsis in
	// the tail says: a tail that silently lost its beginning reads as the whole message.
	Dropped bool
	// line is the start of the current line while it is too short to say whether it is a
	// trace line; kept and trace record what it turned out to be, until its newline.
	line  []byte
	kept  bool
	trace bool
}

func (t *StderrTail) Write(p []byte) (int, error) {
	size := len(p)
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		complete := end >= 0
		if !complete {
			end = len(p)
		}
		t.lineBytes(p[:end])
		if !complete {
			break
		}
		if !t.kept && !t.trace {
			t.decide(true)
		}
		if t.kept {
			t.keep([]byte{'\n'})
		}
		t.line, t.kept, t.trace = nil, false, false
		p = p[end+1:]
	}
	return size, nil
}

// lineBytes takes the next bytes of the current line.
func (t *StderrTail) lineBytes(part []byte) {
	switch {
	case t.trace:
	case t.kept:
		t.keep(part)
	default:
		t.line = append(t.line, part...)
		t.decide(false)
	}
}

// decide settles whether the current line is a trace line once enough of it is known: at its
// end, or once it is longer than every trace prefix.
func (t *StderrTail) decide(ended bool) {
	if !ended && len(t.line) < TraceLinePrefixLen {
		return
	}
	if IsTraceLine(t.line) {
		t.trace = true
	} else {
		t.kept = true
		t.keep(t.line)
	}
	t.line = nil
}

func (t *StderrTail) keep(p []byte) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > StderrTailBytes {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-StderrTailBytes:]...)
		t.Dropped = true
	}
}

// String is the tail as a record holds it: trimmed at both ends, because a step's trailing
// newline is formatting and its leading blank line is not the start of what it said. A last
// line with no newline yet is part of what the step said unless it is trace.
func (t *StderrTail) String() string {
	text := string(t.buf)
	if !t.kept && !t.trace && len(t.line) > 0 && !IsTraceLine(t.line) {
		text += string(t.line)
	}
	body := strings.TrimSpace(text)
	if t.Dropped {
		return "…" + body
	}
	return body
}
