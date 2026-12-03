package item_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func TestEditItemAuditHistoryAndRevisionReset(t *testing.T) {
	ctx := context.Background()
	root := requestRoot(t)
	s := syncStore(t)
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	f := fourRequests[0].filing
	f.Criteria = []string{"Initial custom criterion."}
	f.At = t0
	env, err := fileRequest(t, s, root, f)
	if err != nil {
		t.Fatal(err)
	}
	var filed map[string]any
	if err := json.Unmarshal(env.Payload, &filed); err != nil {
		t.Fatal(err)
	}
	itemID := filed["item_id"].(string)

	// Record a mechanical verdict on c5 before editing so we can verify reset on wording/criteria edits.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		vEnv, err := json.Marshal(map[string]any{
			"item_id":        itemID,
			"criterion_id":   "c5",
			"criterion_hash": item.CriterionHash("Initial custom criterion."),
			"verdict":        "done",
			"claim_class":    "verification-only",
			"reason":         "checked",
			"evidence":       []string{"work:ok"},
			"actor_kind":     "mechanical",
		})
		if err != nil {
			return err
		}
		_, err = item.RecordVerdict(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          item.VerdictRecordKind,
			ID:            "v-c5",
			Producer:      record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
			CreatedAt:     t0.Add(time.Minute),
			Payload:       vEnv,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Metadata-only edit by whale: must NOT increment edit_revision or reset c5 verdict.
	newTitle := "Updated title only"
	newSeat := "design"
	newWorkflow := "scouted-design@v1"
	newExpress := false
	newPaths := []string{"tools/tillr-item/"}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		resEnv, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID:       itemID,
			By:           "whale",
			Reason:       "route to design",
			At:           t0.Add(2 * time.Minute),
			Title:        &newTitle,
			Seat:         &newSeat,
			Workflow:     &newWorkflow,
			Express:      &newExpress,
			AllowedPaths: &newPaths,
		})
		if err != nil {
			return err
		}
		var res item.EditItemResult
		if err := json.Unmarshal(resEnv.Payload, &res); err != nil {
			return err
		}
		if !res.Edited || res.WordingChanged || res.Revision != 0 {
			t.Fatalf("metadata edit = %+v, want edited=true wording_changed=false revision=0", res)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Verify c5 state is still 'done' after metadata-only edit.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM item_criteria WHERE item_id=? AND criterion_id='c5'`, itemID).Scan(&state); err != nil {
			return err
		}
		if state != "done" {
			t.Fatalf("c5 state after metadata edit = %q, want done", state)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Wording + task + criteria edit by planner: must increment edit_revision to 1 and reset item_criteria.state = ''.
	newWords := "Updated request wording for s10a"
	newTask := "Implement updated s10a behavior"
	newCriteria := []string{"Updated custom criterion."}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		resEnv, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID:       itemID,
			By:           "planner",
			Reason:       "clarify scope",
			At:           t0.Add(3 * time.Minute),
			RequestWords: &newWords,
			Task:         &newTask,
			Criteria:     &newCriteria,
		})
		if err != nil {
			return err
		}
		var res item.EditItemResult
		if err := json.Unmarshal(resEnv.Payload, &res); err != nil {
			return err
		}
		if !res.Edited || !res.WordingChanged || res.Revision != 1 {
			t.Fatalf("wording edit = %+v, want edited=true wording_changed=true revision=1", res)
		}
		if res.Before.RequestWords == res.After.RequestWords || res.After.RequestWords != newWords {
			t.Fatalf("before/after words mismatch: before=%q after=%q", res.Before.RequestWords, res.After.RequestWords)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Verify c5 state was reset to '', edit_revision=1, item.edited events emitted, and Show projects newest-first.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM item_criteria WHERE item_id=? AND criterion_id='c5'`, itemID).Scan(&state); err != nil {
			return err
		}
		if state != "" {
			t.Fatalf("c5 state after wording edit = %q, want empty", state)
		}
		var evCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, item.EditedKind, itemID).Scan(&evCount); err != nil {
			return err
		}
		if evCount != 2 {
			t.Fatalf("item.edited event count = %d, want 2", evCount)
		}
		shown, err := item.ShowWithQuestions(r, itemID, root, vantage.Preloaded(root, vantage.ParseIndex([]byte(`{"index":{"documents":[]}}`), "fixture")))
		if err != nil {
			return err
		}
		var payload struct {
			EditRevision int                     `json:"edit_revision"`
			EditHistory  []item.EditHistoryEntry `json:"edit_history"`
		}
		if err := json.Unmarshal(shown.Payload, &payload); err != nil {
			return err
		}
		if payload.EditRevision != 1 {
			t.Fatalf("show edit_revision = %d, want 1", payload.EditRevision)
		}
		if len(payload.EditHistory) != 2 {
			t.Fatalf("show edit_history len = %d, want 2", len(payload.EditHistory))
		}
		if payload.EditHistory[0].EditedBy != "planner" || payload.EditHistory[1].EditedBy != "whale" {
			t.Fatalf("edit_history not newest-first: %+v", payload.EditHistory)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEditItemRefusals(t *testing.T) {
	ctx := context.Background()
	root := requestRoot(t)
	s := syncStore(t)
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	f := fourRequests[1].filing
	f.At = t0
	env, err := fileRequest(t, s, root, f)
	if err != nil {
		t.Fatal(err)
	}
	var filed map[string]any
	_ = json.Unmarshal(env.Payload, &filed)
	itemID := filed["item_id"].(string)

	denyList := item.DenyList{
		Entries: []item.DenyEntry{{Path: ".tillr", Reason: "store is private"}},
	}

	runEdit := func(in item.EditItemInput) error {
		in.At = t0.Add(time.Minute)
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.EditItem(ctx, tx, in)
			return err
		})
	}

	title := "Valid title"
	// Missing --by
	assertRejectionCode(t, runEdit(item.EditItemInput{ItemID: itemID, Title: &title}), "edit-actor-required")
	// Unauthorized actor (worker / verifier)
	assertRejectionCode(t, runEdit(item.EditItemInput{ItemID: itemID, By: "worker", Title: &title}), "edit-unauthorized-actor")
	assertRejectionCode(t, runEdit(item.EditItemInput{ItemID: itemID, By: "verifier", Title: &title}), "edit-unauthorized-actor")
	// Standard criterion change
	assertRejectionCode(t, runEdit(item.EditItemInput{
		ItemID:           itemID,
		By:               "fixer",
		CriterionUpdates: map[string]string{"c1": "modified standard criterion"},
	}), "criterion-standard")
	// Denied declared path (D-RA13)
	deniedPaths := []string{".tillr/state.db"}
	assertRejectionCode(t, runEdit(item.EditItemInput{
		ItemID:       itemID,
		By:           "designer",
		AllowedPaths: &deniedPaths,
		DenyList:     denyList,
	}), "denied-path")

	// Close the item, then verify terminal item cannot be edited.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, itemID, "no longer needed", "operator", t0.Add(2*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertRejectionCode(t, runEdit(item.EditItemInput{ItemID: itemID, By: "operator", Title: &title}), "edit-terminal")
}

func TestWordsHashRelaxationAndLegacyMigration(t *testing.T) {
	ctx := context.Background()
	root := requestRoot(t)
	s := syncStore(t)
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	// Simulate a legacy store where request_words had words_hash TEXT NOT NULL UNIQUE.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DROP TABLE request_words`); err != nil {
			return err
		}
		_, err := tx.Exec(`CREATE TABLE request_words (
			item_id TEXT PRIMARY KEY REFERENCES items(item_id),
			words_hash TEXT NOT NULL UNIQUE,
			words BLOB NOT NULL,
			input_hash TEXT NOT NULL,
			filed_by TEXT NOT NULL DEFAULT '',
			dedup_key TEXT NOT NULL DEFAULT '',
			seat_explicit INTEGER NOT NULL DEFAULT 0
		)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// File request 1.
	f := fourRequests[0].filing
	f.At = t0
	env1, err := fileRequest(t, s, root, f)
	if err != nil {
		t.Fatal(err)
	}
	var m1 map[string]any
	_ = json.Unmarshal(env1.Payload, &m1)
	id1 := m1["item_id"].(string)

	// Verify idempotent re-filing on open item returns id1.
	envAgain, err := fileRequest(t, s, root, f)
	if err != nil {
		t.Fatal(err)
	}
	var mAgain map[string]any
	_ = json.Unmarshal(envAgain.Payload, &mAgain)
	if mAgain["item_id"] != id1 {
		t.Fatalf("idempotent refile = %v, want %s", mAgain["item_id"], id1)
	}

	// Close id1, then file the same words with a different title -> must succeed with a NEW item_id!
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, id1, "superseded", "operator", t0.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	f2 := f
	f2.Title = "Refiled after close with new title"
	f2.At = t0.Add(2 * time.Minute)
	env2, err := fileRequest(t, s, root, f2)
	if err != nil {
		t.Fatalf("refiling after close failed: %v", err)
	}
	var m2 map[string]any
	_ = json.Unmarshal(env2.Payload, &m2)
	id2 := m2["item_id"].(string)
	if id2 == id1 {
		t.Fatalf("refiled after close reused closed item_id %s", id1)
	}

	// Verify request_words now has 2 rows with the same words_hash.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM request_words`).Scan(&count); err != nil {
			return err
		}
		if count != 2 {
			t.Fatalf("request_words count = %d, want 2", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestVerdictEditRevisionBindingAndExportRoundTrip(t *testing.T) {
	ctx := context.Background()
	root := requestRoot(t)
	s := syncStore(t)
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	f := fourRequests[2].filing
	f.At = t0
	env, err := fileRequest(t, s, root, f)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(env.Payload, &m)
	itemID := m["item_id"].(string)

	// Edit wording -> edit_revision becomes 1.
	updatedWords := "Revised wording for verdict binding"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID:       itemID,
			By:           "whale",
			Reason:       "tighten wording",
			At:           t0.Add(time.Minute),
			RequestWords: &updatedWords,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Seed evaluator binding so CheckJudge exercises EditRevision binding.
	var binding item.EvaluatorBinding
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS workflow_selections(item_id TEXT PRIMARY KEY, workflow TEXT, source TEXT, graph TEXT)`); err != nil {
			return err
		}
		graph := `{"stages":[{"id":"verify","kind":"agent","access":"read_only","judge_classes":["verification-only"]}],"exit":{"evaluator_slot":"verify","requires_nodes":["verify"]}}`
		if _, err := tx.Exec(`INSERT OR REPLACE INTO workflow_selections VALUES(?,?,?,?)`, itemID, "review@v1", "block", graph); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Build a minimal JudgeOutput for all 4 standard criteria.
	var criteria []struct {
		ID   string
		Text string
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		binding, err = item.ReadEvaluatorBinding(r, itemID)
		if err != nil {
			return err
		}
		rows, err := r.Query(`SELECT criterion_id, text FROM item_criteria WHERE item_id=? ORDER BY criterion_id ASC`, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c struct {
				ID   string
				Text string
			}
			if err := rows.Scan(&c.ID, &c.Text); err != nil {
				return err
			}
			criteria = append(criteria, c)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}

	verdicts := make([]map[string]any, 0, len(criteria))
	for _, c := range criteria {
		verdicts = append(verdicts, map[string]any{
			"criterion_id":   c.ID,
			"criterion_hash": item.CriterionHash(c.Text),
			"verdict":        "done",
			"claim_class":    "verification-only",
			"reason":         "verified",
			"evidence":       []string{"work:ok"},
		})
	}
	judgeRaw, _ := json.Marshal(map[string]any{
		"evaluated_head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"evaluated_tree": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"outcome":        "pass",
		"verdicts":       verdicts,
	})

	// CheckJudge at stale EditRevision=0 must fail with edit-stale.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		_, err := item.CheckJudge(ctx, r, judgeRaw, item.JudgeOptions{
			EvaluatorBinding: binding,
			ItemID:           itemID,
			Head:             "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Tree:             "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Actor:            "verifier-1",
			JudgedActor:      "worker-1",
			At:               t0.Add(2 * time.Minute),
			EditRevision:     0,
		})
		assertRejectionCode(t, err, "edit-stale")
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// CheckJudge at current EditRevision=1 must pass.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		res, err := item.CheckJudge(ctx, r, judgeRaw, item.JudgeOptions{
			EvaluatorBinding: binding,
			ItemID:           itemID,
			Head:             "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Tree:             "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Actor:            "verifier-1",
			JudgedActor:      "worker-1",
			At:               t0.Add(2 * time.Minute),
			EditRevision:     1,
		})
		if err != nil {
			t.Fatalf("CheckJudge at current EditRevision=1 failed: %v", err)
		}
		if res.Outcome != "pass" {
			t.Fatalf("CheckJudge outcome = %q, want pass", res.Outcome)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// RecordVerdict at stale EditRevision=0 must fail with edit-stale, and succeed at EditRevision=1.
	staleVerdictRaw, _ := json.Marshal(map[string]any{
		"item_id":        itemID,
		"criterion_id":   "c1",
		"criterion_hash": item.CriterionHash(criteria[0].Text),
		"verdict":        "done",
		"claim_class":    item.ClaimVerification,
		"reason":         "checked",
		"evidence":       []string{"work:ok"},
		"actor_kind":     "human",
		"actor":          "owner",
		"edit_revision":  99,
	})
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.RecordVerdict(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          item.VerdictRecordKind,
			ID:            "v-stale",
			Producer:      record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
			CreatedAt:     t0.Add(2 * time.Minute),
			Payload:       staleVerdictRaw,
		})
		return err
	})
	assertRejectionCode(t, err, "edit-stale")

	// Export -> Import round-trip preserves edit_revision and item_edit_history.
	var exported record.Envelope
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		exported, err = item.Export(ctx, r, item.ExportOptions{At: t0.Add(3 * time.Minute)})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	s2, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "reimport.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Import(ctx, tx, exported, item.ImportOptions{At: t0.Add(4 * time.Minute)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s2.ReadTx(ctx, func(r *store.Reader) error {
		rev, err := item.CurrentEditRevision(r, itemID)
		if err != nil || rev != 1 {
			t.Fatalf("imported edit_revision = %d (err=%v), want 1", rev, err)
		}
		hist, err := item.EditHistory(r, itemID)
		if err != nil || len(hist) != 1 || hist[0].EditedBy != "whale" {
			t.Fatalf("imported edit_history = %+v (err=%v), want 1 entry by whale", hist, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEditItemsBatchAtomicRollback(t *testing.T) {
	ctx := context.Background()
	root := requestRoot(t)
	s := syncStore(t)
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	env1, err := fileRequest(t, s, root, fourRequests[0].filing)
	if err != nil {
		t.Fatal(err)
	}
	env2, err := fileRequest(t, s, root, fourRequests[1].filing)
	if err != nil {
		t.Fatal(err)
	}
	var m1, m2 map[string]any
	_ = json.Unmarshal(env1.Payload, &m1)
	_ = json.Unmarshal(env2.Payload, &m2)
	id1, id2 := m1["item_id"].(string), m2["item_id"].(string)

	// Close id2 so the second edit in the batch fails.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, id2, "closed", "operator", t0.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	t1 := "Batch title 1"
	t2 := "Batch title 2"
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItemsBatch(ctx, tx, []item.EditItemInput{
			{ItemID: id1, By: "whale", Title: &t1, At: t0.Add(2 * time.Minute)},
			{ItemID: id2, By: "whale", Title: &t2, At: t0.Add(2 * time.Minute)},
		})
		return err
	})
	assertRejectionCode(t, err, "edit-terminal")

	// Verify id1 was NOT modified (atomic rollback).
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		hist, err := item.EditHistory(r, id1)
		if err != nil {
			return err
		}
		if len(hist) != 0 {
			t.Fatalf("id1 edit_history len = %d after batch rollback, want 0", len(hist))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

var _ = os.ErrNotExist
