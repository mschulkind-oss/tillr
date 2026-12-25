package waveshaper

import "time"

// MaxBackoff caps the wait after repeated failures.
const MaxBackoff = 4 * time.Hour

// MinFreeSlots is how many scout slots must be free before a run starts: one for the session and
// one left for a worker, so the session never takes the last slot.
const MinFreeSlots = 2

// FailuresAfter answers the failure count after one attempt. Only a failure adds to it, and an
// accepted attempt clears it. A yielded or discarded attempt was not the session's fault, so it
// leaves the count alone and does not lengthen the wait.
func FailuresAfter(failures int, outcome string) int {
	switch outcome {
	case OutcomeAccepted:
		return 0
	case OutcomeFailed:
		return failures + 1
	default:
		return failures
	}
}

// Wait is the time from the end of the last attempt to the next run. It doubles with each failure
// and stops at MaxBackoff. With no failure it is the configured interval.
func Wait(interval time.Duration, failures int) time.Duration {
	d := interval
	for i := 0; i < failures && d < MaxBackoff; i++ {
		d *= 2
	}
	if failures > 0 && d > MaxBackoff {
		d = MaxBackoff
	}
	return d
}

// DueFacts is everything the due rule reads. The caller measures it; the rule does no I/O.
type DueFacts struct {
	Now             time.Time
	LastEnded       time.Time // zero when no attempt has ever ended
	Failures        int
	Runnable        int
	SnapshotChanged bool
	SessionAlive    bool // a session is running, including one that outlived an earlier loop
	BackendOpen     bool // the scout seat's backend is open
	FreeSlots       int  // the scout backend's free slots
}

// DueResult says whether a run is due. When it is not, Unmet names the first condition that failed,
// in plain words, and NextCheck is the earliest time the clock can change the answer.
type DueResult struct {
	Due       bool
	Unmet     string
	NextCheck time.Time
}

// Due applies the five start conditions in order: the wait has passed, enough items are runnable,
// the snapshot changed, no session is alive, and the scout backend is open with two free slots.
func Due(cfg Config, f DueFacts) DueResult {
	if !f.LastEnded.IsZero() {
		opens := f.LastEnded.Add(Wait(cfg.Interval, f.Failures))
		if f.Now.Before(opens) {
			return DueResult{Unmet: "the wait since the last attempt has not passed", NextCheck: opens}
		}
	}
	// The remaining conditions change with the queue, not the clock, so the next check is now.
	switch {
	case f.Runnable < cfg.MinItems:
		return DueResult{Unmet: "fewer runnable items than min_items", NextCheck: f.Now}
	case !f.SnapshotChanged:
		return DueResult{Unmet: "the snapshot matches the last successful one", NextCheck: f.Now}
	case f.SessionAlive:
		return DueResult{Unmet: "a wave-shaper session is still alive", NextCheck: f.Now}
	case !f.BackendOpen:
		return DueResult{Unmet: "the scout backend is shut", NextCheck: f.Now}
	case f.FreeSlots < MinFreeSlots:
		return DueResult{Unmet: "fewer than two scout slots are free", NextCheck: f.Now}
	}
	return DueResult{Due: true, NextCheck: f.Now}
}
