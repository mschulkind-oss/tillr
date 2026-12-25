package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
)

func TestControlRoomPopulatedStore(t *testing.T) {
	indexJSON := `{"documents":[{"path":"docs/design/test-oq.md","present":true,"questions":[{"id":"OQ-1","title":"OQ-1: Choose rollout strategy","state":"open"}]}]}`
	h := newServeHarnessWithQuestions(t, "https://vantage.local", stubIndexCommand(t, indexJSON))

	// Ensure category and roadmap_milestone columns exist.
	for _, colDef := range []struct{ name, def string }{
		{"category", "TEXT NOT NULL DEFAULT ''"},
		{"roadmap_milestone", "TEXT NOT NULL DEFAULT ''"},
		{"seat", "TEXT NOT NULL DEFAULT ''"},
		{"workflow", "TEXT NOT NULL DEFAULT ''"},
		{"trunk_repair", "INTEGER NOT NULL DEFAULT 0"},
	} {
		rs, err := store.OpenRead(context.Background(), h.store)
		if err != nil {
			t.Fatal(err)
		}
		var has bool
		_ = rs.ReadTx(context.Background(), func(r *store.Reader) error {
			has, _ = hasItemsColumn(r, colDef.name)
			return nil
		})
		_ = rs.Close()
		if !has {
			h.exec(`ALTER TABLE items ADD COLUMN ` + colDef.name + ` ` + colDef.def)
		}
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	t30mAgo := now.Add(-30 * time.Minute).UnixMilli()
	t45mAgo := now.Add(-45 * time.Minute).UnixMilli()
	t2hAgo := now.Add(-2 * time.Hour).UnixMilli()
	t10dAgo := now.Add(-10 * 24 * time.Hour).UnixMilli()

	// Seed items:
	// 1. Ready item in M1 at rank "a" (before first skip)
	// 2. Item held on open OQ at rank "b"
	// 3. Ready item in M1 at rank "c" (after first skip)
	// 4. Ready item in M2 at rank "d"
	// 5. Landed feature item
	// 6. Landed fix item
	// 7. Wheel-spinning item (3 failed runs)
	// 8. Running fixer item (started 45m ago -> long-running fixer anomaly)
	// 9. Queued fix item for alert
	h.seed(
		item.SeedItem{ItemID: "item-ready-1", Title: "Ready M1 item", State: item.StateInQueue, Rank: "a", DesignDoc: ""},
		item.SeedItem{ItemID: "item-oq-held", Title: "Needs OQ ruling", State: item.StateInQueue, Rank: "b", DesignDoc: "docs/design/test-oq.md"},
		item.SeedItem{ItemID: "item-ready-2", Title: "Second M1 item", State: item.StateInQueue, Rank: "c"},
		item.SeedItem{ItemID: "item-m2-1", Title: "M2 item", State: item.StateInQueue, Rank: "d"},
		item.SeedItem{ItemID: "item-feat-landed", Title: "Shipped feature", State: "landed", Rank: "e"},
		item.SeedItem{ItemID: "item-fix-landed", Title: "Shipped fix", State: "landed", Rank: "f"},
		item.SeedItem{ItemID: "item-spin", Title: "Spinning item", State: item.StateInQueue, Rank: "g"},
		item.SeedItem{ItemID: "fixer-trunk-1", Title: "Fix red trunk", State: item.StateInQueue, Rank: "h"},
		item.SeedItem{ItemID: "item-alert-queued", Title: "Queued alert fix", State: item.StateInQueue, Rank: "i"},
	)
	// The populated room also covers legacy alert links whose item row carries running state.
	h.exec(`DROP TRIGGER items_sm_update; UPDATE items SET state = 'running' WHERE item_id = 'fixer-trunk-1'`)
	h.exec(`UPDATE items SET category = 'feature', roadmap_milestone = 'M1' WHERE item_id IN ('item-ready-1', 'item-oq-held', 'item-ready-2', 'item-feat-landed')`)
	h.exec(`UPDATE items SET category = 'feature', roadmap_milestone = 'M2' WHERE item_id = 'item-m2-1'`)
	h.exec(`UPDATE items SET category = 'fix', roadmap_milestone = 'Fixer' WHERE item_id IN ('item-fix-landed', 'fixer-trunk-1', 'item-alert-queued')`)
	h.exec(`UPDATE items SET category = 'maintenance', roadmap_milestone = 'M1' WHERE item_id = 'item-spin'`)
	h.exec(`UPDATE items SET category = 'feature' WHERE item_id LIKE 'item-seed-%'`)

	// Runs
	h.exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, workflow, state, started_at, finished_at, usage_tokens, event_seq) VALUES
		('run-feat', 'item-feat-landed', 'lane-1', 'pi', 'build', 'wf', 'finished', ?, ?, 1000, 10),
		('run-spin-1', 'item-spin', 'lane-2', 'pi', 'build', 'wf', 'failed', ?, ?, 500, 2),
		('run-spin-2', 'item-spin', 'lane-2', 'pi', 'build', 'wf', 'failed', ?, ?, 500, 3),
		('run-spin-3', 'item-spin', 'lane-2', 'pi', 'build', 'wf', 'aborted', ?, ?, 500, 4),
		('run-fixer-long', 'fixer-trunk-1', 'lane-3', 'pi', 'build', 'wf', 'running', ?, 0, 200, 5)`,
		t2hAgo, t30mAgo,
		t2hAgo, t2hAgo+1000,
		t2hAgo+2000, t2hAgo+3000,
		t2hAgo+4000, t2hAgo+5000,
		t45mAgo,
	)

	// Landings + events
	h.exec(`CREATE TABLE IF NOT EXISTS landings (
		landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
		verdict_id TEXT NOT NULL, result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
		base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL,
		trunk_after TEXT NOT NULL, gated_tree TEXT NOT NULL DEFAULT '', landed_tree TEXT NOT NULL DEFAULT '',
		conflict_paths TEXT NOT NULL DEFAULT '[]', gate_skipped_reason TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL DEFAULT 0)`)
	h.exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, reason, base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree, conflict_paths, gate_skipped_reason, event_seq) VALUES
		('land-feat', 'item-feat-landed', 'run-feat', 'v-1', 'landed', '', 'b1', 'h1', 't0', 't1', 'g1', 'l1', '[]', '', 10),
		('land-fix', 'item-fix-landed', 'run-fix', 'v-2', 'landed', '', 'b2', 'h2', 't1', 't2', 'g2', 'l2', '[]', '', 11)`)

	// Events spanning > 7d so windows are complete, plus drain.capacity, drain.ci-run, drain.fast-gate-timing, land.landing, item.record, and alerts.
	h.exec(`INSERT INTO events (seq, kind, object_type, object_id, payload, ts) VALUES
		(1, 'item.record', 'item', 'item-ready-1', '{"item_id":"item-ready-1","state":"in-queue"}', ?),
		(2, 'item.record', 'item', 'item-feat-landed', '{"item_id":"item-feat-landed","state":"in-queue"}', ?),
		(10, 'land.landing', 'landing', 'land-feat', '{"landing_id":"land-feat"}', ?),
		(11, 'land.landing', 'landing', 'land-fix', '{"landing_id":"land-fix"}', ?),
		(12, 'drain.fast-gate-timing', 'run', 'run-feat', '{"total_cpu_ms":1200}', ?),
		(13, 'drain.fast-gate-timing', 'run', 'run-spin-1', '{"total_cpu_ms":800}', ?),
		(14, 'drain.capacity', 'pass', 'pass-1', '{"lane_cap":6,"active_ordinary":2,"active_express":1,"idle_reasons":{"trunk_repair_lock":2,"path_fence":1,"dependency_wait":0,"owner_wait":1,"backend_alarm":0,"no_eligible_work":0,"other":0}}', ?),
		(15, 'drain.ci-run', 'ci-target', 'trunk', '{"target":"trunk","commit_sha":"t2","workflow":"ci","run_id":"1","conclusion":"success","url":"https://ci.example/1"}', ?),
		(16, 'run.finish', 'run', 'run-feat', '{"spend_status":"recorded","cost_usd":1.25,"usage":{"details":{"tokens":1000}}}', ?)`,
		t10dAgo, t2hAgo, t30mAgo, t2hAgo, t30mAgo, t2hAgo, nowMS-60000, nowMS-30000, t30mAgo,
	)

	// Drain passes for over_budget_rate
	h.exec(`DELETE FROM drain_passes`)
	h.exec(`INSERT INTO drain_passes (tick_id, started_at, stage_ms, dispatch_ms, gate_ms, land_ms, gate_budget_ms, gate_over_budget) VALUES
		('tick-cr-1', ?, 10, 10, 500, 10, 1000, 0),
		('tick-cr-2', ?, 10, 10, 1500, 10, 1000, 1)`,
		t2hAgo, t30mAgo,
	)

	// Watch alerts: one Being fixed, one Fix queued, one Triaging, one Unhandled
	h.exec(`INSERT INTO alert_episodes (alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count, bundle_json, triage_state, active_triage_run_id) VALUES
		('al-1', 'trunk-red', 'main', 1, 'open', 'uninvestigated', 'critical', 'fp1', 20, ?, 20, ?, 1, '{}', 'untriaged', ''),
		('al-2', 'slow-check', 'go-test', 1, 'open', 'uninvestigated', 'warning', 'fp2', 21, ?, 21, ?, 1, '{}', 'untriaged', ''),
		('al-3', 'backend-flap', 'pi', 1, 'open', 'uninvestigated', 'warning', 'fp3', 22, ?, 22, ?, 1, '{}', 'triaging', 'run-triage-1'),
		('al-4', 'disk-warn', 'host', 1, 'open', 'uninvestigated', 'warning', 'fp4', 23, ?, 23, ?, 1, '{}', 'untriaged', '')`,
		t30mAgo, t30mAgo, t30mAgo, t30mAgo, t30mAgo, t30mAgo, t30mAgo, t30mAgo,
	)
	h.exec(`INSERT INTO alert_item_links (alert_id, item_id, relation, linked_at, event_seq) VALUES
		('al-1', 'fixer-trunk-1', 'fix', ?, 24),
		('al-2', 'item-alert-queued', 'fix', ?, 25)`,
		t30mAgo, t30mAgo,
	)
	telemetryDB, err := telemetry.Open(context.Background(), filepath.Join(filepath.Dir(h.store), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := telemetry.Append(context.Background(), telemetryDB, []telemetry.Sample{
		{Kind: "drain.capacity", TSMillis: nowMS, Value: 7, Payload: `{"lane_cap":7,"active_ordinary":3,"active_express":1,"idle_reasons":{"owner_wait":2}}`},
		{Kind: "drain.fast-gate-timing", TSMillis: nowMS - 60_000, Value: 1200, Payload: `{"total_cpu_ms":1200}`},
		{Kind: "drain.fast-gate-timing", TSMillis: nowMS - 30_000, Value: 800, Payload: `{"total_cpu_ms":800}`},
		{Kind: "drain.fast-gate-timing", TSMillis: nowMS - 15_000, Value: 0, Payload: `{"wall_ms":500}`},
	}); err != nil {
		_ = telemetryDB.Close()
		t.Fatal(err)
	}
	if err := telemetryDB.Close(); err != nil {
		t.Fatal(err)
	}

	code, _, raw := h.get("/api/v1/control-room?now=" + now.Format(time.RFC3339))
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/control-room = %d: %s", code, raw)
	}
	if strings.Contains(strings.ToLower(string(raw)), "cost_usd") || strings.Contains(string(raw), "$") {
		t.Fatalf("control-room leaked price fields: %s", raw)
	}
	if strings.Contains(string(raw), "NaN") {
		t.Fatalf("control-room emitted NaN: %s", raw)
	}

	var resp struct {
		Data controlRoomData `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("unmarshal control-room: %v\nraw: %s", err, raw)
	}
	cr := resp.Data
	if cr.Empty {
		t.Fatalf("expected Empty=false on populated store")
	}

	// Capacity
	if !cr.Capacity.Available || cr.Capacity.LaneCap != 7 || cr.Capacity.ActiveOrdinary != 3 || cr.Capacity.ActiveExpress != 1 {
		t.Fatalf("unexpected capacity: %+v", cr.Capacity)
	}
	if cr.Capacity.IdleReasons["trunk_repair_lock"] != 0 || cr.Capacity.IdleReasons["owner_wait"] != 2 {
		t.Fatalf("unexpected idle_reasons: %+v", cr.Capacity.IdleReasons)
	}

	// Alerts
	if cr.Alerts.Active != 4 || cr.Alerts.BeingFixed != 1 || cr.Alerts.FixQueued != 1 || cr.Alerts.Triaging != 1 || cr.Alerts.Unhandled != 1 {
		t.Fatalf("unexpected alert counts: %+v", cr.Alerts)
	}
	if cr.Alerts.Rows[0].LinkedItemTitle == "" || cr.Alerts.Rows[0].AgeMS <= 0 {
		t.Fatalf("expected linked item title and age on alert row: %+v", cr.Alerts.Rows[0])
	}

	// OQ runway
	if cr.OQRunway.VantageUnavailable {
		t.Fatalf("expected VantageUnavailable=false")
	}
	if cr.OQRunway.BeforeFirstSkip != 1 {
		t.Fatalf("BeforeFirstSkip = %d, want 1", cr.OQRunway.BeforeFirstSkip)
	}
	if cr.OQRunway.CurrentMilestoneReady != 3 { // item-ready-1, item-ready-2, item-spin
		t.Fatalf("CurrentMilestoneReady = %d, want 3", cr.OQRunway.CurrentMilestoneReady)
	}
	if cr.OQRunway.TotalQueueReady != 5 { // ready-1, ready-2, m2-1, spin, alert-queued
		t.Fatalf("TotalQueueReady = %d, want 5", cr.OQRunway.TotalQueueReady)
	}
	if cr.OQRunway.HeldOnOpenRulings != 1 {
		t.Fatalf("HeldOnOpenRulings = %d, want 1", cr.OQRunway.HeldOnOpenRulings)
	}
	if cr.OQRunway.HighestImpactBlocker == nil || cr.OQRunway.HighestImpactBlocker.VantageURL == "" {
		t.Fatalf("expected HighestImpactBlocker with VantageURL, got %+v", cr.OQRunway.HighestImpactBlocker)
	}

	// Active work
	if cr.ActiveWork.ActiveRuns < 1 || cr.ActiveWork.ByCategory["fix"] != 1 || cr.ActiveWork.ByMilestone["Fixer"] != 1 {
		t.Fatalf("unexpected ActiveWork: %+v", cr.ActiveWork)
	}

	// Throughput (1h, 24h, 48h, 7d)
	if len(cr.Throughput) != 4 {
		t.Fatalf("len(Throughput) = %d, want 4", len(cr.Throughput))
	}
	if cr.Throughput[1].Window != "24h" || cr.Throughput[1].LandingsTotal != 2 || cr.Throughput[1].LandingsFeature != 1 || cr.Throughput[1].LandingsFix != 1 || cr.Throughput[1].ItemsAdded != 1 {
		t.Fatalf("unexpected 24h throughput: %+v", cr.Throughput[1])
	}

	// Queue trends
	if len(cr.QueueTrends["24h"].Buckets) != 24 || len(cr.QueueTrends["48h"].Buckets) != 48 || len(cr.QueueTrends["7d"].Buckets) != 168 {
		t.Fatalf("unexpected queue trend bucket counts: 24h=%d 48h=%d 7d=%d",
			len(cr.QueueTrends["24h"].Buckets), len(cr.QueueTrends["48h"].Buckets), len(cr.QueueTrends["7d"].Buckets))
	}

	// Efficiency
	if len(cr.Efficiency) != 2 {
		t.Fatalf("len(Efficiency) = %d, want 2", len(cr.Efficiency))
	}
	eff24 := cr.Efficiency[0]
	if eff24.GateCPUMedianMS.Value == nil || *eff24.GateCPUMedianMS.Value != 1000 || eff24.GateCPUMedianMS.SampleSize != 2 {
		t.Fatalf("unexpected GateCPUMedianMS: %+v", eff24.GateCPUMedianMS)
	}
	if eff24.OverBudgetRate.Value == nil || *eff24.OverBudgetRate.Value != 0.5 {
		t.Fatalf("unexpected OverBudgetRate: %+v", eff24.OverBudgetRate)
	}
	if eff24.SpendGoodput.Value == nil || *eff24.SpendGoodput.Value <= 0 || eff24.SpendGoodput.SampleSize != 5 {
		t.Fatalf("unexpected SpendGoodput: %+v", eff24.SpendGoodput)
	}
	if eff24.WheelSpinRate.Value == nil || *eff24.WheelSpinRate.Value <= 0 || eff24.WheelSpinRate.SampleSize != 3 {
		t.Fatalf("unexpected WheelSpinRate: %+v", eff24.WheelSpinRate)
	}

	// Hosted CI
	if len(cr.HostedCI) != 1 || cr.HostedCI[0].Workflow != "ci" {
		t.Fatalf("unexpected HostedCI: %+v", cr.HostedCI)
	}

	// Anomalies (long_running_fixer + wheel_spinning)
	if len(cr.Anomalies) < 2 {
		t.Fatalf("expected at least 2 anomalies, got %+v", cr.Anomalies)
	}
}

func TestControlRoomEmptyStore(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "empty.db")
	st, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	srv := newServer(context.Background(), dbPath, filepath.Join(dir, "loop"), filepath.Join(dir, "lanes"), filepath.Join(dir, "no-trace"), dir, "", []string{"false"})
	ts := httptest.NewServer(srv.routes())
	defer ts.Close()

	res, err := http.Get(ts.URL + "/api/v1/control-room?now=2026-12-06T12:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/control-room = %d: %s", res.StatusCode, raw)
	}
	if strings.Contains(string(raw), "NaN") {
		t.Fatalf("empty store emitted NaN: %s", raw)
	}
	var resp struct {
		Data controlRoomData `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Data.Empty {
		t.Fatalf("expected Empty=true on fresh store")
	}
	if resp.Data.OQRunway.TotalQueueReady != 0 || resp.Data.Alerts.Active != 0 || len(resp.Data.Anomalies) != 0 {
		t.Fatalf("expected zeroed state on empty store, got %+v", resp.Data)
	}
	if len(resp.Data.Throughput) != 4 || len(resp.Data.QueueTrends) != 3 || len(resp.Data.MilestoneBurndown) != 3 || len(resp.Data.Efficiency) != 2 {
		t.Fatalf("expected windowed projections on empty store, got throughput=%d trends=%d burndown=%d eff=%d",
			len(resp.Data.Throughput), len(resp.Data.QueueTrends), len(resp.Data.MilestoneBurndown), len(resp.Data.Efficiency))
	}
}

func TestControlRoomHistoricalStorePartialFallback(t *testing.T) {
	h := newServeHarness(t)
	h.seed(
		item.SeedItem{ItemID: "defect-old", Title: "Fix legacy bug", State: "landed", IntakeSource: "defect"},
	)
	h.exec(`CREATE TABLE IF NOT EXISTS landings (
		landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
		verdict_id TEXT NOT NULL, result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
		base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL,
		trunk_after TEXT NOT NULL, gated_tree TEXT NOT NULL DEFAULT '', landed_tree TEXT NOT NULL DEFAULT '',
		conflict_paths TEXT NOT NULL DEFAULT '[]', gate_skipped_reason TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL DEFAULT 0)`)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	h.exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, reason, base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree, conflict_paths, gate_skipped_reason, event_seq)
		VALUES ('land-old', 'defect-old', 'run-old', 'v-1', 'landed', '', 'b', 'h', 't0', 't1', 'g', 'l', '[]', '', 2)`)
	h.exec(`INSERT INTO events (seq, kind, object_type, object_id, payload, ts) VALUES
		(1, 'run.finish', 'run', 'run-old', '{}', ?),
		(2, 'land.landing', 'landing', 'land-old', '{"landing_id":"land-old"}', ?)`, now.Add(-10*time.Minute).UnixMilli(), now.Add(-10*time.Minute).UnixMilli())

	code, _, raw := h.get("/api/v1/control-room?now=" + now.Format(time.RFC3339))
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/control-room = %d: %s", code, raw)
	}
	var resp struct {
		Data controlRoomData `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data.Capacity.Available || !resp.Data.Capacity.Partial {
		t.Fatalf("expected capacity Available=false Partial=true when drain.capacity missing, got %+v", resp.Data.Capacity)
	}
	if !resp.Data.Throughput[0].Partial || resp.Data.Throughput[0].LandingsFix != 1 {
		t.Fatalf("expected 1h throughput Partial=true LandingsFix=1 via fallback, got %+v", resp.Data.Throughput[0])
	}
}

func TestControlRoomVantageUnavailable(t *testing.T) {
	h := newServeHarnessWithQuestions(t, "https://vantage.local", []string{"false"})
	docPath := filepath.Join(h.dir, "docs", "design", "existing.md")
	if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docPath, []byte("# Existing Design\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.seed(item.SeedItem{ItemID: "item-doc", Title: "Doc item", State: item.StateInQueue, DesignDoc: "docs/design/existing.md"})

	code, _, raw := h.get("/api/v1/control-room?now=2026-12-06T12:00:00Z")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/control-room = %d: %s", code, raw)
	}
	var resp struct {
		Data controlRoomData `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Data.OQRunway.VantageUnavailable {
		t.Fatalf("expected VantageUnavailable=true when Vantage index cannot be read")
	}
}

func TestControlRoomUnreadableStore503(t *testing.T) {
	h := newServeHarness(t)
	if err := os.WriteFile(h.store, []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, raw := h.get("/api/v1/control-room")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/v1/control-room on unreadable store = %d, want 503: %s", code, raw)
	}
	if !strings.Contains(string(raw), codeStoreUnreadable) {
		t.Fatalf("expected %q in 503 body: %s", codeStoreUnreadable, raw)
	}
}

func TestControlRoomTrunkHeavyProofAndFixer(t *testing.T) {
	h := newServeHarness(t)
	h.seed(
		item.SeedItem{ItemID: "fixer-main-deadbeef", Title: "Fix failing trunk unit test", State: "in-queue", UpdatedAt: 1000},
	)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	t1Start := now.Add(-10 * time.Minute).UnixMilli()
	t1End := now.Add(-8 * time.Minute).UnixMilli() // 120s
	t2Start := now.Add(-6 * time.Minute).UnixMilli()
	t2End := now.Add(-3 * time.Minute).UnixMilli() // 180s -> median 150s
	t3Start := now.Add(-90 * time.Second).UnixMilli()

	h.exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-fixer-1', 'fixer-main-deadbeef', 'desk-trunk-fixer', 'pi-build', 'running', ?, 0)`, t3Start)
	h.exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES
		(?, 'drain.heavy-progress', 'trunk', 'main', '{"tip_sha":"sha1","phase":"started"}'),
		(?, 'drain.heavy-progress', 'trunk', 'main', '{"tip_sha":"sha1","phase":"ended","outcome":"green"}'),
		(?, 'drain.heavy-progress', 'trunk', 'main', '{"tip_sha":"sha2","phase":"started"}'),
		(?, 'drain.heavy-progress', 'trunk', 'main', '{"tip_sha":"sha2","phase":"ended","outcome":"red"}'),
		(?, 'drain.heavy-fault', 'trunk', 'main', '{"red_sha":"sha2","failing_checks":["go-test-tillr"],"fixer_item":"fixer-main-deadbeef"}'),
		(?, 'drain.heavy-progress', 'trunk', 'main', '{"tip_sha":"sha3","phase":"started"}')`,
		t1Start, t1End, t2Start, t2End, t2End+100, t3Start)

	code, _, raw := h.get("/api/v1/control-room?now=2026-12-06T12:00:00Z")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/control-room = %d: %s", code, raw)
	}
	var resp struct {
		Data controlRoomData `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	tr := resp.Data.Trunk
	if tr.State != "red" || tr.RedSHA != "sha2" {
		t.Fatalf("trunk state/red_sha = %q/%q, want red/sha2", tr.State, tr.RedSHA)
	}
	if tr.HeavyProofSHA != "sha3" {
		t.Fatalf("heavy_proof_sha = %q, want sha3", tr.HeavyProofSHA)
	}
	if tr.HeavyProofElapsedMS == nil || *tr.HeavyProofElapsedMS != 90000 {
		t.Fatalf("heavy_proof_elapsed_ms = %v, want 90000", tr.HeavyProofElapsedMS)
	}
	if tr.HeavyProofMedianMS == nil || *tr.HeavyProofMedianMS != 150000 {
		t.Fatalf("heavy_proof_median_ms = %v, want 150000", tr.HeavyProofMedianMS)
	}
	if tr.ActiveFixerItemID != "fixer-main-deadbeef" || tr.ActiveFixerTitle != "Fix failing trunk unit test" || tr.ActiveFixerRunID != "run-fixer-1" {
		t.Fatalf("active fixer = (%q, %q, %q)", tr.ActiveFixerItemID, tr.ActiveFixerTitle, tr.ActiveFixerRunID)
	}
}

func TestControlRoomMilestoneBurndown(t *testing.T) {
	h := newServeHarness(t)
	for _, colDef := range []struct{ name, def string }{
		{"category", "TEXT NOT NULL DEFAULT ''"},
		{"roadmap_milestone", "TEXT NOT NULL DEFAULT ''"},
	} {
		rs, err := store.OpenRead(context.Background(), h.store)
		if err != nil {
			t.Fatal(err)
		}
		var has bool
		_ = rs.ReadTx(context.Background(), func(r *store.Reader) error {
			has, _ = hasItemsColumn(r, colDef.name)
			return nil
		})
		_ = rs.Close()
		if !has {
			h.exec(`ALTER TABLE items ADD COLUMN ` + colDef.name + ` ` + colDef.def)
		}
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	t20hAgo := now.Add(-20 * time.Hour).UnixMilli()
	t10hAgo := now.Add(-10 * time.Hour).UnixMilli()
	t3hAgo := now.Add(-3 * time.Hour).UnixMilli()
	t30mAgo := now.Add(-30 * time.Minute).UnixMilli()

	// M1: 2 items created 20h ago; one lands 10h ago, one stays ready (idle between 10h ago and now).
	// M2: 1 item created 3h ago, stays ready.
	// Fixer: 1 item without item.record history that landed 30m ago.
	h.seed(
		item.SeedItem{ItemID: "m1-a", Title: "M1 A", State: "landed", Rank: "a"},
		item.SeedItem{ItemID: "m1-b", Title: "M1 B", State: item.StateInQueue, Rank: "b"},
		item.SeedItem{ItemID: "m2-a", Title: "M2 A", State: item.StateInQueue, Rank: "c"},
		item.SeedItem{ItemID: "fix-1", Title: "Fix 1", State: "landed", Rank: "d"},
	)
	h.exec(`UPDATE items SET roadmap_milestone = 'M1' WHERE item_id IN ('m1-a', 'm1-b')`)
	h.exec(`UPDATE items SET roadmap_milestone = 'M2' WHERE item_id = 'm2-a'`)
	h.exec(`UPDATE items SET roadmap_milestone = 'Fixer' WHERE item_id = 'fix-1'`)
	h.exec(`UPDATE items SET category = 'feature' WHERE item_id LIKE 'item-seed-%'`)

	h.exec(`CREATE TABLE IF NOT EXISTS landings (
		landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
		verdict_id TEXT NOT NULL, result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
		base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL,
		trunk_after TEXT NOT NULL, gated_tree TEXT NOT NULL DEFAULT '', landed_tree TEXT NOT NULL DEFAULT '',
		conflict_paths TEXT NOT NULL DEFAULT '[]', gate_skipped_reason TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL DEFAULT 0)`)
	h.exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, reason, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES
		('land-m1-a', 'm1-a', 'run-1', 'v1', 'landed', '', 'b1', 'h1', 't0', 't1', 3),
		('land-fix-1', 'fix-1', 'run-2', 'v2', 'landed', '', 'b2', 'h2', 't1', 't2', 5)`)

	h.exec(`INSERT INTO events (seq, kind, object_type, object_id, payload, ts) VALUES
		(1, 'item.record', 'item', 'm1-a', '{"item_id":"m1-a","state":"in-queue"}', ?),
		(2, 'item.record', 'item', 'm1-b', '{"item_id":"m1-b","state":"in-queue"}', ?),
		(3, 'land.landing', 'landing', 'land-m1-a', '{"landing_id":"land-m1-a"}', ?),
		(4, 'item.record', 'item', 'm2-a', '{"item_id":"m2-a","state":"in-queue"}', ?),
		(5, 'land.landing', 'landing', 'land-fix-1', '{"landing_id":"land-fix-1"}', ?)`,
		t20hAgo, t20hAgo, t10hAgo, t3hAgo, t30mAgo,
	)

	code, _, raw := h.get("/api/v1/control-room?now=" + now.Format(time.RFC3339))
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/control-room = %d: %s", code, raw)
	}
	var resp struct {
		Data controlRoomData `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("unmarshal control-room: %v", err)
	}

	mb24, ok := resp.Data.MilestoneBurndown["24h"]
	if !ok {
		t.Fatalf("missing 24h milestone_burndown")
	}
	if len(mb24.Milestones) != 4 {
		t.Fatalf("len(Milestones) = %d, want 4: %+v", len(mb24.Milestones), mb24.Milestones)
	}
	if mb24.Milestones[0].Milestone != "M1" || mb24.Milestones[1].Milestone != "M2" || mb24.Milestones[2].Milestone != "Fixers" || mb24.Milestones[3].Milestone != "Unmilestoned" {
		t.Fatalf("unexpected milestone order: %v, %v, %v, %v",
			mb24.Milestones[0].Milestone, mb24.Milestones[1].Milestone, mb24.Milestones[2].Milestone, mb24.Milestones[3].Milestone)
	}

	m1 := mb24.Milestones[0]
	if len(m1.Buckets) != 24 {
		t.Fatalf("len(M1.Buckets) = %d, want 24", len(m1.Buckets))
	}
	// Bucket 0 (24h..23h ago): neither M1 item existed yet.
	if m1.Buckets[0].Remaining != 0 || m1.Buckets[0].Completed != 0 {
		t.Fatalf("M1 bucket[0] = %+v, want remaining=0 completed=0", m1.Buckets[0])
	}
	// Bucket 5 (19h..18h ago): both M1 items exist and are remaining.
	if m1.Buckets[5].Remaining != 2 || m1.Buckets[5].Completed != 0 {
		t.Fatalf("M1 bucket[5] = %+v, want remaining=2 completed=0", m1.Buckets[5])
	}
	// Bucket 14 (10h..9h ago, endMS = now-9h): m1-a landed 10h ago -> remaining=1, completed=1.
	if m1.Buckets[14].Remaining != 1 || m1.Buckets[14].Completed != 1 {
		t.Fatalf("M1 bucket[14] = %+v, want remaining=1 completed=1", m1.Buckets[14])
	}
	// Bucket 23 (1h..now): still remaining=1, completed=1 (idle gap visible as flat line).
	if m1.Buckets[23].Remaining != 1 || m1.Buckets[23].Completed != 1 {
		t.Fatalf("M1 bucket[23] = %+v, want remaining=1 completed=1", m1.Buckets[23])
	}

	// Fixers: before 30m ago (bucket 22) remaining=1 completed=0; at now (bucket 23) remaining=0 completed=1.
	fixers := mb24.Milestones[2]
	if fixers.Buckets[22].Remaining != 1 || fixers.Buckets[22].Completed != 0 {
		t.Fatalf("Fixers bucket[22] = %+v, want remaining=1 completed=0", fixers.Buckets[22])
	}
	if fixers.Buckets[23].Remaining != 0 || fixers.Buckets[23].Completed != 1 {
		t.Fatalf("Fixers bucket[23] = %+v, want remaining=0 completed=1", fixers.Buckets[23])
	}

	if len(resp.Data.MilestoneBurndown["48h"].Milestones[0].Buckets) != 48 {
		t.Fatalf("expected 48 buckets in 48h window")
	}
	if len(resp.Data.MilestoneBurndown["7d"].Milestones[0].Buckets) != 168 {
		t.Fatalf("expected 168 buckets in 7d window")
	}
}

func TestControlRoomParallelHeatmap(t *testing.T) {
	h := newServeHarness(t)
	for _, colDef := range []struct{ name, def string }{
		{"category", "TEXT NOT NULL DEFAULT ''"},
		{"roadmap_milestone", "TEXT NOT NULL DEFAULT ''"},
		{"seat", "TEXT NOT NULL DEFAULT ''"},
		{"workflow", "TEXT NOT NULL DEFAULT ''"},
		{"trunk_repair", "INTEGER NOT NULL DEFAULT 0"},
	} {
		rs, err := store.OpenRead(context.Background(), h.store)
		if err != nil {
			t.Fatal(err)
		}
		var has bool
		_ = rs.ReadTx(context.Background(), func(r *store.Reader) error {
			has, _ = hasItemsColumn(r, colDef.name)
			return nil
		})
		_ = rs.Close()
		if !has {
			h.exec(`ALTER TABLE items ADD COLUMN ` + colDef.name + ` ` + colDef.def)
		}
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	h2Start := now.Add(-2 * time.Hour).UnixMilli() // bucket 22: [10:00, 11:00)
	h1Start := now.Add(-1 * time.Hour).UnixMilli() // bucket 23: [11:00, 12:00)
	t10dAgo := now.Add(-10 * 24 * time.Hour).UnixMilli()

	h.seed(
		item.SeedItem{ItemID: "item-m1-a", Title: "M1 A", State: "in-queue", Rank: "a"},
		item.SeedItem{ItemID: "item-m1-b", Title: "M1 B", State: "in-queue", Rank: "b"},
		item.SeedItem{ItemID: "item-m2-a", Title: "M2 A", State: "in-queue", Rank: "c"},
		item.SeedItem{ItemID: "fixer-1", Title: "Fixer 1", State: "in-queue", Rank: "d"},
	)
	h.exec(`UPDATE items SET category = 'feature', roadmap_milestone = 'M1' WHERE item_id IN ('item-m1-a', 'item-m1-b')`)
	h.exec(`UPDATE items SET category = 'feature', roadmap_milestone = 'M2' WHERE item_id = 'item-m2-a'`)
	h.exec(`UPDATE items SET category = 'fix', roadmap_milestone = 'Fixer' WHERE item_id = 'fixer-1'`)

	// In bucket 22 ([10:00, 11:00)):
	// - M1 has two overlapping runs: full 60m + 30m -> PeakConcurrent=2, LaneMS=90m, Intensity=1.5
	// - M2 has two back-to-back sequential runs: 10:00-10:30 and 10:30-11:00 -> RunCount=2, PeakConcurrent=1, LaneMS=60m, Intensity=1.0
	// In bucket 23 ([11:00, 12:00)):
	// - Fixer has a currently running run from 11:30 to now (12:00) -> PeakConcurrent=1, LaneMS=30m, Intensity=0.5
	h.exec(`DELETE FROM runs`)
	h.exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, workflow, state, started_at, finished_at) VALUES
		('r-m1-1', 'item-m1-a', 'lane-1', 'pi', 'build', 'wf', 'finished', ?, ?),
		('r-m1-2', 'item-m1-b', 'lane-2', 'pi', 'build', 'wf', 'finished', ?, ?),
		('r-m2-1', 'item-m2-a', 'lane-3', 'pi', 'build', 'wf', 'finished', ?, ?),
		('r-m2-2', 'item-m2-a', 'lane-3', 'pi', 'build', 'wf', 'finished', ?, ?),
		('r-fix-1', 'fixer-1', 'lane-4', 'pi', 'build', 'wf', 'running', ?, 0)`,
		h2Start, h1Start,
		h2Start, h2Start+30*60*1000,
		h2Start, h2Start+30*60*1000,
		h2Start+30*60*1000, h1Start,
		h1Start+30*60*1000,
	)

	h.exec(`INSERT INTO events (seq, kind, object_type, object_id, payload, ts) VALUES (1, 'item.record', 'item', 'item-m1-a', '{"item_id":"item-m1-a","state":"in-queue"}', ?)`, t10dAgo)

	code, _, raw := h.get("/api/v1/control-room?now=" + now.Format(time.RFC3339))
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/control-room = %d: %s", code, raw)
	}
	var resp struct {
		Data controlRoomData `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	s24, ok := resp.Data.ParallelHeatmap["24h"]
	if !ok {
		t.Fatalf("missing 24h parallel_heatmap series")
	}
	if len(s24.Buckets) != 24 {
		t.Fatalf("24h buckets = %d, want 24", len(s24.Buckets))
	}
	if s24.Partial {
		t.Fatalf("expected Partial=false when earliest event is 10d ago")
	}
	if s24.SampleSize != 5 {
		t.Fatalf("24h SampleSize = %d, want 5", s24.SampleSize)
	}
	if s24.ConcurrentBuckets != 1 {
		t.Fatalf("24h ConcurrentBuckets = %d, want 1 (bucket 22 has M1 and M2)", s24.ConcurrentBuckets)
	}
	if s24.Buckets[22].ActiveMilestones != 2 {
		t.Fatalf("bucket 22 ActiveMilestones = %d, want 2", s24.Buckets[22].ActiveMilestones)
	}
	if s24.Buckets[23].ActiveMilestones != 1 {
		t.Fatalf("bucket 23 ActiveMilestones = %d, want 1", s24.Buckets[23].ActiveMilestones)
	}
	if len(s24.Rows) != 3 {
		t.Fatalf("24h rows = %d, want 3 (M1, M2, Fixers)", len(s24.Rows))
	}
	if s24.Rows[0].Milestone != "M1" || s24.Rows[1].Milestone != "M2" || s24.Rows[2].Milestone != "Fixers" {
		t.Fatalf("row order = [%s, %s, %s], want [M1, M2, Fixers]", s24.Rows[0].Milestone, s24.Rows[1].Milestone, s24.Rows[2].Milestone)
	}

	m1b22 := s24.Rows[0].Cells[22]
	if m1b22.RunCount != 2 || m1b22.PeakConcurrent != 2 || m1b22.LaneMS != 90*60*1000 || m1b22.Intensity != 1.5 {
		t.Fatalf("M1 bucket 22 = %+v, want RunCount=2 PeakConcurrent=2 LaneMS=5400000 Intensity=1.5", m1b22)
	}

	m2b22 := s24.Rows[1].Cells[22]
	if m2b22.RunCount != 2 || m2b22.PeakConcurrent != 1 || m2b22.LaneMS != 60*60*1000 || m2b22.Intensity != 1.0 {
		t.Fatalf("M2 bucket 22 = %+v, want RunCount=2 PeakConcurrent=1 LaneMS=3600000 Intensity=1.0", m2b22)
	}

	fixb23 := s24.Rows[2].Cells[23]
	if fixb23.RunCount != 1 || fixb23.PeakConcurrent != 1 || fixb23.LaneMS != 30*60*1000 || fixb23.Intensity != 0.5 {
		t.Fatalf("Fixers bucket 23 = %+v, want RunCount=1 PeakConcurrent=1 LaneMS=1800000 Intensity=0.5", fixb23)
	}
	if s24.MaxIntensity != 1.5 || s24.MaxPeakConcurrent != 2 || s24.MaxRunCount != 2 {
		t.Fatalf("maxes = (intensity=%v, peak=%d, runs=%d), want (1.5, 2, 2)", s24.MaxIntensity, s24.MaxPeakConcurrent, s24.MaxRunCount)
	}

	// Verify 48h and 7d series also exist with expected bucket counts.
	if s48 := resp.Data.ParallelHeatmap["48h"]; len(s48.Buckets) != 24 {
		t.Fatalf("48h buckets = %d, want 24", len(s48.Buckets))
	}
	if s7d := resp.Data.ParallelHeatmap["7d"]; len(s7d.Buckets) != 28 {
		t.Fatalf("7d buckets = %d, want 28", len(s7d.Buckets))
	}
	_ = nowMS
}

func TestControlRoomQueueFrontAndLandedVelocity(t *testing.T) {
	h := newServeHarness(t)
	for _, colDef := range []struct{ name, def string }{
		{"category", "TEXT NOT NULL DEFAULT ''"},
		{"roadmap_milestone", "TEXT NOT NULL DEFAULT ''"},
	} {
		rs, err := store.OpenRead(context.Background(), h.store)
		if err != nil {
			t.Fatal(err)
		}
		var has bool
		_ = rs.ReadTx(context.Background(), func(r *store.Reader) error {
			has, _ = hasItemsColumn(r, colDef.name)
			return nil
		})
		_ = rs.Close()
		if !has {
			h.exec(`ALTER TABLE items ADD COLUMN ` + colDef.name + ` ` + colDef.def)
		}
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	h.exec(`DROP TRIGGER items_sm_delete; DELETE FROM items`)

	// Insert 28 in-order items across milestones, plus finished/parked items that must be excluded.
	// Top 25 ranks (r01..r25):
	//   r01..r10: M1 (10 items: 1 working, 2 blocked, 7 queued)
	//   r11..r20: M2 (10 items: 1 blocked, 9 queued)
	//   r21..r23: Fixer -> Fixers (3 items: 1 running via run, 2 queued)
	//   r24..r25: Unmilestoned (2 items: 2 queued)
	// Ranks r26..r28 (outside Top-25): M3 (3 items) — must NOT appear in Top-25!
	var seeds []item.SeedItem
	for i := 1; i <= 10; i++ {
		state := "in-queue"
		if i == 2 || i == 3 {
			state = "blocked"
		}
		seeds = append(seeds, item.SeedItem{ItemID: fmt.Sprintf("item-m1-%02d", i), Title: fmt.Sprintf("M1 item %d", i), State: state, Rank: fmt.Sprintf("r%02d", i)})
	}
	for i := 1; i <= 10; i++ {
		state := "in-queue"
		if i == 1 {
			state = "blocked"
		}
		seeds = append(seeds, item.SeedItem{ItemID: fmt.Sprintf("item-m2-%02d", i), Title: fmt.Sprintf("M2 item %d", i), State: state, Rank: fmt.Sprintf("r%02d", 10+i)})
	}
	for i := 1; i <= 3; i++ {
		seeds = append(seeds, item.SeedItem{ItemID: fmt.Sprintf("defect-fix-%02d", i), Title: fmt.Sprintf("Fixer item %d", i), State: "in-queue", Rank: fmt.Sprintf("r%02d", 20+i)})
	}
	for i := 1; i <= 2; i++ {
		seeds = append(seeds, item.SeedItem{ItemID: fmt.Sprintf("item-unm-%02d", i), Title: fmt.Sprintf("Unmilestoned %d", i), State: "in-queue", Rank: fmt.Sprintf("r%02d", 23+i)})
	}
	for i := 1; i <= 3; i++ {
		seeds = append(seeds, item.SeedItem{ItemID: fmt.Sprintf("item-m3-%02d", i), Title: fmt.Sprintf("M3 item %d", i), State: "in-queue", Rank: fmt.Sprintf("r%02d", 25+i)})
	}
	seeds = append(seeds,
		item.SeedItem{ItemID: "item-parked", Title: "Parked item", State: "not-started", Rank: "r00"},
		item.SeedItem{ItemID: "item-landed-m1", Title: "Landed M1", State: "landed", Rank: "r00a"},
		item.SeedItem{ItemID: "item-landed-m2", Title: "Landed M2", State: "landed", Rank: "r00b"},
		item.SeedItem{ItemID: "defect-landed-fix", Title: "Landed Fix", State: "landed", Rank: "r00c"},
	)
	h.seed(seeds...)

	h.exec(`UPDATE items SET category = 'feature', roadmap_milestone = 'M1' WHERE item_id LIKE 'item-m1-%' OR item_id = 'item-landed-m1'`)
	h.exec(`UPDATE items SET category = 'feature', roadmap_milestone = 'M2' WHERE item_id LIKE 'item-m2-%'`)
	h.exec(`UPDATE items SET category = 'doc', roadmap_milestone = 'M2' WHERE item_id = 'item-landed-m2'`)
	h.exec(`UPDATE items SET category = 'fix', roadmap_milestone = 'Fixer' WHERE item_id LIKE 'defect-%'`)
	h.exec(`UPDATE items SET category = 'feature', roadmap_milestone = 'M3' WHERE item_id LIKE 'item-m3-%'`)
	h.exec(`UPDATE items SET category = 'feature', roadmap_milestone = 'M0' WHERE item_id = 'item-parked'`)
	h.exec(`UPDATE items SET category = 'feature' WHERE item_id LIKE 'item-unm-%'`)

	h.exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES
		('run-m1-1', 'item-m1-01', 'lane-2', 'pi-build', 'running', ?, 0),
		('run-fix-1', 'defect-fix-01', 'lane-1', 'pi-build', 'running', ?, 0)`, nowMS-10*60*1000, nowMS-10*60*1000)

	h.exec(`CREATE TABLE IF NOT EXISTS landings (
		landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
		verdict_id TEXT NOT NULL, result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
		base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL,
		trunk_after TEXT NOT NULL, gated_tree TEXT NOT NULL DEFAULT '', landed_tree TEXT NOT NULL DEFAULT '',
		conflict_paths TEXT NOT NULL DEFAULT '[]', gate_skipped_reason TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL DEFAULT 0)`)
	h.exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, reason, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES
		('land-1h', 'item-landed-m1', 'run-1', 'v1', 'landed', '', 'b1', 'h1', 't0', 't1', 10),
		('land-4h', 'defect-landed-fix', 'run-2', 'v2', 'landed', '', 'b2', 'h2', 't1', 't2', 11),
		('land-10h', 'item-landed-m2', 'run-3', 'v3', 'landed', '', 'b3', 'h3', 't2', 't3', 12),
		('land-30h', 'item-landed-m1', 'run-4', 'v4', 'landed', '', 'b4', 'h4', 't3', 't4', 13),
		('land-fail', 'item-m1-01', 'run-5', 'v5', 'gate-failed', '', 'b5', 'h5', 't4', 't4', 14)`)

	h.exec(`INSERT INTO events (seq, kind, object_type, object_id, payload, ts) VALUES
		(1, 'item.add', 'item', 'item-m1-01', '{"item_id":"item-m1-01","state":"in-queue"}', ?),
		(10, 'land.landing', 'landing', 'land-1h', '{"landing_id":"land-1h"}', ?),
		(11, 'land.landing', 'landing', 'land-4h', '{"landing_id":"land-4h"}', ?),
		(12, 'land.landing', 'landing', 'land-10h', '{"landing_id":"land-10h"}', ?),
		(13, 'land.landing', 'landing', 'land-30h', '{"landing_id":"land-30h"}', ?),
		(14, 'land.landing', 'landing', 'land-fail', '{"landing_id":"land-fail"}', ?)`,
		nowMS-72*3600*1000,
		nowMS-1*3600*1000,
		nowMS-4*3600*1000,
		nowMS-10*3600*1000,
		nowMS-30*3600*1000,
		nowMS-30*60*1000,
	)

	code, _, raw := h.get("/api/v1/control-room?now=" + now.Format(time.RFC3339))
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/control-room = %d: %s", code, raw)
	}
	var resp struct {
		Data controlRoomData `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	qf := resp.Data.QueueFront
	if qf.Limit != 25 || qf.TopN != 25 || qf.TotalInQueue != 28 {
		t.Fatalf("QueueFront counts = (limit=%d, top_n=%d, total=%d), want (25, 25, 28)", qf.Limit, qf.TopN, qf.TotalInQueue)
	}
	if len(qf.ByMilestone) != 4 {
		t.Fatalf("QueueFront milestones = %+v, want 4 (M1, M2, Fixers, Unmilestoned)", qf.ByMilestone)
	}
	if qf.ByMilestone[0] != (queueFrontMilestoneRow{Milestone: "M1", Count: 10, Queued: 7, Running: 1, Blocked: 2}) {
		t.Fatalf("M1 QueueFront = %+v", qf.ByMilestone[0])
	}
	if qf.ByMilestone[1] != (queueFrontMilestoneRow{Milestone: "M2", Count: 10, Queued: 9, Running: 0, Blocked: 1}) {
		t.Fatalf("M2 QueueFront = %+v", qf.ByMilestone[1])
	}
	if qf.ByMilestone[2] != (queueFrontMilestoneRow{Milestone: "Fixers", Count: 3, Queued: 2, Running: 1, Blocked: 0}) {
		t.Fatalf("Fixers QueueFront = %+v", qf.ByMilestone[2])
	}
	if qf.ByMilestone[3] != (queueFrontMilestoneRow{Milestone: "Unmilestoned", Count: 2, Queued: 2, Running: 0, Blocked: 0}) {
		t.Fatalf("Unmilestoned QueueFront = %+v", qf.ByMilestone[3])
	}

	lv := resp.Data.LandedVelocity
	if len(lv) != 3 {
		t.Fatalf("LandedVelocity windows = %d, want 3 (2h, 6h, 24h)", len(lv))
	}
	if w2 := lv["2h"]; w2.TotalLanded != 1 || len(w2.ByMilestone) != 1 || w2.ByMilestone[0] != (landedVelocityMilestoneRow{Milestone: "M1", Count: 1, Features: 1}) {
		t.Fatalf("2h velocity = %+v", w2)
	}
	if w6 := lv["6h"]; w6.TotalLanded != 2 || len(w6.ByMilestone) != 2 ||
		w6.ByMilestone[0] != (landedVelocityMilestoneRow{Milestone: "M1", Count: 1, Features: 1}) ||
		w6.ByMilestone[1] != (landedVelocityMilestoneRow{Milestone: "Fixers", Count: 1, Fixes: 1}) {
		t.Fatalf("6h velocity = %+v", w6)
	}
	if w24 := lv["24h"]; w24.TotalLanded != 3 || len(w24.ByMilestone) != 3 ||
		w24.ByMilestone[0] != (landedVelocityMilestoneRow{Milestone: "M1", Count: 1, Features: 1}) ||
		w24.ByMilestone[1] != (landedVelocityMilestoneRow{Milestone: "M2", Count: 1, Docs: 1}) ||
		w24.ByMilestone[2] != (landedVelocityMilestoneRow{Milestone: "Fixers", Count: 1, Fixes: 1}) {
		t.Fatalf("24h velocity = %+v", w24)
	}
}
