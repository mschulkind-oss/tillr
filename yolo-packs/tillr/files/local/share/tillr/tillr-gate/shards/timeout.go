package shards

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const goTestActionTimeout = "timeout"

var timeoutTestLine = regexp.MustCompile(`^\t+(\S+) \([^\n]+\)$`)

// shardAttemptState tracks only assigned top-level tests. A subtest's terminal
// event does not complete its parent.
func shardAttemptState(names []string, events []TestEvent) map[string]string {
	state := make(map[string]string, len(names))
	for _, name := range names {
		state[name] = ""
	}
	for _, ev := range events {
		if _, assigned := state[ev.Test]; !assigned {
			continue
		}
		switch ev.Action {
		case goTestActionRun, goTestActionPass, goTestActionFail, goTestActionSkip:
			state[ev.Test] = ev.Action
		}
	}
	return state
}

func shardTimeoutError(label string, names []string, deadline float64, watchdog bool, procStatus int, events []TestEvent, stderr string) *ShardError {
	if !watchdog {
		if procStatus == 0 || (!timeoutPanicRe.MatchString(stderr) && !hasGoTimeoutOutput(events)) {
			return nil
		}
		return &ShardError{Message: buildFailureMessage(label, procStatus, events, stderr), Events: events, TimedOut: true}
	}
	var active, pending []string
	for name, action := range shardAttemptState(names, events) {
		if action == goTestActionRun {
			active = append(active, name)
		}
		if action == "" || action == goTestActionRun {
			pending = append(pending, name)
		}
	}
	sort.Strings(active)
	sort.Strings(pending)
	return &ShardError{
		Message: fmt.Sprintf("%s timed out after %ss without test progress; running: %s; not completed: %s\n%s",
			label, formatTimeoutFloat(deadline), joinTestNames(active, "none reported"), joinTestNames(pending, "none"),
			buildFailureMessage(label, procStatus, events, stderr)),
		Events: events, TimedOut: true,
	}
}

func joinTestNames(names []string, empty string) string {
	if len(names) == 0 {
		return empty
	}
	return strings.Join(names, ", ")
}

func hasGoTimeoutOutput(events []TestEvent) bool {
	for _, ev := range events {
		if timeoutPanicRe.MatchString(ev.Output) {
			return true
		}
	}
	return false
}

// goTimeoutTests reads the testing package's running-tests block, not arbitrary
// names in the following goroutine dump. It can identify a parent even when its
// run event did not make it to the JSON stream.
func goTimeoutTests(message string) map[string]bool {
	active := goTimeoutCulprits(message)
	parents := make(map[string]bool, len(active))
	for name := range active {
		top, _, _ := strings.Cut(name, "/")
		parents[top] = true
	}
	return parents
}

func goTimeoutCulprits(message string) map[string]bool {
	var active map[string]bool
	panicStart := timeoutPanicRe.FindStringIndex(message)
	if panicStart == nil {
		return nil
	}
	tail := message[panicStart[1]:]
	_, block, ok := strings.Cut(tail, "\nrunning tests:\n")
	if !ok {
		_, block, ok = strings.Cut(tail, "\n\trunning tests:\n")
		if !ok {
			return nil
		}
	}
	for line := range strings.SplitSeq(block, "\n") {
		match := timeoutTestLine.FindStringSubmatch(line)
		if match == nil {
			break
		}
		if active == nil {
			active = make(map[string]bool)
		}
		active[match[1]] = true
	}
	return active
}

// Once a shard times out, keep all observed verdicts and retry only unstarted
// assignments. Each retry removes at least one identified hang, so a shard
// needs at most one attempt per assigned test. Never turn a timeout green.
func isolateShardTimeout(pkg string, index int, names []string, opts RunOptions, run func([]string, bool) ([]TestEvent, error)) ([]TestEvent, error) {
	events, err := run(names, false)
	var first *ShardError
	if !errors.As(err, &first) || !first.TimedOut || opts.failFastEnabled() || len(names) == 0 {
		return events, err
	}

	label := fmt.Sprintf("%s shard %d", pkg, index)
	var allEvents []TestEvent
	var report strings.Builder
	namedTimeouts := 0
	verdicts := make(map[string]string, len(names))
	pending := names
	for {
		var attempt *ShardError
		timedOut := errors.As(err, &attempt) && attempt.TimedOut
		if attempt != nil {
			events = attempt.Events
		}
		if err != nil {
			fmt.Fprintln(&report, strings.TrimRight(err.Error(), "\n"))
		}
		allEvents = append(allEvents, events...)
		state := shardAttemptState(pending, events)
		var panicTests map[string]bool
		if timedOut {
			panicTests = goTimeoutTests(attempt.Message)
		}
		var next []string
		namedBefore := namedTimeouts
		addVerdict := func(name, action, output string) {
			verdicts[name] = action
			allEvents = append(allEvents, TestEvent{Action: action, Package: pkg, Test: name, Output: output + "\n"})
			fmt.Fprintln(&report, output)
		}
		for _, name := range pending {
			switch action := state[name]; {
			case action == goTestActionPass || action == goTestActionFail || action == goTestActionSkip:
				verdicts[name] = action
			case timedOut && (action == goTestActionRun || panicTests[name]):
				addVerdict(name, goTestActionTimeout, fmt.Sprintf("--- FAIL: %s (timeout)", name))
				namedTimeouts++
			default:
				next = append(next, name)
			}
		}
		if len(next) == 0 {
			break
		}
		if !timedOut || namedTimeouts == namedBefore {
			for _, name := range next {
				if timedOut {
					addVerdict(name, goTestActionTimeout, fmt.Sprintf("%s test %s: no verdict before shard timeout; hung test not identified", label, name))
				} else {
					addVerdict(name, goTestActionFail, fmt.Sprintf("%s test %s: recovery ended without a verdict", label, name))
				}
			}
			break
		}
		pending = next
		events, err = run(pending, true)
	}
	if namedTimeouts > 0 {
		// Pair the synthetic FAIL headers with a package, as go test does.
		fmt.Fprintf(&report, "FAIL\t%s\n", pkg)
	}
	for _, name := range names {
		fmt.Fprintf(&report, "%s test %s: %s\n", label, name, verdicts[name])
	}
	return nil, &ShardError{Message: strings.TrimRight(report.String(), "\n"), Events: allEvents, TimedOut: true}
}
