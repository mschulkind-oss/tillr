package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

// TestPulseCrossSurfaceInvariants verifies the five live Pulse accuracy invariants
// end-to-end against a real HTTP server backed by a real SQLite store and loop dir:
//  1. A newer active loop session suppresses a stale STOPPED banner in /api/v1/snapshot.
//  2. /api/v1/passes skips legacy/malformed drain-*.json files (including missing stop)
//     instead of failing with HTTP 503.
//  3. /api/v1/control-room counts only live unsettled alert episodes (excluding settled/resolved).
//  4. /api/v1/control-room OQ Runway counts ready in-queue items.
//  5. /api/v1/control-room Throughput & Queue computes real additions and queue deltas
//     from item.add and item.update events across 1h/24h/48h/7d windows.
func TestPulseCrossSurfaceInvariants(t *testing.T) {
	now := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()

	h := newServeHarness(t)
	h.setNow(now)

	// Seed 3 in-queue ready items, 1 blocked item, and 1 landed item.
	h.seed(
		item.SeedItem{ItemID: "item-q-1", Title: "Ready 1", State: "in-queue", Rank: "a"},
		item.SeedItem{ItemID: "item-q-2", Title: "Ready 2", State: "in-queue", Rank: "b"},
		item.SeedItem{ItemID: "item-q-3", Title: "Ready 3", State: "in-queue", Rank: "c"},
		item.SeedItem{ItemID: "item-blk-1", Title: "Blocked 1", State: "blocked", Rank: "d"},
		item.SeedItem{ItemID: "item-land-1", Title: "Landed 1", State: "landed", Rank: "e"},
	)

	// 1. Stale STOPPED banner vs newer active drain session.
	// Write an older valid drain result with stop="quota-hit", plus a malformed drain-*.json
	// (missing stop) and a truncated file into loopDir.
	loopDir := h.loopDir
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeLoopResult(t, loopDir, "20261206T160000Z", "quota-hit", nil)
	malformedMissingStop := `{"record_version":1,"command":"tillr-drain loop","result":{"started_at":"2026-12-06T14:00:00Z","finished_at":"2026-12-06T14:05:00Z","stop":"","passes":0}}`
	if err := os.WriteFile(filepath.Join(loopDir, "drain-84944-84962.json"), []byte(malformedMissingStop), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "drain-corrupt.json"), []byte(`{truncated`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Insert a newer active (un-ended) drain_sessions row.
	h.exec(`CREATE TABLE IF NOT EXISTS drain_sessions (
		session_id TEXT PRIMARY KEY,
		started_at INTEGER NOT NULL,
		refreshed_at INTEGER NOT NULL,
		next_pass_at INTEGER NOT NULL,
		ended_at INTEGER
	)`)
	sessionStart := now.Add(-30 * time.Minute).UnixMilli()
	sessionRefresh := now.Add(-500 * time.Millisecond).UnixMilli()
	sessionNext := now.Add(60 * time.Second).UnixMilli()
	h.exec(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, ended_at)
		VALUES ('sess-live', ?, ?, ?, NULL)`, sessionStart, sessionRefresh, sessionNext)

	// 3. Alert episodes: 2 live unsettled, 3 open+settled, 4 resolved.
	h.exec(`INSERT INTO alert_episodes (alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count, bundle_json) VALUES
		('a-live-1', 'rule.a', 'sub-1', 1, 'open', 'uninvestigated', 'critical', 'fp1', 1, ?, 1, ?, 1, '{}'),
		('a-live-2', 'rule.b', 'sub-2', 1, 'acknowledged', 'investigating', 'warning', 'fp2', 2, ?, 2, ?, 1, '{}'),
		('a-settled-1', 'rule.c', 'sub-3', 1, 'open', 'settled', 'critical', 'fp3', 3, ?, 3, ?, 1, '{}'),
		('a-settled-2', 'rule.c', 'sub-4', 1, 'open', 'settled', 'warning', 'fp4', 4, ?, 4, ?, 1, '{}'),
		('a-settled-3', 'rule.c', 'sub-5', 1, 'open', 'settled', 'warning', 'fp5', 5, ?, 5, ?, 1, '{}'),
		('a-res-1', 'rule.d', 'sub-6', 1, 'resolved', 'settled', 'warning', 'fp6', 6, ?, 6, ?, 1, '{}'),
		('a-res-2', 'rule.d', 'sub-7', 1, 'resolved', 'uninvestigated', 'warning', 'fp7', 7, ?, 7, ?, 1, '{}'),
		('a-res-3', 'rule.d', 'sub-8', 1, 'resolved', 'settled', 'critical', 'fp8', 8, ?, 8, ?, 1, '{}'),
		('a-res-4', 'rule.d', 'sub-9', 1, 'resolved', 'settled', 'warning', 'fp9', 9, ?, 9, ?, 1, '{}')`,
		nowMS-60000, nowMS-60000, nowMS-50000, nowMS-50000,
		nowMS-40000, nowMS-40000, nowMS-30000, nowMS-30000, nowMS-20000, nowMS-20000,
		nowMS-10000, nowMS-10000, nowMS-9000, nowMS-9000, nowMS-8000, nowMS-8000, nowMS-7000, nowMS-7000)

	// 5. Item lifecycle events (item.add / item.update) across windows.
	t3dAgo := now.Add(-72 * time.Hour).UnixMilli()
	t30mAgo := now.Add(-30 * time.Minute).UnixMilli()
	t15mAgo := now.Add(-15 * time.Minute).UnixMilli()
	h.exec(`INSERT INTO events (ts, kind, object_id, payload) VALUES
		(?, 'item.add', 'item-q-1', '{"item_id":"item-q-1","state":"in-queue"}'),
		(?, 'item.add', 'item-q-2', '{"item_id":"item-q-2","state":"in-queue"}'),
		(?, 'item.add', 'item-q-3', '{"item_id":"item-q-3","state":"in-queue"}'),
		(?, 'item.update', 'item-blk-1', '{"item_id":"item-blk-1","state":"blocked"}')`,
		t3dAgo, t30mAgo, t15mAgo, t15mAgo)

	ts := httptest.NewServer(h.srv.routes())
	defer ts.Close()

	// Check Invariant 1: /api/v1/snapshot suppresses stale stop when active session is newer.
	{
		resp, err := http.Get(ts.URL + "/api/v1/snapshot")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			var body any
			_ = json.NewDecoder(resp.Body).Decode(&body)
			t.Fatalf("GET /api/v1/snapshot status=%d, want 200; body=%#v", resp.StatusCode, body)
		}
		var env struct {
			Data struct {
				DrainSummary *struct {
					Active     bool   `json:"active"`
					Stop       any    `json:"stop"`
					StopReason string `json:"stop_reason"`
				} `json:"drain_summary"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
		if env.Data.DrainSummary == nil {
			t.Fatalf("expected drain_summary payload in snapshot")
		}
		if env.Data.DrainSummary.Stop != nil || env.Data.DrainSummary.StopReason != "" {
			t.Errorf("stale stop leaked despite newer active session: stop=%#v reason=%q", env.Data.DrainSummary.Stop, env.Data.DrainSummary.StopReason)
		}
		if !env.Data.DrainSummary.Active {
			t.Errorf("expected active drain_summary, got %#v", env.Data.DrainSummary)
		}
	}

	// Check Invariant 2: /api/v1/passes returns 200 and includes the valid pass while skipping malformed ones.
	{
		resp, err := http.Get(ts.URL + "/api/v1/passes")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/v1/passes status=%d, want 200 (must tolerate malformed drain-*.json)", resp.StatusCode)
		}
		var env struct {
			Data []json.RawMessage `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
		if len(env.Data) < 1 {
			t.Errorf("passes count=%d, want >= 1", len(env.Data))
		}
	}

	// Check Invariants 3, 4, 5 on /api/v1/control-room.
	{
		resp, err := http.Get(ts.URL + "/api/v1/control-room?now=" + now.Format(time.RFC3339))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/v1/control-room status=%d, want 200", resp.StatusCode)
		}
		var env struct {
			Data controlRoomData `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
		cr := env.Data

		// Invariant 3: Only live unsettled alerts counted (2, not 5 or 9).
		if cr.Alerts.Active != 2 {
			t.Errorf("control-room alerts.active=%d, want 2 (live unsettled only)", cr.Alerts.Active)
		}

		// Invariant 4: OQ Runway counts in-queue ready items (3).
		if cr.OQRunway.TotalQueueReady != 3 {
			t.Errorf("oq_runway.total_queue_ready=%d, want 3", cr.OQRunway.TotalQueueReady)
		}
		if cr.OQRunway.BeforeFirstSkip != 3 {
			t.Errorf("oq_runway.before_first_skip=%d, want 3", cr.OQRunway.BeforeFirstSkip)
		}

		// Invariant 5: Throughput & Queue reflects item.add/item.update additions & deltas.
		byWindow := map[string]controlRoomThroughputRow{}
		for _, row := range cr.Throughput {
			byWindow[row.Window] = row
		}
		w1h := byWindow["1h"]
		if w1h.ItemsAdded != 2 {
			t.Errorf("throughput 1h items_added=%d, want 2 (item-q-2, item-q-3)", w1h.ItemsAdded)
		}
		if w1h.QueueNow <= w1h.QueueStart {
			t.Errorf("throughput 1h expected queue growth, got %d -> %d (net=%d)", w1h.QueueStart, w1h.QueueNow, w1h.NetQueueChange)
		}
		w7d := byWindow["7d"]
		if w7d.ItemsAdded != 3 {
			t.Errorf("throughput 7d items_added=%d, want 3 (item-q-1, item-q-2, item-q-3)", w7d.ItemsAdded)
		}
	}
}

// TestCacheAndSlowVantageNonBlocking verifies that:
//   - HTTP handlers do not block on a slow vantage-check subprocess (stale-while-revalidate).
//   - Repeated /api/v1/control-room and /api/v1/snapshot requests hit the event_head_seq cache
//     (builds unchanged).
func TestCacheAndSlowVantageNonBlocking(t *testing.T) {
	// Mock vantage-check that blocks on a test-controlled gate file until released.
	gateDir := t.TempDir()
	startedFile := filepath.Join(gateDir, "vantage-started")
	releaseFile := filepath.Join(gateDir, "vantage-release")
	finishedFile := filepath.Join(gateDir, "vantage-finished")
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("release\n"), 0o644)
	})

	script := filepath.Join(gateDir, "slow-vantage.sh")
	body := fmt.Sprintf("#!/bin/sh\n: > %q\nwhile [ ! -f %q ]; do\n  sleep 0.02\ndone\n: > %q\nprintf '%%s' '{\"documents\":[]}'\n",
		startedFile, releaseFile, finishedFile)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	h := newServeHarnessWithQuestions(t, "https://vantage.local", []string{script})
	h.seed(
		item.SeedItem{ItemID: "item-perf-1", Title: "Perf item 1", State: "in-queue", Rank: "a"},
		item.SeedItem{ItemID: "item-perf-2", Title: "Perf item 2", State: "in-queue", Rank: "b"},
	)

	ts := httptest.NewServer(h.srv.routes())
	defer ts.Close()

	// Cold /api/v1/control-room must return 200 without waiting for the blocked vantage-check subprocess.
	t0 := time.Now()
	resp, err := http.Get(ts.URL + "/api/v1/control-room")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	t.Logf("cold /api/v1/control-room took %s", time.Since(t0))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cold control-room status=%d, want 200", resp.StatusCode)
	}

	// Warm /api/v1/control-room must hit the event_head_seq cache without rebuilding.
	buildsBeforeCR := h.srv.controlRoomShare.builds.Load()
	t1 := time.Now()
	resp2, err := http.Get(ts.URL + "/api/v1/control-room")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	t.Logf("warm /api/v1/control-room took %s", time.Since(t1))
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("warm control-room status=%d, want 200", resp2.StatusCode)
	}
	if got := h.srv.controlRoomShare.builds.Load(); got != buildsBeforeCR {
		t.Errorf("warm /api/v1/control-room missed cache: builds went %d -> %d", buildsBeforeCR, got)
	}

	// Cold + warm /api/v1/snapshot must also return 200 while vantage-check is blocked and hit cache on repeat.
	t2 := time.Now()
	sresp1, err := http.Get(ts.URL + "/api/v1/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	sresp1.Body.Close()
	t.Logf("cold /api/v1/snapshot took %s", time.Since(t2))
	if sresp1.StatusCode != http.StatusOK {
		t.Fatalf("cold snapshot status=%d, want 200", sresp1.StatusCode)
	}

	buildsBeforeSnap := h.srv.snapshotShare.builds.Load()
	t3 := time.Now()
	sresp2, err := http.Get(ts.URL + "/api/v1/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	sresp2.Body.Close()
	t.Logf("warm /api/v1/snapshot took %s", time.Since(t3))
	if sresp2.StatusCode != http.StatusOK {
		t.Fatalf("warm snapshot status=%d, want 200", sresp2.StatusCode)
	}
	if got := h.srv.snapshotShare.builds.Load(); got != buildsBeforeSnap {
		t.Errorf("warm /api/v1/snapshot missed cache: builds went %d -> %d", buildsBeforeSnap, got)
	}

	// Verify deterministically that the mock slow vantage-check subprocess is still blocked
	// after the cold and warm requests returned HTTP 200.
	if _, err := os.Stat(finishedFile); !os.IsNotExist(err) {
		t.Fatalf("mock vantage-check finished before gate was released (stat err=%v)", err)
	}
	h.srv.vantage.mu.Lock()
	flight := h.srv.vantage.inflight
	rawNil := h.srv.vantage.raw == nil
	h.srv.vantage.mu.Unlock()
	if flight == nil || !rawNil {
		t.Fatalf("expected vantageCache to still have inflight build while gate closed (inflight=%v, rawNil=%v)", flight != nil, rawNil)
	}

	// Wait for the subprocess to reach the gate, verify it has not finished, then release it.
	deadline := time.Now().Add(hangGuard)
	for {
		if _, err := os.Stat(startedFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("mock vantage-check subprocess did not start within %s", hangGuard)
		}
		runtime.Gosched()
	}
	if _, err := os.Stat(finishedFile); !os.IsNotExist(err) {
		t.Fatalf("mock vantage-check finished while gate was still closed (stat err=%v)", err)
	}

	if err := os.WriteFile(releaseFile, []byte("release\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-flight.done:
	case <-time.After(hangGuard):
		t.Fatalf("mock vantage-check subprocess did not finish after gate release within %s", hangGuard)
	}
	if _, err := os.Stat(finishedFile); err != nil {
		t.Fatalf("mock vantage-check did not record finished sentinel after release: %v", err)
	}
}
