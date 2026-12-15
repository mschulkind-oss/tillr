package main

import "testing"

// A role whose restart request has no answer yet is reported as pending in
// drain_summary.restart_pending, beside the latest answers that restarts keeps.
//
// Negative control: the view request answered in the same store is not pending, and
// neither is a role nobody asked, so the pending map names only the open request.
func TestSnapshotReportsAnUnansweredRestartRequestAsPending(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
 (1000,'drain.restart-request','restart','restart-view-1','{"id":"restart-view-1","role":"view","at":"2026-11-17T00:00:00Z"}'),
 (1001,'drain.restart-answer','restart','restart-view-1','{"request_id":"restart-view-1","role":"view","answer":"restarted","from_build":"a","to_build":"b","at":"2026-11-17T00:00:01Z"}'),
 (1002,'drain.restart-request','restart','restart-drain-1','{"id":"restart-drain-1","role":"drain","at":"2026-11-17T00:02:00Z"}')`)
	status, body, raw := h.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("snapshot: %d %s", status, raw)
	}
	summary := body["data"].(map[string]any)["drain_summary"].(map[string]any)
	pending, ok := summary["restart_pending"].(map[string]any)
	if !ok {
		t.Fatalf("drain_summary has no restart_pending: %v", summary)
	}
	drain, ok := pending["drain"].(map[string]any)
	if !ok || drain["id"] != "restart-drain-1" {
		t.Fatalf("restart_pending.drain = %v, want the open request restart-drain-1", pending["drain"])
	}
	if _, answered := pending["view"]; answered {
		t.Fatalf("an answered request is not pending: %v", pending["view"])
	}
	if len(pending) != 1 {
		t.Fatalf("restart_pending names %v, want only drain", pending)
	}
}
