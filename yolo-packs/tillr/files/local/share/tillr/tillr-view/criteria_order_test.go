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
