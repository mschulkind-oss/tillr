package item_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func seedSupersedableItem(t *testing.T, s *store.Store, state string) {
	t.Helper()
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := item.SeedItems(tx, item.SeedItem{
			ItemID: "item-sup",
			Title:  "Supersedable",
			State:  state,
			Criteria: []item.SeedCriterion{
				{CriterionID: "c1", Text: "old frozen text", State: "defective", ClaimClass: item.ClaimVerification},
				{CriterionID: "c2", Text: "unfrozen text", State: "", ClaimClass: item.ClaimVerification},
			},
			UpdatedAt: 1000,
		}); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE item_criteria SET state = '' WHERE item_id = 'item-sup' AND criterion_id = 'c2'`)
		return err
	}); err != nil {
		t.Fatalf("SeedItems: %v", err)
	}
}

func assertRejectionRule(t *testing.T, err error, wantRule string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got nil error, want rejection %q", wantRule)
	}
	rej, ok := item.RejectionOf(err)
	if !ok {
		t.Fatalf("got %T (%v), want rejection (%q)", err, err, wantRule)
	}
	if rej.Rule != wantRule {
		t.Fatalf("rejection rule = %q, want %q (%v)", rej.Rule, wantRule, err)
	}
}

func TestSupersedeCriterionRefusals(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	t.Run("validation and state refusals", func(t *testing.T) {
		s := syncStore(t)
		seedSupersedableItem(t, s, "in-queue")

		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.SupersedeCriterion(ctx, tx, "item-sup", "c1", "", "reason", "design", now)
			assertRejectionRule(t, err, "criterion-text")

			_, err = item.SupersedeCriterion(ctx, tx, "item-sup", "c1", "new text", "   ", "design", now)
			assertRejectionRule(t, err, "criterion-reason")

			_, err = item.SupersedeCriterion(ctx, tx, "item-sup", "c1", "new text", "reason", "", now)
			if err == nil {
				t.Fatal("expected error for empty actor")
			}

			_, err = item.SupersedeCriterion(ctx, tx, "no-such-item", "c1", "new text", "reason", "design", now)
			assertRejectionRule(t, err, "not-found")

			_, err = item.SupersedeCriterion(ctx, tx, "item-sup", "c99", "new text", "reason", "design", now)
			assertRejectionRule(t, err, "criterion-missing")

			_, err = item.SupersedeCriterion(ctx, tx, "item-sup", "c2", "new text", "reason", "design", now)
			assertRejectionRule(t, err, "criterion-not-frozen")

			_, err = item.SupersedeCriterion(ctx, tx, "item-sup", "c1", "old frozen text", "reason", "design", now)
			assertRejectionRule(t, err, "criterion-unchanged")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("closed item refused", func(t *testing.T) {
		s := syncStore(t)
		seedSupersedableItem(t, s, "closed")
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.SupersedeCriterion(ctx, tx, "item-sup", "c1", "new text", "reason", "design", now)
			assertRejectionRule(t, err, "closed-use-reopen")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("terminal item refused", func(t *testing.T) {
		s := syncStore(t)
		seedSupersedableItem(t, s, "landed")
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.SupersedeCriterion(ctx, tx, "item-sup", "c1", "new text", "reason", "design", now)
			assertRejectionRule(t, err, "state-terminal")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("landing-in-progress refused", func(t *testing.T) {
		s := syncStore(t)
		seedSupersedableItem(t, s, "in-queue")
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return land.SeedLandingClaims(tx, land.SeedLandingClaim{
				RunID:  "run-landing-1",
				ItemID: "item-sup",
			})
		}); err != nil {
			t.Fatal(err)
		}
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.SupersedeCriterion(ctx, tx, "item-sup", "c1", "new text", "reason", "design", now)
			assertRejectionRule(t, err, "landing-in-progress")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestSupersedeCriterionAndShowAndVerdictHash(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	seedSupersedableItem(t, s, "in-queue")
	root := scratch(t)
	t1 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	// 1. Supersede frozen c1.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.SupersedeCriterion(ctx, tx, "item-sup", "c1", "standing text v2", "premise expired", "design", t1)
		if err != nil {
			return err
		}
		if env.Kind != item.RecordKind {
			t.Fatalf("envelope kind = %q, want %q", env.Kind, item.RecordKind)
		}
		return nil
	}); err != nil {
		t.Fatalf("SupersedeCriterion v2: %v", err)
	}

	// Verify table row, event, and item_criteria state/text.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var text, state string
		if err := r.QueryRow(`SELECT text, state FROM item_criteria WHERE item_id='item-sup' AND criterion_id='c1'`).Scan(&text, &state); err != nil {
			return err
		}
		if text != "standing text v2" || state != "" {
			t.Fatalf("item_criteria = (%q, %q), want (%q, %q)", text, state, "standing text v2", "")
		}

		var seq int
		var priorText, priorHash, newText, newHash, reason, by, at string
		if err := r.QueryRow(`SELECT seq, prior_text, prior_hash, new_text, new_hash, reason, "by", at FROM item_criterion_supersessions WHERE item_id='item-sup' AND criterion_id='c1'`).
			Scan(&seq, &priorText, &priorHash, &newText, &newHash, &reason, &by, &at); err != nil {
			return err
		}
		if seq != 1 || priorText != "old frozen text" || priorHash != item.CriterionHash("old frozen text") ||
			newText != "standing text v2" || newHash != item.CriterionHash("standing text v2") ||
			reason != "premise expired" || by != "design" || at != "2026-12-03T10:00:00Z" {
			t.Fatalf("unexpected supersession row: seq=%d prior=%q/%s new=%q/%s reason=%q by=%q at=%q",
				seq, priorText, priorHash, newText, newHash, reason, by, at)
		}

		var evCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = 'item-sup'`, item.CriterionSupersededKind).Scan(&evCount); err != nil {
			return err
		}
		if evCount != 1 {
			t.Fatalf("item.criterion-superseded event count = %d, want 1", evCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Verdict against prior text is rejected by CriterionHash(text).
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		stalePayload, _ := json.Marshal(map[string]any{
			"item_id":        "item-sup",
			"criterion_id":   "c1",
			"criterion_hash": item.CriterionHash("old frozen text"),
			"verdict":        "done",
			"claim_class":    item.ClaimVerification,
			"reason":         "stale judge",
			"evidence":       []string{"check:ok"},
			"actor_kind":     item.ActorMechanical,
			"actor":          "gate",
			"evaluated_head": "abc123",
		})
		_, err := item.RecordVerdict(ctx, tx, record.Envelope{
			Kind:      item.VerdictRecordKind,
			ID:        "v-stale",
			CreatedAt: t1,
			Payload:   stalePayload,
		})
		assertRejectionRule(t, err, "criterion-hash")

		// Verdict against standing text succeeds and freezes c1 again.
		freshPayload, _ := json.Marshal(map[string]any{
			"item_id":        "item-sup",
			"criterion_id":   "c1",
			"criterion_hash": item.CriterionHash("standing text v2"),
			"verdict":        "done",
			"claim_class":    item.ClaimVerification,
			"reason":         "verified against standing text",
			"evidence":       []string{"check:ok"},
			"actor_kind":     item.ActorMechanical,
			"actor":          "gate",
			"evaluated_head": "abc123",
		})
		if _, err := item.RecordVerdict(ctx, tx, record.Envelope{
			Kind:      item.VerdictRecordKind,
			ID:        "v-fresh",
			CreatedAt: t1,
			Payload:   freshPayload,
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Second supersession increments seq to 2 and Show exposes full per-criterion history.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SupersedeCriterion(ctx, tx, "item-sup", "c1", "standing text v3", "second refinement", "design", t2)
		return err
	}); err != nil {
		t.Fatalf("SupersedeCriterion v3: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		shown, err := fixtureShow(r, "item-sup", root)
		if err != nil {
			return err
		}
		var body struct {
			Criteria []struct {
				CriterionID   string                       `json:"criterion_id"`
				Text          string                       `json:"text"`
				State         string                       `json:"state"`
				Supersessions []item.CriterionSupersession `json:"supersessions"`
			} `json:"criteria"`
		}
		if err := json.Unmarshal(shown.Payload, &body); err != nil {
			return err
		}
		if len(body.Criteria) != 2 {
			t.Fatalf("criteria count = %d, want 2", len(body.Criteria))
		}
		c1 := body.Criteria[0]
		if c1.CriterionID != "c1" || c1.Text != "standing text v3" || c1.State != "" {
			t.Fatalf("c1 = %+v", c1)
		}
		if len(c1.Supersessions) != 2 {
			t.Fatalf("c1 supersessions = %d, want 2", len(c1.Supersessions))
		}
		if c1.Supersessions[0].Seq != 1 || c1.Supersessions[0].PriorText != "old frozen text" || c1.Supersessions[0].NewText != "standing text v2" {
			t.Fatalf("c1 supersession[0] = %+v", c1.Supersessions[0])
		}
		if c1.Supersessions[1].Seq != 2 || c1.Supersessions[1].PriorText != "standing text v2" || c1.Supersessions[1].NewText != "standing text v3" {
			t.Fatalf("c1 supersession[1] = %+v", c1.Supersessions[1])
		}
		c2 := body.Criteria[1]
		if c2.CriterionID != "c2" || len(c2.Supersessions) != 0 {
			t.Fatalf("c2 = %+v, want no supersessions", c2)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
