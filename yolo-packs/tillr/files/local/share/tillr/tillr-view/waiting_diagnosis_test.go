package main

import (
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestWaitingDiagnosisTicketHoldNamesTicket(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`ALTER TABLE dispatches ADD COLUMN deferred_by TEXT`)
	h.exec(`DELETE FROM dispatches`)
	h.seed(item.SeedItem{ItemID: "failed", Title: "failed", State: "in-queue"})
	h.exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at,deferred_by) VALUES('failed','failed','hold','diagnosis-ticket-held',1000,'fp-abc')`)
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("%d: %s", status, raw)
	}
	for _, v := range body["data"].([]any) {
		row := v.(map[string]any)
		if row["item_id"] != "failed" {
			continue
		}
		if row["class"] != "waits on work" || row["mover"] != "drain; diagnosis ticket fp-abc" || row["why"] != "diagnosis-ticket-held: blocked by diagnosis ticket fp-abc" {
			t.Fatalf("ticket hold: %v", row)
		}
		return
	}
	t.Fatal("held item missing from waiting face")
}
