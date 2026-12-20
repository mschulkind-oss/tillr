package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

func TestSnapshotExposesMilestoneCutoffOnly(t *testing.T) {
	t.Parallel()

	h0 := newServeHarness(t)
	status, initial, raw := h0.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("initial snapshot status=%d body=%s", status, raw)
	}
	drain0 := initial["data"].(map[string]any)["drain_summary"].(map[string]any)
	if _, ok := drain0["cutoff"]; ok {
		t.Fatalf("expected cutoff omitted when inactive, got %v", drain0["cutoff"])
	}

	// A legacy release-mode row is ignored rather than resurfacing the removed hold.
	h1 := newServeHarness(t)
	h1.exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at TEXT NOT NULL, updated_by TEXT NOT NULL)`)
	h1.exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES(?,?,?,?,?)`,
		"release_mode", "true", "operator", "2026-12-03T12:00:00Z", "owner")
	_, legacyBody, _ := h1.get("/api/v1/snapshot")
	if _, ok := legacyBody["data"].(map[string]any)["drain_summary"].(map[string]any)["cutoff"]; ok {
		t.Fatal("legacy stabilization row unexpectedly exposed in snapshot")
	}

	h2 := newServeHarness(t)
	h2.exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at TEXT NOT NULL, updated_by TEXT NOT NULL)`)
	h2.exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES(?,?,?,?,?)`,
		heavy.CutoffKey, `{"target":"v0.9","kind":"milestone","rank":"am","item_id":"item-2","milestone":"v0.9: Reliable local storage"}`, "operator", "2026-12-03T12:00:00Z", "owner")
	status, cutoffBody, raw := h2.get("/api/v1/snapshot")
	if status != 200 {
		t.Fatalf("cutoff snapshot status=%d body=%s", status, raw)
	}
	state, ok := cutoffBody["data"].(map[string]any)["drain_summary"].(map[string]any)["cutoff"].(map[string]any)
	if !ok {
		t.Fatalf("snapshot cutoff = %v", state)
	}
	cutoff, ok := state["cutoff"].(map[string]any)
	if !ok || cutoff["target"] != "v0.9" || cutoff["rank"] != "am" {
		t.Fatalf("snapshot cutoff = %v, want target=v0.9 rank=am", state["cutoff"])
	}

	rule := waitingRuleFor("held behind milestone cutoff v0.9")
	if rule.class != "parked" || rule.where != "queue" {
		t.Fatalf("waitingRuleFor held behind cutoff = %+v", rule)
	}
}
