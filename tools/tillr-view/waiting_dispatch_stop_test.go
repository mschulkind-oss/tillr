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

func TestPilotWaitingDispatchStop(t *testing.T) {
	h := newServeHarness(t)
	h.seed(item.SeedItem{ItemID: "broken-a", Title: "a", State: "blocked"}, item.SeedItem{ItemID: "broken-b", Title: "b", State: "in-queue"}, item.SeedItem{ItemID: "broken-c", Title: "c", State: "in-queue"}, item.SeedItem{ItemID: "parked", Title: "parked", State: "in-queue"})
	h.exec(`INSERT INTO pilot_broken_facts(fact_id,item_id,admitted,rank,cause,cord,recorded_seq) VALUES
 ('a','broken-a',1,'r-01','self-healing-stalled',1,1000),('b','broken-b',1,'r-02','scope-escape',0,1000),('c','broken-c',1,'r-03','scope-escape',0,1000),('park','parked',0,'r-05','scope-escape',0,1000)`)
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("waiting %d %s", status, raw)
	}
	for _, v := range body["data"].([]any) {
		row := v.(map[string]any)
		if row["observation"] != "pilot-pressure" {
			continue
		}
		p := row["pilot_pressure"].(map[string]any)
		cords := p["cords"].([]any)
		if len(cords) != 2 {
			t.Fatalf("cords: %v", cords)
		}
		cap := cords[1].(map[string]any)
		if p["threshold"] != float64(3) || p["parked_backlog_count"] != float64(1) || cap["rank"] != "r-03" || cap["cause"] != "admitted-broken-item-cap" || len(cap["affected"].([]any)) != 3 {
			t.Fatalf("pressure: %v", p)
		}
		return
	}
	t.Fatalf("no pilot pressure: %s", raw)
}
