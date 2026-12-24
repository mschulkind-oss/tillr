package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestTrunkRedNoRepairRule(t *testing.T) {
	const ruleID = "trunk-red-no-repair"
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}
	rule := rules[idx]
	if rule.When.Pattern != watch.DurationWithoutEvent || rule.When.GroupBy != "global" || rule.When.ThresholdDuration != 10*time.Minute || rule.When.Window <= 10*time.Minute {
		t.Fatalf("unexpected when config: %+v", rule.When)
	}
	if rule.Delivery.Remediation != watch.RemediationEscalate || rule.Delivery.Receiver != "operator-session" {
		t.Fatalf("unexpected delivery config: %+v", rule.Delivery)
	}

	openEvaluator := func(t *testing.T, t0 time.Time) (*store.Store, *watch.Evaluator, *time.Time) {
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
		return s, e, &now
	}

	appendEvent := func(t *testing.T, s *store.Store, kind, objectType, objectID string, at time.Time, payload any) {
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

	appendRedProof := func(t *testing.T, s *store.Store, tipSHA string, at time.Time) {
		t.Helper()
		appendEvent(t, s, "drain.heavy-progress", "commit", tipSHA, at, map[string]any{
			"phase":          "ended",
			"outcome":        "red",
			"tip_sha":        tipSHA,
			"failing_checks": []string{"go-test-tillr-drain"},
		})
	}

	pendingAt := func(t *testing.T, e *watch.Evaluator, now *time.Time, at time.Time) []watch.Notice {
		t.Helper()
		*now = at
		results, err := e.EvaluateRules(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 1 || results[0].ID != ruleID || results[0].Diagnostic() != "" || results[0].Skipped != 0 {
			t.Fatalf("unexpected evaluation results: %+v", results)
		}
		notices, err := e.Pending(context.Background(), "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	t.Run("fires_after_10m_without_autonomous_remedy", func(t *testing.T) {
		t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		s, e, now := openEvaluator(t, t0)

		if notices := pendingAt(t, e, now, t0); len(notices) != 0 {
			t.Fatalf("expected 0 notices on empty store, got %+v", notices)
		}

		appendRedProof(t, s, "abc1234", t0)
		// Unrelated item.add must not suppress the 10m timer.
		appendEvent(t, s, "item.add", "item", "item-unrelated", t0.Add(time.Minute), map[string]any{
			"item_id": "item-unrelated",
		})
		if notices := pendingAt(t, e, now, t0.Add(9*time.Minute+59*time.Second)); len(notices) != 0 {
			t.Fatalf("expected 0 notices before 10m, got %+v", notices)
		}

		notices := pendingAt(t, e, now, t0.Add(10*time.Minute))
		if len(notices) != 1 {
			t.Fatalf("expected 1 notice at 10m, got %+v", notices)
		}
		got := notices[0]
		if got.Bundle.RuleID != ruleID || got.Bundle.Subject != "global" || got.Bundle.Severity != "warning" {
			t.Fatalf("unexpected notice bundle: %+v", got.Bundle)
		}
		if !strings.Contains(got.Bundle.Guidance.Summary, "10m") || !strings.Contains(got.Bundle.Guidance.Summary, "abc1234") {
			t.Fatalf("summary lacks elapsed or tip_sha: %q", got.Bundle.Guidance.Summary)
		}

		// Verify evaluating and firing the rule executed no autonomous remedies:
		// no new items rows and no non-watch events were written.
		var nonWatchEventCount, itemCount int
		if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			if err := rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind NOT LIKE 'watch.%'`).Scan(&nonWatchEventCount); err != nil {
				return err
			}
			return rd.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&itemCount)
		}); err != nil {
			t.Fatal(err)
		}
		if nonWatchEventCount != 2 || itemCount != 0 {
			t.Fatalf("expected no autonomous remedies (nonWatchEvents=2 items=0), got nonWatchEvents=%d items=%d", nonWatchEventCount, itemCount)
		}
	})

	t.Run("active_express_trunk_repair_prevents_reopening", func(t *testing.T) {
		t0 := time.Date(2026, 12, 4, 12, 30, 0, 0, time.UTC)
		s, e, now := openEvaluator(t, t0)
		if notices := pendingAt(t, e, now, t0); len(notices) != 0 {
			t.Fatalf("expected no notice before the red proof, got %+v", notices)
		}

		appendRedProof(t, s, "red-active", t0)
		appendEvent(t, s, "item.add", "item", "item-express-repair", t0.Add(5*time.Minute), map[string]any{
			"item_id":      "item-express-repair",
			"state":        "in-queue",
			"express":      true,
			"trunk_repair": true,
		})
		if notices := pendingAt(t, e, now, t0.Add(10*time.Minute)); len(notices) != 0 {
			t.Fatalf("active express trunk repair must prevent the notice, got %+v", notices)
		}
		if notices := pendingAt(t, e, now, t0.Add(20*time.Minute)); len(notices) != 0 {
			t.Fatalf("active express trunk repair must not reopen the notice, got %+v", notices)
		}
	})

	t.Run("suppressed_and_cleared_by_drain_revert", func(t *testing.T) {
		t0 := time.Date(2026, 12, 4, 13, 0, 0, 0, time.UTC)
		s, e, now := openEvaluator(t, t0)

		appendRedProof(t, s, "red1", t0)
		appendEvent(t, s, "drain.revert", "landing", "red1", t0.Add(5*time.Minute), map[string]any{
			"result": "reverted",
		})
		if notices := pendingAt(t, e, now, t0.Add(12*time.Minute)); len(notices) != 0 {
			t.Fatalf("expected 0 notices when drain.revert arrived within 10m, got %+v", notices)
		}

		// Fire after 10m, then clear once replay verifies a revert is unnecessary.
		t1 := t0.Add(20 * time.Minute)
		appendRedProof(t, s, "red2", t1)
		if notices := pendingAt(t, e, now, t1.Add(10*time.Minute)); len(notices) != 1 {
			t.Fatalf("expected 1 notice at 10m, got %+v", notices)
		}
		appendEvent(t, s, "drain.revert", "landing", "red2", t1.Add(11*time.Minute), map[string]any{
			"result": "dropped",
		})
		if notices := pendingAt(t, e, now, t1.Add(11*time.Minute+time.Second)); len(notices) != 0 {
			t.Fatalf("expected 0 notices after verified drop cleared episode, got %+v", notices)
		}
	})

	t.Run("filed_blocked_fixer_preserves_escalation", func(t *testing.T) {
		t0 := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
		s, e, now := openEvaluator(t, t0)

		if notices := pendingAt(t, e, now, t0); len(notices) != 0 {
			t.Fatalf("expected no notice before the red proof, got %+v", notices)
		}
		appendRedProof(t, s, "red3", t0)
		fileBlockedFixer := func(id string, at time.Time) {
			appendEvent(t, s, "item.add", "item", id, at, map[string]any{"item_id": id})
			if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, 'Parked repair', 'blocked', ?)`, id, at.UnixMilli())
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		fileBlockedFixer("fixer-main-123", t0.Add(4*time.Minute))
		notices := pendingAt(t, e, now, t0.Add(10*time.Minute))
		if len(notices) != 1 {
			t.Fatalf("blocked filing before threshold: want one notice, got %+v", notices)
		}
		alertID := notices[0].AlertID

		fileBlockedFixer("fixer-main-456", t0.Add(11*time.Minute))
		appendEvent(t, s, "drain.revert", "landing", "red3", t0.Add(12*time.Minute), map[string]any{"result": "not-possible"})
		appendEvent(t, s, "drain.heavy-progress", "commit", "red3", t0.Add(13*time.Minute), map[string]any{
			"phase": "ended", "outcome": "cancelled", "tip_sha": "red3",
		})
		// Reload the evaluator with the same store as on watcher restart.
		e = &watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return *now }}
		notices = pendingAt(t, e, now, t0.Add(14*time.Minute))
		if len(notices) != 1 || notices[0].AlertID != alertID {
			t.Fatalf("filing, failed revert or cancelled proof changed the existing notice: %+v", notices)
		}
	})

	t.Run("suppressed_and_cleared_by_green_heavy_progress", func(t *testing.T) {
		t0 := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
		s, e, now := openEvaluator(t, t0)

		appendRedProof(t, s, "red5", t0)
		appendEvent(t, s, "drain.heavy-progress", "commit", "green5", t0.Add(6*time.Minute), map[string]any{
			"phase":   "ended",
			"outcome": "green",
			"tip_sha": "green5",
		})
		if notices := pendingAt(t, e, now, t0.Add(12*time.Minute)); len(notices) != 0 {
			t.Fatalf("expected 0 notices when green drain.heavy-progress arrived within 10m, got %+v", notices)
		}

		// Fire after 10m, then clear on green drain.heavy-progress.
		t1 := t0.Add(20 * time.Minute)
		appendRedProof(t, s, "red6", t1)
		if notices := pendingAt(t, e, now, t1.Add(10*time.Minute)); len(notices) != 1 {
			t.Fatalf("expected 1 notice at 10m, got %+v", notices)
		}
		appendEvent(t, s, "drain.heavy-progress", "commit", "green6", t1.Add(11*time.Minute), map[string]any{
			"phase":   "ended",
			"outcome": "green",
			"tip_sha": "green6",
		})
		if notices := pendingAt(t, e, now, t1.Add(11*time.Minute+time.Second)); len(notices) != 0 {
			t.Fatalf("expected 0 notices after green drain.heavy-progress cleared episode, got %+v", notices)
		}
	})
}
