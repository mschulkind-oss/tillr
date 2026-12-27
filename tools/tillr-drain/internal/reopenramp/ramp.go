package reopenramp

import (
	"sync"
	"time"
)

// DefaultCoolIn is the default time a probe run must remain running and healthy
// before a reopened backend scales to full capacity.
const DefaultCoolIn = 60 * time.Second

type backendState struct {
	probeRunID     string
	probeStartedAt time.Time
	coolIn         time.Duration
}

// Tracker tracks closed->open backend transitions and gates each reopened backend
// to at most 1 concurrent probe run until the probe exits cleanly or the cool-in
// window elapses while the probe remains running and healthy.
type Tracker struct {
	mu            sync.Mutex
	defaultCoolIn time.Duration
	wasClosed     map[string]bool
	gating        map[string]*backendState
}

func (t *Tracker) coolIn() time.Duration {
	if t.defaultCoolIn > 0 {
		return t.defaultCoolIn
	}
	return DefaultCoolIn
}

// SetCoolIn overrides the cool-in duration (intended for tests; 0 uses DefaultCoolIn).
func (t *Tracker) SetCoolIn(d time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.defaultCoolIn = d
}

// ObserveShut updates closed/reopened state from the current shut-backend set
// and releases any gated backend whose running probe has completed its cool-in
// window while remaining healthy.
func (t *Tracker) ObserveShut(shut map[string]bool, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.wasClosed == nil {
		t.wasClosed = map[string]bool{}
	}
	if t.gating == nil {
		t.gating = map[string]*backendState{}
	}
	for b := range t.wasClosed {
		if !shut[b] && t.gating[b] == nil {
			t.gating[b] = &backendState{coolIn: t.coolIn()}
		}
	}
	nextClosed := make(map[string]bool, len(shut))
	for b, isShut := range shut {
		if isShut {
			nextClosed[b] = true
		}
	}
	t.wasClosed = nextClosed
	for b, st := range t.gating {
		if shut[b] {
			delete(t.gating, b)
			continue
		}
		if st.probeRunID != "" && !st.probeStartedAt.IsZero() && !now.IsZero() && !now.Before(st.probeStartedAt.Add(st.coolIn)) {
			delete(t.gating, b)
		}
	}
}

// Snapshot returns the per-backend remaining probe slots for all currently gated
// backends: 1 when a probe slot is open, 0 when a probe run is already in flight.
func (t *Tracker) Snapshot() map[string]int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.gating) == 0 {
		return nil
	}
	out := make(map[string]int, len(t.gating))
	for b, st := range t.gating {
		if st.probeRunID == "" {
			out[b] = 1
		} else {
			out[b] = 0
		}
	}
	return out
}

// AllowDispatch reports whether a run targeting backend may be dispatched now.
func (t *Tracker) AllowDispatch(backend string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.gating[backend]
	if st == nil {
		return true
	}
	if st.probeRunID != "" {
		if !st.probeStartedAt.IsZero() && !now.IsZero() && !now.Before(st.probeStartedAt.Add(st.coolIn)) {
			delete(t.gating, backend)
			return true
		}
		return false
	}
	return true
}

// BlockedBackends returns the set of reopened backends that currently have an
// active probe in flight whose cool-in window has not yet elapsed.
func (t *Tracker) BlockedBackends(now time.Time) map[string]bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.gating) == 0 {
		return nil
	}
	var out map[string]bool
	for b, st := range t.gating {
		if st.probeRunID == "" {
			continue
		}
		if !st.probeStartedAt.IsZero() && !now.IsZero() && !now.Before(st.probeStartedAt.Add(st.coolIn)) {
			delete(t.gating, b)
			continue
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[b] = true
	}
	return out
}

// AllowParallelDispatch reports whether a dispatch with the given per-node
// backends may proceed without exceeding any reopened backend's 1-probe limit.
// If not, it returns the first blocked backend and false.
func (t *Tracker) AllowParallelDispatch(backends []string, now time.Time) (string, bool) {
	if len(backends) == 0 {
		return "", true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.gating) == 0 {
		return "", true
	}
	counts := map[string]int{}
	for _, b := range backends {
		if b == "" || b == "command" {
			continue
		}
		counts[b]++
		st := t.gating[b]
		if st == nil {
			continue
		}
		if st.probeRunID != "" && !st.probeStartedAt.IsZero() && !now.IsZero() && !now.Before(st.probeStartedAt.Add(st.coolIn)) {
			delete(t.gating, b)
			continue
		}
		remaining := 1
		if st.probeRunID != "" {
			remaining = 0
		}
		if counts[b] > remaining {
			return b, false
		}
	}
	return "", true
}

// ReserveProbe reserves the single probe slot for runID while it is being
// staged, without starting the cool-in clock until MarkProbeRunning is called.
func (t *Tracker) ReserveProbe(backend, runID string) {
	if backend == "" || runID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.gating[backend]
	if st == nil {
		return
	}
	if st.probeRunID == "" {
		st.probeRunID = runID
		st.probeStartedAt = time.Time{}
	}
}

// MarkProbeRunning records that the reserved probe run has actually started
// running at now, starting its cool-in window.
func (t *Tracker) MarkProbeRunning(backend, runID string, now time.Time) {
	if backend == "" || runID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.gating[backend]
	if st == nil {
		return
	}
	if st.probeRunID == "" {
		st.probeRunID = runID
		st.probeStartedAt = now
		return
	}
	if st.probeRunID == runID && st.probeStartedAt.IsZero() {
		st.probeStartedAt = now
	}
}

// RecordProbeStarted records that runID was dispatched and started as the probe
// for backend.
func (t *Tracker) RecordProbeStarted(backend, runID string, now time.Time) {
	if backend == "" || runID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.gating[backend]
	if st == nil {
		return
	}
	if st.probeRunID == "" {
		st.probeRunID = runID
		st.probeStartedAt = now
	}
}

// CancelProbe clears an in-flight probe reservation if staging failed or was cancelled.
func (t *Tracker) CancelProbe(backend, runID string) {
	if backend == "" || runID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.gating[backend]
	if st != nil && st.probeRunID == runID {
		st.probeRunID = ""
		st.probeStartedAt = time.Time{}
	}
}

// ObserveProbeFinished updates ramp state when a run finishes. A clean exit of
// the active probe releases full capacity; an unclean exit clears the probe slot
// so another single probe run can be attempted while remaining gated.
func (t *Tracker) ObserveProbeFinished(backend, runID string, cleanExit bool) {
	if runID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if backend != "" {
		st := t.gating[backend]
		if st != nil && st.probeRunID == runID {
			if cleanExit {
				delete(t.gating, backend)
			} else {
				st.probeRunID = ""
				st.probeStartedAt = time.Time{}
			}
		}
		return
	}
	for b, st := range t.gating {
		if st.probeRunID == runID {
			if cleanExit {
				delete(t.gating, b)
			} else {
				st.probeRunID = ""
				st.probeStartedAt = time.Time{}
			}
			return
		}
	}
}

// ProbeStatus describes the verified store/process state of a reserved or
// running probe run during pass reconciliation.
type ProbeStatus int

const (
	// ProbeInFlight means the probe run is still actively staging, launching, or running.
	ProbeInFlight ProbeStatus = iota
	// ProbeMissingOrFailed means the probe run is missing, orphaned, dead, or failed.
	ProbeMissingOrFailed
	// ProbeSucceeded means the probe run exited cleanly.
	ProbeSucceeded
)

// ReconcileProbes checks every backend that currently holds a probe reservation
// against live store/process state and clears phantom/dead reservations or lifts
// the gate for cleanly exited probes. The callback is invoked without holding t.mu.
func (t *Tracker) ReconcileProbes(check func(backend, runID string) ProbeStatus) {
	if check == nil {
		return
	}
	type target struct {
		backend string
		runID   string
	}
	t.mu.Lock()
	var targets []target
	for b, st := range t.gating {
		if st != nil && st.probeRunID != "" {
			targets = append(targets, target{backend: b, runID: st.probeRunID})
		}
	}
	t.mu.Unlock()
	for _, tgt := range targets {
		status := check(tgt.backend, tgt.runID)
		if status == ProbeInFlight {
			continue
		}
		t.mu.Lock()
		st := t.gating[tgt.backend]
		if st != nil && st.probeRunID == tgt.runID {
			if status == ProbeSucceeded {
				delete(t.gating, tgt.backend)
			} else {
				st.probeRunID = ""
				st.probeStartedAt = time.Time{}
			}
		}
		t.mu.Unlock()
	}
}

// NextCoolInExpiry returns the earliest cool-in completion timestamp among
// currently active probe runs, or the zero time if none is active.
func (t *Tracker) NextCoolInExpiry() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	var earliest time.Time
	for _, st := range t.gating {
		if st.probeRunID != "" && !st.probeStartedAt.IsZero() {
			exp := st.probeStartedAt.Add(st.coolIn)
			if earliest.IsZero() || exp.Before(earliest) {
				earliest = exp
			}
		}
	}
	return earliest
}
