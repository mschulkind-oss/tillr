package item_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func openDeferralStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	s, id := openAmendStore(t)
	return s, id
}

func TestRecordAmendmentDeferralAndMove(t *testing.T) {
	s, origID := openDeferralStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// Record a rewrite call first.
	var callID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		c, err := item.RecordRewriteCall(ctx, tx, item.RewriteCallInput{
			ItemID: origID, Caller: item.RewriteCallerOperator,
			Flaws: []string{"F4"}, Evidence: "Unbounded reach in request.", At: t0,
		})
		if err != nil {
			return err
		}
		callID = c.CallID
		return nil
	}); err != nil {
		t.Fatalf("RecordRewriteCall: %v", err)
	}

	// File an existing open item to link as well.
	var existingID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Existing open item for case B."),
			Title:       "Existing open item",
			Destination: item.Destination{To: "last"},
			At:          t0,
		})
		if err != nil {
			return err
		}
		existingID = env.ID
		return nil
	}); err != nil {
		t.Fatalf("FileRequest existing: %v", err)
	}

	rawStmt, _ := json.Marshal(map[string]any{
		"reasons": []map[string]string{{"flaw": "F4", "evidence": "Deferring edge cases."}},
		"scope":   []string{"Deliver the core gate run case."},
		"criteria": map[string]any{
			"c5": map[string]string{"action": "move", "followup": "edge-a", "reason": "Belongs to edge-a follow-up."},
		},
		"deferred_cases": []map[string]string{
			{"label": "edge-a", "title": "Handle edge A", "case_text": "Handle edge case A."},
			{"label": "edge-b", "case_text": "Handle edge case B.", "existing_item_id": existingID},
		},
		"remaining_followup": map[string]string{
			"label":     "remaining",
			"title":     "Handle remaining cases",
			"case_text": "Handle any remaining unnamed cases.",
		},
	})

	var am item.Amendment
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		am, err = item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID: origID, DesignRunID: "run-design-1", CallIDs: []string{callID}, Statement: rawStmt, At: t0.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatalf("RecordAmendment: %v", err)
	}
	if am.Seq != 1 {
		t.Fatalf("Seq = %d, want 1", am.Seq)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		// Original item's moved criterion c5 was removed from item_criteria.
		var c5Count int
		if err := r.QueryRow(`SELECT count(*) FROM item_criteria WHERE item_id=? AND criterion_id='c5'`, origID).Scan(&c5Count); err != nil {
			return err
		}
		if c5Count != 0 {
			t.Fatalf("c5 still present on original item (%d rows)", c5Count)
		}
		sum, err := item.ReadDeferralSummary(r, origID)
		if err != nil {
			return err
		}
		if sum == nil || sum.Total != 3 {
			t.Fatalf("DeferralSummary = %+v, want Total=3", sum)
		}
		origWords, err := item.RequestWords(r, origID)
		if err != nil {
			return err
		}
		var edgeAID string
		for _, dc := range sum.Cases {
			if dc.Label == "edge-a" {
				edgeAID = dc.FollowupID
			}
			if dc.Label == "edge-b" && (!dc.Existing || dc.FollowupID != existingID) {
				t.Fatalf("edge-b = %+v, want existing=%s", dc, existingID)
			}
		}
		if edgeAID == "" {
			t.Fatal("missing edge-a follow-up")
		}
		for _, dc := range sum.Cases {
			var n int
			if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=?`, dc.FollowupID, origID).Scan(&n); err != nil {
				return err
			}
			if dc.Existing && n != 0 {
				t.Fatalf("linked existing %s gained %d blocked_by edges on origin, want 0", dc.FollowupID, n)
			}
			if !dc.Existing && n != 1 {
				t.Fatalf("new follow-up %s (%s) has %d blocked_by edges on origin, want 1", dc.FollowupID, dc.Label, n)
			}
		}
		fw, err := item.RequestWords(r, edgeAID)
		if err != nil {
			return err
		}
		if !bytes.HasPrefix(fw, origWords) || !bytes.Contains(fw, []byte("Handle edge case A.")) {
			t.Fatalf("edge-a request_words = %q, want prefix %q + deferred case", fw, origWords)
		}
		// Moved criterion c5 should be on edge-a (5 criteria total: c1..c5).
		var edgeACritCount int
		if err := r.QueryRow(`SELECT count(*) FROM item_criteria WHERE item_id=?`, edgeAID).Scan(&edgeACritCount); err != nil {
			return err
		}
		if edgeACritCount != 5 {
			t.Fatalf("edge-a criteria count = %d, want 5", edgeACritCount)
		}
		origin, err := item.ReadDeferralOrigin(r, edgeAID)
		if err != nil {
			return err
		}
		if origin == nil || origin.OriginItemID != origID || origin.Label != "edge-a" {
			t.Fatalf("ReadDeferralOrigin = %+v, want origin %s label edge-a", origin, origID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRecordAmendmentDeferralRollbackOnFollowupFailure(t *testing.T) {
	s, origID := openDeferralStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// Invalid title with {{ in remaining_followup causes FileRequest to fail -> whole Tx rolls back.
	rawStmt, _ := json.Marshal(map[string]any{
		"reasons": []map[string]string{{"flaw": "F4", "evidence": "Deferring."}},
		"criteria": map[string]any{
			"c5": map[string]string{"action": "move", "followup": "edge-a", "reason": "Moved."},
		},
		"deferred_cases": []map[string]string{
			{"label": "edge-a", "title": "Valid follow-up", "case_text": "Handle edge A."},
		},
		"remaining_followup": map[string]string{
			"label":     "remaining",
			"title":     "Bad {{placeholder}} title",
			"case_text": "Remaining cases.",
		},
	})

	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID: origID, DesignRunID: "run-design-1", Statement: rawStmt, At: t0,
		})
		return err
	})
	wantRule(t, err, "title-braces")

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var amCount, defCount, itemCount int
		_ = r.QueryRow(`SELECT count(*) FROM request_amendments`).Scan(&amCount)
		_ = r.QueryRow(`SELECT count(*) FROM request_amendment_deferrals`).Scan(&defCount)
		_ = r.QueryRow(`SELECT count(*) FROM items`).Scan(&itemCount)
		if amCount != 0 || defCount != 0 || itemCount != 1 {
			t.Fatalf("rollback failed: amendments=%d deferrals=%d items=%d", amCount, defCount, itemCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRecordJudgeDeferredGapsAndReleaseDeferred(t *testing.T) {
	s, origID := openDeferralStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	rawStmt, _ := json.Marshal(map[string]any{
		"reasons": []map[string]string{{"flaw": "F4", "evidence": "Deferring."}},
		"scope":   []string{"Core case only."},
		"criteria": map[string]any{
			"c5": map[string]string{"action": "keep"},
		},
		"deferred_cases": []map[string]string{
			{"label": "edge-a", "title": "Edge A", "case_text": "Handle edge A."},
		},
		"remaining_followup": map[string]string{
			"label":     "remaining",
			"title":     "Remaining",
			"case_text": "Handle remaining cases.",
		},
	})
	var am item.Amendment
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		am, err = item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID: origID, DesignRunID: "run-design-1", Statement: rawStmt, At: t0,
		})
		return err
	}); err != nil {
		t.Fatalf("RecordAmendment: %v", err)
	}

	var binding item.EvaluatorBinding
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS workflow_selections(item_id TEXT PRIMARY KEY, workflow TEXT, source TEXT, graph TEXT)`); err != nil {
			return err
		}
		graph := `{"stages":[{"id":"verify","kind":"agent","access":"read_only","judge_classes":["verification-only"]}],"exit":{"evaluator_slot":"verify","requires_nodes":["verify"]}}`
		if _, err := tx.Exec(`INSERT OR REPLACE INTO workflow_selections VALUES(?,?,?,?)`, origID, "review@v1", "block", graph); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Build judge output with deferred_gaps for edge-a and remaining.
	var verdicts []item.JudgeEntry
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		binding, err = item.ReadEvaluatorBinding(r, origID)
		if err != nil {
			return err
		}
		rows, err := r.Query(`SELECT criterion_id, text, claim_class FROM item_criteria WHERE item_id=? ORDER BY criterion_id`, origID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cid, text, cc string
			if err := rows.Scan(&cid, &text, &cc); err != nil {
				return err
			}
			verdicts = append(verdicts, item.JudgeEntry{
				CriterionID: cid, CriterionHash: item.CriterionHash(text),
				Verdict: item.VerdictDone, ClaimClass: cc,
				Reason: "Core scope met.", Evidence: []string{"diff:candidate.diff"},
			})
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}

	head := "1111111111111111111111111111111111111111"
	tree := "2222222222222222222222222222222222222222"
	judgeRaw, _ := json.Marshal(map[string]any{
		"evaluated_head": head,
		"evaluated_tree": tree,
		"outcome":        "pass",
		"verdicts":       verdicts,
		"deferred_gaps": []map[string]any{
			{"followup": "edge-a", "case": "Edge A still matches trunk.", "evidence": []string{"diff:candidate.diff"}},
			{"followup": "remaining", "case": "Unnamed case outside scope matches trunk.", "evidence": []string{"diff:candidate.diff"}},
		},
	})
	opts := item.JudgeOptions{
		EvaluatorBinding: binding,
		ItemID:           origID, Head: head, Tree: tree, Actor: "eval-1", JudgedActor: "worker-1",
		AmendmentID: am.AmendmentID, At: t0.Add(2 * time.Minute),
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.RecordJudge(ctx, tx, judgeRaw, opts)
		return err
	}); err != nil {
		t.Fatalf("RecordJudge: %v", err)
	}
	// Idempotent replay of RecordAmendmentGaps writes no duplicate event.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordAmendmentGaps(ctx, tx, origID, []item.DeferredGap{
			{Followup: "edge-a", Case: "Edge A still matches trunk.", Evidence: []string{"diff:candidate.diff"}},
		}, head, "eval-1", t0.Add(3*time.Minute))
	}); err != nil {
		t.Fatalf("RecordAmendmentGaps replay: %v", err)
	}

	var edgeAID, remID string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		sum, err := item.ReadDeferralSummary(r, origID)
		if err != nil {
			return err
		}
		for _, c := range sum.Cases {
			if c.Label == "edge-a" {
				edgeAID = c.FollowupID
			} else {
				remID = c.FollowupID
			}
		}
		gaps, err := item.AmendmentGapsForFollowup(r, edgeAID)
		if err != nil || len(gaps) != 1 {
			t.Fatalf("edge-a gaps = (%+v, %v), want 1", gaps, err)
		}
		var evCount int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_id=?`, item.AmendmentGapKind, edgeAID).Scan(&evCount); err != nil {
			return err
		}
		if evCount != 1 {
			t.Fatalf("item.amendment-gap events on edge-a = %d, want 1", evCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Mark original item landed and close edge-a without owner release -> NeedsOwner=true.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, origID); err != nil {
			return err
		}
		_, err := item.Close(ctx, tx, edgeAID, "dropped by operator", "operator", t0.Add(4*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("land/close: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		sum, err := item.ReadDeferralSummary(r, origID)
		if err != nil {
			return err
		}
		if !sum.NeedsOwner || sum.Summary != "landed; 0 of 2 deferred cases landed" {
			t.Fatalf("sum = %+v, want NeedsOwner=true and 0 of 2 summary", sum)
		}
		origin, err := item.ReadDeferralOrigin(r, edgeAID)
		if err != nil {
			return err
		}
		if !origin.NeedsOwner {
			t.Fatalf("origin.NeedsOwner = false, want true")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Owner releases edge-a; remaining lands -> summary clears!
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.ReleaseDeferred(ctx, tx, edgeAID, "2026-12-01 owner: drop edge-a", "owner", t0.Add(5*time.Minute)); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, remID)
		return err
	}); err != nil {
		t.Fatalf("ReleaseDeferred: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		sum, err := item.ReadDeferralSummary(r, origID)
		if err != nil {
			return err
		}
		if sum.NeedsOwner || sum.Released != 1 || sum.Landed != 1 || sum.Summary != "" {
			t.Fatalf("after release+land: sum = %+v, want NeedsOwner=false Released=1 Landed=1 Summary=''", sum)
		}
		origin, err := item.ReadDeferralOrigin(r, edgeAID)
		if err != nil {
			return err
		}
		if origin.NeedsOwner || !origin.Released {
			t.Fatalf("after release: origin = %+v, want Released=true NeedsOwner=false", origin)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
