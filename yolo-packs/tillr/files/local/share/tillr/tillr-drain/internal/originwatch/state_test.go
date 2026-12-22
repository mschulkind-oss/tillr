package originwatch

import (
	"testing"
	"time"
)

func TestOriginSyncStateCoalescesAndFollowsEventsDuringFlight(t *testing.T) {
	var m PendingMachine
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	m.Event("a", "one")
	m.Event("b", "two")
	first, ok := m.Begin(now)
	if !ok || first.Generation != 2 || first.Entry != "b" || first.SHA != "two" {
		t.Fatalf("Begin = %+v, %v", first, ok)
	}
	m.Event("a", "three")
	if m.Terminal(first) {
		t.Fatal("older generation cleared follow-up event")
	}
	follow, ok := m.Begin(now)
	if !ok || follow.Generation != 3 || follow.SHA != "three" {
		t.Fatalf("follow-up = %+v, %v", follow, ok)
	}
	if !m.Terminal(follow) || m.Due(now) {
		t.Fatal("terminal follow-up did not clear pending state")
	}
}

func TestOriginSyncStateRetriesAndFreshEventClearsBackoff(t *testing.T) {
	var m PendingMachine
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	m.Event("a", "one")
	a, _ := m.Begin(now)
	attempt, next := m.Failed(a, now)
	if attempt != 1 || next.Sub(now) != 5*time.Second || m.Due(now) {
		t.Fatalf("first failure = %d %s", attempt, next)
	}
	if _, ok := m.Begin(next.Add(-time.Nanosecond)); ok {
		t.Fatal("retry ran before deadline")
	}
	a2, ok := m.Begin(next)
	if !ok {
		t.Fatal("retry not due at deadline")
	}
	if n, got := m.Failed(a2, next); n != 2 || got.Sub(next) != 10*time.Second {
		t.Fatalf("second failure = %d %s", n, got)
	}
	m.Event("fresh", "two")
	if !m.Due(next) {
		t.Fatal("fresh event did not clear backoff")
	}
}

func TestOriginSyncClassification(t *testing.T) {
	tests := []struct {
		local, fetched     string
		inLocal, inFetched bool
		want               Classification
	}{
		{"same", "same", false, false, AlreadyContained},
		{"newer", "older", true, false, AlreadyContained},
		{"older", "newer", false, true, FastForward},
		{"left", "right", false, false, Diverged},
	}
	for _, tt := range tests {
		if got := Classify(tt.local, tt.fetched, tt.inLocal, tt.inFetched); got != tt.want {
			t.Errorf("Classify(%+v) = %s, want %s", tt, got, tt.want)
		}
	}
}
