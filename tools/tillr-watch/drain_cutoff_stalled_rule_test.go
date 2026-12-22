package main

import (
	"encoding/json"
	"strings"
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
		"loop_running":   0,
		"loop_ready":     0,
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
		"loop_running":   0,
		"loop_ready":     0,
		"stuck_held_ids": []string{"item-a"},
	})
	appendRuleTestEvent(t, s, "drain.cutoff-stalled-cleared", "session", "loop", t0.Add(3*time.Minute), map[string]any{
		"cutoff": "v0.9",
	})
	if notices := pendingAtRule(t, e, now, t0.Add(time.Hour)); len(notices) != 0 {
		t.Fatalf("cutoff reached within 3m still alarmed: %+v", notices)
	}
}

// A stall that opens with stuck holds above the cutoff and nothing running or ready anywhere in
// the loop carries the zero loop counts and the stuck item IDs, and the alert text names them.
func TestCutoffStalledRuleAlertNamesStuckItems(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
		"cutoff":         "v0.9",
		"running":        0,
		"ready":          0,
		"loop_running":   0,
		"loop_ready":     0,
		"stuck_held":     2,
		"below_held":     1,
		"stuck_held_ids": []string{"item-a", "item-b"},
	})
	notices := pendingAtRule(t, e, now, t0.Add(11*time.Minute))
	if len(notices) != 1 {
		t.Fatalf("stalled above cutoff for 11m: %d notices, want 1", len(notices))
	}
	text, err := json.Marshal(notices[0].Bundle.Guidance)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"nothing runs or is ready anywhere in the loop", "2 item(s)", "item-a", "item-b"} {
		if !strings.Contains(string(text), want) {
			t.Fatalf("alert guidance %s missing %q", text, want)
		}
	}
}

// A below-cutoff run that is live keeps the stall clear: the drain records the stall only once
// that run ends, so a run that starts inside the ten-minute wait cancels the alarm.
func TestCutoffStalledRuleSilentWhileBelowCutoffRunIsLive(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
		"cutoff":         "v0.9",
		"loop_running":   0,
		"loop_ready":     0,
		"stuck_held":     1,
		"stuck_held_ids": []string{"item-a"},
	})
	appendRuleTestEvent(t, s, "drain.cutoff-stalled-cleared", "session", "loop", t0.Add(2*time.Minute), map[string]any{
		"cutoff": "v0.9",
	})
	if notices := pendingAtRule(t, e, now, t0.Add(30*time.Minute)); len(notices) != 0 {
		t.Fatalf("stall cleared by a below-cutoff run still alarmed: %+v", notices)
	}
}

func TestCutoffStalledRuleKeepsPressureThroughBlockerChurn(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	stalled := func(session, item string) {
		// The producer retains the original start time when the blocker set changes.
		appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", session, t0, map[string]any{
			"cutoff": "v0.9", "loop_running": 0, "loop_ready": 0, "stuck_held": 1, "stuck_held_ids": []string{item},
		})
	}
	stalled("first-session", "first-blocker")
	if notices := pendingAtRule(t, e, now, t0.Add(9*time.Minute)); len(notices) != 0 {
		t.Fatalf("alarm before 10m: %+v", notices)
	}
	if notices := pendingAtRule(t, e, now, t0.Add(10*time.Minute)); len(notices) != 1 {
		t.Fatalf("expected one alarm at 10m: %+v", notices)
	}
	stalled("next-session", "next-blocker")
	appendRuleTestEvent(t, s, "item.add", "item", "unrelated", t0.Add(11*time.Minute), map[string]any{"item_id": "unrelated"})
	notices := pendingAtRule(t, e, now, t0.Add(11*time.Minute))
	if len(notices) != 1 || !strings.Contains(notices[0].Bundle.Guidance.Summary, "next-blocker") || !strings.Contains(notices[0].Bundle.Guidance.Summary, "11m") {
		t.Fatalf("expected one alarm naming the new blocker without restarting the wait: %+v", notices)
	}
	appendRuleTestEvent(t, s, "drain.cutoff-stalled-cleared", "session", "next-session", t0.Add(12*time.Minute), map[string]any{"cutoff": "v0.9"})
	if notices := pendingAtRule(t, e, now, t0.Add(12*time.Minute)); len(notices) != 0 {
		t.Fatalf("alarm persisted after the stall cleared: %+v", notices)
	}
}

func TestCutoffStalledRuleNeedsZeroReadyAndStuckHolds(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		ready, running, held int
	}{
		{name: "empty or only below cutoff"},
		{name: "ready", ready: 1, held: 1},
		{name: "running", running: 1, held: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := loadShippedRuleForTest(t, "drain-cutoff-stalled")
			t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
			s, e, now := openRuleEvalStore(t, rule, t0)
			appendRuleTestEvent(t, s, "drain.cutoff-stalled", "session", "loop", t0, map[string]any{
				"cutoff": "v0.9", "loop_running": tc.running, "loop_ready": tc.ready, "stuck_held": tc.held, "below_held": 1,
			})
			if notices := pendingAtRule(t, e, now, t0.Add(11*time.Minute)); len(notices) != 0 {
				t.Fatalf("non-stall sample alarmed: %+v", notices)
			}
		})
	}
}
