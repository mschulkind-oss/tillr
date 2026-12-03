package run

import (
	"time"
)

// DefaultSilenceTimeout is how long a run's parent output stream (run.log) may
// remain silent (zero new bytes written) before the silence watchdog terminates
// the child process group and marked descendants.
const DefaultSilenceTimeout = 15 * time.Minute

type silenceWatchdog struct {
	threshold    time.Duration
	after        func(time.Duration) <-chan time.Time
	timer        *time.Timer
	ch           <-chan time.Time
	lastRevision int64
	timedOut     bool
}

func newSilenceWatchdog(threshold time.Duration, after func(time.Duration) <-chan time.Time, initialRevision int64) *silenceWatchdog {
	if threshold < 0 {
		return nil
	}
	if threshold == 0 {
		threshold = DefaultSilenceTimeout
	}
	w := &silenceWatchdog{
		threshold:    threshold,
		after:        after,
		lastRevision: initialRevision,
	}
	if after != nil {
		w.ch = after(threshold)
	} else {
		w.timer = time.NewTimer(threshold)
		w.ch = w.timer.C
	}
	return w
}

func (w *silenceWatchdog) stop() {
	if w == nil || w.timer == nil {
		return
	}
	if !w.timer.Stop() {
		select {
		case <-w.timer.C:
		default:
		}
	}
}

func (w *silenceWatchdog) reset() {
	if w == nil {
		return
	}
	if w.after != nil {
		w.ch = w.after(w.threshold)
		return
	}
	if !w.timer.Stop() {
		select {
		case <-w.timer.C:
		default:
		}
	}
	w.timer.Reset(w.threshold)
}

func (w *silenceWatchdog) noteProgress(revision int64) bool {
	if w == nil {
		return false
	}
	if revision > w.lastRevision {
		w.lastRevision = revision
		w.reset()
		return true
	}
	return false
}
