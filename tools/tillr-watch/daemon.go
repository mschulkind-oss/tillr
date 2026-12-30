package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/mschulkind-oss/tillr/tlog"
	"github.com/mschulkind-oss/tillr/watch"
)

// daemonWake is what the daemon sleeps on between passes.
type daemonWake interface {
	beginPass(ctx context.Context) error
	next(ctx context.Context, deadline <-chan time.Time) (wakeReason, error)
	close()
}

func newDaemonWake(e watch.Evaluator, statePath string, ticks <-chan time.Time) (daemonWake, error) {
	if e.Store != nil {
		w, err := watchStore(e.Store, ticks)
		if err != nil {
			return nil, err
		}
		w.minWALInterval = defaultMinNotifyInterval
		return w, nil
	}
	poll := 60 * time.Second
	if sp := sourcePoll(e.Source); sp > 0 && sp < poll {
		poll = sp
	}
	w, err := newStateWake(statePath, poll, ticks, sourceFiles(e.Source)...)
	if err != nil {
		return nil, err
	}
	return stateDaemonWake{w}, nil
}

// daemon evaluates until ctx ends. statePath names the --state file to watch
// and is unused when e keeps its state in a store.
func daemon(ctx context.Context, e watch.Evaluator, statePath string, stderr io.Writer, ticks <-chan time.Time) error {
	if ctx.Err() != nil {
		return nil
	}
	wake, err := newDaemonWake(e, statePath, ticks)
	if err != nil {
		return err
	}
	defer wake.close()
	var diagnostics ruleDiagnostics
	var previous map[string]int
	for ctx.Err() == nil {
		if err := wake.beginPass(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		pollStart := time.Now()
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		diagnostics.report(stderr, results)
		for _, r := range results {
			outcome, reason := "evaluated", "ok"
			if d := r.Diagnostic(); d != "" {
				outcome, reason = "skipped", d
			}
			tlog.Event(ctx, tlog.WatchRule, tlog.Debug, "watch.rule.decision", tlog.Str("rule", r.ID), tlog.Int64("seq", 0), tlog.Str("alert_key", r.ID), tlog.Str("outcome", outcome), tlog.Str("reason_code", reason))
		}
		tlog.Event(ctx, tlog.WatchPoll, tlog.Info, "watch.poll", tlog.Str("source", "daemon"), tlog.Int64("cursor_from", 0), tlog.Int64("cursor_to", 0), tlog.Int("count", len(results)), tlog.DurMS("dur_ms", time.Since(pollStart)))
		previous = reportSkipped(stderr, results, previous)
		if _, err := wake.next(ctx, nil); err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}

// ruleDiagnostics reports a reason once until it changes or clears.
type ruleDiagnostics struct {
	previous       map[string]string
	skipOutOfScope bool
}

func (d *ruleDiagnostics) report(stderr io.Writer, results []watch.RuleResult) {
	current := make(map[string]string)
	for _, r := range results {
		if d.skipOutOfScope && r.OutOfScope != "" {
			continue
		}
		if reason := r.Diagnostic(); reason != "" {
			if d.previous[r.ID] != reason {
				fmt.Fprintf(stderr, "tillr watch: rule %s not evaluated: %s\n", r.ID, reason)
			}
			current[r.ID] = reason
		}
	}
	d.previous = current
}

func reportSkipped(stderr io.Writer, results []watch.RuleResult, previous map[string]int) map[string]int {
	current := make(map[string]int)
	for _, r := range results {
		if r.Skipped > 0 {
			if r.Skipped != previous[r.ID] {
				fmt.Fprintf(stderr, "tillr watch: rule %s skipped %d events: group_by %s missing or not a string\n", r.ID, r.Skipped, r.GroupBy)
			}
			current[r.ID] = r.Skipped
		}
	}
	return current
}
