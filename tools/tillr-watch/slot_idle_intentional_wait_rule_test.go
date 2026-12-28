package main

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// A slot idle only because the drain is intentionally waiting (dispatch-scope
// pause or backend quota window) must not alarm; any genuine reason must.
func TestSlotIdleRuleSilentOnIntentionalWaits(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-slot-idle")

	cases := map[string][]string{
		"dispatch_scope_pause":                {"intake-source-paused"},
		"quota_window":                        {"backend-window"},
		"quota_window_and_scope_pause":        {"backend-window", "intake-source-paused"},
		"named_dispatch_scope_pause":          {"intake-source-paused: sync-plan"},
		"multi_source_scope_pauses":           {"intake-source-paused: sync-design", "intake-source-paused: sync-plan"},
		"quota_window_and_named_pause":        {"backend-window", "intake-source-paused: sync-plan"},
		"reverse_ordered_pause_window":        {"intake-source-paused", "backend-window"},
		"explicit_scope_with_parked_items":    {"intake-source-paused", "blocked", "conflict-owner", "question-blocked-external", "condition-wait"},
		"roadmap_focus_with_milestone_cutoff": {"intake-source-paused: sync-plan", "held behind milestone cutoff v0.9 (unplaced)"},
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
		"legacy_disk_wait_without_flag":        {"worktree-bound"},
		"genuine_reason":                       {"no-lane"},
		"genuine_with_scope_pause":             {"intake-source-paused", "no-lane"},
		"genuine_with_cutoff_and_parked_items": {"held behind milestone cutoff v0.9", "conflict-owner", "no-lane"},
		"genuine_with_quota_window":            {"backend-window", "no-lane"},
		"genuine_with_worktree_bound":          {"worktree-bound", "no-lane"},
		"quota_window_with_scope_pause_extra":  {"backend-window", "intake-source-paused", "no-lane"},
		"empty_reasons":                        []string{},
		"no_reason":                            nil,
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

func TestSlotIdleRuleStartsTimerWhenLastDiskHolderEnds(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-slot-idle")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)
	// Live slot-idle samples come from the sibling telemetry database.
	tel, err := sql.Open("sqlite", filepath.Join(filepath.Dir(s.Path()), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer tel.Close()
	if _, err := tel.Exec(`CREATE TABLE telemetry_samples (seq INTEGER PRIMARY KEY, ts INTEGER, kind TEXT, object_type TEXT, object_id TEXT, payload TEXT)`); err != nil {
		t.Fatal(err)
	}
	appendSample := func(at time.Time, kind string, payload map[string]any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tel.Exec(`INSERT INTO telemetry_samples (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'session', 'loop', ?)`, at.UnixMilli(), kind, string(body)); err != nil {
			t.Fatal(err)
		}
	}
	idle := func(at time.Time, active int, waiting bool) {
		payload := map[string]any{
			"free_slots": 2 - active, "active_slots": active, "slot_limit": 2,
			"ready_items": []string{"item-ready"}, "reasons": []string{"worktree-bound"},
		}
		if waiting {
			payload["waiting_on_disk"] = true
		}
		appendSample(at, "drain.slot-idle", payload)
	}
	clear := func(at time.Time) {
		appendSample(at, "drain.slot-idle-cleared", map[string]any{})
	}
	for i := range 2 {
		at := t0.Add(time.Duration(i) * 10 * time.Minute)
		idle(at, 1, true)
		if notices := pendingAtRule(t, e, now, at.Add(3*time.Minute)); len(notices) != 0 {
			t.Fatalf("disk wait with an active worker alarmed: %+v", notices)
		}
		clear(at.Add(4 * time.Minute))
	}
	idle(t0.Add(20*time.Minute), 1, true)
	ended := t0.Add(23 * time.Minute)
	clear(ended)
	idle(ended, 0, false)
	if notices := pendingAtRule(t, e, now, ended.Add(2*time.Minute-time.Millisecond)); len(notices) != 0 {
		t.Fatalf("disk stall alarmed before its new timer elapsed: %+v", notices)
	}
	if notices := pendingAtRule(t, e, now, ended.Add(2*time.Minute)); len(notices) != 1 || notices[0].Bundle.RuleID != rule.ID {
		t.Fatalf("disk stall notices = %+v, want one %s after two minutes", notices, rule.ID)
	}
}
