package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
)

func TestStatuslineShowsMilestoneCutoffSeparatelyFromBlocked(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, rank, roadmap_milestone) VALUES
			('above-1','Above one','in-queue',1,'a','M1'),
			('above-2','Above two','in-queue',2,'b','M2'),
			('below-1','Below one','in-queue',3,'z','M3'),
			('blocked','Blocked','in-queue',4,'d','M3'),
			('edge-blocked','Blocked by edge','in-queue',5,'e','M3')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'blocked'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by) VALUES ('edge-blocked', 'above-1')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_runtime_config(key, value_json, source, updated_at, updated_by) VALUES
			('release_cutoff', '{"target":"M2","kind":"milestone","rank":"b","milestone":"M2"}', 'operator', '', 'owner')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	read := func(t *testing.T) statuslinePayload {
		t.Helper()
		payload := statuslineBoth(t, storePath)
		if payload.Queued != 3 || payload.Blocked != 2 || !strings.Contains(payload.Text, " · 2 blocked") {
			t.Fatalf("want 3 queued candidates and only the 2 genuinely blocked items: %+v", payload)
		}
		return payload
	}
	for _, tc := range []struct {
		name      string
		projected bool
		wantQueue string
	}{
		{"without planner projection", false, "3 queued (readiness unavailable)"},
		{"with planner projection", true, "2 ready, 2 waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.projected {
				seedStatuslineDisposition(t, storePath, true, map[string]string{"above-1": "", "above-2": "", "below-1": "held behind milestone cutoff"})
			}
			p := read(t)
			if p.AdmittedQueued == nil || *p.AdmittedQueued != 2 || p.Cutoff != "M2" || p.PastCutoff != 1 {
				t.Fatalf("want 2 admitted and 1 past cutoff M2: %+v", p)
			}
			if !strings.Contains(p.Text, " · cutoff M2 (1 past cutoff) · "+tc.wantQueue) {
				t.Fatalf("cutoff missing from footer: %q", p.Text)
			}
		})
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM drain_runtime_config WHERE key = 'release_cutoff'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seedStatuslineDisposition(t, storePath, true, map[string]string{"above-1": "", "above-2": "", "below-1": ""})
	p := read(t)
	if p.AdmittedQueued != nil || p.Cutoff != "" || p.PastCutoff != 0 || strings.Contains(p.Text, "cutoff") || !strings.Contains(p.Text, " · 3 ready · ") {
		t.Fatalf("want 3 ready and no cutoff after clearing it: %+v", p)
	}
}

func TestStatuslineCountsGeneratedRepairBehindCutoffAsAdmitted(t *testing.T) {
	// The repair carries the stored facts the loop's filing writes: intake_source generated
	// and a repair kind. Its name alone would not admit it.
	payload := statuslineCutoffPayload(t, `intake_source, repair_kind) VALUES
			('item-cutoff','Cutoff item','in-queue',1,'r-00080','',''),
			('heavy-repair-go-sig-tools-tillr-github.com-mschulkind-oss-til-3','Generated repair','in-queue',2,'zi2zi2hu','generated','heavy-check')`)
	if payload.Queued != 2 || payload.AdmittedQueued == nil || *payload.AdmittedQueued != 2 || payload.PastCutoff != 0 {
		t.Fatalf("queue counts = %+v; generated repair behind the cutoff must match why --above-cutoff admission", payload)
	}
	if !strings.Contains(payload.Text, " · cutoff item-cutoff · ") || strings.Contains(payload.Text, "past cutoff") {
		t.Fatalf("want cutoff name but no past-cutoff count: %q", payload.Text)
	}
}

// TestStatuslineHoldsRepairNamedItemWithoutStoredFacts is the name-only case: an item named
// like a heavy repair, with no stored door or repair kind, is held behind the cutoff.
func TestStatuslineHoldsRepairNamedItemWithoutStoredFacts(t *testing.T) {
	payload := statuslineCutoffPayload(t, `intake_source, repair_kind) VALUES
			('item-cutoff','Cutoff item','in-queue',1,'r-00080','',''),
			('heavy-repair-go-sig-tools-tillr-github.com-mschulkind-oss-til-3','Named repair','in-queue',2,'zi2zi2hu','','')`)
	if payload.PastCutoff != 1 {
		t.Fatalf("past cutoff = %d, want 1: a repair name with no stored facts must not be admitted: %+v", payload.PastCutoff, payload)
	}
}

// statuslineCutoffPayload stores the two items of a cutoff test (the columns in tail end
// the INSERT's column list) with an item cutoff at r-00080 and returns the --json payload.
func statuslineCutoffPayload(t *testing.T, tail string) statuslinePayload {
	t.Helper()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, rank, ` + tail); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_runtime_config(key, value_json, source, updated_at, updated_by) VALUES
			('release_cutoff', '{"target":"item-cutoff","kind":"item","rank":"r-00080","item_id":"item-cutoff"}', 'operator', '', 'owner')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if code := statuslineFace([]string{"--store", storePath, "--now", "2026-04-20T12:00:00Z", "--json"}, &out); code != record.ExitOK {
		t.Fatalf("statusline --json exit %d: %s", code, out.String())
	}
	var payload statuslinePayload
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestStatuslineRevisionFallsBackWhenVCSRevisionIsAbsent(t *testing.T) {
	if got := statuslineRevision("", "abcdef123456"); got != "abcdef12" {
		t.Fatalf("fallback revision = %q, want %q", got, "abcdef12")
	}
	if got := statuslineRevision("1234567890abcdef", "abcdef123456"); got != "12345678" {
		t.Fatalf("VCS revision = %q, want it to take precedence over fallback", got)
	}
	if got := embeddedStatuslineRevision(); got == "" {
		t.Fatalf("embeddedStatuslineRevision() returned empty string; want VCS or buildstamp fallback")
	}
}

func TestStatuslineReportsEmbeddedRevision(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	originalProvider := statuslineRevisionProvider
	t.Cleanup(func() { statuslineRevisionProvider = originalProvider })
	for _, tc := range []struct {
		name     string
		build    string
		wantRev  string
		wantText string
	}{
		{name: "present", build: "1b97c9e1aabb", wantRev: "1b97c9e1", wantText: "tillr@1b97c9e1 stopped"},
		{name: "absent", build: "", wantRev: "", wantText: "tillr stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statuslineRevisionProvider = func() string { return tc.build }
			var out bytes.Buffer
			if code := statuslineFace([]string{"--store", storePath, "--json"}, &out); code != record.ExitOK {
				t.Fatalf("statusline --json exit %d: %s", code, out.String())
			}
			var payload statuslinePayload
			if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
				t.Fatalf("unmarshal statusline JSON: %v", err)
			}
			if payload.Revision != tc.wantRev {
				t.Errorf("revision = %q, want %q", payload.Revision, tc.wantRev)
			}
			if !strings.Contains(payload.Text, tc.wantText) {
				t.Errorf("text %q does not contain %q", payload.Text, tc.wantText)
			}
		})
	}
}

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
	if gotText != "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing" {
		t.Fatalf("statusline text = %q, want %q", gotText, "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing")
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
	if payload.Text != "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing" {
		t.Fatalf("payload.Text = %q, want %q", payload.Text, "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped"))
	}
	if payload.Charter != "" {
		t.Fatalf("default payload.Charter = %q, want empty", payload.Charter)
	}
	if payload.RunningLanes != 0 || payload.TargetLanes != 0 || payload.Queued != 0 || payload.Blocked != 0 || payload.Alarms != 0 {
		t.Fatalf("expected zero counts for empty store, got %+v", payload)
	}
	if payload.CongestionState != "" || payload.CacheHitPct != 0 || payload.TimeGoodputPct != 0 || payload.GateQueueWaitP50MS != 0 {
		t.Fatalf("expected empty throughput metrics for empty store, got %+v", payload)
	}
}

func TestStatuslineGitLeanCharter(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	definitionPath := filepath.Join("..", "..", "config", "tillr", "charters", "git-lean", "definition.json")
	raw, err := os.ReadFile(definitionPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, s, raw); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)

	var textBuf bytes.Buffer
	code := statuslineFace([]string{"--store", storePath, "--now", now.Format(time.RFC3339)}, &textBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline exited %d, want 0", code)
	}
	gotText := strings.TrimSpace(textBuf.String())
	if gotText != "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing" {
		t.Fatalf("statusline text = %q, want compact idle line", gotText)
	}

	var jsonBuf bytes.Buffer
	code = statuslineFace([]string{"--store", storePath, "--now", now.Format(time.RFC3339), "--json"}, &jsonBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline --json exited %d, want 0", code)
	}
	var payload statuslinePayload
	if err := json.Unmarshal(jsonBuf.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal statusline JSON: %v", err)
	}
	if payload.Charter != "git-lean" {
		t.Fatalf("payload.Charter = %q, want %q", payload.Charter, "git-lean")
	}
	if payload.Text != gotText {
		t.Fatalf("payload.Text = %q, want %q", payload.Text, gotText)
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
		('item-b1', 'Blocked 1', 'in-queue', ?),
		('item-b2', 'Blocked by edge', 'in-queue', ?)`,
		h.now.UnixMilli(), h.now.UnixMilli(), h.now.UnixMilli(), h.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-b1'`); err != nil {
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
		"lanes",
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
	for _, wantSub := range []string{statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "1/12 lanes"), "3 queued (readiness unavailable)", "2 blocked"} {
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
	for _, flagName := range []string{"-store", "-cwd", "-max-lanes", "-json", "-now"} {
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
	for _, want := range []string{"copilot-gemini (fallback)"} {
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
	if !strings.Contains(restored.Text, "claude-sub") {
		t.Errorf("restored statusline text %q missing %q", restored.Text, "profile: claude-sub")
	}
	if strings.Contains(restored.Text, "fallback:") || strings.Contains(restored.Text, "resets ") {
		t.Errorf("restored statusline text %q should not show fallback or resets", restored.Text)
	}
}

func TestStatuslineLanesAndMaxLanes(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed two additional active lanes so we have 3 live lanes total.
	if _, err := db.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES
		('item-live-2', 'Second live item', 'in-queue', ?),
		('item-live-3', 'Third live item', 'in-queue', ?)`,
		h.now.UnixMilli(), h.now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE lanes SET state = 'leased', run_id = 'run-live-2', leased_until = ? WHERE lane_id = 'lane-2'`,
		h.now.Add(2*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES ('lane-3', 'leased', 'run-live-3', ?)`,
		h.now.Add(3*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	started2 := h.now.Add(-5 * time.Minute)
	started3 := h.now.Add(-30 * time.Second)
	h.addEvent(started2, "run.allocate", "run-live-2",
		`{"run_id":"run-live-2","item_id":"item-live-2","backend":"pi","seat":"coder-high","lane_id":"lane-2","started_at":"`+started2.Format(time.RFC3339)+`"}`)
	h.addEvent(started3, "run.allocate", "run-live-3",
		`{"run_id":"run-live-3","item_id":"item-live-3","backend":"pi","seat":"coder-fast","lane_id":"lane-3","started_at":"`+started3.Format(time.RFC3339)+`"}`)
	if _, err := db.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at, event_seq)
		VALUES ('run-live-3', 'item-live-3', 'lane-3', 'pi', 'coder-fast', 'staged', ?, 0, 0)`,
		started3.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// Write a live pi JSONL log for lane-1/run-live so turns, cost_usd, and spent are populated.
	logPath := runLogPath(h.laneRoot, "lane-1", "run-live")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	liveLog := strings.Join([]string{
		`{"type":"turn_end","message":{"usage":{"totalTokens":1200,"cost":{"total":0.18}}}}`,
		`{"type":"turn_end","message":{"usage":{"totalTokens":800,"cost":{"total":0.24}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(liveLog), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Chtimes(logPath, h.now.Add(-7*time.Second), h.now.Add(-7*time.Second)); err != nil {
		t.Fatal(err)
	}

	// Default --max-lanes (12) returns all 3 active lanes with key fields populated.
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
	if got.RunningLanes != 3 {
		t.Fatalf("running_lanes = %d, want 3", got.RunningLanes)
	}
	if len(got.Lanes) != 3 {
		t.Fatalf("len(lanes) = %d, want 3: %+v", len(got.Lanes), got.Lanes)
	}

	byLane := map[string]statuslineLane{}
	for _, l := range got.Lanes {
		byLane[l.Lane] = l
	}
	l1 := byLane["lane-1"]
	if l1.LastActivityMS == nil || *l1.LastActivityMS != 7_000 {
		t.Errorf("lane-1 last_activity_ms = %v, want 7000", l1.LastActivityMS)
	}
	if l1.Activity != "waiting" {
		t.Errorf("lane-1 activity = %q, want waiting (last event turn_end)", l1.Activity)
	}
	if l2 := byLane["lane-2"]; l2.LastActivityMS != nil {
		t.Errorf("lane-2 last_activity_ms = %v, want nil without a log", l2.LastActivityMS)
	}
	if l1.ItemID != "item-live" || l1.Title != "live item" || l1.State != "running" {
		t.Errorf("lane-1 core fields = %+v", l1)
	}
	if l1.ElapsedMS == nil || *l1.ElapsedMS != 65_000 || l1.Elapsed != "1m" {
		t.Errorf("lane-1 elapsed = (%v, %q), want (65000, \"1m\")", l1.ElapsedMS, l1.Elapsed)
	}
	if l1.Turns == nil || *l1.Turns != 2 {
		t.Errorf("lane-1 turns = %v, want 2", l1.Turns)
	}
	if l1.CostUSD == nil || math.Abs(*l1.CostUSD-0.42) > 0.001 || l1.Spent != "$0.42" {
		t.Errorf("lane-1 cost/spent = (%v, %q), want (0.42, \"$0.42\")", l1.CostUSD, l1.Spent)
	}
	if l1.LogPath != logPath {
		t.Errorf("lane-1 log_path = %q, want %q", l1.LogPath, logPath)
	}

	l2 := byLane["lane-2"]
	if l2.ItemID != "item-live-2" || l2.Title != "Second live item" || l2.Seat != "coder-high" || l2.Elapsed != "5m" || l2.State != "running" {
		t.Errorf("lane-2 = %+v", l2)
	}
	l3 := byLane["lane-3"]
	if l3.ItemID != "item-live-3" || l3.Seat != "coder-fast" || l3.Elapsed != "30s" || l3.State != "staged" {
		t.Errorf("lane-3 = %+v", l3)
	}

	// --max-lanes 2 caps the lanes array at 2 while running_lanes remains 3.
	jsonBuf.Reset()
	code = statuslineFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--max-lanes", "2",
		"--json",
	}, &jsonBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline --max-lanes 2 exited %d, want 0", code)
	}
	var capped statuslinePayload
	if err := json.Unmarshal(jsonBuf.Bytes(), &capped); err != nil {
		t.Fatalf("unmarshal capped: %v", err)
	}
	if capped.RunningLanes != 3 {
		t.Errorf("capped.RunningLanes = %d, want 3", capped.RunningLanes)
	}
	if len(capped.Lanes) != 2 {
		t.Errorf("len(capped.Lanes) = %d, want 2", len(capped.Lanes))
	}

	// --max-lanes 0 emits an empty JSON array (not null).
	jsonBuf.Reset()
	code = statuslineFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--max-lanes", "0",
		"--json",
	}, &jsonBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline --max-lanes 0 exited %d, want 0", code)
	}
	if !strings.Contains(jsonBuf.String(), `"lanes":[]`) {
		t.Errorf("expected empty lanes JSON array, got: %s", jsonBuf.String())
	}

	// Negative --max-lanes is a usage error.
	jsonBuf.Reset()
	code = statuslineFace([]string{
		"--store", h.store,
		"--max-lanes", "-1",
		"--json",
	}, &jsonBuf)
	if code != record.ExitUsage {
		t.Errorf("statusline --max-lanes -1 exited %d, want %d", code, record.ExitUsage)
	}
}

func TestStatuslineCwdResolution(t *testing.T) {
	repo := t.TempDir()
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	nested := filepath.Join(repo, "tools", "sub", "deep")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)

	// --cwd pointing at repo root resolves <repo>/.tillr/state.db without --store.
	var buf bytes.Buffer
	code := statuslineFace([]string{
		"--cwd", repo,
		"--now", now.Format(time.RFC3339),
		"--json",
	}, &buf)
	if code != record.ExitOK {
		t.Fatalf("statusline --cwd <repo> exited %d, want 0", code)
	}
	var got statuslinePayload
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Text != "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing" {
		t.Errorf("got.Text = %q, want %q", got.Text, "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing")
	}

	// --cwd pointing at nested subdirectory walks up to <repo>/.tillr/state.db.
	buf.Reset()
	code = statuslineFace([]string{
		"--cwd", nested,
		"--now", now.Format(time.RFC3339),
		"--json",
	}, &buf)
	if code != record.ExitOK {
		t.Fatalf("statusline --cwd <nested> exited %d, want 0", code)
	}
	got = statuslinePayload{}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal nested: %v", err)
	}
	if got.Text != "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing" {
		t.Errorf("nested got.Text = %q, want %q", got.Text, "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing")
	}

	// Omitting both --store and --cwd resolves from the process's current working directory.
	t.Chdir(nested)
	buf.Reset()
	code = statuslineFace([]string{
		"--now", now.Format(time.RFC3339),
		"--json",
	}, &buf)
	if code != record.ExitOK {
		t.Fatalf("statusline with default cwd exited %d, want 0", code)
	}
	got = statuslinePayload{}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal default cwd: %v", err)
	}
	if got.Text != "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing" {
		t.Errorf("default cwd got.Text = %q, want %q", got.Text, "⚠ LOOP STOPPED · "+statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "stopped")+" · queue missing")
	}

	// A temp directory can inherit a store from an ancestor. The volume root
	// has no parent, so only its own store needs to be ruled out.
	volumeRoot := filepath.VolumeName(repo) + string(filepath.Separator)
	rootStore := filepath.Join(volumeRoot, ".tillr", "state.db")
	if _, err := os.Stat(rootStore); !os.IsNotExist(err) {
		t.Fatalf("no-store test requires %s to be absent; stat error: %v", rootStore, err)
	}
	buf.Reset()
	code = statuslineFace([]string{
		"--cwd", volumeRoot,
		"--now", now.Format(time.RFC3339),
		"--json",
	}, &buf)
	if code != record.ExitUsage {
		t.Errorf("statusline --cwd %q exited %d, want %d", volumeRoot, code, record.ExitUsage)
	}
}

func newEmptyStatuslineStore(t *testing.T) string {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return storePath
}

func TestStatuslineAnsiColorsStateSegments(t *testing.T) {
	storePath := newEmptyStatuslineStore(t)
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	args := []string{"--store", storePath, "--now", now.Format(time.RFC3339)}

	var plain bytes.Buffer
	if code := statuslineFace(args, &plain); code != record.ExitOK {
		t.Fatalf("plain statusline exited %d", code)
	}
	if strings.Contains(plain.String(), "\x1b") {
		t.Fatalf("statusline without --ansi emitted escapes: %q", plain.String())
	}

	var colored bytes.Buffer
	if code := statuslineFace(append(args, "--ansi"), &colored); code != record.ExitOK {
		t.Fatalf("statusline --ansi exited %d", code)
	}
	if got := stripANSI(colored.String()); got != plain.String() {
		t.Fatalf("--ansi text stripped = %q, want plain %q", got, plain.String())
	}
}

func TestStyleStatuslineTextPaintsStateSegments(t *testing.T) {
	got := styleStatuslineText("green 3m · 2 queued · ⚠ 1 alarm")
	want := "\x1b[32mgreen 3m\x1b[0m · 2 queued · \x1b[33m⚠ 1 alarm\x1b[0m"
	if got != want {
		t.Fatalf("styleStatuslineText = %q, want %q", got, want)
	}
	if got := styleStatuslineText("tillr 2/12 lanes · cpu 10% (idle 90%)"); got != "tillr 2/12 lanes · cpu 10% (idle 90%)" {
		t.Fatalf("plain segments were painted: %q", got)
	}
}

func TestFitStatuslineWidthPlainText(t *testing.T) {
	cases := []struct {
		text  string
		width int
		want  string
	}{
		{"tillr idle", 10, "tillr idle"},
		{"tillr idle", 20, "tillr idle"},
		{"tillr idle", 5, "till…"},
		{"tillr idle", 1, "…"},
		{"⚠ 2 alarms", 4, "⚠ 2…"},
	}
	for _, tc := range cases {
		got := fitStatuslineWidth(tc.text, tc.width)
		if got != tc.want {
			t.Fatalf("fitStatuslineWidth(%q, %d) = %q, want %q", tc.text, tc.width, got, tc.want)
		}
		if w := visibleWidth(got); w > tc.width {
			t.Fatalf("fitStatuslineWidth(%q, %d) has visible width %d", tc.text, tc.width, w)
		}
	}
}

func TestFitStatuslineWidthCountsVisibleColumnsNotEscapes(t *testing.T) {
	styled := "\x1b[31mred 5m\x1b[0m · tillr 1 lanes"
	if w := visibleWidth(styled); w != 22 {
		t.Fatalf("visibleWidth = %d, want 22", w)
	}
	if got := fitStatuslineWidth(styled, 22); got != styled {
		t.Fatalf("text that fits was changed: %q", got)
	}
	got := fitStatuslineWidth(styled, 10)
	if visible := stripANSI(got); visible != "red 5m · …" {
		t.Fatalf("truncated visible text = %q, want %q", visible, "red 5m · …")
	}
	if !strings.HasPrefix(got, "\x1b[31m") || !strings.HasSuffix(got, ansiReset) {
		t.Fatalf("truncated styled text lost its color envelope: %q", got)
	}
}

func TestStatuslineWidthTruncatesFace(t *testing.T) {
	storePath := newEmptyStatuslineStore(t)
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	code := statuslineFace([]string{"--store", storePath, "--now", now.Format(time.RFC3339), "--width", "5"}, &out)
	if code != record.ExitOK {
		t.Fatalf("statusline --width 5 exited %d", code)
	}
	if got := strings.TrimSpace(out.String()); got != "⚠ LO…" {
		t.Fatalf("statusline --width 5 = %q, want %q", got, "⚠ LO…")
	}
}

func TestStatuslineRefusesInvalidWidthAndIncompatibleFlags(t *testing.T) {
	storePath := newEmptyStatuslineStore(t)
	cases := map[string][]string{
		"zero width":        {"--width", "0"},
		"negative width":    {"--width", "-3"},
		"non-numeric width": {"--width", "wide"},
		"ansi with json":    {"--ansi", "--json"},
		"width with json":   {"--width", "20", "--json"},
	}
	for name, extra := range cases {
		var out bytes.Buffer
		args := append([]string{"--store", storePath}, extra...)
		if code := statuslineFace(args, &out); code != record.ExitUsage {
			t.Fatalf("%s: exit %d, want usage %d", name, code, record.ExitUsage)
		}
		if out.Len() != 0 {
			t.Fatalf("%s: wrote %q to stdout on refusal", name, out.String())
		}
	}
}

func TestStatuslineFastPathSkipsDiscoverySchemaAndLeavesStoreUnchanged(t *testing.T) {
	if discoveryMetaRequested([]string{"statusline", "--store", "x"}) {
		t.Fatal("statusline must not take the discovery schema path")
	}
	if !discoveryMetaRequested([]string{"__schema"}) || !discoveryMetaRequested([]string{"docs"}) {
		t.Fatal("__schema and docs must take the discovery path")
	}

	storePath := newEmptyStatuslineStore(t)
	before, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	if code := statuslineFace([]string{"--store", storePath, "--now", now.Format(time.RFC3339), "--ansi", "--width", "40"}, &out); code != record.ExitOK {
		t.Fatalf("statusline exited %d", code)
	}
	after, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("statusline changed the store file")
	}
}

func TestStatuslineKeeperDeadWithRunningLanesAndLivenessCases(t *testing.T) {
	// Direct formatStatuslineText check when RunningLanes > 0 and !loopActive.
	got := formatStatuslineText(statuslinePayload{RunningLanes: 1, TargetLanes: 2}, false, "keeper dead (pid 1234)", false, time.Now())
	if !strings.Contains(got, "keeper dead (pid 1234)") || !strings.Contains(got, "tillr 1/2 lanes") {
		t.Fatalf("formatStatuslineText with RunningLanes>0 = %q, want both lane count and keeper dead", got)
	}

	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	live := *here
	dead := *here
	dead.PID = cmd.Process.Pid
	reused := *here
	reused.Start = here.Start + "-reused"
	zeroPID := *here
	zeroPID.PID = 0
	emptyStart := *here
	emptyStart.Start = ""
	boot, ns, _ := strings.Cut(here.Domain, ":")
	foreignSameBoot := *here
	foreignSameBoot.Domain = boot + ":" + ns + "-other"
	foreignDiffBoot := *here
	foreignDiffBoot.Domain = "other-boot:" + ns

	cases := []struct {
		name         string
		owner        presence.Owner
		runningLanes int
		wantDead     bool
	}{
		{"live PID", live, 1, false},
		{"dead PID with 0 lanes", dead, 0, true},
		{"dead PID with running lanes", dead, 1, true},
		{"reused PID", reused, 1, true},
		{"zero PID", zeroPID, 0, false},
		{"empty Start", emptyStart, 0, false},
		{"foreign same boot", foreignSameBoot, 0, false},
		{"foreign different boot", foreignDiffBoot, 1, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRunningHarness(t)
			db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()

			if tc.runningLanes == 0 {
				if _, err := db.Exec(`UPDATE lanes SET state = 'idle', run_id = NULL, leased_until = NULL`); err != nil {
					t.Fatal(err)
				}
			}
			nowMS := h.now.UnixMilli()
			rawOwner, err := json.Marshal(tc.owner)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, ended_at, loop_owner) VALUES ('s1', ?, ?, ?, NULL, ?)`,
				nowMS-5000, nowMS, nowMS+60_000, string(rawOwner)); err != nil {
				t.Fatal(err)
			}

			var out bytes.Buffer
			code := statuslineFace([]string{
				"--store", h.store,
				"--loop-dir", h.loopDir,
				"--lane-root", h.laneRoot,
				"--now", h.now.Format(time.RFC3339),
			}, &out)
			if code != record.ExitOK {
				t.Fatalf("statusline exited %d", code)
			}
			text := strings.TrimSpace(out.String())
			hasDead := strings.Contains(text, fmt.Sprintf("keeper dead (pid %d)", tc.owner.PID))
			if tc.wantDead && !hasDead {
				t.Fatalf("statusline = %q, want keeper dead", text)
			}
			if !tc.wantDead && strings.Contains(text, "keeper dead") {
				t.Fatalf("statusline = %q, did not want keeper dead", text)
			}
		})
	}
}

func TestStatuslineTrunkSeparatesLastProofStaleFaultAndCurrentRun(t *testing.T) {
	storePath := newEmptyStatuslineStore(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(t.Context(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at) VALUES ('sess-1', ?, ?, ?)`,
			now.Add(-time.Hour).UnixMilli(), now.UnixMilli(), now.Add(time.Minute).UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	appendFact := func(kind, tip, phase, outcome string, at time.Time) {
		t.Helper()
		payload, err := json.Marshal(map[string]string{"tip_sha": tip, "phase": phase, "outcome": outcome})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (kind, object_type, object_id, ts, payload) VALUES (?, 'commit', ?, ?, ?)`, kind, tip, at.UnixMilli(), string(payload))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendFact("drain.heavy-fault", "aaaaaaa", "", "", now.Add(-24*time.Hour))
	appendFact("drain.heavy-progress", "bbbbbbb", "ended", "green", now.Add(-time.Hour))
	appendFact("drain.heavy-progress", "ccccccc", "started", "", now.Add(-25*time.Minute))
	for i := 0; i < 20; i++ {
		appendFact("drain.heavy-progress", "ccccccc", "progress", "running", now.Add(time.Duration(i-24)*time.Minute))
	}
	read := func() statuslinePayload {
		t.Helper()
		got, err := readStatusline(t.Context(), storePath, "", "", "", now, 0)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := read()
	if got.Trunk == nil || got.Trunk.LastProof == nil || got.Trunk.LastProof.Outcome != "green" || got.Trunk.LastProof.TipSHA != "bbbbbbb" ||
		got.Trunk.CurrentRun == nil || got.Trunk.CurrentRun.SinceMS != now.Add(-25*time.Minute).UnixMilli() || got.Trunk.CurrentRun.TipSHA != "ccccccc" ||
		got.Trunk.Fault == nil || !got.Trunk.Fault.Stale || got.Trunk.Fault.TipSHA != "aaaaaaa" {
		t.Fatalf("trunk fields do not distinguish proof, run and fault: %+v", got.Trunk)
	}
	for _, want := range []string{"proof running 25m"} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("statusline %q does not distinguish %q", got.Text, want)
		}
	}
	appendFact("drain.heavy-progress", "ccccccc", "ended", "cancelled", now.Add(-2*time.Minute))
	if got := read(); strings.Contains(got.Text, "proof running") || strings.Contains(got.Text, "green 1h") {
		t.Fatalf("cancelled run replaced the last completed proof or still looks active: %q", got.Text)
	}
	appendFact("drain.heavy-fault", "ddddddd", "", "", now.Add(-time.Minute))
	if got := read(); !strings.Contains(got.Text, "heavy fault") || strings.Contains(got.Text, "red 1d") {
		t.Fatalf("new fault obscured the last proof or was marked stale: %q", got.Text)
	}
	appendFact("drain.heavy-progress", "eeeeeee", "ended", "red", now)
	if got := read(); strings.Contains(got.Text, "red 0s") {
		t.Fatalf("old fault obscured the new red proof: %q", got.Text)
	}
}

func TestReadStatuslineTrunkRedProofEpisodes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		events    []trunkEpisodeEvent
		wantSince int
		wantTip   string
	}{
		{
			name: "repeated red closes active run without resetting age",
			events: []trunkEpisodeEvent{
				{at: -60, phase: "ended", outcome: "green", tip: "green"},
				{at: -20, phase: "ended", outcome: "red", tip: "red-a"},
				{at: -10, phase: "started", tip: "red-b"},
				{at: 0, phase: "ended", outcome: "red", tip: "red-b"},
			},
			wantSince: -20, wantTip: "red-b",
		},
		{
			name: "green resets red episode",
			events: []trunkEpisodeEvent{
				{at: -90, phase: "ended", outcome: "red", tip: "red-a"},
				{at: -20, phase: "ended", outcome: "green", tip: "green"},
				{at: -30, phase: "ended", outcome: "red", tip: "red-b"},
			},
			wantSince: -30, wantTip: "red-b",
		},
		{
			name: "no preceding green and future proofs ignored",
			events: []trunkEpisodeEvent{
				{at: 1, phase: "ended", outcome: "red", tip: "future-onset"},
				{at: -5, phase: "ended", outcome: "red", tip: "red-a"},
				{at: -15, phase: "ended", outcome: "red", tip: "red-b"},
				{at: 2, phase: "ended", outcome: "green", tip: "future-green"},
				{at: 3, phase: "ended", outcome: "red", tip: "future-red"},
				{at: 4, phase: "started", tip: "future-run"},
			},
			wantSince: -5, wantTip: "red-b",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, appendEvent, read := newTrunkEpisodeFixture(t)
			for _, event := range tc.events {
				appendEvent(event)
			}
			got := read()
			want := statuslineProof{SinceMS: now.Add(time.Duration(tc.wantSince) * time.Minute).UnixMilli(), TipSHA: tc.wantTip, Outcome: "red"}
			if got == nil || got.LastProof == nil || *got.LastProof != want || got.CurrentRun != nil {
				t.Fatalf("trunk = %+v, want last proof %+v and no active run", got, want)
			}
		})
	}
}

func TestReadStatuslineTrunkFaultEpisodes(t *testing.T) {
	now, appendEvent, read := newTrunkEpisodeFixture(t)
	assertFault := func(at int, tip string, stale bool) {
		t.Helper()
		got := read()
		want := statuslineHeavyFault{SinceMS: now.Add(time.Duration(at) * time.Minute).UnixMilli(), TipSHA: tip, Stale: stale}
		if got == nil || got.Fault == nil || *got.Fault != want {
			if got != nil {
				t.Fatalf("fault = %+v, want %+v", got.Fault, want)
			}
			t.Fatalf("trunk absent, want fault %+v", want)
		}
	}
	appendEvent(trunkEpisodeEvent{at: 1, kind: "drain.heavy-fault", tip: "future-onset"})
	appendEvent(trunkEpisodeEvent{at: -40, kind: "drain.heavy-fault", tip: "fault-a"})
	appendEvent(trunkEpisodeEvent{at: -30, phase: "ended", outcome: "red", tip: "red-a"})
	assertFault(-40, "fault-a", true)
	appendEvent(trunkEpisodeEvent{at: -35, kind: "drain.heavy-fault", tip: "fault-b"})
	appendEvent(trunkEpisodeEvent{at: 2, kind: "drain.heavy-fault", tip: "future-fault"})
	appendEvent(trunkEpisodeEvent{at: 3, kind: "drain.heavy-fault-cleared"})
	assertFault(-40, "fault-b", false) // The proof is newer than A, but not B.
	appendEvent(trunkEpisodeEvent{at: -20, phase: "ended", outcome: "red", tip: "red-b"})
	assertFault(-40, "fault-b", true) // Staleness uses the latest red proof, not its onset.
	appendEvent(trunkEpisodeEvent{at: -15, kind: "drain.heavy-fault-cleared"})
	if got := read(); got == nil || got.Fault != nil {
		t.Fatalf("trunk = %+v, want proof with no fault after clear", got)
	}
	appendEvent(trunkEpisodeEvent{at: -5, kind: "drain.heavy-fault", tip: "fault-c"})
	assertFault(-5, "fault-c", false)
}

type trunkEpisodeEvent struct {
	at                        int // Minutes relative to the fixture clock.
	kind, phase, outcome, tip string
}

func newTrunkEpisodeFixture(t *testing.T) (time.Time, func(trunkEpisodeEvent), func() *statuslineTrunk) {
	t.Helper()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	storePath := newEmptyStatuslineStore(t)
	s, err := store.Open(t.Context(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	appendEvent := func(event trunkEpisodeEvent) {
		t.Helper()
		if event.kind == "" {
			event.kind = "drain.heavy-progress"
		}
		at := now.Add(time.Duration(event.at) * time.Minute).UnixMilli()
		if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (kind, ts, payload) VALUES (?, ?, json_object('phase', ?, 'outcome', ?, 'tip_sha', ?))`,
				event.kind, at, event.phase, event.outcome, event.tip)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() *statuslineTrunk {
		t.Helper()
		got, err := readStatusline(t.Context(), storePath, "", "", "", now, 0)
		if err != nil {
			t.Fatal(err)
		}
		return got.Trunk
	}
	return now, appendEvent, read
}

func TestStatuslineStarvationUsesPlannerCountsAboveCutoff(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		cutoff, paused, cleared  bool
		queued, blocked, starved bool
	}{
		{name: "cutoff holds despite queued rows", cutoff: true, queued: true, starved: true},
		{name: "cutoff stall cleared", cutoff: true, queued: true, cleared: true},
		{name: "intentional pause", cutoff: true, queued: true, paused: true},
		{name: "empty queue", cutoff: true},
		{name: "no cutoff blocked only", blocked: true, starved: true},
		{name: "no cutoff with queued work", queued: true, blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			storePath := newEmptyStatuslineStore(t)
			now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
			loopDir := t.TempDir()
			s, err := store.Open(ctx, storePath, true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if !tc.paused {
					if _, err := tx.Exec(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at) VALUES ('sess-1', ?, ?, ?)`,
						now.Add(-time.Hour).UnixMilli(), now.UnixMilli(), now.Add(time.Minute).UnixMilli()); err != nil {
						return err
					}
				}
				if tc.cutoff {
					if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key, value_json, source, updated_at, updated_by) VALUES
						('release_cutoff', '{"target":"v0.9","kind":"item","rank":"b","item_id":"item-a"}', 'operator', '', 'owner')`); err != nil {
						return err
					}
				}
				if tc.queued {
					if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, rank) VALUES ('item-a','Mechanical hold','in-queue',1,'a')`); err != nil {
						return err
					}
				}
				if tc.blocked {
					if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, rank) VALUES ('fixer-main-a','Blocked repair','in-queue',1,'b')`); err != nil {
						return err
					}
					_, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'fixer-main-a'`)
					return err
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if tc.paused {
				if err := os.WriteFile(filepath.Join(loopDir, "drain-1-1.json"), []byte(`{"record_version":1,"kind":"drain.loop","id":"pause","producer":{"system":"tillr","utility":"drain","version":"0.1.0"},"created_at":"2026-12-22T11:55:00Z","payload":{"stop":"paused"}}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.cutoff {
				db, err := telemetry.Open(ctx, telemetryDBPath(storePath))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				appendSample := func(kind, payload string, at time.Time) {
					t.Helper()
					if _, err := db.Exec(`INSERT INTO telemetry_samples (kind, subject_key, ts_ms, value, payload, ts, object_type, object_id, seq) VALUES (?, 'sess-1', ?, 0, ?, ?, 'session', 'sess-1', (SELECT COALESCE(MAX(seq), 0) + 1 FROM telemetry_samples))`,
						kind, at.UnixMilli(), payload, at.UnixMilli()); err != nil {
						t.Fatal(err)
					}
				}
				start := now.Add(-20 * time.Minute)
				appendSample("drain.cutoff-stalled", `{"cutoff":"v0.9","loop_ready":0,"loop_running":0,"stuck_held":1,"stuck_held_ids":["old-blocker"]}`, start)
				appendSample("drain.cutoff-stalled", `{"cutoff":"v0.9","loop_ready":0,"loop_running":0,"stuck_held":1,"stuck_held_ids":["item-a"]}`, start)
				if tc.cleared {
					appendSample("drain.cutoff-stalled-cleared", `{"cutoff":"v0.9"}`, now.Add(-time.Minute))
				}
			}
			got, err := readStatusline(ctx, storePath, loopDir, "", "", now, 0)
			if err != nil {
				t.Fatal(err)
			}
			if tc.paused && !strings.Contains(got.Text, statuslineTillrLabel(shortStatuslineRevision(statuslineRevisionProvider()), "paused")) {
				t.Fatalf("pause fixture did not produce the paused statusline: %q", got.Text)
			}
			if (got.Starvation != nil) != tc.starved || strings.Contains(got.Text, "starved: 0 ready") != tc.starved {
				t.Fatalf("statusline = %q, starvation = %+v, want starvation=%v", got.Text, got.Starvation, tc.starved)
			}
			if tc.starved && tc.cutoff && (!strings.Contains(got.Text, "item-a") || strings.Contains(got.Text, "old-blocker")) {
				t.Fatalf("statusline did not name the current held item: %q", got.Text)
			}
		})
	}
}

func TestStatuslineExpressLanesBesideOrdinaryCount(t *testing.T) {
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		payload statuslinePayload
		loop    bool
		want    string
	}{
		{
			name:    "ordinary only",
			payload: statuslinePayload{RunningLanes: 2, TargetLanes: 4},
			loop:    true,
			want:    "tillr 2/4 lanes",
		},
		{
			name:    "express only",
			payload: statuslinePayload{RunningLanes: 0, TargetLanes: 4, ExpressRunningLanes: 2, ExpressTargetLanes: 2},
			loop:    true,
			want:    "tillr 0/4 lanes · 2/2 express",
		},
		{
			name:    "express exceeds nominal limit",
			payload: statuslinePayload{TargetLanes: 10, ExpressRunningLanes: 12, ExpressTargetLanes: 2},
			loop:    true,
			want:    "tillr 0/10 lanes · 12 express",
		},
		{
			name:    "mixed ordinary and express",
			payload: statuslinePayload{RunningLanes: 3, TargetLanes: 4, ExpressRunningLanes: 1, ExpressTargetLanes: 2},
			loop:    true,
			want:    "tillr 3/4 lanes · 1/2 express",
		},
		{
			name:    "express active without configured limit",
			payload: statuslinePayload{RunningLanes: 1, TargetLanes: 4, ExpressRunningLanes: 1},
			loop:    true,
			want:    "tillr 1/4 lanes · 1 express",
		},
		{
			name:    "express only while loop stopped stays out of the stopped branch",
			payload: statuslinePayload{RunningLanes: 0, TargetLanes: 4, ExpressRunningLanes: 2, ExpressTargetLanes: 2},
			loop:    false,
			want:    "⚠ LOOP STOPPED · tillr 0/4 lanes · 2/2 express",
		},
		{
			name:    "express configured while loop stopped with nothing running",
			payload: statuslinePayload{RunningLanes: 0, TargetLanes: 4, ExpressTargetLanes: 2},
			loop:    false,
			want:    "⚠ LOOP STOPPED · tillr stopped · 0/2 express",
		},
		{
			name:    "nothing running and no express configured",
			payload: statuslinePayload{RunningLanes: 0, TargetLanes: 4},
			loop:    true,
			want:    "tillr 0/4 lanes",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatStatuslineText(tc.payload, tc.loop, "", false, now)
			if !strings.HasPrefix(got, tc.want) {
				t.Fatalf("formatStatuslineText = %q, want prefix %q", got, tc.want)
			}
		})
	}
}

func TestReadLiveActivityAndSpendAGYStreamJSON(t *testing.T) {
	stream := strings.Join([]string{
		`{"event":"init","conversation_id":"c1"}`,
		`{"event":"step_update","step_update":{"state":"DONE","step_type":"agent_response","usage":{"input_tokens":100,"output_tokens":20,"thinking_tokens":10,"cache_read_tokens":30}}}`,
		`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go test ./..."}}}}`,
	}, "\n") + "\n"
	logPath := filepath.Join(t.TempDir(), "stream.log")
	if err := os.WriteFile(logPath, []byte(stream), 0o644); err != nil {
		t.Fatal(err)
	}
	act := readLiveActivity(logPath)
	if act.State != "tool" || act.Tool != "run_command" || act.Target != "go test ./..." {
		t.Fatalf("readLiveActivity = %+v, want tool/run_command/go test ./...", act)
	}
	spend := readLiveSpend(logPath)
	if spend.Turns == nil || *spend.Turns != 1 {
		t.Fatalf("Turns = %v, want 1", spend.Turns)
	}
	if spend.Tokens == nil || *spend.Tokens != 160 {
		t.Fatalf("Tokens = %v, want 160", spend.Tokens)
	}

	// Thinking vs streaming states.
	thinking := parseLiveActivity([]byte(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"agent_response"}}`+"\n"), false)
	if thinking.State != "thinking" {
		t.Fatalf("thinking.State = %q, want thinking", thinking.State)
	}
	streaming := parseLiveActivity([]byte(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"agent_response","text_delta":"hi"}}`+"\n"), false)
	if streaming.State != "streaming" {
		t.Fatalf("streaming.State = %q, want streaming", streaming.State)
	}
}

func TestStatuslineEmptyLogOmitsQuietAndClampsToElapsed(t *testing.T) {
	t.Run("empty log omits LastActivityMS", func(t *testing.T) {
		h := newRunningHarness(t)
		logPath := runLogPath(h.laneRoot, "lane-1", "run-live")
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(logPath, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := readStatusline(t.Context(), h.store, h.loopDir, h.laneRoot, "", h.now, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Lanes) != 1 {
			t.Fatalf("len(out.Lanes) = %d, want 1", len(out.Lanes))
		}
		if out.Lanes[0].LastActivityMS != nil {
			t.Fatalf("empty log LastActivityMS = %v, want nil", *out.Lanes[0].LastActivityMS)
		}
	})

	t.Run("stale log clamps LastActivityMS to ElapsedMS", func(t *testing.T) {
		h := newRunningHarness(t)
		logPath := runLogPath(h.laneRoot, "lane-1", "run-live")
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(logPath, []byte(`{"event":"init"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		staleMtime := h.now.Add(-10 * time.Minute)
		if err := os.Chtimes(logPath, staleMtime, staleMtime); err != nil {
			t.Fatal(err)
		}
		out, err := readStatusline(t.Context(), h.store, h.loopDir, h.laneRoot, "", h.now, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Lanes) != 1 {
			t.Fatalf("len(out.Lanes) = %d, want 1", len(out.Lanes))
		}
		lane := out.Lanes[0]
		if lane.ElapsedMS == nil {
			t.Fatal("expected non-nil ElapsedMS")
		}
		if lane.LastActivityMS == nil || *lane.LastActivityMS != *lane.ElapsedMS {
			t.Fatalf("stale log LastActivityMS = %v, want clamped to ElapsedMS (%d)", lane.LastActivityMS, *lane.ElapsedMS)
		}
	})
}

func TestStatuslineHumanTextPrioritizesCriticalCompactState(t *testing.T) {
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	cpu, idle := 96.4, 3.6
	payload := statuslinePayload{
		Charter:      "git-lean",
		RunningLanes: 2, TargetLanes: 10,
		ExpressRunningLanes: 1, ExpressTargetLanes: 2,
		QueueInputSeq: new(int64), Queued: 205, RunnableQueued: 202, HeldQueued: 3,
		Alarms: 1, CacheHitPct: 99, CongestionState: "headroom",
		Trunk: &statuslineTrunk{
			LastProof: &statuslineProof{TipSHA: "1234567890abcdef", SinceMS: now.Add(-25 * time.Minute).UnixMilli(), Outcome: "green"},
			Fault:     &statuslineHeavyFault{TipSHA: "fedcba0987654321", SinceMS: now.Add(-2 * time.Hour).UnixMilli()},
		},
		Profile:    &profileSummary{Profile: "copilot-bedrock-floor", ProfileIndex: 1, Profiles: []string{"primary", "copilot-bedrock-floor"}},
		CPUBusyPct: &cpu, IdleGapPct: &idle,
	}

	got := formatStatuslineText(payload, true, "", true, now)
	want := "⚠ 1 alarm · tillr 2/10 lanes · 1/2 express · 202 ready · heavy fault · copilot-bedrock-floor (fallback) · cpu 96%"
	if got != want {
		t.Fatalf("compact statusline = %q, want %q", got, want)
	}
	for _, noise := range []string{"charter:", "12345678", "fedcba09", "cache", "headroom", "idle 4%"} {
		if strings.Contains(got, noise) {
			t.Errorf("compact statusline retained low-value noise %q: %q", noise, got)
		}
	}
	if clipped := fitStatuslineWidth(got, 55); !strings.HasPrefix(clipped, "⚠ 1 alarm · tillr 2/10 lanes") {
		t.Errorf("narrow statusline clipped urgent prefix: %q", clipped)
	}
}

func TestStatuslineJSONSchemaKeepsExistingFields(t *testing.T) {
	admitted := 2
	cpu := 50.0
	laneElapsed := int64(1)
	turns := 1
	cost := 0.1
	activity := int64(2)
	payload := statuslinePayload{
		Text: "text", Charter: "git-lean", RunningLanes: 1, TargetLanes: 2,
		ExpressRunningLanes: 1, ExpressTargetLanes: 2, Queued: 3, AdmittedQueued: &admitted,
		RunnableQueued: 2, HeldQueued: 1, QueueHolds: []statuslineQueueHold{{Count: 1}}, Blocked: 1,
		Starvation: &statuslineStarvation{}, Trunk: &statuslineTrunk{}, Alarms: 1,
		CongestionState: "steady", CacheHitPct: 90, TimeGoodputPct: 80, GateQueueWaitP50MS: 10,
		CPUBusyPct: &cpu, IdleGapPct: &cpu, Profile: &profileSummary{}, GatePolicy: &gatePolicySummary{},
		Lanes: []statuslineLane{{Lane: "lane-1", ItemID: "item-1", Title: "Title", State: "running", ElapsedMS: &laneElapsed, Turns: &turns, CostUSD: &cost, LastActivityMS: &activity}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"text", "charter", "running_lanes", "target_lanes", "express_running_lanes", "express_target_lanes",
		"queued", "admitted_queued", "runnable_queued", "held_queued", "queue_holds", "blocked", "starvation",
		"trunk", "alarms", "congestion_state", "cache_hit_pct", "time_goodput_pct", "gate_queue_wait_p50_ms",
		"cpu_busy_pct", "idle_gap_pct", "profile", "gate_policy", "lanes",
	} {
		if _, ok := fields[name]; !ok {
			t.Errorf("statusline JSON missing backward-compatible field %q: %s", name, raw)
		}
	}
}

func TestStatuslineMilestoneAdmissionIncludesSplitPrerequisites(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	parent := "item-statusline-parent"
	child := item.SplitPartID(parent, "required")
	prerequisite := "item-statusline-prerequisite"
	legacy := "item-statusline-legacy"
	statement, err := json.Marshal(item.SplitStatement{Parts: []item.SplitPart{{Label: "required", ItemID: child}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range []struct{ id, milestone, rank string }{
			{parent, "M2", "a"}, {child, "", "z"}, {prerequisite, "", "z"}, {legacy, "", "z"},
		} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,roadmap_milestone) VALUES(?,?,'in-queue',1,?,?)`, row.id, row.id, row.rank, row.milestone); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO item_splits(parent_id,statement) VALUES(?,?)`, parent, statement); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by) VALUES(?,?)`, child, prerequisite)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	items := []storeItem{
		{ItemID: parent, State: "in-queue", Rank: "a", RoadmapMilestone: "M2"},
		{ItemID: child, State: "in-queue", Rank: "z"},
		{ItemID: prerequisite, State: "in-queue", Rank: "z"},
		{ItemID: legacy, State: "in-queue", Rank: "z"},
	}
	cutoff := &heavy.MilestoneCutoff{Kind: "milestone", Milestone: "M2", Target: "M2", Rank: "b"}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		admission, err := readiness.MilestoneAdmittedSet(r, cutoff)
		if err != nil {
			return err
		}
		for _, id := range []string{parent, child, prerequisite} {
			if !admission[id] {
				t.Errorf("%s missing from shared milestone admission", id)
			}
		}
		queue, admitted, _, err := countStatuslineQueue(r, items, nil, cutoff)
		if err != nil {
			return err
		}
		if admitted == nil || *admitted != 2 || len(queue) != 3 {
			t.Fatalf("queue=%+v admitted=%v; want two unblocked candidates and legacy past-cutoff", queue, admitted)
		}
		behind := map[string]bool{}
		for _, queued := range queue {
			behind[queued.ItemID] = queued.BehindCutoff
		}
		for _, id := range []string{parent, child, prerequisite} {
			if behind[id] {
				t.Errorf("%s incorrectly behind cutoff", id)
			}
		}
		if !behind[legacy] {
			t.Errorf("unmilestoned legacy item was not held behind cutoff")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
