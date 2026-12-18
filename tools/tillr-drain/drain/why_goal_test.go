package drain

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/cutoffsplit"
)

// The goal is stalled with the first stuck item named as the primary blocker when nothing runs
// or is ready above the cutoff.
func TestReleaseGoalStalledNamesFirstStuckBlocker(t *testing.T) {
	rm := heavy.ReleaseModeState{Cutoff: &heavy.ReleaseCutoff{Target: "v0.9"}}
	above := &cutoffsplit.AboveCounts{StuckHeld: 2, StuckHeldIDs: []string{"item-z", "item-m2"}}
	rows := []WhyRow{{ItemID: "item-m2", Reason: "conflict"}, {ItemID: "item-z", Reason: "dispatch scope"}}
	g := releaseGoal(rm, above, rows)
	if g == nil || g.State != "stalled" || g.ReadyAboveCutoff != 0 {
		t.Fatalf("goal = %+v, want stalled with no ready items", g)
	}
	if want := "item-m2 held by conflict"; g.PrimaryBlocker != want {
		t.Fatalf("primary blocker = %q, want %q", g.PrimaryBlocker, want)
	}
}

// Goal states progressing when an item runs or is ready above the cutoff, reached when nothing
// is left above it, and nil when no cutoff is active.
func TestReleaseGoalProgressingReachedAndInactive(t *testing.T) {
	rm := heavy.ReleaseModeState{Cutoff: &heavy.ReleaseCutoff{Target: "v0.9"}}
	if g := releaseGoal(rm, &cutoffsplit.AboveCounts{Ready: 1, StuckHeld: 1}, nil); g == nil || g.State != "progressing" || g.PrimaryBlocker != "" {
		t.Fatalf("ready goal = %+v, want progressing without blocker", g)
	}
	if g := releaseGoal(rm, &cutoffsplit.AboveCounts{}, nil); g == nil || g.State != "reached" {
		t.Fatalf("empty above goal = %+v, want reached", g)
	}
	if g := releaseGoal(heavy.ReleaseModeState{}, &cutoffsplit.AboveCounts{}, nil); g != nil {
		t.Fatalf("goal without cutoff = %+v, want nil", g)
	}
}
