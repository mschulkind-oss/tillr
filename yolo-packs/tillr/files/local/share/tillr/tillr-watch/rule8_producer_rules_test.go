package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func loadShippedRuleForTest(t *testing.T, ruleID string) watch.Rule {
	t.Helper()
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing rule %s", ruleID)
	}
	r := rules[idx]
	if r.Delivery.Remediation != watch.RemediationEscalate || r.Delivery.Receiver != "operator-session" {
		t.Fatalf("rule %s delivery = %+v, want escalate/operator-session (no autonomous remedies)", ruleID, r.Delivery)
	}
	return r
}

func openRuleEvalStore(t *testing.T, rule watch.Rule, t0 time.Time) (*store.Store, *watch.Evaluator, *time.Time) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := t0
	e := &watch.Evaluator{
		Store: s,
		Rules: []watch.Rule{rule},
		Clock: func() time.Time { return now },
	}
	if results, err := e.EvaluateRules(ctx); err != nil || len(results) != 1 || results[0].Diagnostic() != "" {
		t.Fatalf("baseline EvaluateRules = (%+v, %v)", results, err)
	}
	return s, e, &now
}

func pendingAtRule(t *testing.T, e *watch.Evaluator, now *time.Time, at time.Time) []watch.Notice {
	t.Helper()
	*now = at
	results, err := e.EvaluateRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Diagnostic() != "" {
		t.Fatalf("unexpected evaluation results: %+v", results)
	}
	notices, err := e.Pending(context.Background(), "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	return notices
}

func appendRuleTestEvent(t *testing.T, s *store.Store, kind, objectType, objectID string, at time.Time, payload any) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       kind,
			ObjectType: objectType,
			ObjectID:   &objectID,
			At:         at,
			Payload:    body,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRepairRefusedRule(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-repair-refused")
	if rule.When.Pattern != watch.CountInWindow || rule.When.ForEach != "repaired_checks" || rule.When.GroupBy != "check_id" || rule.When.Threshold != 2 {
		t.Fatalf("unexpected when config: %+v", rule.When)
	}

	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)

	// 1. Ordinary refusal (no repaired_checks) + 1 fixer refusal for chk-a + 1 revert refusal for chk-b -> 0 notices.
	appendRuleTestEvent(t, s, "drain.refusal", "run", "run-ord-1", t0, map[string]any{
		"step":    "no-op",
		"item_id": "item-ord",
	})
	// Non-hold auto-return refusals (classify-no-decision, report-missing) on a fixer
	// carry repaired_checks too, but must not count as repair refusals.
	appendRuleTestEvent(t, s, "drain.refusal", "run", "run-fixer-cnd-1", t0.Add(15*time.Second), map[string]any{
		"step":            "classify-no-decision",
		"item_id":         "fixer-main-222222222222",
		"repaired_checks": []map[string]string{{"check_id": "chk-c"}},
	})
	appendRuleTestEvent(t, s, "drain.refusal", "run", "run-fixer-cnd-2", t0.Add(30*time.Second), map[string]any{
		"step":            "classify-no-decision",
		"item_id":         "fixer-main-222222222222",
		"repaired_checks": []map[string]string{{"check_id": "chk-c"}},
	})
	appendRuleTestEvent(t, s, "drain.refusal", "run", "run-fixer-rm-1", t0.Add(40*time.Second), map[string]any{
		"step":            "report-missing",
		"item_id":         "fixer-main-333333333333",
		"repaired_checks": []map[string]string{{"check_id": "chk-d"}},
	})
	appendRuleTestEvent(t, s, "drain.refusal", "run", "run-fixer-rm-2", t0.Add(50*time.Second), map[string]any{
		"step":            "report-missing",
		"item_id":         "fixer-main-333333333333",
		"repaired_checks": []map[string]string{{"check_id": "chk-d"}},
	})
	appendRuleTestEvent(t, s, "drain.refusal", "run", "run-fixer-1", t0.Add(time.Minute), map[string]any{
		"step":            "gate",
		"item_id":         "fixer-main-111111111111",
		"repaired_checks": []map[string]string{{"check_id": "chk-a"}},
	})
	appendRuleTestEvent(t, s, "drain.revert", "landing", "deadbeef1111", t0.Add(2*time.Minute), map[string]string{
		"landing": "deadbeef1111",
	})
	appendRuleTestEvent(t, s, "drain.revert", "landing", "deadbeef2222", t0.Add(3*time.Minute), map[string]any{
		"landing":         "deadbeef2222",
		"result":          "not-possible",
		"repaired_checks": []map[string]string{{"check_id": "chk-b"}},
	})
	if notices := pendingAtRule(t, e, now, t0.Add(4*time.Minute)); len(notices) != 0 {
		t.Fatalf("notices before second refusal for same check = %+v, want 0", notices)
	}

	// 2. Second refusal for chk-a (via drain.revert not-possible) -> fires 1 notice for chk-a.
	appendRuleTestEvent(t, s, "drain.revert", "landing", "deadbeef3333", t0.Add(5*time.Minute), map[string]any{
		"landing":         "deadbeef3333",
		"result":          "not-possible",
		"repaired_checks": []map[string]string{{"check_id": "chk-a"}},
	})
	notices := pendingAtRule(t, e, now, t0.Add(6*time.Minute))
	if len(notices) != 1 || notices[0].Bundle.Subject != "chk-a" {
		t.Fatalf("notices after second refusal = %+v, want 1 for chk-a", notices)
	}

	appendRuleTestEvent(t, s, "drain.repair-cleared", "trunk", "main", t0.Add(7*time.Minute), map[string]any{
		"commit":          "fixed-commit",
		"repaired_checks": []map[string]string{{"check_id": "chk-a"}},
	})
	if notices := pendingAtRule(t, e, now, t0.Add(8*time.Minute)); len(notices) != 0 {
		t.Fatalf("notices after watermark recovery = %+v, want 0", notices)
	}
}

func TestSlotIdleRule(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-slot-idle")
	if rule.When.Pattern != watch.DurationWithoutEvent || rule.When.GroupBy != "global" || rule.When.ThresholdDuration != 2*time.Minute {
		t.Fatalf("unexpected when config: %+v", rule.When)
	}

	t.Run("fires_after_2m_and_clears_on_cleared_event", func(t *testing.T) {
		t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
		s, e, now := openRuleEvalStore(t, rule, t0)

		appendRuleTestEvent(t, s, "drain.slot-idle", "session", "sess-1", t0, map[string]any{
			"free_slots":   1,
			"active_slots": 1,
			"slot_limit":   2,
			"ready_items":  []string{"item-ready"},
			"reasons":      []string{"worktree-bound"},
		})

		if notices := pendingAtRule(t, e, now, t0.Add(90*time.Second)); len(notices) != 0 {
			t.Fatalf("fired before 2m: %+v", notices)
		}

		notices := pendingAtRule(t, e, now, t0.Add(2*time.Minute+time.Second))
		if len(notices) != 1 || notices[0].Bundle.RuleID != "drain-slot-idle" {
			t.Fatalf("notices at 2m = %+v, want 1 drain-slot-idle", notices)
		}

		appendRuleTestEvent(t, s, "drain.slot-idle-cleared", "session", "sess-1", now.Add(time.Second), map[string]any{
			"free_slots":   0,
			"active_slots": 2,
			"slot_limit":   2,
		})
		if notices := pendingAtRule(t, e, now, now.Add(2*time.Second)); len(notices) != 0 {
			t.Fatalf("alert did not clear on drain.slot-idle-cleared: %+v", notices)
		}
	})

	t.Run("does_not_fire_if_cleared_within_2m", func(t *testing.T) {
		t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
		s, e, now := openRuleEvalStore(t, rule, t0)

		appendRuleTestEvent(t, s, "drain.slot-idle", "session", "sess-1", t0, map[string]any{
			"free_slots": 1, "active_slots": 1, "slot_limit": 2, "ready_items": []string{"item-ready"},
		})
		appendRuleTestEvent(t, s, "drain.slot-idle-cleared", "session", "sess-1", t0.Add(time.Minute), map[string]any{
			"free_slots": 0, "active_slots": 2, "slot_limit": 2,
		})
		if notices := pendingAtRule(t, e, now, t0.Add(3*time.Minute)); len(notices) != 0 {
			t.Fatalf("notices = %+v, want 0 when cleared within 2m", notices)
		}
	})
}

func TestSameClassTwiceRule(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-same-class-twice")
	if rule.When.Pattern != watch.CountInWindow || rule.When.GroupBy != "incident_class" || rule.When.Threshold != 2 {
		t.Fatalf("unexpected when config: %+v", rule.When)
	}

	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)

	// 2 items without incident_class, 1 with class-a, 1 with class-b -> 0 notices.
	appendRuleTestEvent(t, s, "item.add", "item", "item-1", t0, map[string]any{"item_id": "item-1"})
	appendRuleTestEvent(t, s, "item.add", "item", "item-2", t0.Add(time.Second), map[string]any{"item_id": "item-2", "incident_class": ""})
	appendRuleTestEvent(t, s, "item.add", "item", "item-3", t0.Add(2*time.Second), map[string]any{"item_id": "item-3", "incident_class": "class-a"})
	appendRuleTestEvent(t, s, "item.add", "item", "item-4", t0.Add(3*time.Second), map[string]any{"item_id": "item-4", "incident_class": "class-b"})
	if notices := pendingAtRule(t, e, now, t0.Add(time.Minute)); len(notices) != 0 {
		t.Fatalf("notices before second incident of same class = %+v, want 0", notices)
	}

	// Second incident under class-a -> fires 1 notice for class-a.
	appendRuleTestEvent(t, s, "item.add", "item", "item-5", t0.Add(2*time.Minute), map[string]any{"item_id": "item-5", "incident_class": "class-a"})
	notices := pendingAtRule(t, e, now, t0.Add(3*time.Minute))
	if len(notices) != 1 || notices[0].Bundle.Subject != "class-a" {
		t.Fatalf("notices after second class-a incident = %+v, want 1 for class-a", notices)
	}
}

// A revert that stays not-possible for one landing is re-recorded on every heavy
// proof while its fixer is open. Those re-records are one refusal of one landing, so
// they must not count as a second repair refusal for the check.
func TestRepairRefusedRuleCountsDistinctLandings(t *testing.T) {
	rule := loadShippedRuleForTest(t, "drain-repair-refused")
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s, e, now := openRuleEvalStore(t, rule, t0)

	for i := range 3 {
		appendRuleTestEvent(t, s, "drain.revert", "landing", "deadbeef4444", t0.Add(time.Duration(i)*time.Minute), map[string]any{
			"landing":         "deadbeef4444",
			"result":          "not-possible",
			"repaired_checks": []map[string]string{{"check_id": "chk-e"}},
		})
	}
	if notices := pendingAtRule(t, e, now, t0.Add(4*time.Minute)); len(notices) != 0 {
		t.Fatalf("re-recorded refusal of one landing fired %+v, want 0", notices)
	}

	appendRuleTestEvent(t, s, "drain.revert", "landing", "deadbeef5555", t0.Add(5*time.Minute), map[string]any{
		"landing":         "deadbeef5555",
		"result":          "not-possible",
		"repaired_checks": []map[string]string{{"check_id": "chk-e"}},
	})
	if notices := pendingAtRule(t, e, now, t0.Add(6*time.Minute)); len(notices) != 1 || notices[0].Bundle.Subject != "chk-e" {
		t.Fatalf("second landing refused for chk-e: notices = %+v, want 1 for chk-e", notices)
	}
}
