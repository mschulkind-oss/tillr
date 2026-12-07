package main

import (
	"database/sql"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func TestSnapshotAndStatusExposeReleaseMode(t *testing.T) {
	t.Parallel()

	// Initially disabled: omitted from snapshot drain_summary.
	h0 := newServeHarness(t)
	status, initial, raw := h0.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("initial snapshot status=%d body=%s", status, raw)
	}
	drain0 := initial["data"].(map[string]any)["drain_summary"].(map[string]any)
	if _, ok := drain0["release_mode"]; ok {
		t.Fatalf("expected release_mode omitted when disabled, got %v", drain0["release_mode"])
	}

	// Enabled in drain_runtime_config: exposed in snapshot drain_summary.
	h1 := newServeHarness(t)
	h1.exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at TEXT NOT NULL, updated_by TEXT NOT NULL)`)
	h1.exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES(?,?,?,?,?)`,
		heavy.ReleaseModeKey, "true", "operator", "2026-12-03T12:00:00Z", "owner")

	status2, enabledBody, raw2 := h1.get("/api/v1/snapshot")
	if status2 != 200 {
		t.Fatalf("enabled snapshot status=%d body=%s", status2, raw2)
	}
	rm, ok := enabledBody["data"].(map[string]any)["drain_summary"].(map[string]any)["release_mode"].(map[string]any)
	if !ok || rm["enabled"] != true || rm["updated_by"] != "owner" {
		t.Fatalf("snapshot release_mode = %v, want enabled=true updated_by=owner", enabledBody["data"].(map[string]any)["drain_summary"].(map[string]any)["release_mode"])
	}

	// Stage 1 cutoff alone (enabled=false): exposed in snapshot drain_summary and held reason resolves.
	h2 := newServeHarness(t)
	h2.exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at TEXT NOT NULL, updated_by TEXT NOT NULL)`)
	h2.exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES(?,?,?,?,?)`,
		heavy.ReleaseCutoffKey, `{"target":"v0.9","kind":"milestone","rank":"am","item_id":"item-2","milestone":"v0.9: Reliable local storage"}`, "operator", "2026-12-03T12:00:00Z", "owner")
	status3, cutoffBody, raw3 := h2.get("/api/v1/snapshot")
	if status3 != 200 {
		t.Fatalf("cutoff snapshot status=%d body=%s", status3, raw3)
	}
	rm3, ok := cutoffBody["data"].(map[string]any)["drain_summary"].(map[string]any)["release_mode"].(map[string]any)
	if !ok || rm3["enabled"] != false {
		t.Fatalf("snapshot cutoff release_mode = %v", cutoffBody["data"].(map[string]any)["drain_summary"].(map[string]any)["release_mode"])
	}
	cutoff, ok := rm3["cutoff"].(map[string]any)
	if !ok || cutoff["target"] != "v0.9" || cutoff["rank"] != "am" {
		t.Fatalf("snapshot cutoff = %v, want target=v0.9 rank=am", rm3["cutoff"])
	}

	rule := waitingRuleFor("held behind release cutoff v0.9")
	if rule.class != "parked" || rule.where != "queue" {
		t.Fatalf("waitingRuleFor(held behind release cutoff v0.9) = %+v, want class=parked where=queue", rule)
	}
}

func TestWaitingSurfacesReleaseModeHoldAndClearsWhenResolved(t *testing.T) {
	t.Parallel()

	wantRule := holdrules.Rules["release-mode"]
	rule := waitingRuleFor("release-mode")
	if rule.class != wantRule.Class || rule.where != wantRule.Where || rule.mover != wantRule.Mover {
		t.Fatalf("waitingRuleFor(release-mode) = %+v, want (%q, %q, %q)", rule, wantRule.Class, wantRule.Where, wantRule.Mover)
	}

	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedItems(t, db, item.SeedItem{ItemID: "item-ordinary", Title: "ordinary", State: "in-queue", UpdatedAt: 1000})
	h.exec(`DELETE FROM dispatches`)
	h.exec(`INSERT INTO dispatches (decision_id,item_id,action,reason,dispatched_at) VALUES ('d1','item-ordinary','hold','release-mode',2000)`)
	h.exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (2000,'drain.decision','item','item-ordinary','{"item_id":"item-ordinary","action":"hold","reason":"release-mode"}')`)

	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("waiting status=%d body=%s", status, raw)
	}
	rows, _ := body["data"].([]any)
	var found map[string]any
	for _, r := range rows {
		m, _ := r.(map[string]any)
		if m["item_id"] == "item-ordinary" {
			found = m
			break
		}
	}
	if found == nil {
		t.Fatalf("expected item-ordinary in waiting rows, got %v", rows)
	}
	if found["class"] != wantRule.Class || found["where"] != wantRule.Where || found["why"] != "release-mode" || found["mover"] != "drain; "+wantRule.Mover {
		t.Fatalf("item-ordinary waiting row = %v, want class=%q where=%q why=release-mode mover=%q", found, wantRule.Class, wantRule.Where, "drain; "+wantRule.Mover)
	}

	// Once release_mode clears and the next decision is judge, waiting no longer reports release-mode.
	h.exec(`INSERT INTO dispatches (decision_id,item_id,action,reason,dispatched_at) VALUES ('d2','item-ordinary','judge','judge',3000)`)
	h.exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (3000,'drain.decision','item','item-ordinary','{"item_id":"item-ordinary","action":"judge","reason":"judge"}')`)

	status2, body2, raw2 := h.get("/api/v1/waiting")
	if status2 != 200 {
		t.Fatalf("waiting after clear status=%d body=%s", status2, raw2)
	}
	rows2, _ := body2["data"].([]any)
	for _, r := range rows2 {
		m, _ := r.(map[string]any)
		if m["item_id"] == "item-ordinary" && m["why"] == "release-mode" {
			t.Fatalf("expected release-mode hold cleared after judge decision, still got %v", m)
		}
	}
}
