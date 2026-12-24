package item

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStoreAt(t *testing.T, path string) *store.Store {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("open store %s: %v", path, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestQueueExportDeterministicAndIncludeFinished(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	s := openTestStoreAt(t, dbPath)

	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, trig := range []string{"items_sm_insert", "items_sm_update", "items_sm_delete"} {
			if _, err := tx.Exec("DROP TRIGGER IF EXISTS " + trig); err != nil {
				return err
			}
		}
		for _, spec := range []struct {
			id, state, rank string
		}{
			{"item-second", "in-queue", "b"},
			{"item-first", "leased", "a"},
			{"item-unranked", "in-queue", ""},
			{"item-closed", "in-queue", "c"},
		} {
			if _, err := tx.Exec(
				`INSERT INTO items (item_id, title, state, updated_at, rank) VALUES (?, ?, ?, ?, ?)`,
				spec.id, "Title "+spec.id, spec.state, at.UnixMilli(), spec.rank,
			); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'closed', close_reason = 'done' WHERE item_id = 'item-closed'`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	var env1, env2, envWithFinished record.Envelope
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		env1, err = Export(ctx, r, ExportOptions{StoreDir: dir})
		if err != nil {
			return err
		}
		env2, err = Export(ctx, r, ExportOptions{StoreDir: dir})
		if err != nil {
			return err
		}
		envWithFinished, err = Export(ctx, r, ExportOptions{IncludeFinished: true, StoreDir: dir})
		return err
	}); err != nil {
		t.Fatalf("export: %v", err)
	}

	raw1, _ := record.Encode(env1)
	raw2, _ := record.Encode(env2)
	if !bytes.Equal(raw1, raw2) {
		t.Fatalf("export is not deterministic:\n%s\nvs\n%s", raw1, raw2)
	}
	if env1.RecordVersion != 1 || env1.Kind != QueueExportKind {
		t.Fatalf("unexpected envelope metadata: version=%d kind=%q", env1.RecordVersion, env1.Kind)
	}

	var p1, pFin QueueExportPayload
	if err := json.Unmarshal(env1.Payload, &p1); err != nil {
		t.Fatalf("unmarshal p1: %v", err)
	}
	if err := json.Unmarshal(envWithFinished.Payload, &pFin); err != nil {
		t.Fatalf("unmarshal pFin: %v", err)
	}
	if len(p1.Items) != 3 {
		t.Fatalf("got %d active items, want 3", len(p1.Items))
	}
	// Exact items.rank order: "a", "b", then unranked "".
	wantOrder := []string{"item-first", "item-second", "item-unranked"}
	for i, want := range wantOrder {
		if p1.Items[i].ItemID != want {
			t.Fatalf("item[%d] = %q, want %q", i, p1.Items[i].ItemID, want)
		}
	}
	if len(pFin.Items) != 4 || pFin.Items[2].ItemID != "item-closed" {
		t.Fatalf("expected item-closed in --include-finished export, got %+v", pFin.Items)
	}
}

func TestQueueExportImportMultiTableRoundTrip(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()
	srcDB := filepath.Join(srcDir, "state.db")
	src := openTestStoreAt(t, srcDB)

	at := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	reqWords := []byte("Implement the export and import commands\n")
	reqHash := fmt.Sprintf("%x", sha256.Sum256(reqWords))
	ideaWords := []byte("An uncommitted idea in intake\n")
	ideaHash := fmt.Sprintf("%x", sha256.Sum256(ideaWords))

	if _, err := PreserveIdea(filepath.Join(srcDir, "intake"), "item-idea-1", ideaWords); err != nil {
		t.Fatalf("PreserveIdea: %v", err)
	}

	if err := src.WriteTx(ctx, func(tx *store.Tx) error {
		// Create conditional workflow_selections table as drain does.
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS workflow_selections (
			item_id TEXT PRIMARY KEY, workflow TEXT NOT NULL, source TEXT NOT NULL, graph TEXT NOT NULL,
			judge_graph TEXT NOT NULL DEFAULT '', judge_attempt INTEGER NOT NULL DEFAULT 0
		)`); err != nil {
			return err
		}
		for _, trig := range []string{"items_sm_insert", "items_sm_update", "items_sm_delete"} {
			if _, err := tx.Exec("DROP TRIGGER IF EXISTS " + trig); err != nil {
				return err
			}
		}
		due := at.Add(time.Hour).UnixMilli()
		recur := int64(60000)
		if _, err := tx.Exec(`
			INSERT INTO items (item_id, title, body_ref, task, state, design_doc, updated_at, allowed_paths, rank, seat, prose, workflow, workflow_args, judge_mode, express, exclusive, intake_source, due_at, recur_interval_ms)
			VALUES ('item-req-1', 'Request item', '', 'do work', 'leased', '', ?, '["tools/tillr-item/"]', 'a', 'build', '2', 'single-worker@v1', '{"k":"v"}', 'agent', 1, 1, 'request', ?, ?)`,
			at.UnixMilli(), due, recur,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			INSERT INTO items (item_id, title, state, updated_at, rank, seat, intake_source, waiting_on, underlying_state)
			VALUES ('item-idea-1', 'Idea item', 'blocked', ?, 'b', 'design', 'idea', '{"kind":"question"}', 'in-queue')`,
			at.UnixMilli(),
		); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			INSERT INTO items (item_id, title, state, updated_at, rank, seat, intake_source)
			VALUES ('item-child-1', 'Child item', 'in-queue', ?, 'c', 'build', 'split')`,
			at.UnixMilli(),
		); err != nil {
			return err
		}

		// Criteria with claim_class and live_check.
		if _, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state, claim_class, live_check) VALUES ('item-req-1', 'c1', 'crit 1', 'done', 'verification-only', 'go test .')`); err != nil {
			return err
		}
		// Edges with kind.
		if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-child-1', 'item-req-1', 'blocked_by')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-idea-1', 'item-req-1', 'after')`); err != nil {
			return err
		}
		// design_without_item.
		if _, err := tx.Exec(`INSERT INTO design_without_item (document, roadmap, roadmap_line, first_seen) VALUES ('docs/design/foo.md', 'docs/roadmap.md', 42, ?)`, at.UnixMilli()); err != nil {
			return err
		}
		// request_words & amendments & deferrals & left_undone.
		if _, err := tx.Exec(`INSERT INTO request_words (item_id, words_hash, words, input_hash, filed_by, dedup_key, seat_explicit) VALUES ('item-req-1', ?, ?, 'inhash1', 'owner', 'dk1', 1)`, reqHash, reqWords); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_rewrite_calls (call_id, item_id, caller, flaws_json, evidence, status, design_run_id, amendment_id, no_change_reason, created_at, answered_at) VALUES ('call-1', 'item-req-1', 'worker', '[]', 'ev', 'answered', 'run-d1', 'amend-1', '', '2026-12-02T10:00:00Z', '2026-12-02T10:01:00Z')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_amendments (amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at) VALUES ('amend-1', 'item-req-1', 1, 'run-d1', '["call-1"]', '{}', 'ch1', '2026-12-02T10:01:00Z')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_criterion_replacements (amendment_id, item_id, criterion_id, action, old_text, new_text, followup_id, reason) VALUES ('amend-1', 'item-req-1', 'c1', 'replace', 'old', 'new', 'fu-1', 'better')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_left_undone (entry_id, item_id, run_id, head_sha, seq, quote, criterion_id, reason, evidence, status, created_at) VALUES ('lu-1', 'item-req-1', 'run-1', 'deadbeefdeadbeefdeadbeefdeadbeefdeadbeef', 1, 'q', 'c1', 'other-seat', 'ev', 'open', '2026-12-02T10:00:00Z')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_amendment_deferrals (amendment_id, item_id, label, is_remaining, case_text, followup_id, existing) VALUES ('amend-1', 'item-req-1', 'L1', 1, 'case', 'fu-1', 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_amendment_gaps (gap_id, amendment_id, item_id, followup_id, followup_label, case_text, evidence, evaluated_head, actor, recorded_at) VALUES ('agap-1', 'amend-1', 'item-req-1', 'fu-1', 'L1', 'case', 'ev', 'deadbeef', 'judge', ?)`, at.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_deferred_releases (followup_id, owner_words, released_by, released_at) VALUES ('fu-1', 'go ahead', 'owner', '2026-12-02T10:02:00Z')`); err != nil {
			return err
		}
		// idea_intake.
		if _, err := tx.Exec(`INSERT INTO idea_intake (item_id, words_hash, words_size, words_path, intake_path) VALUES ('item-idea-1', ?, ?, 'docs/ideas/item-idea-1.md', ?)`, ideaHash, len(ideaWords), filepath.Join(srcDir, "intake", "item-idea-1.txt")); err != nil {
			return err
		}
		// splits.
		if _, err := tx.Exec(`INSERT INTO item_splits (parent_id, statement) VALUES ('item-req-1', ?)`, []byte(`{"parts":[]}`)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_split_gaps (gap_id, parent_id, from_part_id, from_part_label, sibling_id, sibling_label, case_text, paths, evidence, evaluated_head, actor, recorded_at) VALUES ('sgap-1', 'item-req-1', 'item-idea-1', 'p1', 'item-child-1', 'p2', 'case', '[]', 'ev', 'deadbeef', 'judge', ?)`, at.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO split_calls (call_id, item_id, caller, run_id, donor_ref, donor_sha, base_sha, signals, status, created_at) VALUES (7, 'item-req-1', 'worker', 'run-1', 'refs/tillr/runs/run-1', 'deadbeef', 'cafebabe', ?, 'pending', '2026-12-02T10:00:00Z')`, []byte(`{}`)); err != nil {
			return err
		}
		// comments.
		if _, err := tx.Exec(`INSERT INTO comment_batches (item_id, document, batch) VALUES ('item-req-1', 'docs/design/foo.md', 'b1')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO comment_taken (document, comment_id, turns, changed) VALUES ('docs/design/foo.md', 'cm-1', 1, 123.5)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO comment_intake (id, first_intake, last_answer, unavailable) VALUES (1, '2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z', 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO comment_intake_documents (document, older) VALUES ('docs/design/foo.md', 1)`); err != nil {
			return err
		}
		// followups.
		if _, err := tx.Exec(`INSERT INTO item_followups (followup_link_id, source_item_id, source_run_id, origin_kind, mode, entry_seq, entry_hash, title, words, disposition, target_item_id, created_at, updated_at) VALUES ('fl-1', 'item-req-1', 'run-1', 'worker-outside-work', 'continue', 1, 'eh1', 'Followup', ?, 'filed', 'item-child-1', '2026-12-02T10:00:00Z', '2026-12-02T10:00:00Z')`, []byte("fix it")); err != nil {
			return err
		}
		// document_dependencies & notices.
		if _, err := tx.Exec(`INSERT INTO document_dependencies (dependent_doc, dependency_doc, last_seen_blob) VALUES ('docs/a.md', 'docs/b.md', 'blob1')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO document_change_notices (notice_id, dependent_doc, dependency_doc, trunk_sha, old_blob, new_blob, summary, created_at) VALUES ('n1', 'docs/a.md', 'docs/b.md', 'deadbeef', 'blob0', 'blob1', 'changed', '2026-12-02T10:00:00Z')`); err != nil {
			return err
		}
		// question waits & overrides.
		if _, err := tx.Exec(`INSERT INTO item_question_waits (item_id, ref_key, doc_path, question_id, reason, source) VALUES ('item-idea-1', 'docs/a.md#OQ-1', 'docs/a.md', 'OQ-1', 'needs answer', 'plan')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_question_overrides (item_id, ref_key, op, doc_path, question_id, reason, actor, created_at) VALUES ('item-req-1', 'docs/a.md#OQ-2', 'drop', 'docs/a.md', 'OQ-2', 'not needed', 'owner', '2026-12-02T10:00:00Z')`); err != nil {
			return err
		}
		// holds.
		if _, err := tx.Exec(`INSERT INTO holds (hold_id, item_id, state, generation, cause, authorized_mover, release_tip_sha, created_at, updated_at) VALUES ('hold-1', 'item-idea-1', 'active', 1, 'blocked', 'owner', 'deadbeef', ?, ?)`, at.UnixMilli(), at.UnixMilli()); err != nil {
			return err
		}
		// sync residue.
		if _, err := tx.Exec(`INSERT INTO item_sync_residue (singleton, synced_at, unshared_open_ids, unshared_open_oldest, stale_doc_block_ids) VALUES (1, '2026-12-02T10:00:00Z', '["item-req-1"]', '2026-12-02T09:00:00Z', '[]')`); err != nil {
			return err
		}
		// decisions with supersedes chain.
		if _, err := tx.Exec(`INSERT INTO decisions (decision_id, text, scope_kind, scope_ref, decided_by, decided_at, status, session_id) VALUES ('dec-1', 'first', 'global', '', 'owner', ?, 'superseded', 's1')`, at.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO decisions (decision_id, text, scope_kind, scope_ref, decided_by, decided_at, status, supersedes, session_id) VALUES ('dec-2', 'second', 'items', 'item-req-1', 'owner', ?, 'active', 'dec-1', 's1')`, at.UnixMilli()+1); err != nil {
			return err
		}
		// mail_deliveries.
		if _, err := tx.Exec(`INSERT INTO mail_deliveries (mail_id, from_session, to_target, subject, body, created_at, acked_at, acked_by, revision, delivery) VALUES ('mail-1', 's1', 'owner', 'subj', 'body', ?, ?, 'owner', 2, 'sent')`, at.UnixMilli(), at.UnixMilli()+5); err != nil {
			return err
		}
		// workflow_selections.
		if _, err := tx.Exec(`INSERT INTO workflow_selections (item_id, workflow, source, graph, judge_graph, judge_attempt) VALUES ('item-req-1', 'single-worker@v1', 'block', '{}', '{}', 1)`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed src: %v", err)
	}

	var exported record.Envelope
	if err := src.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		exported, err = Export(ctx, r, ExportOptions{StoreDir: srcDir, At: at})
		return err
	}); err != nil {
		t.Fatalf("export src: %v", err)
	}

	// Import into fresh target store.
	dstDir := t.TempDir()
	dstDB := filepath.Join(dstDir, "state.db")
	dst := openTestStoreAt(t, dstDB)

	var report1, report2 ImportReport
	if err := dst.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS workflow_selections (
			item_id TEXT PRIMARY KEY, workflow TEXT NOT NULL, source TEXT NOT NULL, graph TEXT NOT NULL,
			judge_graph TEXT NOT NULL DEFAULT '', judge_attempt INTEGER NOT NULL DEFAULT 0
		)`); err != nil {
			return err
		}
		var err error
		report1, err = Import(ctx, tx, exported, ImportOptions{StoreDir: dstDir, At: at})
		return err
	}); err != nil {
		t.Fatalf("import 1: %v", err)
	}
	if report1.ItemsAdded != 3 || report1.DecisionsImported != 2 || report1.MailImported != 1 {
		t.Fatalf("unexpected report1: %+v", report1)
	}

	// Idempotent re-import.
	if err := dst.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		report2, err = Import(ctx, tx, exported, ImportOptions{StoreDir: dstDir, At: at})
		return err
	}); err != nil {
		t.Fatalf("import 2: %v", err)
	}
	if report2.ItemsAdded != 0 || report2.ItemsUpdated != 0 || report2.ItemsUnchanged != 3 || report2.DecisionsImported != 0 || report2.MailImported != 0 {
		t.Fatalf("re-import was not idempotent: %+v", report2)
	}

	// Verify leased -> in-queue, stripped pins, intake file written, and lossless round-trip.
	gotIntake, err := os.ReadFile(filepath.Join(dstDir, "intake", "item-idea-1.txt"))
	if err != nil {
		t.Fatalf("read target intake file: %v", err)
	}
	if !bytes.Equal(gotIntake, ideaWords) {
		t.Fatalf("intake bytes mismatch: got %q, want %q", gotIntake, ideaWords)
	}

	var reExported record.Envelope
	if err := dst.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		reExported, err = Export(ctx, r, ExportOptions{StoreDir: dstDir, At: at})
		return err
	}); err != nil {
		t.Fatalf("re-export dst: %v", err)
	}

	var pSrc, pDst QueueExportPayload
	if err := json.Unmarshal(exported.Payload, &pSrc); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(reExported.Payload, &pDst); err != nil {
		t.Fatal(err)
	}
	if pDst.Items[0].State != "in-queue" {
		t.Fatalf("expected leased item-req-1 to reset to in-queue, got %q", pDst.Items[0].State)
	}
	if pDst.SplitCalls[0].DonorRef != "" || pDst.SplitCalls[0].DonorSHA != "" || pDst.SplitCalls[0].BaseSHA != "" {
		t.Fatalf("expected split_calls commit pins stripped, got %+v", pDst.SplitCalls[0])
	}
	if pDst.Holds[0].ReleaseTipSHA != "" || pDst.RequestLeftUndone[0].HeadSHA != "" || pDst.DocumentChangeNotices[0].TrunkSHA != "" {
		t.Fatalf("expected commit pins stripped across holds/left_undone/notices")
	}

	// Normalize the expected leased->in-queue, stripped pins, and target intake path, then compare JSON!
	pSrc.Items[0].State = "in-queue"
	pSrc.SplitCalls[0].DonorRef, pSrc.SplitCalls[0].DonorSHA, pSrc.SplitCalls[0].BaseSHA = "", "", ""
	pSrc.ItemSplitGaps[0].EvaluatedHead = ""
	pSrc.RequestAmendmentGaps[0].EvaluatedHead = ""
	pSrc.RequestLeftUndone[0].HeadSHA = ""
	pSrc.Holds[0].ReleaseTipSHA = ""
	pSrc.DocumentChangeNotices[0].TrunkSHA = ""
	pSrc.IdeaIntake[0].IntakePath = filepath.Join(dstDir, "intake", "item-idea-1.txt")
	for i := range pSrc.Items {
		pSrc.Items[i].UpdatedAt = pDst.Items[i].UpdatedAt
		pSrc.Items[i].EventSeq = pDst.Items[i].EventSeq
	}
	bSrc, _ := json.Marshal(pSrc)
	bDst, _ := json.Marshal(pDst)
	if !bytes.Equal(bSrc, bDst) {
		t.Fatalf("round-trip mismatch:\nwant: %s\ngot:  %s", bSrc, bDst)
	}
}

func TestQueueImportValidationRefusesBadHashesAndForeignKeys(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := openTestStoreAt(t, filepath.Join(dir, "state.db"))

	basePayload := QueueExportPayload{
		Items: []ExportItem{
			{ItemID: "item-1", Title: "One", State: "in-queue"},
		},
		RequestWords: []ExportRequestWords{
			{ItemID: "item-1", WordsHash: "badhash", Words: []byte("hello")},
		},
	}
	raw, _ := json.Marshal(basePayload)
	env := record.Envelope{
		RecordVersion: 1,
		Kind:          QueueExportKind,
		ID:            "e1",
		Producer:      record.Producer{System: record.System, Utility: Utility, Version: Version},
		CreatedAt:     time.Unix(0, 0).UTC(),
		Payload:       raw,
	}
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := Import(ctx, tx, env, ImportOptions{StoreDir: dir})
		return err
	})
	if err == nil {
		t.Fatalf("expected hash-mismatch error")
	}

	// Foreign key error on unknown blocker.
	fkPayload := QueueExportPayload{
		Items: []ExportItem{
			{ItemID: "item-1", Title: "One", State: "in-queue"},
		},
		Edges: []ExportEdge{
			{ItemID: "item-1", BlockedBy: "item-missing", Kind: EdgeKindBlockedBy},
		},
	}
	rawFK, _ := json.Marshal(fkPayload)
	env.Payload = rawFK
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := Import(ctx, tx, env, ImportOptions{StoreDir: dir})
		return err
	})
	if err == nil {
		t.Fatalf("expected foreign-key error")
	}
}

func TestQueueImportOntoSyncedItems(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()
	src := openTestStoreAt(t, filepath.Join(srcDir, "state.db"))
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	if err := src.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			INSERT INTO items (item_id, title, body_ref, state, design_doc, updated_at, rank, waiting_on, underlying_state)
			VALUES ('item-synced-1', 'Synced', 'docs/a.md#synced', 'in-queue', 'docs/a.md', ?, 'a', '{"kind":"question"}', 'in-queue')`,
			at.UnixMilli(),
		); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-synced-1'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state, claim_class) VALUES ('item-synced-1', 'c1', 'do thing', '', 'verification-only')`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var exported record.Envelope
	if err := src.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		exported, err = Export(ctx, r, ExportOptions{StoreDir: srcDir, At: at})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	dstDir := t.TempDir()
	dst := openTestStoreAt(t, filepath.Join(dstDir, "state.db"))
	// Pre-populate dst as if `tillr item sync` already imported item-synced-1 in-queue with rank "z".
	if err := dst.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			INSERT INTO items (item_id, title, body_ref, state, design_doc, updated_at, rank)
			VALUES ('item-synced-1', 'Synced', 'docs/a.md#synced', 'in-queue', 'docs/a.md', ?, 'z')`,
			at.UnixMilli(),
		); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state, claim_class) VALUES ('item-synced-1', 'c1', 'do thing', '', 'verification-only')`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var rep ImportReport
	if err := dst.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		rep, err = Import(ctx, tx, exported, ImportOptions{StoreDir: dstDir, At: at})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rep.ItemsUpdated != 1 {
		t.Fatalf("expected ItemsUpdated=1, got %+v", rep)
	}
	if err := dst.ReadTx(ctx, func(r *store.Reader) error {
		it, err := readExportItem(ctx, r, "item-synced-1")
		if err != nil {
			return err
		}
		if it.Rank != "a" || it.State != "blocked" || it.WaitingOn == "" {
			t.Fatalf("expected rank='a', state='blocked', waiting_on set; got %+v", it)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExportImportRoundTripsCriterionSupersessions(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	srcDir := t.TempDir()
	src := openTestStoreAt(t, filepath.Join(srcDir, "state.db"))
	if err := src.WriteTx(ctx, func(tx *store.Tx) error {
		if err := SeedItems(tx, SeedItem{
			ItemID: "item-exp-sup",
			Title:  "Exportable supersession",
			State:  "in-queue",
			Criteria: []SeedCriterion{
				{CriterionID: "c1", Text: "prior criterion text", State: "defective", ClaimClass: ClaimVerification},
			},
			UpdatedAt: at.UnixMilli(),
		}); err != nil {
			return err
		}
		_, err := SupersedeCriterion(ctx, tx, "item-exp-sup", "c1", "replacement criterion text", "premise expired", "design", at)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var exported record.Envelope
	if err := src.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		exported, err = Export(ctx, r, ExportOptions{StoreDir: srcDir, At: at})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	dstDir := t.TempDir()
	dst := openTestStoreAt(t, filepath.Join(dstDir, "state.db"))
	if err := dst.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := Import(ctx, tx, exported, ImportOptions{StoreDir: dstDir, At: at})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := dst.ReadTx(ctx, func(r *store.Reader) error {
		got, err := readCriterionSupersessions(r, "item-exp-sup")
		if err != nil {
			return err
		}
		list := got["c1"]
		if len(list) != 1 {
			t.Fatalf("imported supersessions = %d, want 1", len(list))
		}
		cs := list[0]
		if cs.ItemID != "item-exp-sup" || cs.CriterionID != "c1" || cs.Seq != 1 ||
			cs.PriorText != "prior criterion text" || cs.PriorHash != CriterionHash("prior criterion text") ||
			cs.NewText != "replacement criterion text" || cs.NewHash != CriterionHash("replacement criterion text") ||
			cs.Reason != "premise expired" || cs.By != "design" || cs.At != "2026-12-03T12:00:00Z" {
			t.Fatalf("unexpected imported supersession: %+v", cs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A read-only open does not migrate, so export must read a store that predates items.timeout_ms.
func TestExportReadsStoreWithoutTimeoutColumn(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s := openTestStoreAt(t, path)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := SeedItems(tx, SeedItem{ItemID: "item-legacy", Title: "Legacy item", State: "in-queue"}); err != nil {
			return err
		}
		_, err := tx.Exec(`ALTER TABLE items DROP COLUMN timeout_ms`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		env, err := Export(ctx, r, ExportOptions{})
		if err != nil {
			return err
		}
		var payload QueueExportPayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		if len(payload.Items) != 1 || payload.Items[0].ItemID != "item-legacy" || payload.Items[0].TimeoutMS != 0 {
			t.Errorf("exported items = %+v, want item-legacy with no timeout", payload.Items)
		}
		it, err := readExportItem(ctx, r, "item-legacy")
		if err != nil {
			return err
		}
		if it.ItemID != "item-legacy" || it.TimeoutMS != 0 {
			t.Errorf("readExportItem = %+v, want item-legacy with no timeout", it)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
