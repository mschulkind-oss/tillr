package main

import (
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func waitingCauseRow(t *testing.T, h *serveHarness, id string) map[string]any {
	t.Helper()
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("waiting %d %s", status, raw)
	}
	for _, v := range body["data"].([]any) {
		if row := v.(map[string]any); row["item_id"] == id {
			return row
		}
	}
	t.Fatalf("no waiting row for %s", id)
	return nil
}

// A post-run hold shows the stage and normalized error recorded with it, and a hold
// recorded without a cause statement says it has none.
func TestWaitingShowsTheCauseStatementOrItsAbsence(t *testing.T) {
	h := newServeHarness(t)
	h.seed(
		item.SeedItem{ItemID: "with-cause", Title: "with cause", State: "in-queue"},
		item.SeedItem{ItemID: "no-cause", Title: "no cause", State: "in-queue"},
		item.SeedItem{ItemID: "ordinary", Title: "ordinary", State: "in-queue"},
	)
	h.exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at) VALUES
		('d1','with-cause','hold','gate-failed',1000),
		('d2','no-cause','hold','candidate-no-op',1000),
		('d3','ordinary','hold','backend-window',1000)`)
	h.exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
		(1000,'drain.hold-cause','item','with-cause','{"decision_id":"d1","item_id":"with-cause","reason":"gate-failed","stage":"gate","error":"failing checks: go-test-x"}')`)

	row := waitingCauseRow(t, h, "with-cause")
	cause, _ := row["cause"].(map[string]any)
	if cause["stage"] != "gate" || cause["error"] != "failing checks: go-test-x" {
		t.Fatalf("cause = %v in %v", row["cause"], row)
	}
	if row := waitingCauseRow(t, h, "no-cause"); row["cause"] != nil || row["cause_note"] != "no cause statement" {
		t.Fatalf("no-cause row = %v", row)
	}
	if row := waitingCauseRow(t, h, "ordinary"); row["cause"] != nil || row["cause_note"] != nil {
		t.Fatalf("an ordinary hold carries a cause field: %v", row)
	}
}
