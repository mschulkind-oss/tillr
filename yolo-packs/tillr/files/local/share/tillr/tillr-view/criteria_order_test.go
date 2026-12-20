package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

// TestItemRouteOrdersCriteriaNaturally checks that c10..c16 sort after c2 on the item route,
// which reads item_criteria through itemmeta.CriterionOrderSQL rather than lexical criterion_id order.
func TestItemRouteOrdersCriteriaNaturally(t *testing.T) {
	const n = 16
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "item-criteria-order", Title: "Many criteria", State: "in-queue"})
	var values []string
	for i := 1; i <= n; i++ {
		values = append(values, fmt.Sprintf("('item-criteria-order', 'c%d', 'text %d', '')", i, i))
	}
	h.exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES ` + strings.Join(values, ", "))

	status, body, raw := h.get("/api/v1/items/item-criteria-order")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	criteria := body["data"].(map[string]any)["criteria"].([]any)
	if len(criteria) != n {
		t.Fatalf("expected %d criteria, got %d: %s", n, len(criteria), raw)
	}
	for i, c := range criteria {
		got := c.(map[string]any)["criterion_id"]
		want := fmt.Sprintf("c%d", i+1)
		if got != want {
			t.Fatalf("criteria[%d] = %v, want %s (c10 must not sort before c2): %s", i, got, want, raw)
		}
	}
}

// TestItemRouteOrdersReplacedCriteriaNaturally checks that amendments[].replaced_criteria sort
// c1, c2, c10, c16 by criterion number, not lexically (where c10 would sort before c2).
func TestItemRouteOrdersReplacedCriteriaNaturally(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "item-rep-order", Title: "Replaced order", State: "in-queue"})
	h.exec(`CREATE TABLE IF NOT EXISTS request_amendments (
		amendment_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, seq INTEGER NOT NULL, design_run_id TEXT NOT NULL,
		call_ids_json TEXT NOT NULL, statement_json TEXT NOT NULL, content_hash TEXT NOT NULL, created_at TEXT NOT NULL
	)`)
	h.exec(`CREATE TABLE IF NOT EXISTS request_criterion_replacements (
		amendment_id TEXT NOT NULL, item_id TEXT NOT NULL, criterion_id TEXT NOT NULL, action TEXT NOT NULL,
		old_text TEXT NOT NULL, new_text TEXT NOT NULL DEFAULT '', followup_id TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL,
		PRIMARY KEY(amendment_id, criterion_id)
	)`)
	h.exec(`INSERT INTO request_amendments(amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at)
		VALUES ('amend-rep','item-rep-order',1,'run-d1','[]','{}','h1','2026-12-01T10:00:00Z')`)
	h.exec(`INSERT INTO request_criterion_replacements(amendment_id, item_id, criterion_id, action, old_text, new_text, reason)
		VALUES ('amend-rep','item-rep-order','c16','replace','o16','n16','F'),
		       ('amend-rep','item-rep-order','c10','replace','o10','n10','F'),
		       ('amend-rep','item-rep-order','c2','replace','o2','n2','F'),
		       ('amend-rep','item-rep-order','c1','replace','o1','n1','F')`)

	status, body, raw := h.get("/api/v1/items/item-rep-order")
	if status != http.StatusOK {
		t.Fatalf("status=%d raw=%s", status, raw)
	}
	ams := body["data"].(map[string]any)["amendments"].([]any)
	if len(ams) != 1 {
		t.Fatalf("expected 1 amendment, got %d: %s", len(ams), raw)
	}
	reps := ams[0].(map[string]any)["replaced_criteria"].([]any)
	want := []string{"c1", "c2", "c10", "c16"}
	if len(reps) != len(want) {
		t.Fatalf("expected %d replaced criteria, got %d: %s", len(want), len(reps), raw)
	}
	for i, r := range reps {
		if got := r.(map[string]any)["criterion_id"]; got != want[i] {
			t.Fatalf("replaced_criteria[%d] = %v, want %s: %s", i, got, want[i], raw)
		}
	}
}
