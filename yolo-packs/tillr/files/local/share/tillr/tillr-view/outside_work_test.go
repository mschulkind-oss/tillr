package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

func TestOutsideWorkViewAndRunSurfaces(t *testing.T) {
	ctx := context.Background()
	h := newServeHarness(t)

	s, err := store.Open(ctx, h.store, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	var sourceItemID, runID string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id, run_id FROM runs LIMIT 1`).Scan(&sourceItemID, &runID)
	}); err != nil {
		s.Close()
		t.Fatalf("read run: %v", err)
	}

	targetItemID := "item-prereq-ow"
	heldLinkID := "fup-held-1"
	blockLinkID := "fup-block-1"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS item_followups (
			followup_link_id TEXT PRIMARY KEY,
			source_item_id   TEXT NOT NULL,
			source_run_id    TEXT NOT NULL,
			origin_kind      TEXT NOT NULL DEFAULT 'worker-outside-work',
			mode             TEXT NOT NULL DEFAULT 'continue',
			block_reason     TEXT NOT NULL DEFAULT '',
			saved_ref        TEXT NOT NULL DEFAULT '',
			entry_seq        INTEGER NOT NULL DEFAULT 0,
			entry_hash       TEXT NOT NULL,
			title            TEXT NOT NULL,
			words            BLOB NOT NULL,
			criteria_json    TEXT NOT NULL DEFAULT '[]',
			paths_json       TEXT NOT NULL DEFAULT '[]',
			seat             TEXT NOT NULL DEFAULT 'build',
			dedup_key        TEXT NOT NULL DEFAULT '',
			disposition      TEXT NOT NULL,
			target_item_id   TEXT,
			limit_scope      TEXT NOT NULL DEFAULT '',
			limit_value      INTEGER NOT NULL DEFAULT 0,
			decided_by       TEXT NOT NULL DEFAULT '',
			decided_reason   TEXT NOT NULL DEFAULT '',
			created_at       TEXT NOT NULL,
			updated_at       TEXT NOT NULL
		)`); err != nil {
			return err
		}
		if err := item.SeedItems(tx, item.SeedItem{ItemID: targetItemID, Title: "Broken shared prerequisite", State: "in-queue", UpdatedAt: 1000}); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO item_followups(
				followup_link_id, source_item_id, source_run_id, origin_kind, mode, block_reason, saved_ref,
				entry_seq, entry_hash, title, words, criteria_json, paths_json, seat, dedup_key,
				disposition, target_item_id, limit_scope, limit_value, decided_by, decided_reason, created_at, updated_at
			) VALUES
			(?, ?, ?, 'worker-outside-work', 'block', 'Shared prerequisite fails', ?, 0, 'h1', 'Broken shared prerequisite', 'Shared prerequisite fails on startup.', '[]', '[]', 'build', 'outside-work:shared:startup-fail', 'filed', ?, '', 0, '', '', '2026-12-02T12:00:00Z', '2026-12-02T12:00:00Z'),
			(?, ?, ?, 'worker-outside-work', 'continue', '', '', 1, 'h2', 'Extra held report', 'This second report hits max_per_run = 1.', '[]', '[]', 'build', 'outside-work:extra:held-report', 'held-at-limit', NULL, 'per-run', 1, '', '', '2026-12-02T12:00:00Z', '2026-12-02T12:00:00Z')`,
			blockLinkID, sourceItemID, runID, "refs/tillr/ended/"+runID, targetItemID,
			heldLinkID, sourceItemID, runID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO item_edges(item_id, blocked_by) VALUES(?, ?)`,
			sourceItemID, targetItemID,
		); err != nil {
			return err
		}
		_, err := tx.Exec(
			`UPDATE items SET state = 'blocked' WHERE item_id = ?`,
			sourceItemID,
		)
		return err
	}); err != nil {
		s.Close()
		t.Fatalf("seed outside work: %v", err)
	}
	s.Close()

	// 1. GET /api/v1/outside-work?disposition=pending-triage treats legacy held-at-limit alongside pending-triage.
	status, _, raw := h.get("/api/v1/outside-work?disposition=pending-triage")
	if status != 200 {
		t.Fatalf("GET /api/v1/outside-work: status=%d body=%s", status, raw)
	}
	var owResp struct {
		Data struct {
			Records   []outsideWorkView `json:"records"`
			HeldCount int               `json:"held_count"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &owResp); err != nil {
		t.Fatalf("decode /api/v1/outside-work: %v", err)
	}
	if owResp.Data.HeldCount != 1 || len(owResp.Data.Records) != 1 || owResp.Data.Records[0].FollowupLinkID != heldLinkID {
		t.Fatalf("outside-work resp = %+v, want 1 pending record %q", owResp.Data, heldLinkID)
	}

	// 2. GET /api/v1/snapshot: pending_outside_work_count, held_outside_work_count, and unblocks_count
	status, _, raw = h.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("GET /api/v1/snapshot: status=%d body=%s", status, raw)
	}
	var snapResp struct {
		Data struct {
			Counts struct {
				PendingOutsideWorkCount int `json:"pending_outside_work_count"`
				HeldOutsideWorkCount    int `json:"held_outside_work_count"`
			} `json:"counts"`
			Items []struct {
				ItemID        string `json:"item_id"`
				UnblocksCount int    `json:"unblocks_count"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &snapResp); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snapResp.Data.Counts.PendingOutsideWorkCount != 1 || snapResp.Data.Counts.HeldOutsideWorkCount != 1 {
		t.Fatalf("pending/held_outside_work_count = %d/%d, want 1/1", snapResp.Data.Counts.PendingOutsideWorkCount, snapResp.Data.Counts.HeldOutsideWorkCount)
	}
	foundTargetUnblocks := false
	for _, it := range snapResp.Data.Items {
		if it.ItemID == targetItemID && it.UnblocksCount >= 1 {
			foundTargetUnblocks = true
		}
	}
	if !foundTargetUnblocks {
		t.Fatalf("snapshot items missing unblocks_count >= 1 for %s", targetItemID)
	}

	// 3. GET /api/v1/items/{sourceItemID} and /api/v1/items/{targetItemID}
	status, _, raw = h.get("/api/v1/items/" + sourceItemID)
	if status != 200 {
		t.Fatalf("GET /api/v1/items/%s: status=%d", sourceItemID, status)
	}
	if !strings.Contains(string(raw), `"followups"`) || !strings.Contains(string(raw), "refs/tillr/ended/"+runID) {
		t.Fatalf("source item payload missing followups/saved_ref: %s", raw)
	}
	status, _, raw = h.get("/api/v1/items/" + targetItemID)
	if status != 200 {
		t.Fatalf("GET /api/v1/items/%s: status=%d", targetItemID, status)
	}
	if !strings.Contains(string(raw), `"followup_origins"`) || !strings.Contains(string(raw), sourceItemID) {
		t.Fatalf("target item payload missing followup_origins: %s", raw)
	}

	// 4. GET /api/v1/runs/{runID}
	status, _, raw = h.get("/api/v1/runs/" + runID)
	if status != 200 {
		t.Fatalf("GET /api/v1/runs/%s: status=%d", runID, status)
	}
	if !strings.Contains(string(raw), "outside_work: 1 filed, 0 deduplicated, 1 pending-triage, 1 blocked-self") {
		t.Fatalf("run payload missing outside_work_summary: %s", raw)
	}

	// 5. tillr-view run --store ... --run ... (text)
	var textOut bytes.Buffer
	_, code := runFace([]string{"--store", h.store, "--run", runID}, &textOut)
	if code != 0 {
		t.Fatalf("runFace text exit code = %d", code)
	}
	for _, want := range []string{
		"outside_work: 1 filed, 0 deduplicated, 1 pending-triage, 1 blocked-self",
		"parked_on=" + targetItemID,
		"saved_ref=refs/tillr/ended/" + runID,
	} {
		if !strings.Contains(textOut.String(), want) {
			t.Fatalf("tillr-view run text output missing %q:\n%s", want, textOut.String())
		}
	}
}
