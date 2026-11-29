package shards

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var crashLineRe = regexp.MustCompile(`(?m)^(panic: |fatal error: )`)

// failurePinned reports whether a failed test process left every failure with a test to
// name: the binary exited with the ordinary failure status 1, did not panic or die with a
// runtime fatal error (a timeout panic included), reported a failed test, and reported a
// final event for every top-level test it was given (or, with none given, for the package).
// Anything else (a build error, a crash, an early exit) has tests with no verdict.
func failurePinned(names []string, events []TestEvent, procStatus int, stderr string) bool {
	if procStatus != 1 || crashLineRe.MatchString(stderr) {
		return false
	}
	final := make(map[string]struct{})
	var out strings.Builder
	for _, ev := range events {
		out.WriteString(ev.Output)
		if ev.Action == goTestActionPass || ev.Action == goTestActionSkip || ev.Action == goTestActionFail {
			final[ev.Test] = struct{}{}
		}
	}
	if crashLineRe.MatchString(out.String()) || len(FailedTests(events)) == 0 {
		return false
	}
	if len(names) == 0 {
		_, ok := final[""]
		return ok
	}
	for _, n := range names {
		if _, ok := final[n]; !ok {
			return false
		}
	}
	return true
}

// failureFold gathers one run's shard results by package so a failure that cannot be
// pinned to a test in one package never hides the failed tests of another.
type failureFold struct {
	unpinned map[string]bool
	pinned   map[string][]TestEvent
	order    []string
	anyLoose bool
}

// add records one job's result for pkg; a nil err is a pass and adds nothing.
func (f *failureFold) add(pkg string, err error) {
	if err == nil {
		return
	}
	var se *ShardError
	if !errors.As(err, &se) || !se.Pinned {
		if f.unpinned == nil {
			f.unpinned = map[string]bool{}
		}
		f.unpinned[pkg] = true
		f.anyLoose = true
		return
	}
	if f.pinned == nil {
		f.pinned = map[string][]TestEvent{}
	}
	if _, ok := f.pinned[pkg]; !ok {
		f.order = append(f.order, pkg)
	}
	f.pinned[pkg] = append(f.pinned[pkg], se.Events...)
}

// result builds the run's ShardError. Pinned holds only when no failure was loose.
func (f *failureFold) result(message string, events []TestEvent) *ShardError {
	se := &ShardError{Message: message, Events: events, Pinned: !f.anyLoose}
	for _, pkg := range f.order {
		if !f.unpinned[pkg] {
			se.PinnedEvents = append(se.PinnedEvents, f.pinned[pkg]...)
		}
	}
	return se
}

// DisabledFailure is one failed test the trunk proof disables: the selector to list, the
// first line of its own output for the list entry, and its whole output slice as evidence.
type DisabledFailure struct {
	Selector  string `json:"selector"`
	FirstLine string `json:"first_line,omitempty"`
	Output    string `json:"output,omitempty"`
}

// DisabledFailures names the leaf failed tests in events as go-test selectors of module
// (the module's path relative to the repository root, slash-separated).
func DisabledFailures(module string, events []TestEvent) []DisabledFailure {
	var out []DisabledFailure
	for _, ft := range FailedTests(events) {
		out = append(out, DisabledFailure{
			Selector:  "go-test:" + module + ":" + ft.Package + ":" + ft.Test,
			FirstLine: firstOutputLine(ft.Output),
			Output:    ft.Output,
		})
	}
	return out
}

func firstOutputLine(output string) string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "=== ") || strings.HasPrefix(line, "--- ") {
			continue
		}
		return line
	}
	return ""
}

// moduleSelectorPath is the module's slash path relative to its repository root, as the
// disabled list names it; with no repository it is the module path as given.
func moduleSelectorPath(module string) string {
	if root := LocateRepoRoot(module, false, true); root != "" {
		if rel, err := filepath.Rel(root, module); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(module)
}

func writeDisabledFailures(path string, failures []DisabledFailure) error {
	data, err := json.MarshalIndent(failures, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
