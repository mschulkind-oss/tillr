package main

import (
	"testing"
	"time"
)

func TestDrainPerfPressureRuleAlertsAndClears(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-perf-pressure")
	if rule.Delivery.Remediation != "escalate" || rule.Delivery.Receiver != "operator-session" {
		t.Fatalf("unexpected pressure delivery: %+v", rule.Delivery)
	}
	t0 := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	for i, payload := range []map[string]any{
		{"consecutive_captures": 3},
		{"consecutive_captures": 3, "bug_signal": "", "active_workers": 1},
		{"consecutive_captures": 2, "bug_signal": "idle_drain_pressure"},
		{"consecutive_captures": 3, "bug_signal": "idle_drain_pressure"},
	} {
		at := t0.Add(time.Duration(i) * time.Minute)
		appendRuleTestEvent(t, s, "perf.pressure.breach", "drain", "flight-recorder", at, payload)
		want := 0
		if i == 3 {
			want = 1
		}
		notices := pendingAtRule(t, e, now, at.Add(time.Second))
		if len(notices) != want {
			t.Fatalf("payload %+v: want %d alerts, got %+v", payload, want, notices)
		}
		if want == 1 {
			escalation := notices[0].Bundle.Escalation
			if escalation == nil || escalation.EscalatedTo != "operator-session" {
				t.Fatalf("want an operator-session escalation, got %+v", escalation)
			}
		}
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
