package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// The split is read from a planner summary; reached (no stuck holds) and stalled both carry
// the above- and below-cutoff counts while a cutoff is active.
func TestCutoffSplitReadsReachedAndStalledCounts(t *testing.T) {
	reached := json.RawMessage(`{"summary":{"above_cutoff":{"running":1,"ready":0,"stuck_held":0,"blocked":0},"below_cutoff":{"held":2}}}`)
	split := cutoffSplitOf(reached)
	if split == nil || split.AboveCutoff.StuckHeld != 0 || split.BelowCutoff.Held != 2 {
		t.Fatalf("reached split = %+v, want stuck 0 and below held 2", split)
	}
	if line := split.line(); !strings.Contains(line, "above cutoff [running 1, ready 0, stuck 0, blocked 0]") || !strings.Contains(line, "below cutoff [held 2]") {
		t.Fatalf("reached line = %q", line)
	}

	stalled := json.RawMessage(`{"summary":{"above_cutoff":{"running":0,"ready":0,"stuck_held":2,"blocked":0,"stuck_held_ids":["item-a","item-b"]},"below_cutoff":{"held":1}}}`)
	split = cutoffSplitOf(stalled)
	if split == nil || split.AboveCutoff.StuckHeld != 2 || split.BelowCutoff.Held != 1 {
		t.Fatalf("stalled split = %+v, want stuck 2 and below held 1", split)
	}
	if line := split.line(); !strings.Contains(line, "stuck 2") {
		t.Fatalf("stalled line = %q", line)
	}
}

// Without a cutoff the planner summary has no split, so waiting and status print none.
func TestCutoffSplitAbsentWithoutCutoff(t *testing.T) {
	if split := cutoffSplitOf(json.RawMessage(`{"summary":{"held":{}}}`)); split != nil {
		t.Fatalf("split without a cutoff = %+v, want nil", split)
	}
}
