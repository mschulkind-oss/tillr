package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/pprofsock"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
)

func TestBuildPerfReportReadsCaptureAndTelemetry(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, ".tillr", "state.db")
	profilesDir := filepath.Join(dir, ".tillr", "loop", "profiles")
	captureDir := filepath.Join(profilesDir, "20261231T210000Z-cpu")
	if err := os.MkdirAll(captureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Staging directory must be ignored.
	if err := os.MkdirAll(filepath.Join(profilesDir, ".staging-20261231T220000Z-cpu"), 0o755); err != nil {
		t.Fatal(err)
	}

	meta := pprofsock.CaptureMeta{
		Trigger:   "cpu",
		Timestamp: "2026-12-31T21:00:00Z",
		Sample: pprofsock.Sample{
			CPUPercent:    262.4,
			AllocMBPerSec: 151.6,
			HeapBytes:     128 << 20,
			RSSBytes:      512 << 20,
			Goroutines:    42,
			WALBytes:      16 << 20,
		},
	}
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(captureDir, "metrics.json"), rawMeta, 0o644); err != nil {
		t.Fatal(err)
	}

	breach := pprofsock.PressureBreach{
		Level:               "warn",
		Event:               "perf.pressure.breach",
		Timestamp:           "2026-12-31T21:05:00Z",
		ConsecutiveCaptures: 4,
		ProfileDirectory:    profilesDir,
		CPUPct:              300.0,
		AllocMBPerSec:       160.0,
	}
	rawBreach, err := json.Marshal(breach)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profilesDir, "active-pressure.json"), rawBreach, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := telemetrydb.AppendSample(context.Background(), storePath, telemetrydb.Sample{
		TS:         time.Date(2026, 12, 31, 21, 1, 0, 0, time.UTC).UnixMilli(),
		Kind:       "drain.pass-step-slow",
		ObjectType: "drain",
		ObjectID:   "loop",
		Payload:    []byte(`{"step":"plan","duration_ms":39000}`),
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := buildPerfReport(context.Background(), dir, storePath, profilesDir)
	if err != nil {
		t.Fatalf("buildPerfReport: %v", err)
	}
	if rep.CaptureDir != captureDir {
		t.Fatalf("CaptureDir = %q, want %q", rep.CaptureDir, captureDir)
	}
	if rep.Metrics == nil || rep.Metrics.CPUPercent != 262.4 {
		t.Fatalf("Metrics = %+v, want cpu 262.4", rep.Metrics)
	}
	if rep.ActivePressure == nil || rep.ActivePressure.ConsecutiveCaptures != 4 {
		t.Fatalf("ActivePressure = %+v, want 4 consecutive captures", rep.ActivePressure)
	}
	if len(rep.SlowPassSteps) != 1 || rep.SlowPassSteps[0].Step != "plan" || rep.SlowPassSteps[0].DurationMS != 39000 {
		t.Fatalf("SlowPassSteps = %+v, want plan 39000ms", rep.SlowPassSteps)
	}

	md := formatPerfReportMarkdown(rep)
	for _, want := range []string{"CPU 262.4%", "Alloc 151.6 MB/s", "20261231T210000Z-cpu", "plan", "39000"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown missing %q:\n%s", want, md)
		}
	}
}
