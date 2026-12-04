package main

import (
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

// An item held by the dispatch stop shows in one line that dispatch is stopped, the
// failure, and the defect item that releases it.
func TestWaitingShowsTheDispatchStopInOneLine(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "later", Title: "later", State: "in-queue"})
	h.exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at) VALUES
		('d1','later','hold','unrelated-failure-stop',1000)`)
	h.exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
		(1000,'drain.dispatch-stop','item','defect-unrelated-abc','{"stage":"gate","error":"failing checks: go-test-x","items":["a","b"],"defect_item":"defect-unrelated-abc"}')`)
	row := waitingCauseRow(t, h, "later")
	want := `dispatch stopped: gate failure "failing checks: go-test-x" holds a and b; defect item defect-unrelated-abc releases it`
	if row["why"] != want || row["mover"] != "drain; defect-unrelated-abc" || row["class"] != "waits on work" {
		t.Fatalf("row = %v, want why %q", row, want)
	}
}
