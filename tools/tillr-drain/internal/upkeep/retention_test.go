package upkeep

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
)

func TestDefaultRetentionMatchesDocumentedWindows(t *testing.T) {
	got := DefaultRetention()
	if got.Raw != 24*time.Hour || got.Rollup5m != 14*24*time.Hour || got.Rollup1h != 90*24*time.Hour || got.MaxRows != 50_000 {
		t.Fatalf("DefaultRetention() = %+v", got)
	}
}

func TestOpenTelemetryWithRetentionFillsZeroFieldsWithDefaults(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	m, err := OpenTelemetryWithRetention(ctx, statePath, Retention{Raw: time.Hour}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	want := Retention{Raw: time.Hour, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour, MaxRows: 50_000}
	if m.retention != want {
		t.Fatalf("retention = %+v, want %+v", m.retention, want)
	}
}

func TestRowCountAndAgeTriggersUseConfiguredRetention(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	m, err := OpenTelemetryWithRetention(ctx, statePath, Retention{Raw: 2 * time.Hour, MaxRows: 3}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.now = func() time.Time { return now }

	// Baseline: the first check compacts unconditionally and records lastCompact.
	if err := m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	base := m.lastCompact
	if base.IsZero() {
		t.Fatalf("baseline check did not record a compaction")
	}

	// Three fresh rows (MaxRows=3, not exceeded) within the safety window: no compaction.
	for i := 0; i < 3; i++ {
		if _, err := telemetrydb.AppendSample(ctx, statePath, telemetrydb.Sample{TS: now.UnixMilli(), Kind: "drain.loop-pass"}); err != nil {
			t.Fatal(err)
		}
	}
	m.now = func() time.Time { return now.Add(time.Minute) }
	if err := m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if !m.lastCompact.Equal(base) {
		t.Fatalf("compacted at count=3 with MaxRows=3 and fresh samples")
	}

	// A fourth row exceeds MaxRows and must trigger compaction after the safety window.
	if _, err := telemetrydb.AppendSample(ctx, statePath, telemetrydb.Sample{TS: now.UnixMilli(), Kind: "drain.loop-pass"}); err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return now.Add(2*SafetyCheck + 2*time.Minute) }
	m.lastCheck = time.Time{}
	if err := m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if m.lastCompact.Equal(base) {
		t.Fatalf("row-count trigger did not compact at count=4 > MaxRows=3")
	}

	// Age trigger: samples are older than the configured 2h raw window.
	prev := m.lastCompact
	m.retention.MaxRows = 1_000
	m.now = func() time.Time { return now.Add(3 * time.Hour) }
	m.lastCheck = time.Time{}
	if err := m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if m.lastCompact.Equal(prev) {
		t.Fatalf("age trigger did not compact with Raw=2h and samples 3h old")
	}
}
