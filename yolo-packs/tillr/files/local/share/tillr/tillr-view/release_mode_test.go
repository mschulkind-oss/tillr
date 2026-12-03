package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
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
