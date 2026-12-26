package main

import (
	"testing"
	"time"
)

// A slot idle only because the drain is intentionally waiting (dispatch-scope
// pause or backend quota window) must not alarm; any genuine reason must.
func TestSlotIdleRuleSilentOnIntentionalWaits(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-slot-idle")

	cases := map[string][]string{
		"dispatch_scope_pause":         {"intake-source-paused"},
		"quota_window":                 {"backend-window"},
		"quota_window_and_scope_pause": {"backend-window", "intake-source-paused"},
		"named_dispatch_scope_pause":   {"intake-source-paused: sync-plan"},
		"multi_source_scope_pauses":    {"intake-source-paused: sync-design", "intake-source-paused: sync-plan"},
		"quota_window_and_named_pause": {"backend-window", "intake-source-paused: sync-plan"},
		"reverse_ordered_pause_window": {"intake-source-paused", "backend-window"},
		"worktree_bound":               {"worktree-bound"},
		"worktree_bound_with_pause":    {"intake-source-paused", "worktree-bound"},
		"worktree_bound_with_quota":    {"backend-window", "worktree-bound"},
	}
	for name, reasons := range cases {
		t.Run(name, func(t *testing.T) {
			t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
			s, e, now := openRuleEvalStore(t, rule, t0)
			appendRuleTestEvent(t, s, "drain.slot-idle", "session", "loop", t0, map[string]any{
				"free_slots":   2,
				"active_slots": 0,
				"slot_limit":   2,
				"ready_items":  []string{"item-paused"},
				"reasons":      reasons,
			})
			if notices := pendingAtRule(t, e, now, t0.Add(time.Hour)); len(notices) != 0 {
				t.Fatalf("intentional wait %v alarmed: %+v", reasons, notices)
			}
		})
	}
}

// Genuine stalls keep alarming at two minutes, including when an intentional
// reason shares the transition with a genuine one, or when no reason (omitted
// or an explicit empty list) is given.
func TestSlotIdleRuleStillAlarmsOnGenuineStalls(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-slot-idle")

	cases := map[string][]string{
		"genuine_reason":                      {"no-lane"},
		"genuine_with_scope_pause":            {"intake-source-paused", "no-lane"},
		"genuine_with_quota_window":           {"backend-window", "no-lane"},
		"genuine_with_worktree_bound":         {"worktree-bound", "no-lane"},
		"quota_window_with_scope_pause_extra": {"backend-window", "intake-source-paused", "no-lane"},
		"empty_reasons":                       []string{},
		"no_reason":                           nil,
	}
	for name, reasons := range cases {
		t.Run(name, func(t *testing.T) {
			t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
			s, e, now := openRuleEvalStore(t, rule, t0)
			payload := map[string]any{
				"free_slots":   1,
				"active_slots": 1,
				"slot_limit":   2,
				"ready_items":  []string{"item-stuck"},
			}
			if reasons != nil {
				payload["reasons"] = reasons
			}
			appendRuleTestEvent(t, s, "drain.slot-idle", "session", "loop", t0, payload)
			if notices := pendingAtRule(t, e, now, t0.Add(2*time.Minute+time.Second)); len(notices) != 1 || notices[0].Bundle.RuleID != "drain-slot-idle" {
				t.Fatalf("genuine stall %v notices = %+v, want 1 drain-slot-idle", reasons, notices)
			}
		})
	}
}
