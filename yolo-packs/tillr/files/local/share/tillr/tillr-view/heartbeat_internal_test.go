package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/presence"
)

func TestSnapshotCountsRecordedPassesAndKeepsUngatedPassesOutOfGateTrend(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`INSERT INTO drain_passes(tick_id,started_at,stage_ms,dispatch_ms,gate_ms,land_ms,gate_budget_ms,gate_over_budget,ended_at,gate_count)
	 VALUES ('pass-3',2500,0,0,0,0,330000,0,2501,0);
	 INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at,pass_id)
	 VALUES ('new','item-seed-06','hold','blocked',2500,'pass-3')`)
	status, env, raw := h.get("/api/v1/snapshot")
	if status != http.StatusOK {
		t.Fatalf("snapshot: %d %s", status, raw)
	}
	summary := env["data"].(map[string]any)["drain_summary"].(map[string]any)
	if summary["ticks"] != float64(3) || len(summary["gate_trend"].([]any)) != 2 {
		t.Fatalf("pass count or gate trend includes an invented measurement: %s", raw)
	}
	if summary["last_decision"].(map[string]any)["pass_id"] != "pass-3" {
		t.Fatalf("decision lost its pass: %s", raw)
	}
}

func TestSnapshotLiveSessionHidesHistoricalStop(t *testing.T) {
	h := newServeHarness(t)
	writeLoopResult(t, h.loopDir, "20261113T065219Z", "operator-stop", nil)
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	h.setNow(at)
	now := at.UnixMilli()
	h.exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at)
	 VALUES ('live', ?, ?, ?)`, now-30000, now, now+60000)
	status, env, raw := h.get("/api/v1/snapshot")
	if status != http.StatusOK {
		t.Fatalf("snapshot: %d %s", status, raw)
	}
	summary := env["data"].(map[string]any)["drain_summary"].(map[string]any)
	if summary["last_stop_reason"] != nil || summary["stop_note"] != "" {
		t.Fatalf("live session exposes a historical stop: %s", raw)
	}
	session := summary["session"].(map[string]any)
	if session["started_at_ms"] != float64(now-30000) || session["refreshed_at_ms"] != float64(now) {
		t.Fatalf("session lost its clocks: %s", raw)
	}
	h.exec(`UPDATE drain_sessions SET ended_at = ?`, now)
	_, env, raw = h.get("/api/v1/snapshot")
	summary = env["data"].(map[string]any)["drain_summary"].(map[string]any)
	if summary["last_stop_reason"] != "operator-stop" {
		t.Fatalf("ended session lost stop: %s", raw)
	}
}

func TestSnapshotInactiveSessionHidesStopOnlyAfterNewerRefresh(t *testing.T) {
	// writeLoopResult stamps the envelope at this time. A result without a
	// reason carries a diagnostic note instead of a stop explanation.
	at := time.Date(2026, 11, 13, 6, 52, 19, 0, time.UTC)
	stopMS := at.UnixMilli()
	for _, tc := range []struct {
		name      string
		reason    string
		refreshMS int64
		hide      bool
	}{
		{"newer", "operator-stop", stopMS + 1, true},
		{"equal", "operator-stop", stopMS, false},
		{"older", "operator-stop", stopMS - 1, false},
		{"newer with note", "", stopMS + 1, true},
		{"equal with note", "", stopMS, false},
		{"older with note", "", stopMS - 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newServeHarness(t)
			writeLoopResult(t, h.loopDir, "test", tc.reason, nil)
			h.setNow(at.Add(time.Minute))
			h.exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at)
			 VALUES ('stalled', ?, ?, ?)`, stopMS-30000, tc.refreshMS, stopMS+1000)
			status, env, raw := h.get("/api/v1/snapshot")
			if status != http.StatusOK {
				t.Fatalf("snapshot: %d %s", status, raw)
			}
			summary := env["data"].(map[string]any)["drain_summary"].(map[string]any)
			session := summary["session"].(map[string]any)
			if summary["active"] != false || session["ended_at_ms"] != nil || session["refreshed_at_ms"] != float64(tc.refreshMS) {
				t.Fatalf("expected an inactive, unended session: %v", summary)
			}
			reason, note, stop := summary["last_stop_reason"], summary["stop_note"], summary["stop"]
			if tc.hide {
				if reason != nil || note != "" || stop != nil {
					t.Errorf("newer refresh left reason=%v note=%v stop=%v", reason, note, stop)
				}
			} else if tc.reason == "" {
				if reason != nil || !strings.HasSuffix(note.(string), " names no stop reason") || stop != nil {
					t.Errorf("expected only the diagnostic note, got reason=%v note=%v stop=%v", reason, note, stop)
				}
			} else {
				account, _ := stop.(map[string]any)
				if reason != tc.reason || note != "" || account["reason"] != tc.reason || account["at_ms"] != float64(stopMS) {
					t.Errorf("expected the recorded stop, got reason=%v note=%v stop=%v", reason, note, stop)
				}
			}
		})
	}
}

func TestLoopLivenessNeverComesFromLeases(t *testing.T) {
	h := newServeHarness(t)
	status, env, raw := h.get("/api/v1/snapshot")
	if status != http.StatusOK {
		t.Fatalf("snapshot: %d %s", status, raw)
	}
	summary := env["data"].(map[string]any)["drain_summary"].(map[string]any)
	if summary["active"] != false {
		t.Fatalf("leases without a session claim an active loop: %s", raw)
	}
}

func TestLoopLivenessUsesTheSessionDeadlineAndStop(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`DELETE FROM lanes; UPDATE runs SET state = 'finished'`)
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	h.setNow(at)
	now := at.UnixMilli()
	h.exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at) VALUES ('live', ?, ?, ?)`, now, now, now+60000)
	check := func(want bool) {
		t.Helper()
		status, env, raw := h.get("/api/v1/snapshot")
		if status != http.StatusOK {
			t.Fatalf("snapshot: %d %s", status, raw)
		}
		summary := env["data"].(map[string]any)["drain_summary"].(map[string]any)
		if summary["active"] != want {
			t.Fatalf("active = %v, want %v: %s", summary["active"], want, raw)
		}
	}
	check(true)
	h.exec(`UPDATE drain_sessions SET next_pass_at = ?`, now-60000)
	check(false)
	h.exec(`UPDATE drain_sessions SET next_pass_at = ?, ended_at = ?`, now+60000, now)
	check(false)
}

func TestSnapshotSessionCarriesTheConfiguredLanes(t *testing.T) {
	h := newServeHarness(t)
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	h.setNow(at)
	now := at.UnixMilli()
	h.exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, lanes)
	 VALUES ('live', ?, ?, ?, '["lane-1","express-1"]')`, now, now, now+60000)
	_, env, raw := h.get("/api/v1/snapshot")
	session := env["data"].(map[string]any)["drain_summary"].(map[string]any)["session"].(map[string]any)
	lanes, _ := session["lanes"].([]any)
	if len(lanes) != 2 || lanes[0] != "lane-1" || lanes[1] != "express-1" {
		t.Fatalf("session lost the loop's configured lanes: %s", raw)
	}
}

func TestLiveOwnerDelayedHeartbeatDoesNotReportStoppedOrOrphans(t *testing.T) {
	h := newServeHarness(t)
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatalf("CurrentOwner: %v", err)
	}
	rawOwner, err := json.Marshal(here)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	h.setNow(at)
	now := at.UnixMilli()

	h.exec(`DELETE FROM lanes; DELETE FROM runs;`)
	h.exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-1', 'leased', 'run-live-1', NULL)`)
	seedDeadRunEvents(t, h, "run-live-1", "item-seed-02", "lane-1", *here, now-15000, "")
	h.exec(`CREATE TABLE IF NOT EXISTS drain_sessions(
		session_id TEXT PRIMARY KEY,
		started_at INTEGER NOT NULL,
		refreshed_at INTEGER NOT NULL,
		next_pass_at INTEGER NOT NULL,
		loop_owner TEXT,
		ended_at INTEGER
	)`)
	// Heartbeat and next-pass deadline are both > SessionGraceMS (5s) behind,
	// simulating a brief SQLITE_BUSY stall while the loop PID is still alive.
	h.exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner) VALUES('sess-live', ?, ?, ?, ?)`,
		now-60000, now-8000, now-6000, string(rawOwner))

	running, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, at)
	if err != nil {
		t.Fatalf("readRunning: %v", err)
	}
	if !running.Loop.Active {
		t.Fatalf("live loop PID with brief delayed heartbeat reported stopped: %+v", running.Loop)
	}
	if running.Loop.Session == nil || running.Loop.Session.EndedAtMS != nil {
		t.Fatalf("live loop session unexpectedly marked ended: %+v", running.Loop.Session)
	}
	if running.Lanes.Leased != 1 || len(running.Active) != 1 || running.Active[0].RunID != "run-live-1" {
		t.Fatalf("active worker misclassified while loop PID is alive: lanes=%+v active=%+v", running.Lanes, running.Active)
	}

	status, env, raw := h.get("/api/v1/snapshot")
	if status != http.StatusOK {
		t.Fatalf("snapshot: %d %s", status, raw)
	}
	summary := env["data"].(map[string]any)["drain_summary"].(map[string]any)
	if summary["active"] != true {
		t.Fatalf("snapshot drain_summary.active = %v, want true: %s", summary["active"], raw)
	}

	// A genuinely wedged live PID whose heartbeat exceeds LiveOwnerGraceMS still flips to inactive.
	h.exec(`UPDATE drain_sessions SET refreshed_at = ?, next_pass_at = ? WHERE session_id = 'sess-live'`,
		now-LiveOwnerGraceMS-5000, now-LiveOwnerGraceMS-5000)
	wedged, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, at)
	if err != nil {
		t.Fatalf("readRunning (wedged): %v", err)
	}
	if wedged.Loop.Active {
		t.Fatalf("wedged loop past LiveOwnerGraceMS still reported active: %+v", wedged.Loop)
	}
}

func TestDeadOwnerPIDReportsStoppedAndFiltersOrphanedRun(t *testing.T) {
	h := newServeHarness(t)
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatalf("CurrentOwner: %v", err)
	}
	// Spawn and reap a real short-lived process so we test against a genuinely exited PID.
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("spawn exited helper: %v", err)
	}
	deadOwner := presence.Owner{
		PID:    cmd.Process.Pid,
		Start:  "1",
		Domain: here.Domain,
		UID:    here.UID,
	}
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	h.setNow(at)
	now := at.UnixMilli()

	h.exec(`DELETE FROM lanes; DELETE FROM runs;`)
	h.exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-1', 'leased', 'run-dead-pid', NULL)`)
	seedDeadRunEvents(t, h, "run-dead-pid", "item-seed-02", "lane-1", deadOwner, now-5000, "")
	seedDeadSession(t, h, "sess-dead-pid", deadOwner, now)

	running, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, at)
	if err != nil {
		t.Fatalf("readRunning: %v", err)
	}
	if running.Loop.Active {
		t.Fatalf("exited loop PID reported active: %+v", running.Loop)
	}
	if running.Loop.Session == nil || running.Loop.Session.EndedAtMS == nil {
		t.Fatalf("exited loop PID session not marked ended: %+v", running.Loop.Session)
	}
	if running.Lanes.Leased != 0 || len(running.Active) != 0 {
		t.Fatalf("orphaned run of dead loop PID still reported active: lanes=%+v active=%+v", running.Lanes, running.Active)
	}

	status, env, raw := h.get("/api/v1/snapshot")
	if status != http.StatusOK {
		t.Fatalf("snapshot: %d %s", status, raw)
	}
	summary := env["data"].(map[string]any)["drain_summary"].(map[string]any)
	if summary["active"] != false {
		t.Fatalf("snapshot drain_summary.active = %v, want false: %s", summary["active"], raw)
	}
}
