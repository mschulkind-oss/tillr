package cutoffsplit

import (
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// A below-cutoff item is below whatever hold reason the planner reports: a dispatch-scope,
// dependency, or unproved-base hold must not move it above the cutoff as a stuck hold.
func TestClassifyBelowCutoffIgnoresCompetingHoldReason(t *testing.T) {
	for _, reason := range []string{"dispatch scope", "dependency", "unproved base", drainmodel.ReasonBlocked, ""} {
		if got := Classify(true, true, reason, false, false); got != Below {
			t.Fatalf("below item with hold %q = %q, want %q", reason, got, Below)
		}
	}
	if got := Classify(true, true, "dispatch scope", false, true); got != Below {
		t.Fatalf("below item with declined dispatch = %q, want %q", got, Below)
	}
}

func TestClassifyAboveCutoffOutcomes(t *testing.T) {
	cases := []struct {
		name     string
		isHold   bool
		reason   string
		running  bool
		declined bool
		want     Outcome
	}{
		{"running", false, "", true, false, Running},
		{"ready", false, "", false, false, Ready},
		{"blocked", true, drainmodel.ReasonBlocked, false, false, Blocked},
		{"agent limit", true, drainmodel.ReasonAgentLimit, false, false, CapacityWait},
		{"backend cap", true, drainmodel.ReasonBackendCapped, false, true, CapacityWait},
		{"seat cap", true, drainmodel.ReasonSeatCapped, false, true, CapacityWait},
		{"work cap", true, drainmodel.ReasonWorkCapped, false, true, CapacityWait},
		{"no lane", true, drainmodel.ReasonNoLane, false, false, CapacityWait},
		{"stuck hold", true, "conflict", false, false, Stuck},
		{"declined dispatch", true, "dispatch scope", false, true, Stuck},
		{"not due", true, drainmodel.ReasonNotDue, false, false, Skip},
	}
	for _, c := range cases {
		if got := Classify(false, c.isHold, c.reason, c.running, c.declined); got != c.want {
			t.Fatalf("%s: Classify = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAgentLimitWaitsAreCountedSeparatelyFromStuckHolds(t *testing.T) {
	var above AboveCounts
	var below BelowCounts

	for i, itemID := range []string{
		"item-capacity-a", "item-capacity-b", "item-capacity-c", "item-capacity-d",
		"item-capacity-e", "item-capacity-f", "item-capacity-g",
	} {
		outcome := Classify(false, true, drainmodel.ReasonAgentLimit, false, i == 0)
		if outcome != CapacityWait {
			t.Fatalf("Classify agent-limit wait %q = %q, want %q", itemID, outcome, CapacityWait)
		}
		Add(&above, &below, itemID, outcome)
	}
	if above.CapacityWait != 7 || above.StuckHeld != 0 {
		t.Fatalf("capacity-only counts = %+v, want 7 capacity waits and 0 stuck holds", above)
	}
	if above.Stalled() {
		t.Fatalf("capacity waits alone must not make the cutoff stalled: %+v", above)
	}
	if got := above.Banner(); got != "" {
		t.Fatalf("capacity-only banner = %q, want empty", got)
	}

	Add(&above, &below, "item-broken", Classify(false, true, drainmodel.ReasonRetryCircuitBreaker, false, false))
	if above.CapacityWait != 7 || above.StuckHeld != 1 {
		t.Fatalf("above cutoff counts = %+v, want 7 capacity waits and 1 stuck hold", above)
	}
}

// Cutoff-reached: every item is running, ready, or below the cutoff, so nothing is stuck above it
// and no banner or stall is reported.
func TestCutoffReachedIsNotStalled(t *testing.T) {
	var above AboveCounts
	var below BelowCounts
	Add(&above, &below, "item-run", Running)
	Add(&above, &below, "item-ready", Ready)
	Add(&above, &below, "item-post", Below)
	if above.Stalled() {
		t.Fatalf("reached cutoff reported stalled: %+v", above)
	}
	if banner := above.Banner(); banner != "" {
		t.Fatalf("banner = %q, want none when no stuck holds", banner)
	}
	if below.Held != 1 {
		t.Fatalf("below held = %d, want 1", below.Held)
	}
}

// Cutoff-stalled: nothing runs or is ready above the cutoff and stuck holds remain, so the banner
// and the stalled condition both report it, and the top IDs are named in sorted order.
func TestCutoffStalledNamesStuckItems(t *testing.T) {
	var above AboveCounts
	var below BelowCounts
	Add(&above, &below, "item-n", Stuck)
	Add(&above, &below, "item-m", Stuck)
	Add(&above, &below, "item-b", Blocked)
	Add(&above, &below, "item-post", Below)
	if !above.Stalled() {
		t.Fatalf("stuck holds with nothing running or ready not reported stalled: %+v", above)
	}
	if got, want := above.Banner(), "Cutoff NOT reached: 2 items stuck in holds above cutoff"; got != want {
		t.Fatalf("banner = %q, want %q", got, want)
	}
	if got, want := above.TopStuck(1), []string{"item-m"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("TopStuck(1) = %v, want %v", got, want)
	}
}

func TestRunningOrReadyAboveCutoffIsNotStalled(t *testing.T) {
	var above AboveCounts
	var below BelowCounts
	Add(&above, &below, "item-run", Running)
	Add(&above, &below, "item-stuck", Stuck)
	if above.Stalled() {
		t.Fatalf("a running item above cutoff reported stalled: %+v", above)
	}
}

func TestAddWithoutCutoffIsNoop(t *testing.T) {
	Add(nil, nil, "item-a", Stuck)
}
