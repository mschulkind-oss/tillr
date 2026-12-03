package main

import (
	"net/http"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestItemRouteOmitsEditHistoryOnUneditedItem(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "item-unedited", Title: "Unedited item", State: "in-queue"})

	status, body, raw := h.get("/api/v1/items/item-unedited")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	data := body["data"].(map[string]any)
	if _, ok := data["edit_history"]; ok {
		t.Fatalf("expected edit_history omitted on unedited item, got %v", data["edit_history"])
	}
	if _, ok := data["edit_revision"]; ok {
		t.Fatalf("expected edit_revision omitted on unedited item, got %v", data["edit_revision"])
	}
}

func TestItemRouteExposesEditHistoryNewestFirst(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "item-edited-1", Title: "Updated title", State: "in-queue"})
	h.exec(`ALTER TABLE items ADD COLUMN edit_revision INTEGER NOT NULL DEFAULT 0`)
	h.exec(`UPDATE items SET edit_revision = 1 WHERE item_id = 'item-edited-1'`)
	h.exec(`CREATE TABLE IF NOT EXISTS item_edit_history (
		edit_id TEXT PRIMARY KEY,
		item_id TEXT NOT NULL,
		revision INTEGER NOT NULL,
		edited_by TEXT NOT NULL,
		reason TEXT NOT NULL DEFAULT '',
		edited_at TEXT NOT NULL,
		before_json TEXT NOT NULL,
		after_json TEXT NOT NULL,
		wording_changed INTEGER NOT NULL DEFAULT 0
	)`)

	h.exec(`INSERT INTO item_edit_history(edit_id, item_id, revision, edited_by, reason, edited_at, before_json, after_json, wording_changed)
		VALUES (
			'edit-1',
			'item-edited-1',
			0,
			'whale',
			'adjust seat',
			'2026-12-03T10:00:00Z',
			'{"title":"Original title","seat":"build","express":false,"criteria":[]}',
			'{"title":"Original title","seat":"tricky","express":false,"criteria":[]}',
			0
		)`)
	h.exec(`INSERT INTO item_edit_history(edit_id, item_id, revision, edited_by, reason, edited_at, before_json, after_json, wording_changed)
		VALUES (
			'edit-2',
			'item-edited-1',
			1,
			'planner',
			'clarify request wording',
			'2026-12-03T10:05:00Z',
			'{"request_words":"old wording","title":"Original title","seat":"tricky","express":false,"criteria":[{"criterion_id":"c5","text":"old c5"}]}',
			'{"request_words":"new wording","title":"Updated title","seat":"tricky","express":false,"criteria":[{"criterion_id":"c5","text":"new c5"}]}',
			1
		)`)

	status, body, raw := h.get("/api/v1/items/item-edited-1")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	data := body["data"].(map[string]any)
	if rev, ok := data["edit_revision"].(float64); !ok || int(rev) != 1 {
		t.Fatalf("expected edit_revision=1, got %v (%T)", data["edit_revision"], data["edit_revision"])
	}
	hist, ok := data["edit_history"].([]any)
	if !ok || len(hist) != 2 {
		t.Fatalf("expected 2 edit_history entries, got %v: %s", data["edit_history"], raw)
	}

	first := hist[0].(map[string]any)
	second := hist[1].(map[string]any)
	if first["edit_id"] != "edit-2" || second["edit_id"] != "edit-1" {
		t.Fatalf("expected newest-first [edit-2, edit-1], got [%v, %v]", first["edit_id"], second["edit_id"])
	}
	if int(first["revision"].(float64)) != 1 || first["edited_by"] != "planner" ||
		first["reason"] != "clarify request wording" || first["edited_at"] != "2026-12-03T10:05:00Z" ||
		first["wording_changed"] != true {
		t.Fatalf("unexpected first edit entry: %v", first)
	}
	before := first["before"].(map[string]any)
	after := first["after"].(map[string]any)
	if before["request_words"] != "old wording" || after["request_words"] != "new wording" {
		t.Fatalf("unexpected wording snapshots: before=%v after=%v", before, after)
	}
	if second["wording_changed"] != false || second["edited_by"] != "whale" {
		t.Fatalf("unexpected second edit entry: %v", second)
	}
}
