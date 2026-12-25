package waveshaper

import (
	"testing"
	"time"
)

func TestWaveShaperDue(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	// ready is due on every condition except the ones a case changes.
	ready := func() DueFacts {
		return DueFacts{LastEnded: base, Runnable: 5, SnapshotChanged: true, BackendOpen: true, FreeSlots: 2}
	}
	for _, tc := range []struct {
		name      string
		sinceEnd  time.Duration
		failures  int
		mutate    func(*DueFacts)
		wantDue   bool
		wantAfter time.Duration // NextCheck relative to base, when not due on the clock
	}{
		{name: "29 minutes after the last attempt is too soon", sinceEnd: 29 * time.Minute, wantDue: false, wantAfter: 30 * time.Minute},
		{name: "30 minutes after the last attempt is due", sinceEnd: 30 * time.Minute, wantDue: true},
		{name: "4 runnable items is too few", sinceEnd: time.Hour, mutate: func(f *DueFacts) { f.Runnable = 4 }},
		{name: "5 runnable items is enough", sinceEnd: time.Hour, wantDue: true},
		{name: "an unchanged snapshot is not due", sinceEnd: time.Hour, mutate: func(f *DueFacts) { f.SnapshotChanged = false }},
		{name: "a live session is not due", sinceEnd: time.Hour, mutate: func(f *DueFacts) { f.SessionAlive = true }},
		{name: "a shut scout backend is not due", sinceEnd: time.Hour, mutate: func(f *DueFacts) { f.BackendOpen = false }},
		{name: "one free slot is not enough", sinceEnd: time.Hour, mutate: func(f *DueFacts) { f.FreeSlots = 1 }},
		{name: "two free slots are enough", sinceEnd: time.Hour, wantDue: true},
		{name: "no attempt yet is due when the rest holds", sinceEnd: 0, mutate: func(f *DueFacts) { f.LastEnded = time.Time{} }, wantDue: true},
		{name: "one failure waits 1 hour, not 59 minutes", sinceEnd: 59 * time.Minute, failures: 1, wantDue: false, wantAfter: time.Hour},
		{name: "one failure waits 1 hour", sinceEnd: time.Hour, failures: 1, wantDue: true},
		{name: "two failures wait 2 hours", sinceEnd: 119 * time.Minute, failures: 2, wantDue: false, wantAfter: 2 * time.Hour},
		{name: "two failures wait 2 hours, then due", sinceEnd: 2 * time.Hour, failures: 2, wantDue: true},
		{name: "three failures wait 4 hours", sinceEnd: 4*time.Hour - time.Minute, failures: 3, wantDue: false, wantAfter: 4 * time.Hour},
		{name: "three failures wait 4 hours, then due", sinceEnd: 4 * time.Hour, failures: 3, wantDue: true},
		{name: "nine failures still wait at most 4 hours", sinceEnd: 4*time.Hour - time.Minute, failures: 9, wantDue: false, wantAfter: 4 * time.Hour},
		{name: "nine failures are due at 4 hours", sinceEnd: 4 * time.Hour, failures: 9, wantDue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ready()
			f.Now = base.Add(tc.sinceEnd)
			f.Failures = tc.failures
			if tc.mutate != nil {
				tc.mutate(&f)
			}
			got := Due(cfg, f)
			if got.Due != tc.wantDue {
				t.Fatalf("Due = %v (%q), want %v", got.Due, got.Unmet, tc.wantDue)
			}
			if !got.Due && got.Unmet == "" {
				t.Fatal("a run that is not due must say which condition is unmet")
			}
			if tc.wantAfter != 0 && !got.NextCheck.Equal(base.Add(tc.wantAfter)) {
				t.Fatalf("NextCheck = %v, want %v", got.NextCheck, base.Add(tc.wantAfter))
			}
		})
	}
}

func TestWaveShaperFailuresAfter(t *testing.T) {
	// A failed attempt lengthens the wait. An accepted one resets it. A yielded or discarded
	// attempt leaves it where it was, so the wait for the next run does not grow.
	n := 0
	for _, step := range []struct {
		outcome string
		want    int
	}{
		{OutcomeFailed, 1},
		{OutcomeFailed, 2},
		{OutcomeYielded, 2},
		{OutcomeDiscarded, 2},
		{OutcomeFailed, 3},
		{OutcomeAccepted, 0},
	} {
		n = FailuresAfter(n, step.outcome)
		if n != step.want {
			t.Fatalf("after %s the failure count is %d, want %d", step.outcome, n, step.want)
		}
	}
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	withTwo := DueFacts{Now: base.Add(2*time.Hour - time.Minute), LastEnded: base, Failures: FailuresAfter(2, OutcomeYielded), Runnable: 5, SnapshotChanged: true, BackendOpen: true, FreeSlots: 2}
	if Due(DefaultConfig(), withTwo).Due {
		t.Fatal("a yielded attempt lengthened no wait, but the run came due before 2 hours")
	}
}
