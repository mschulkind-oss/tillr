package main

import (
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestWaitingProseRewriteNamesReasonAndMover(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`ALTER TABLE dispatches ADD COLUMN deferred_by TEXT NOT NULL DEFAULT ''`)
	h.seed(item.SeedItem{ItemID: "item-prose", Title: "prose", State: "in-queue"})
	h.exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,deferred_by,dispatched_at) VALUES('prose','item-prose','hold','awaits-rewrite','rewrite-item-prose',1000)`)
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("%d: %s", status, raw)
	}
	for _, value := range body["data"].([]any) {
		row := value.(map[string]any)
		if row["item_id"] == "item-prose" {
			if row["why"] != "awaits-rewrite" || row["mover"] != "drain; rewrite-item-prose" || row["class"] != "waits on work" {
				t.Fatalf("prose hold: %v", row)
			}
			return
		}
	}
	t.Fatal("missing prose hold")
}
