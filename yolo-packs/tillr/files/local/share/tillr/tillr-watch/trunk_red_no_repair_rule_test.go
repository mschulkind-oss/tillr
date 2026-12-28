package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func writeCanonicalTrunkVerdict(t *testing.T, root string, green bool, at time.Time) {
	t.Helper()
	tip := gitIn(t, root, "rev-parse", "refs/heads/main")
	trunk := map[string]any{"tip_sha": tip, "green_sha": tip, "green": green}
	if !green {
		trunk["red_since_at"] = at.UTC().Format(time.RFC3339)
	}
	body, err := json.Marshal(map[string]any{"version": 1, "checks": map[string]any{}, "trunk": trunk})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".git", "tillr-gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "tillr-gate", "check-watermarks.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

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
		root := emptyGitRoot(t)
		writeCanonicalTrunkVerdict(t, root, false, t0)
		s := gitLeanStore(t)
		// tillr-item owns this column; the watch-only test schema does not carry it.
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`ALTER TABLE items ADD COLUMN trunk_repair INTEGER NOT NULL DEFAULT 0`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		now := t0
		e := &watch.Evaluator{
			Store: s,
			Root:  root,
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
		if nonWatchEventCount != 3 || itemCount != 0 {
			t.Fatalf("expected no autonomous remedies (nonWatchEvents=3 items=0), got nonWatchEvents=%d items=%d", nonWatchEventCount, itemCount)
		}
	})

	// moveRepair files or moves a repair the way tillr-item does: the row and its event
	// land in one transaction.
	moveRepair := func(t *testing.T, s *store.Store, kind, id, state string, express, trunkRepair bool, at time.Time) {
		t.Helper()
		if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items (item_id, title, state, express, trunk_repair, updated_at) VALUES (?, 'Repair', ?, ?, ?, ?)
				ON CONFLICT (item_id) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`, id, state, express, trunkRepair, at.UnixMilli())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		appendEvent(t, s, kind, "item", id, at, map[string]any{
			"item_id": id, "state": state, "express": express, "trunk_repair": trunkRepair,
		})
	}

	for _, tc := range []struct {
		name, id             string
		express, trunkRepair bool
		suppresses           bool
	}{
		{"trunk_repair_only", "heavy-repair-go-test", false, true, true},
		{"express_fixer_only", "fixer-main-abc123def456", true, false, true},
		{"express_and_trunk_repair", "item-express-repair", true, true, true},
		{"ordinary_express_item", "item-urgent-feature", true, false, false},
	} {
		t.Run("active_repair/"+tc.name, func(t *testing.T) {
			t0 := time.Date(2026, 12, 4, 12, 30, 0, 0, time.UTC)
			s, e, now := openEvaluator(t, t0)
			pendingAt(t, e, now, t0)

			appendRedProof(t, s, "red-first", t0)
			moveRepair(t, s, "item.add", tc.id, "in-queue", tc.express, tc.trunkRepair, t0.Add(5*time.Minute))
			want := 1
			if tc.suppresses {
				want = 0
			}
			if notices := pendingAt(t, e, now, t0.Add(20*time.Minute)); len(notices) != want {
				t.Fatalf("after first red proof: want %d notices, got %+v", want, notices)
			}
			if !tc.suppresses {
				return
			}

			// A second red proof must not forget the repair filed before it.
			t1 := t0.Add(30 * time.Minute)
			appendRedProof(t, s, "red-second", t1)
			if notices := pendingAt(t, e, now, t1.Add(20*time.Minute)); len(notices) != 0 {
				t.Fatalf("active repair must suppress a second red proof, got %+v", notices)
			}

			// Blocking the repair exposes the unresolved red proof; releasing it clears
			// the notice, and blocking it again reopens it.
			moveRepair(t, s, "item.update", tc.id, "blocked", tc.express, tc.trunkRepair, t1.Add(21*time.Minute))
			notices := pendingAt(t, e, now, t1.Add(21*time.Minute))
			if len(notices) != 1 || !strings.Contains(notices[0].Bundle.Guidance.Summary, "red-second") {
				t.Fatalf("blocked repair must alert on the newest red proof, got %+v", notices)
			}
			moveRepair(t, s, "item.update", tc.id, "in-queue", tc.express, tc.trunkRepair, t1.Add(22*time.Minute))
			if notices := pendingAt(t, e, now, t1.Add(22*time.Minute)); len(notices) != 0 {
				t.Fatalf("released repair must clear the notice, got %+v", notices)
			}
			moveRepair(t, s, "item.update", tc.id, "blocked", tc.express, tc.trunkRepair, t1.Add(23*time.Minute))
			if notices := pendingAt(t, e, now, t1.Add(23*time.Minute)); len(notices) != 1 {
				t.Fatalf("repair blocked again must alert again, got %+v", notices)
			}
			moveRepair(t, s, "item.update", tc.id, "in-queue", tc.express, tc.trunkRepair, t1.Add(24*time.Minute))

			// A landed repair waits for the next proof; if that proof is red with no
			// repair left, the clock starts again.
			moveRepair(t, s, "item.update", tc.id, "landed", tc.express, tc.trunkRepair, t1.Add(25*time.Minute))
			if notices := pendingAt(t, e, now, t1.Add(45*time.Minute)); len(notices) != 0 {
				t.Fatalf("landed repair must stay quiet until the next proof, got %+v", notices)
			}
			t2 := t1.Add(50 * time.Minute)
			appendRedProof(t, s, "red-third", t2)
			if notices := pendingAt(t, e, now, t2.Add(9*time.Minute)); len(notices) != 0 {
				t.Fatalf("want no notice before 10m, got %+v", notices)
			}
			if notices := pendingAt(t, e, now, t2.Add(10*time.Minute)); len(notices) != 1 {
				t.Fatalf("a landed repair must not hide a later red proof, got %+v", notices)
			}
		})
	}

	t.Run("closed_repair_does_not_suppress", func(t *testing.T) {
		t0 := time.Date(2026, 12, 4, 12, 45, 0, 0, time.UTC)
		s, e, now := openEvaluator(t, t0)
		pendingAt(t, e, now, t0)
		moveRepair(t, s, "item.add", "fixer-main-closed", "in-queue", true, false, t0.Add(time.Minute))
		appendRedProof(t, s, "red-closed", t0.Add(2*time.Minute))
		moveRepair(t, s, "item.update", "fixer-main-closed", "closed", true, false, t0.Add(3*time.Minute))
		if notices := pendingAt(t, e, now, t0.Add(12*time.Minute)); len(notices) != 1 {
			t.Fatalf("closing a repair without landing it must leave the alert, got %+v", notices)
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
		e = &watch.Evaluator{Store: s, Root: e.Root, Rules: []watch.Rule{rule}, Clock: func() time.Time { return *now }}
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
		writeCanonicalTrunkVerdict(t, e.Root, true, t1.Add(11*time.Minute))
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
