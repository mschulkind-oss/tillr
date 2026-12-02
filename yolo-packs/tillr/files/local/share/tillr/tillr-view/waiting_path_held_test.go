package main

import (
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestWaitingPathHeldNamesHolderAndContendedFiles(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`ALTER TABLE dispatches ADD COLUMN deferred_by TEXT`)
	h.exec(`DELETE FROM dispatches`)
	h.seed(item.SeedItem{ItemID: "later", Title: "later", State: "in-queue"})
	h.exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at,deferred_by) VALUES('later','later','hold','shared-path-held',1000,'holder')`)
	h.exec(`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES('drain.decision','item','later','{"contended_paths":["docs/a.md","tools/x.go"]}',1000)`)
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("%d: %s", status, raw)
	}
	for _, v := range body["data"].([]any) {
		row := v.(map[string]any)
		if row["item_id"] != "later" {
			continue
		}
		if row["class"] != "waits on work" || row["mover"] != "drain; holder" || row["why"] != "shared-path-held: docs/a.md, tools/x.go" {
			t.Fatalf("path-held wait: %v", row)
		}
		return
	}
	t.Fatal("held item missing from waiting face")
}
