package main

import "testing"

// Cutoff-stalled: the planner answer carries above_cutoff.stuck_held, which Waiting prints.
func TestAboveCutoffStuckHeldReadsPlannerSplit(t *testing.T) {
	raw := []byte(`{"summary":{"above_cutoff":{"running":0,"ready":0,"stuck_held":2,"blocked":0},"below_cutoff":{"held":1}}}`)
	if got := aboveCutoffStuckHeld(raw); got != 2 {
		t.Fatalf("aboveCutoffStuckHeld = %d, want 2", got)
	}
}

// Cutoff-reached or no cutoff: the key is absent, so no banner is printed.
func TestAboveCutoffStuckHeldAbsentWithoutCutoff(t *testing.T) {
	if got := aboveCutoffStuckHeld([]byte(`{"summary":{"held":{}}}`)); got != 0 {
		t.Fatalf("aboveCutoffStuckHeld without cutoff = %d, want 0", got)
	}
	if got := aboveCutoffStuckHeld([]byte(`not json`)); got != 0 {
		t.Fatalf("aboveCutoffStuckHeld on malformed answer = %d, want 0", got)
	}
}
