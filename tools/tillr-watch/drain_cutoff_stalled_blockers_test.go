package main

import (
	"strings"
	"testing"
	"time"
)

// Cutoff-stalled, stuck set changed: item-a clears while item-b stays stuck and the stall does
// not clear. The alert names the current blocker item-b and not the cleared item-a.
func TestCutoffStalledRuleNamesCurrentBlockersAfterStuckSetChanges(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
		"cutoff":         "v0.9",
		"stuck_held":     1,
		"stuck_held_ids": []string{"item-a"},
	})
	appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0.Add(2*time.Minute), map[string]any{
		"cutoff":         "v0.9",
		"stuck_held":     1,
		"stuck_held_ids": []string{"item-b"},
	})
	notices := pendingAtRule(t, e, now, t0.Add(13*time.Minute))
	if len(notices) != 1 {
		t.Fatalf("stalled above cutoff after stuck set changed: %d notices, want 1", len(notices))
	}
	summary := notices[0].Bundle.Guidance.Summary
	if !strings.Contains(summary, "item-b") || strings.Contains(summary, "item-a") {
		t.Fatalf("alert names the wrong blockers after the stuck set changed: %q", summary)
	}
}

// Cutoff-stalled: the alert names the stuck item IDs it blocks the cutoff with.
func TestCutoffStalledRuleNamesStuckItems(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
		"cutoff":         "v0.9",
		"stuck_held":     2,
		"stuck_held_ids": []string{"item-a", "item-b"},
	})
	notices := pendingAtRule(t, e, now, t0.Add(11*time.Minute))
	if len(notices) != 1 {
		t.Fatalf("stalled above cutoff for 11m: %d notices, want 1", len(notices))
	}
	if summary := notices[0].Bundle.Guidance.Summary; !strings.Contains(summary, "item-a") || !strings.Contains(summary, "item-b") {
		t.Fatalf("alert does not name the stuck items: %q", summary)
	}
}

// Cutoff-stalled, blockers churn faster than the rule's wait: the stuck IDs change every four
// minutes while the stall persists. The drain records each update at the original stall start,
// so the ten-minute wait is not restarted and the alert fires at eleven minutes naming the
// current blocker only.
func TestCutoffStalledRuleWaitSurvivesBlockerChurn(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	for _, id := range []string{"item-a", "item-b", "item-c"} {
		appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
			"cutoff":         "v0.9",
			"stuck_held":     1,
			"stuck_held_ids": []string{id},
		})
	}
	notices := pendingAtRule(t, e, now, t0.Add(11*time.Minute))
	if len(notices) != 1 {
		t.Fatalf("stall churning blockers for 11m: %d notices, want 1", len(notices))
	}
	summary := notices[0].Bundle.Guidance.Summary
	if !strings.Contains(summary, "item-c") || strings.Contains(summary, "item-a") {
		t.Fatalf("alert names the wrong blockers under churn: %q", summary)
	}
}

// Cutoff-stalled, stuck count changed with the same IDs: the update names the current count.
func TestCutoffStalledRuleReportsCurrentStuckCount(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
		"cutoff":         "v0.9",
		"stuck_held":     1,
		"stuck_held_ids": []string{"item-a"},
	})
	appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
		"cutoff":         "v0.9",
		"stuck_held":     2,
		"stuck_held_ids": []string{"item-a"},
	})
	notices := pendingAtRule(t, e, now, t0.Add(11*time.Minute))
	if len(notices) != 1 {
		t.Fatalf("stall with a changed count: %d notices, want 1", len(notices))
	}
	if summary := notices[0].Bundle.Guidance.Summary; !strings.Contains(summary, "2 item(s)") {
		t.Fatalf("alert does not report the current stuck count: %q", summary)
	}
}
