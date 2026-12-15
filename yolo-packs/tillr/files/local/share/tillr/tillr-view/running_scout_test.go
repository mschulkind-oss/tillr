package main

import (
	"testing"
	"time"
)

// A running read-only scout is counted in scout_running, apart from the ordinary build
// lanes, so the header's lane breakdown adds up to the live agent runs.
//
// Negative controls: the ordinary build run is still counted as ordinary (1), and a
// scout that holds an express lane stays in express_running, not scout_running.
func TestRunningWorkCountsScoutRunsApartFromOrdinaryLanes(t *testing.T) {
	h := newServeHarness(t)
	h.srv.root = t.TempDir()
	h.srv.obs.laneRoot = t.TempDir()
	now := h.srv.clock()
	h.exec(`DELETE FROM lanes`)
	h.exec(`DELETE FROM runs`)
	h.exec(`INSERT INTO lanes(lane_id,state,run_id,leased_until) VALUES
		('lane-1','leased','run-build',?),
		('lane-scout','leased','run-scout',?),
		('express-scout','leased','run-express-scout',?)`,
		now.Add(5*time.Minute).UnixMilli(),
		now.Add(5*time.Minute).UnixMilli(),
		now.Add(5*time.Minute).UnixMilli(),
	)
	h.exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,node,state,started_at,finished_at,event_seq) VALUES
		('run-build','item-seed-02','lane-1','pi','build','n1','running',?,0,0),
		('run-scout','item-seed-02','lane-scout','pi','scout','n1','running',?,0,0),
		('run-express-scout','item-seed-04','express-scout','pi','scout','n1','running',?,0,0)`,
		now.Add(-30*time.Second).UnixMilli(),
		now.Add(-20*time.Second).UnixMilli(),
		now.Add(-10*time.Second).UnixMilli(),
	)

	status, body, raw := h.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("GET /api/v1/snapshot = %d: %s", status, raw)
	}
	rw := body["data"].(map[string]any)["running_work"].(map[string]any)
	if rw["scout_running"].(float64) != 1 {
		t.Fatalf("scout_running = %v, want 1 (the read-only scout on an ordinary lane)", rw["scout_running"])
	}
	if rw["ordinary_running"].(float64) != 1 {
		t.Fatalf("ordinary_running = %v, want 1 (the build run only)", rw["ordinary_running"])
	}
	if rw["express_running"].(float64) != 1 {
		t.Fatalf("express_running = %v, want 1 (a scout on an express lane is express)", rw["express_running"])
	}
}
