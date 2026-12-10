package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func seedTelemetrySystemCPU(t *testing.T, stateDBPath string, rows []struct {
	ts      int64
	payload string
}) {
	t.Helper()
	telPath := telemetryDBPath(stateDBPath)
	db, err := sql.Open("sqlite", telPath)
	if err != nil {
		t.Fatalf("open telemetry.db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS telemetry_samples (
			seq         INTEGER PRIMARY KEY AUTOINCREMENT,
			ts          INTEGER NOT NULL,
			kind        TEXT NOT NULL,
			object_type TEXT NOT NULL DEFAULT '',
			object_id   TEXT NOT NULL DEFAULT '',
			subject_key TEXT NOT NULL DEFAULT '',
			payload     TEXT NOT NULL DEFAULT '{}'
		);
		CREATE INDEX IF NOT EXISTS idx_telemetry_samples_kind_ts
			ON telemetry_samples (kind, ts);
	`); err != nil {
		t.Fatalf("create telemetry_samples: %v", err)
	}
	for _, r := range rows {
		if _, err := db.Exec(
			`INSERT INTO telemetry_samples (ts, kind, object_type, object_id, subject_key, payload) VALUES (?, ?, 'system', 'cpu', 'cpu', ?)`,
			r.ts, systemCPUKind, r.payload,
		); err != nil {
			t.Fatalf("insert telemetry sample: %v", err)
		}
	}
}

func TestReadLatestSystemCPUTelemetry(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.db")

	// Missing telemetry.db returns nil without creating any file.
	got, err := readLatestSystemCPU(ctx, statePath)
	if err != nil || got != nil {
		t.Fatalf("missing telemetry.db: got=(%v, %v), want (nil, nil)", got, err)
	}
	if _, statErr := os.Stat(telemetryDBPath(statePath)); !os.IsNotExist(statErr) {
		t.Fatalf("expected telemetry.db not to be created, stat err = %v", statErr)
	}

	t1 := time.Date(2026, 12, 10, 12, 1, 0, 0, time.UTC).UnixMilli()
	t2 := time.Date(2026, 12, 10, 12, 2, 0, 0, time.UTC).UnixMilli()
	seedTelemetrySystemCPU(t, statePath, []struct {
		ts      int64
		payload string
	}{
		{ts: t1, payload: `{"session_id":"sess-1","window_ms":60000,"cpu_busy_pct":40.0,"idle_gap_pct":60.0}`},
		{ts: t2, payload: `{"session_id":"sess-1","window_ms":60000,"cpu_busy_pct":62.5,"idle_gap_pct":37.5}`},
	})

	got, err = readLatestSystemCPU(ctx, statePath)
	if err != nil {
		t.Fatalf("readLatestSystemCPU: %v", err)
	}
	if got == nil {
		t.Fatal("expected non-nil systemCPUSummary")
	}
	if got.CPUBusyPct != 62.5 || got.IdleGapPct != 37.5 || got.WindowMS != 60000 || got.RecordedAtMS != t2 {
		t.Fatalf("got = %+v, want busy=62.5 idle=37.5 window=60000 ts=%d", got, t2)
	}
}

func TestStatuslineSystemCPUOutput(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	now := time.Date(2026, 12, 10, 12, 5, 0, 0, time.UTC)

	// Without telemetry.db, JSON omits cpu_busy_pct/idle_gap_pct and text omits cpu.
	var noCPUBuf bytes.Buffer
	if code := statuslineFace([]string{"--store", storePath, "--now", now.Format(time.RFC3339), "--json"}, &noCPUBuf); code != record.ExitOK {
		t.Fatalf("statusline --json exited %d, want 0", code)
	}
	var rawNoCPU map[string]any
	if err := json.Unmarshal(noCPUBuf.Bytes(), &rawNoCPU); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := rawNoCPU["cpu_busy_pct"]; ok {
		t.Fatalf("expected cpu_busy_pct omitted when absent, got %v", rawNoCPU)
	}
	if _, ok := rawNoCPU["idle_gap_pct"]; ok {
		t.Fatalf("expected idle_gap_pct omitted when absent, got %v", rawNoCPU)
	}

	// Seed telemetry.db with latest system CPU sample.
	seedTelemetrySystemCPU(t, storePath, []struct {
		ts      int64
		payload string
	}{
		{ts: now.Add(-time.Minute).UnixMilli(), payload: `{"window_ms":60000,"cpu_busy_pct":62.5,"idle_gap_pct":37.5}`},
	})

	var jsonBuf bytes.Buffer
	if code := statuslineFace([]string{"--store", storePath, "--now", now.Format(time.RFC3339), "--json"}, &jsonBuf); code != record.ExitOK {
		t.Fatalf("statusline --json exited %d, want 0", code)
	}
	var payload statuslinePayload
	if err := json.Unmarshal(jsonBuf.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal statusline JSON: %v", err)
	}
	if payload.CPUBusyPct == nil || *payload.CPUBusyPct != 62.5 {
		t.Fatalf("cpu_busy_pct = %v, want 62.5", payload.CPUBusyPct)
	}
	if payload.IdleGapPct == nil || *payload.IdleGapPct != 37.5 {
		t.Fatalf("idle_gap_pct = %v, want 37.5", payload.IdleGapPct)
	}
	if !strings.Contains(payload.Text, "cpu 63% (idle 37%)") {
		t.Fatalf("payload.Text = %q, want substring %q", payload.Text, "cpu 63% (idle 37%)")
	}

	var textBuf bytes.Buffer
	if code := statuslineFace([]string{"--store", storePath, "--now", now.Format(time.RFC3339)}, &textBuf); code != record.ExitOK {
		t.Fatalf("statusline text exited %d, want 0", code)
	}
	if !strings.Contains(textBuf.String(), "cpu 63% (idle 37%)") {
		t.Fatalf("statusline text = %q, want substring %q", textBuf.String(), "cpu 63% (idle 37%)")
	}
}

func TestObservatorySnapshotAndPerfCPUSystemCPU(t *testing.T) {
	h := newServeHarness(t)
	ts := time.Date(2026, 12, 10, 12, 3, 0, 0, time.UTC).UnixMilli()
	seedTelemetrySystemCPU(t, h.store, []struct {
		ts      int64
		payload string
	}{
		{ts: ts, payload: `{"window_ms":60000,"cpu_busy_pct":72.4,"idle_gap_pct":27.6}`},
	})

	// /api/v1/snapshot includes system_cpu.
	code, snap, _ := h.get("/api/v1/snapshot")
	if code != 200 {
		t.Fatalf("GET /api/v1/snapshot status = %d, want 200", code)
	}
	snapData := snap["data"].(map[string]any)
	sysCPU, ok := snapData["system_cpu"].(map[string]any)
	if !ok {
		t.Fatalf("snapshot missing system_cpu: %+v", snapData)
	}
	if sysCPU["cpu_busy_pct"] != 72.4 || sysCPU["idle_gap_pct"] != 27.6 {
		t.Fatalf("snapshot system_cpu = %+v, want busy=72.4 idle=27.6", sysCPU)
	}

	// /api/v1/perf/cpu includes system_cpu.
	perfCPU := performanceData(t, h, "/api/v1/perf/cpu")
	perfSys, ok := perfCPU["system_cpu"].(map[string]any)
	if !ok {
		t.Fatalf("perf/cpu missing system_cpu: %+v", perfCPU)
	}
	if perfSys["cpu_busy_pct"] != 72.4 || perfSys["idle_gap_pct"] != 27.6 {
		t.Fatalf("perf/cpu system_cpu = %+v, want busy=72.4 idle=27.6", perfSys)
	}
}
