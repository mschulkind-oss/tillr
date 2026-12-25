package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/store"
)

func ensureTestColumn(tx *store.Tx, table, column, decl string) error {
	rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = tx.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + decl)
	return err
}

func seedOwedProofStore(t *testing.T, edgeKind string) (*serveHarness, string, string) {
	t.Helper()
	h := newServeHarness(t)

	// Write a declared live check file so environment resolution is exercised.
	checksDir := filepath.Join(h.dir, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "product-live-smoke.json"), []byte(`{
  "id": "product-live-smoke",
  "tier": "live",
  "scope": "tree",
  "environment": "staging-product",
  "command": ["true"]
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, h.store, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	l1 := "1111111111111111111111111111111111111111"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM dispatches; DELETE FROM item_edges; DELETE FROM item_criteria; DROP TRIGGER IF EXISTS items_sm_delete; DELETE FROM items; DELETE FROM runs; DELETE FROM lanes; DELETE FROM events`); err != nil {
			return err
		}
		if err := ensureTestColumn(tx, "item_criteria", "claim_class", "TEXT NOT NULL DEFAULT 'verification-only'"); err != nil {
			return err
		}
		if err := ensureTestColumn(tx, "item_criteria", "live_check", "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		if err := ensureTestColumn(tx, "item_edges", "kind", "TEXT NOT NULL DEFAULT 'blocked_by'"); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS landings (
			landing_id TEXT PRIMARY KEY,
			item_id TEXT NOT NULL,
			run_id TEXT NOT NULL,
			verdict_id TEXT NOT NULL,
			result TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			base_sha TEXT NOT NULL,
			head_sha TEXT NOT NULL,
			trunk_before TEXT NOT NULL,
			trunk_after TEXT NOT NULL,
			gated_tree TEXT NOT NULL DEFAULT '',
			landed_tree TEXT NOT NULL DEFAULT '',
			conflict_paths TEXT NOT NULL DEFAULT '[]',
			gate_skipped_reason TEXT NOT NULL DEFAULT '',
			event_seq INTEGER NOT NULL DEFAULT 0,
			kind TEXT NOT NULL DEFAULT 'final'
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES
			('item-protocol-step', 'Protocol step', 'in-queue', 1000),
			('item-consumer-call', 'Consumer call', 'in-queue', 2000),
			('item-transitive-call', 'Transitive call', 'in-queue', 3000);
			UPDATE items SET state = 'landed' WHERE item_id = 'item-protocol-step'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class, live_check) VALUES
			('item-protocol-step', 'c1', 'Stand-in unit tests pass', 'done', 'verification-only', ''),
			('item-protocol-step', 'c2', 'Live staging product accepts request', 'not-done', 'live-run', 'product-live-smoke'),
			('item-consumer-call', 'c1', 'Consumer handles response', 'not-done', 'verification-only', ''),
			('item-transitive-call', 'c1', 'Transitive caller works', 'not-done', 'verification-only', '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES
			('item-consumer-call', 'item-protocol-step', ?),
			('item-transitive-call', 'item-consumer-call', 'after')`, edgeKind); err != nil {
			return err
		}
		res, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES
			(1200, 'item.record', 'item', 'item-consumer-call', '{"item_id":"item-consumer-call","state":"in-queue"}'),
			(1500, 'land.attempt', 'item', 'item-protocol-step', '{"result":"landed"}')`)
		if err != nil {
			return err
		}
		landSeq, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES
			('landing-1', 'item-protocol-step', 'run-proto-1', 'ver-1', 'landed', '0000', 'aaaa', '0000', ?, ?)`, l1, landSeq); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return h, l1, h.dir
}

func TestDependentItemFlaggedWhileLiveProofOwedAndReleasedWhenRecorded(t *testing.T) {
	for _, edgeKind := range []string{"after", "blocked_by"} {
		t.Run("edge="+edgeKind, func(t *testing.T) {
			// Step 1: Fixture setup (upstream item lands owing live-run).
			h, l1, root := seedOwedProofStore(t, edgeKind)

			if rule := holdrules.For("live-proof-owed"); rule.Class != "waits on work" || rule.Where != "live" {
				t.Fatalf("holdrules.For(live-proof-owed) = %+v", rule)
			}

			// Step 2: Assert flagged state while proof is owed.
			status, _, raw := h.get("/api/v1/snapshot")
			if status != 200 {
				t.Fatalf("GET /api/v1/snapshot = %d: %s", status, raw)
			}
			var snapResp struct {
				Data snapshotData `json:"data"`
			}
			if err := json.Unmarshal(raw, &snapResp); err != nil {
				t.Fatalf("unmarshal snapshot: %v", err)
			}
			snap := snapResp.Data
			if len(snap.OwedProofs) != 1 {
				t.Fatalf("snapshot.owed_proofs = %+v, want 1 entry", snap.OwedProofs)
			}
			owed := snap.OwedProofs[0]
			if owed.ItemID != "item-protocol-step" || owed.CriterionID != "c2" || owed.LiveCheck != "product-live-smoke" || owed.LandedSHA != l1 || owed.Environment != "staging-product" || owed.DependentCount != 2 {
				t.Fatalf("snapshot.owed_proofs[0] = %+v, want item-protocol-step c2 product-live-smoke %s staging-product deps=2", owed, l1)
			}

			itemsByID := map[string]itemView{}
			for _, it := range snap.Items {
				itemsByID[it.ItemID] = it
			}
			proto := itemsByID["item-protocol-step"]
			if proto.Projected.State != "landed" || len(proto.OwedProofs) != 1 {
				t.Fatalf("item-protocol-step = %+v, want projected=landed and 1 owed_proof", proto)
			}
			for _, depID := range []string{"item-consumer-call", "item-transitive-call"} {
				dep := itemsByID[depID]
				if len(dep.LiveProofFlags) != 1 {
					t.Fatalf("%s.live_proof_flags = %+v, want 1 flag", depID, dep.LiveProofFlags)
				}
				f := dep.LiveProofFlags[0]
				if f.BlockerID != "item-protocol-step" || f.CriterionID != "c2" || f.LiveCheck != "product-live-smoke" || f.LandedSHA != l1 || f.Status != "owed" {
					t.Fatalf("%s.live_proof_flags[0] = %+v", depID, f)
				}
			}

			// Check waiting --history --json and formatted table output.
			ctx := context.Background()
			wRows, err := readWaitingAt(ctx, h.store, docquestions.NewTreeQuestions(root), time.UnixMilli(5000).UTC())
			if err != nil {
				t.Fatalf("readWaitingAt: %v", err)
			}
			var foundOwedRow, foundConsumerFlag bool
			for _, r := range wRows {
				if r.Observation == "live-proof:owed" && r.ItemID == "item-protocol-step" {
					foundOwedRow = true
					if len(r.OwedProofs) != 1 || r.OwedProofs[0].CriterionID != "c2" {
						t.Fatalf("waiting owed row = %+v", r)
					}
				}
				if r.ItemID == "item-consumer-call" {
					if len(r.LiveProofFlags) != 1 || r.LiveProofFlags[0].BlockerID != "item-protocol-step" || !strings.Contains(r.Why, "[flagged: item-protocol-step owes live proof c2]") {
						t.Fatalf("waiting consumer row = %+v", r)
					}
					foundConsumerFlag = true
				}
			}
			if !foundOwedRow || !foundConsumerFlag {
				t.Fatalf("waiting rows missing owed (%v) or consumer flag (%v): %+v", foundOwedRow, foundConsumerFlag, wRows)
			}
			var tableBuf bytes.Buffer
			if err := printWaitingWithQuiet(&tableBuf, wRows, waitingQuietState{}); err != nil {
				t.Fatalf("printWaitingWithQuiet: %v", err)
			}
			tableOut := tableBuf.String()
			if !strings.Contains(tableOut, "Owed live proofs:") || !strings.Contains(tableOut, "item-protocol-step") || !strings.Contains(tableOut, "[flagged: item-protocol-step owes live proof c2]") {
				t.Fatalf("waiting table output missing owed block or flag:\n%s", tableOut)
			}

			// Step 3: Record the live proof (append drain.live-run + item.verdict).
			s, err := store.Open(ctx, h.store, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				liveEv, err := json.Marshal(map[string]any{
					"live_run_id":      "live-run-1",
					"check_id":         "product-live-smoke",
					"environment":      "staging-product",
					"result":           "pass",
					"evaluated_commit": l1,
					"item_id":          "item-protocol-step",
					"covered_items":    []string{"item-protocol-step"},
				})
				if err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (4000, 'drain.live-run', 'live-run', 'live-run-1', ?)`, string(liveEv)); err != nil {
					return err
				}
				vPayload := mustJSON(t, map[string]any{
					"item_id":        "item-protocol-step",
					"criterion_id":   "c2",
					"criterion_hash": criterionTextHash("Live staging product accepts request"),
					"verdict":        "done",
					"claim_class":    "live-run",
					"actor":          "independent-reviewer",
					"actor_kind":     "agent",
					"judged_actor":   "run-proto-1",
					"reason":         "live smoke passed on staging-product",
					"evidence":       []string{"live-run:live-run-1", "commit:" + l1},
				})
				if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (4100, 'item.verdict', 'item', 'item-protocol-step', ?)`, string(vPayload)); err != nil {
					return err
				}
				_, err = tx.Exec(`UPDATE item_criteria SET state = 'done' WHERE item_id = 'item-protocol-step' AND criterion_id = 'c2'`)
				return err
			}); err != nil {
				s.Close()
				t.Fatalf("record live verdict: %v", err)
			}
			s.Close()

			// Step 4: Assert release once proof is recorded.
			status, _, raw = h.get("/api/v1/snapshot")
			if status != 200 {
				t.Fatalf("GET /api/v1/snapshot after verdict = %d: %s", status, raw)
			}
			var snapRespAfter struct {
				Data snapshotData `json:"data"`
			}
			if err := json.Unmarshal(raw, &snapRespAfter); err != nil {
				t.Fatalf("unmarshal snapshot after verdict: %v", err)
			}
			snap = snapRespAfter.Data
			if len(snap.OwedProofs) != 0 {
				t.Fatalf("snapshot.owed_proofs after verdict = %+v, want empty", snap.OwedProofs)
			}
			itemsByID = map[string]itemView{}
			for _, it := range snap.Items {
				itemsByID[it.ItemID] = it
			}
			if len(itemsByID["item-protocol-step"].OwedProofs) != 0 {
				t.Fatalf("item-protocol-step.owed_proofs after verdict = %+v, want empty", itemsByID["item-protocol-step"].OwedProofs)
			}
			consumer := itemsByID["item-consumer-call"]
			if len(consumer.LiveProofFlags) != 0 {
				t.Fatalf("item-consumer-call.live_proof_flags after verdict = %+v, want empty", consumer.LiveProofFlags)
			}
			if edgeKind == "after" && consumer.Projected.State != "in_queue" {
				t.Fatalf("item-consumer-call.projected_state = %q, want in_queue", consumer.Projected.State)
			}
			if snap.Counts.Dispatchable < 1 {
				t.Fatalf("snapshot.counts.dispatchable = %d, want >= 1", snap.Counts.Dispatchable)
			}

			wRowsAfter, err := readWaitingAt(ctx, h.store, docquestions.NewTreeQuestions(root), time.UnixMilli(6000).UTC())
			if err != nil {
				t.Fatalf("readWaitingAt after verdict: %v", err)
			}
			for _, r := range wRowsAfter {
				if r.Observation == "live-proof:owed" {
					t.Fatalf("unexpected owed row after verdict: %+v", r)
				}
				if r.ItemID == "item-consumer-call" && (len(r.LiveProofFlags) != 0 || strings.Contains(r.Why, "[flagged:")) {
					t.Fatalf("consumer row still flagged after verdict: %+v", r)
				}
			}
		})
	}
}

func TestOwedProofOrderingWatermarkAndLegacyStore(t *testing.T) {
	h := newServeHarness(t)
	ctx := context.Background()
	s, err := store.Open(ctx, h.store, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM dispatches; DELETE FROM item_edges; DELETE FROM item_criteria; DROP TRIGGER IF EXISTS items_sm_delete; DELETE FROM items; DELETE FROM events`); err != nil {
			return err
		}
		if err := ensureTestColumn(tx, "item_criteria", "claim_class", "TEXT NOT NULL DEFAULT 'verification-only'"); err != nil {
			return err
		}
		if err := ensureTestColumn(tx, "item_criteria", "live_check", "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		if err := ensureTestColumn(tx, "item_edges", "kind", "TEXT NOT NULL DEFAULT 'blocked_by'"); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS landings (
			landing_id TEXT PRIMARY KEY,
			item_id TEXT NOT NULL,
			run_id TEXT NOT NULL,
			verdict_id TEXT NOT NULL,
			result TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			base_sha TEXT NOT NULL,
			head_sha TEXT NOT NULL,
			trunk_before TEXT NOT NULL,
			trunk_after TEXT NOT NULL,
			event_seq INTEGER NOT NULL DEFAULT 0,
			kind TEXT NOT NULL DEFAULT 'final'
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES
			('item-newer', 'Newer', 'in-queue', 2000),
			('item-older', 'Older', 'in-queue', 1000),
			('item-failed', 'Failed', 'in-queue', 3000),
			('item-dep-failed', 'Dep failed', 'in-queue', 4000);
			UPDATE items SET state = 'landed' WHERE item_id IN ('item-newer', 'item-older')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class, live_check) VALUES
			('item-older', 'c1', 'Older live', 'not-done', 'live-run', ''),
			('item-newer', 'c1', 'Newer live', 'not-done', 'live-run', 'smoke'),
			('item-failed', 'c1', 'Failed live', 'not-done', 'live-run', 'smoke'),
			('item-dep-failed', 'c1', 'Dep', 'not-done', 'verification-only', '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES ('item-dep-failed', 'item-failed', 'blocked_by')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO events(seq, ts, kind, object_type, object_id, payload) VALUES
			(10, 1000, 'land.attempt', 'item', 'item-older', '{"result":"landed"}'),
			(20, 2000, 'land.attempt', 'item', 'item-newer', '{"result":"landed"}'),
			(30, 3000, 'item.verdict', 'item', 'item-failed', '{"criterion_id":"c1","verdict":"not-done"}')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES
			('l-old', 'item-older', 'r1', 'v1', 'landed', 'a', 'b', 'a', 'sha-older', 10),
			('l-new', 'item-newer', 'r2', 'v2', 'landed', 'b', 'c', 'b', 'sha-newer', 20)`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	status, _, raw := h.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("GET /api/v1/snapshot = %d: %s", status, raw)
	}
	var snapResp struct {
		Data snapshotData `json:"data"`
	}
	if err := json.Unmarshal(raw, &snapResp); err != nil {
		t.Fatal(err)
	}
	gotOrder := make([]string, len(snapResp.Data.OwedProofs))
	for i, q := range snapResp.Data.OwedProofs {
		gotOrder[i] = q.ItemID
	}
	if !slices.Equal(gotOrder, []string{"item-older", "item-newer"}) {
		t.Fatalf("owed_proofs order = %v, want [item-older item-newer]", gotOrder)
	}
	if snapResp.Data.OwedProofs[0].LiveState != "manual" || snapResp.Data.OwedProofs[0].Mover != "the owner" {
		t.Fatalf("manual owed proof = %+v", snapResp.Data.OwedProofs[0])
	}
	for _, it := range snapResp.Data.Items {
		if it.ItemID == "item-dep-failed" {
			if len(it.LiveProofFlags) != 1 || it.LiveProofFlags[0].Status != "failed" || it.LiveProofFlags[0].BlockerID != "item-failed" {
				t.Fatalf("item-dep-failed.live_proof_flags = %+v, want failed from item-failed", it.LiveProofFlags)
			}
		}
	}

	// Older store without live_check column on item_criteria: must not fail.
	legacy := newServeHarness(t)
	status, _, raw = legacy.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("legacy store snapshot = %d: %s", status, raw)
	}
	status, _, raw = legacy.get("/api/v1/items/item-seed-02")
	if status != 200 {
		t.Fatalf("legacy store item detail = %d: %s", status, raw)
	}
}

func TestPrintWaitingWithOnlyOwedProofRows(t *testing.T) {
	rows := []waitingRow{
		{
			Observation: "live-proof:owed",
			ItemID:      "item-only-owed",
			Class:       "waits on the loop",
			Where:       "live",
			Why:         "live-proof-owed: c2 (product-live-smoke)",
			Mover:       "drain; live runner",
			Since:       "2026-12-02T12:00:00Z",
			Waited:      "5s",
			OwedProofs: []owedProof{
				{
					CriterionID: "c2",
					Text:        "Live smoke",
					LiveCheck:   "product-live-smoke",
					Environment: "staging-product",
					LandedSHA:   "1111111111111111111111111111111111111111",
					LiveState:   "queued",
					Mover:       "drain; live runner",
					Since:       "2026-12-02T12:00:00Z",
				},
			},
		},
	}
	var buf bytes.Buffer
	if err := printWaitingWithQuiet(&buf, rows, waitingQuietState{}); err != nil {
		t.Fatalf("printWaitingWithQuiet: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "queue empty") || strings.Contains(out, "Nothing needs you") {
		t.Fatalf("printWaitingWithQuiet hid owed live proof behind queue empty:\n%s", out)
	}
	if !strings.Contains(out, "Owed live proofs:") || !strings.Contains(out, "item-only-owed") || !strings.Contains(out, "product-live-smoke @ staging-product") {
		t.Fatalf("printWaitingWithQuiet missing Owed live proofs block:\n%s", out)
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
