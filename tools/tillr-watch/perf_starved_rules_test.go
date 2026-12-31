package main

import (
	"testing"
	"time"
)

func TestDrainPerfPressureRuleAlertsAndClears(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-perf-pressure")
	t0 := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)

	// Fewer than 3 consecutive captures must not alert.
	appendRuleTestEvent(t, s, "perf.pressure.breach", "drain", "flight-recorder", t0, map[string]any{
		"consecutive_captures": 2,
		"profile_directory":    "/workspace/.tillr/loop/profiles",
		"cpu_pct":              200.0,
		"alloc_mb_per_sec":     120.0,
		"io_rchar_mb_per_sec":  10.0,
	})
	if notices := pendingAtRule(t, e, now, t0.Add(time.Minute)); len(notices) != 0 {
		t.Fatalf("unexpected alert for 2 consecutive captures: %+v", notices)
	}

	// >= 3 consecutive captures must alert.
	appendRuleTestEvent(t, s, "perf.pressure.breach", "drain", "flight-recorder", t0.Add(2*time.Minute), map[string]any{
		"consecutive_captures": 3,
		"profile_directory":    "/workspace/.tillr/loop/profiles",
		"cpu_pct":              262.0,
		"alloc_mb_per_sec":     151.6,
		"io_rchar_mb_per_sec":  88.7,
	})
	if notices := pendingAtRule(t, e, now, t0.Add(3*time.Minute)); len(notices) != 1 {
		t.Fatalf("want 1 alert after 3 consecutive captures, got %d: %+v", len(notices), notices)
	}

	// perf.pressure.cleared must clear the alert.
	appendRuleTestEvent(t, s, "perf.pressure.cleared", "drain", "flight-recorder", t0.Add(4*time.Minute), map[string]any{})
	if notices := pendingAtRule(t, e, now, t0.Add(5*time.Minute)); len(notices) != 0 {
		t.Fatalf("alert did not clear after perf.pressure.cleared: %+v", notices)
	}
}

func TestDrainStarvedBelowMinLanesRule(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-starved-below-min-lanes")
	t0 := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)

	appendRuleTestEvent(t, s, "drain.slot-idle", "session", "loop", t0, map[string]any{
		"free_slots":     0,
		"active_slots":   0,
		"active_workers": 0,
		"min_lanes":      2,
		"slot_limit":     0,
		"ready_count":    1,
		"ready_items":    []string{"item-1"},
		"reasons":        []string{"host-pressure"},
	})
	if notices := pendingAtRule(t, e, now, t0.Add(4*time.Minute)); len(notices) != 0 {
		t.Fatalf("alert fired before 5m threshold: %+v", notices)
	}
	if notices := pendingAtRule(t, e, now, t0.Add(5*time.Minute)); len(notices) != 1 {
		t.Fatalf("want 1 alert at 5m starvation below min_lanes, got %d: %+v", len(notices), notices)
	}

	appendRuleTestEvent(t, s, "drain.slot-idle-cleared", "session", "loop", t0.Add(6*time.Minute), map[string]any{
		"free_slots":   0,
		"active_slots": 2,
		"slot_limit":   2,
	})
	if notices := pendingAtRule(t, e, now, t0.Add(7*time.Minute)); len(notices) != 0 {
		t.Fatalf("alert did not clear after drain.slot-idle-cleared: %+v", notices)
	}
}
