package main

import (
	"testing"
	"time"
)

// Cutoff-stalled: stuck holds above the cutoff with nothing running or ready for ten minutes
// alarm, naming the stuck item IDs.
func TestCutoffStalledRuleAlarmsWhenStuckAboveCutoff(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
		"cutoff":         "v0.9",
		"running":        0,
		"ready":          0,
		"stuck_held":     2,
		"blocked":        0,
		"below_held":     1,
		"stuck_held_ids": []string{"item-a", "item-b"},
	})
	notices := pendingAtRule(t, e, now, t0.Add(11*time.Minute))
	if len(notices) != 1 {
		t.Fatalf("stalled above cutoff for 11m: %d notices, want 1", len(notices))
	}
}

// Cutoff-reached: the stalled condition clears before ten minutes, so no alarm is raised.
func TestCutoffStalledRuleSilentWhenCutoffReached(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
		"cutoff":         "v0.9",
		"stuck_held":     1,
		"stuck_held_ids": []string{"item-a"},
	})
	appendRuleTestEvent(t, s, "drain.cutoff-stalled-cleared", "session", "loop", t0.Add(3*time.Minute), map[string]any{
		"cutoff": "v0.9",
	})
	if notices := pendingAtRule(t, e, now, t0.Add(time.Hour)); len(notices) != 0 {
		t.Fatalf("cutoff reached within 3m still alarmed: %+v", notices)
	}
}
