package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStatuslineEmptyIdleStore(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)

	var textBuf bytes.Buffer
	code := statuslineFace([]string{
		"--store", storePath,
		"--now", now.Format(time.RFC3339),
	}, &textBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline exited %d, want 0", code)
	}
	gotText := strings.TrimSpace(textBuf.String())
	if gotText != "tillr idle" {
		t.Fatalf("statusline text = %q, want %q", gotText, "tillr idle")
	}

	var jsonBuf bytes.Buffer
	code = statuslineFace([]string{
		"--store", storePath,
		"--now", now.Format(time.RFC3339),
		"--json",
	}, &jsonBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline --json exited %d, want 0", code)
	}
	var payload statuslinePayload
	if err := json.Unmarshal(jsonBuf.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal statusline JSON: %v (raw=%q)", err, jsonBuf.String())
	}
	if payload.Text != "tillr idle" {
		t.Fatalf("payload.Text = %q, want %q", payload.Text, "tillr idle")
	}
	if payload.RunningLanes != 0 || payload.TargetLanes != 0 || payload.Queued != 0 || payload.Blocked != 0 || payload.Alarms != 0 {
		t.Fatalf("expected zero counts for empty store, got %+v", payload)
	}
	if payload.CongestionState != "" || payload.CacheHitPct != 0 || payload.TimeGoodputPct != 0 || payload.GateQueueWaitP50MS != 0 {
		t.Fatalf("expected empty throughput metrics for empty store, got %+v", payload)
	}
}

func TestStatuslineActiveLanesAndThroughputJSON(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed a live loop session + configured ordinary_lanes target = 12.
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at INTEGER NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO drain_runtime_config (key, value_json, source, updated_at, updated_by) VALUES ('ordinary_lanes', '12', 'operator', ?, 'owner')`, h.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, ended_at) VALUES ('sess-1', ?, ?, ?, NULL)`,
		h.now.Add(-30*time.Minute).UnixMilli(), h.now.Add(-5*time.Second).UnixMilli(), h.now.Add(10*time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// Add 2 queued items and 1 explicitly blocked item (plus 1 in-queue item blocked by an edge).
	if _, err := db.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES
		('item-q1', 'Queued 1', 'in-queue', ?),
		('item-q2', 'Queued 2', 'in-queue', ?),
		('item-b1', 'Blocked 1', 'blocked', ?),
		('item-b2', 'Blocked by edge', 'in-queue', ?)`,
		h.now.UnixMilli(), h.now.UnixMilli(), h.now.UnixMilli(), h.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO item_edges (item_id, blocked_by) VALUES ('item-b2', 'item-q1')`); err != nil {
		t.Fatal(err)
	}

	// Seed recent finished run timing (300s landed + 100s failed => 75% goodput) + gate timing + cache telemetry.
	doneStart := h.now.Add(-20 * time.Minute).UnixMilli()
	doneEnd := h.now.Add(-15 * time.Minute).UnixMilli()
	failStart := h.now.Add(-10 * time.Minute).UnixMilli()
	failEnd := failStart + 100_000
	if _, err := db.Exec(`UPDATE runs SET started_at = ?, finished_at = ? WHERE run_id = 'run-done'`, doneStart, doneEnd); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, event_seq)
		VALUES ('run-failed', 'item-live', 'lane-2', 'pi', 'failed', 1, ?, ?, 0)`, failStart, failEnd); err != nil {
		t.Fatal(err)
	}
	h.addEvent(h.now.Add(-12*time.Minute), "drain.heavy-progress", "main", `{"tip_sha":"abc123","phase":"ended","outcome":"green"}`)
	h.addEvent(h.now.Add(-5*time.Minute), "drain.fast-gate-timing", "run-done", `{"item_id":"item-done","run_id":"run-done","wall_ms":1100,"total_cpu_ms":1000,"queue_wait_ms":250}`)
	h.addEvent(h.now.Add(-4*time.Minute), "run.finish", "run-done", `{"usage":{"details":{"models":[{"model":"m","input":50,"cache_read":950,"cache_write":0}],"turns":[{"id":"t1","started_at_ms":1000,"finished_at_ms":5000}]}}}`)

	var jsonBuf bytes.Buffer
	code := statuslineFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--json",
	}, &jsonBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline --json exited %d, want 0", code)
	}

	var raw map[string]any
	if err := json.Unmarshal(jsonBuf.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal raw JSON: %v", err)
	}
	for _, key := range []string{
		"text", "running_lanes", "target_lanes", "queued", "blocked", "alarms",
		"congestion_state", "cache_hit_pct", "time_goodput_pct", "gate_queue_wait_p50_ms",
	} {
		if _, ok := raw[key]; !ok {
			t.Errorf("JSON output missing required key %q: %s", key, jsonBuf.String())
		}
	}

	var got statuslinePayload
	if err := json.Unmarshal(jsonBuf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal statuslinePayload: %v", err)
	}
	if got.RunningLanes != 1 {
		t.Errorf("running_lanes = %d, want 1", got.RunningLanes)
	}
	if got.TargetLanes != 12 {
		t.Errorf("target_lanes = %d, want 12", got.TargetLanes)
	}
	if got.Queued != 3 {
		t.Errorf("queued = %d, want 3", got.Queued)
	}
	if got.Blocked != 2 {
		t.Errorf("blocked = %d, want 2", got.Blocked)
	}
	if got.Alarms != 0 {
		t.Errorf("alarms = %d, want 0", got.Alarms)
	}
	if got.CongestionState != congestionHeadroom {
		t.Errorf("congestion_state = %q, want %q", got.CongestionState, congestionHeadroom)
	}
	if math.Abs(got.CacheHitPct-95.0) > 0.01 {
		t.Errorf("cache_hit_pct = %.2f, want 95.0", got.CacheHitPct)
	}
	if math.Abs(got.TimeGoodputPct-75.0) > 0.01 {
		t.Errorf("time_goodput_pct = %.2f, want 75.0", got.TimeGoodputPct)
	}
	if got.GateQueueWaitP50MS != 250 {
		t.Errorf("gate_queue_wait_p50_ms = %d, want 250", got.GateQueueWaitP50MS)
	}

	// Verify default text mode matches payload.Text and includes all key segments.
	var textBuf bytes.Buffer
	code = statuslineFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
	}, &textBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline text exited %d, want 0", code)
	}
	gotText := strings.TrimSpace(textBuf.String())
	if gotText != got.Text {
		t.Fatalf("text mode %q != json.text %q", gotText, got.Text)
	}
	for _, wantSub := range []string{"tillr 1/12 lanes", "3 queued", "2 blocked", "green 12m", "95% cache", "headroom"} {
		if !strings.Contains(gotText, wantSub) {
			t.Errorf("statusline text %q missing %q", gotText, wantSub)
		}
	}
}

func TestStatuslineActiveAlarmsBadge(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed an infrastructure backend-closed alarm.
	if _, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload)
		VALUES (?, 'run.finish', 'run', 'run-down', '{"run_id":"run-down","backend":"fixture","state":"exited","exit_code":2}')`,
		h.now.Add(-2*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO backend_outcomes SELECT seq, 'infrastructure', 1 FROM events WHERE object_id = 'run-down'`); err != nil {
		t.Fatal(err)
	}

	var jsonBuf bytes.Buffer
	code := statuslineFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--json",
	}, &jsonBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline --json exited %d, want 0", code)
	}
	var got statuslinePayload
	if err := json.Unmarshal(jsonBuf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Alarms != 1 {
		t.Fatalf("alarms = %d, want 1", got.Alarms)
	}
	if !strings.Contains(got.Text, "⚠ 1 alarm") {
		t.Fatalf("expected alarm badge in %q", got.Text)
	}
}

func TestStatuslineHelpOutput(t *testing.T) {
	captureStdout := func(fn func() int) (int, string) {
		t.Helper()
		orig := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		code := fn()
		w.Close()
		os.Stdout = orig
		raw, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		return code, string(raw)
	}

	code, rootHelp := captureStdout(func() int {
		return run([]string{"--help"})
	})
	if code != record.ExitOK {
		t.Fatalf("tillr-view --help exited %d, want 0", code)
	}
	if !strings.Contains(rootHelp, "statusline") {
		t.Fatalf("tillr-view --help missing statusline: %q", rootHelp)
	}

	code, faceHelp := captureStdout(func() int {
		return run([]string{"statusline", "--help"})
	})
	if code != record.ExitOK {
		t.Fatalf("tillr-view statusline --help exited %d, want 0", code)
	}
	for _, flagName := range []string{"-store", "-json", "-now"} {
		if !strings.Contains(faceHelp, flagName) {
			t.Errorf("tillr-view statusline --help missing %q:\n%s", flagName, faceHelp)
		}
	}
}

func TestStatuslineFallbackProfileAndResetRecovery(t *testing.T) {
	h := newRunningHarness(t)
	writePolicyState := func(state map[string]any) {
		t.Helper()
		if err := os.MkdirAll(h.loopDir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(h.loopDir, "backend-policy.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	resetAt := time.Date(2026, 11, 13, 8, 30, 0, 0, time.UTC)
	switchedAt := time.Date(2026, 11, 13, 6, 0, 0, 0, time.UTC)
	writePolicyState(map[string]any{
		"profile":       "copilot-gemini",
		"profiles":      []string{"claude-sub", "copilot-gemini"},
		"profile_index": 1,
		"source":        "toml",
		"switched_from": "claude-sub",
		"switched_at":   switchedAt.Format(time.RFC3339),
		"skipped_profiles": []map[string]any{
			{
				"profile":  "claude-sub",
				"backend":  "claude-sonnet",
				"reserve":  0.2,
				"reset_at": resetAt.Format(time.RFC3339),
			},
		},
	})

	var jsonBuf bytes.Buffer
	code := statuslineFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--json",
	}, &jsonBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline --json exited %d, want 0", code)
	}
	var got statuslinePayload
	if err := json.Unmarshal(jsonBuf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal statuslinePayload: %v", err)
	}
	if got.Profile == nil || got.Profile.Profile != "copilot-gemini" || got.Profile.ProfileIndex != 1 ||
		got.Profile.SwitchedFrom != "claude-sub" || len(got.Profile.SkippedProfiles) != 1 ||
		got.Profile.SkippedProfiles[0].ResetAt == nil || !got.Profile.SkippedProfiles[0].ResetAt.Equal(resetAt) {
		t.Fatalf("statusline fallback Profile = %+v", got.Profile)
	}
	for _, want := range []string{"fallback: copilot-gemini", "resets 2026-11-13T08:30:00Z"} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("fallback statusline text %q missing %q", got.Text, want)
		}
	}

	var textBuf bytes.Buffer
	code = statuslineFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
	}, &textBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline text exited %d, want 0", code)
	}
	if strings.TrimSpace(textBuf.String()) != got.Text {
		t.Fatalf("text mode %q != json.text %q", strings.TrimSpace(textBuf.String()), got.Text)
	}

	// Primary profile restored after reset.
	writePolicyState(map[string]any{
		"profile":       "claude-sub",
		"profiles":      []string{"claude-sub", "copilot-gemini"},
		"profile_index": 0,
		"source":        "toml",
		"switched_from": "copilot-gemini",
		"switched_at":   resetAt.Add(time.Minute).Format(time.RFC3339),
	})

	jsonBuf.Reset()
	code = statuslineFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", resetAt.Add(2 * time.Minute).Format(time.RFC3339),
		"--json",
	}, &jsonBuf)
	if code != record.ExitOK {
		t.Fatalf("restored statusline --json exited %d, want 0", code)
	}
	var restored statuslinePayload
	if err := json.Unmarshal(jsonBuf.Bytes(), &restored); err != nil {
		t.Fatalf("unmarshal restored statuslinePayload: %v", err)
	}
	if restored.Profile == nil || restored.Profile.Profile != "claude-sub" || restored.Profile.ProfileIndex != 0 ||
		len(restored.Profile.SkippedProfiles) != 0 {
		t.Fatalf("restored statusline Profile = %+v", restored.Profile)
	}
	if !strings.Contains(restored.Text, "profile: claude-sub") {
		t.Errorf("restored statusline text %q missing %q", restored.Text, "profile: claude-sub")
	}
	if strings.Contains(restored.Text, "fallback:") || strings.Contains(restored.Text, "resets ") {
		t.Errorf("restored statusline text %q should not show fallback or resets", restored.Text)
	}
}
