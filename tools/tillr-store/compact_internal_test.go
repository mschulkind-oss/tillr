package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/telemetry"
)

func TestCompactTelemetryDBIdempotentWithFixedNow(t *testing.T) {
	ctx := context.Background()
	telemetryPath := filepath.Join(t.TempDir(), "telemetry.db")
	tdb, err := telemetry.Open(ctx, telemetryPath)
	if err != nil {
		t.Fatalf("opening telemetry.db: %v", err)
	}

	// Fixed Now inside :00-:09 at UTC midnight to prove boundary determinism.
	fixedNow := time.Date(2026, 5, 2, 0, 5, 0, 0, time.UTC)
	agedBase := fixedNow.Add(-48 * time.Hour).Truncate(time.Hour)
	recentTS := fixedNow.Add(-10 * time.Minute)
	err = telemetry.Append(ctx, tdb, []telemetry.Sample{
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: agedBase.Add(1 * time.Minute).UnixMilli(), Value: 100},
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: agedBase.Add(2 * time.Minute).UnixMilli(), Value: 200},
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: recentTS.UnixMilli(), Value: 50},
	})
	if err != nil {
		_ = tdb.Close()
		t.Fatalf("appending telemetry samples: %v", err)
	}
	if err := tdb.Close(); err != nil {
		t.Fatalf("closing telemetry.db: %v", err)
	}

	opt := telemetryCompactOptions{
		RawHours:     24,
		Rollup5mDays: 7,
		Rollup1hDays: 30,
		Now:          fixedNow,
	}
	rep1, err := compactTelemetryDB(ctx, telemetryPath, opt)
	if err != nil {
		t.Fatalf("first compactTelemetryDB: %v", err)
	}
	if !rep1.Present || rep1.RolledUp == 0 || rep1.PrunedRaw != 2 {
		t.Fatalf("unexpected first compactTelemetryDB report: %+v", rep1)
	}

	rep2, err := compactTelemetryDB(ctx, telemetryPath, opt)
	if err != nil {
		t.Fatalf("second compactTelemetryDB: %v", err)
	}
	if !rep2.Present || rep2.RolledUp != 0 || rep2.PrunedRaw != 0 || rep2.Pruned5m != 0 || rep2.Pruned1h != 0 {
		t.Fatalf("expected zero counts on idempotent second compactTelemetryDB run, got %+v", rep2)
	}
}
