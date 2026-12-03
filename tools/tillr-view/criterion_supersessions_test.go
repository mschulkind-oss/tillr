package main

import (
	"net/http"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestItemRouteHandlesMissingCriterionSupersessionsTable(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "item-no-sup-table", Title: "Legacy store item", State: "in-queue"})
	h.exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES ('item-no-sup-table', 'c1', 'standing text', '')`)
	h.exec(`DROP TABLE IF EXISTS item_criterion_supersessions`)

	status, body, raw := h.get("/api/v1/items/item-no-sup-table")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	data := body["data"].(map[string]any)
	criteria := data["criteria"].([]any)
	if len(criteria) != 1 {
		t.Fatalf("expected 1 criterion, got %d: %s", len(criteria), raw)
	}
	c1 := criteria[0].(map[string]any)
	if _, ok := c1["supersessions"]; ok {
		t.Fatalf("expected supersessions omitted when table is absent, got %v", c1["supersessions"])
	}
}

func TestItemRouteProjectsCriterionSupersessions(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "item-sup-view", Title: "Superseded criterion item", State: "in-queue"})
	h.exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES
		('item-sup-view', 'c1', 'final text v3', ''),
		('item-sup-view', 'c2', 'untouched text', 'done')`)
	h.exec(`CREATE TABLE IF NOT EXISTS item_criterion_supersessions (
		item_id TEXT NOT NULL,
		criterion_id TEXT NOT NULL,
		seq INTEGER NOT NULL,
		prior_text TEXT NOT NULL,
		prior_hash TEXT NOT NULL,
		new_text TEXT NOT NULL,
		new_hash TEXT NOT NULL,
		reason TEXT NOT NULL,
		"by" TEXT NOT NULL,
		at TEXT NOT NULL,
		PRIMARY KEY (item_id, criterion_id, seq)
	)`)
	h.exec(`INSERT INTO item_criterion_supersessions (item_id, criterion_id, seq, prior_text, prior_hash, new_text, new_hash, reason, "by", at) VALUES
		('item-sup-view', 'c1', 2, 'middle text v2', 'h2', 'final text v3', 'h3', 'refine scope', 'design-seat', '2026-12-03T10:05:00Z'),
		('item-sup-view', 'c1', 1, 'original text v1', 'h1', 'middle text v2', 'h2', 'premise expired', 'design-seat', '2026-12-03T10:00:00Z')`)

	status, body, raw := h.get("/api/v1/items/item-sup-view")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	data := body["data"].(map[string]any)
	criteria := data["criteria"].([]any)
	if len(criteria) != 2 {
		t.Fatalf("expected 2 criteria, got %d: %s", len(criteria), raw)
	}

	c1 := criteria[0].(map[string]any)
	if c1["criterion_id"] != "c1" || c1["text"] != "final text v3" {
		t.Fatalf("unexpected c1: %+v", c1)
	}
	sups, ok := c1["supersessions"].([]any)
	if !ok || len(sups) != 2 {
		t.Fatalf("expected 2 supersessions on c1, got %v: %s", c1["supersessions"], raw)
	}
	s1 := sups[0].(map[string]any)
	if int(s1["seq"].(float64)) != 1 || s1["prior_text"] != "original text v1" || s1["new_text"] != "middle text v2" || s1["reason"] != "premise expired" || s1["by"] != "design-seat" || s1["at"] != "2026-12-03T10:00:00Z" {
		t.Fatalf("unexpected first supersession: %+v", s1)
	}
	s2 := sups[1].(map[string]any)
	if int(s2["seq"].(float64)) != 2 || s2["prior_text"] != "middle text v2" || s2["new_text"] != "final text v3" || s2["reason"] != "refine scope" || s2["by"] != "design-seat" || s2["at"] != "2026-12-03T10:05:00Z" {
		t.Fatalf("unexpected second supersession: %+v", s2)
	}

	c2 := criteria[1].(map[string]any)
	if c2["criterion_id"] != "c2" {
		t.Fatalf("unexpected c2: %+v", c2)
	}
	if _, ok := c2["supersessions"]; ok {
		t.Fatalf("expected c2 to omit supersessions, got %v", c2["supersessions"])
	}
}
