package upkeep

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/telemetry"
)

func TestOpenTelemetryOwnsSeparateDatabaseAndRollsExpiredSamples(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		t.Fatal(err)
	}
	manager, err := OpenTelemetry(ctx, statePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if !Exists(statePath) {
		t.Fatal("OpenTelemetry did not create telemetry.db")
	}
	if manager.owner == nil || manager.owner.LockError() != nil {
		t.Fatalf("telemetry checkpoint owner = %#v", manager.owner)
	}

	db, err := telemetry.Open(ctx, manager.path)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-48 * time.Hour).Truncate(5 * time.Minute)
	if err := telemetry.Append(ctx, db, []telemetry.Sample{{
		Kind: "drain.process-cpu", SubjectKey: "drain-loop", TSMillis: old.UnixMilli(), Value: 12, Payload: `{"cpu_percent":12}`,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := manager.Check(ctx); err != nil {
		t.Fatal(err)
	}
	readDB, err := sql.Open("sqlite", "file:"+manager.path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer readDB.Close()
	var raw, rollups int
	if err := readDB.QueryRow(`SELECT COUNT(*) FROM telemetry_samples`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := readDB.QueryRow(`SELECT COUNT(*) FROM telemetry_rollups WHERE kind='drain.process-cpu'`).Scan(&rollups); err != nil {
		t.Fatal(err)
	}
	if raw != 0 || rollups == 0 {
		t.Fatalf("after upkeep raw=%d rollups=%d; want pruned raw and committed rollup", raw, rollups)
	}
}

func TestTelemetryCheckpointRunsWhileOwnerIsOpen(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), ".tillr", "state.db")
	manager, err := OpenTelemetry(ctx, statePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	db, err := telemetry.Open(ctx, manager.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := telemetry.Append(ctx, db, []telemetry.Sample{{Kind: "drain.capacity", SubjectKey: "drain-loop", TSMillis: time.Now().UnixMilli(), Value: 2}}); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	immutable, err := sql.Open("sqlite", "file:"+manager.path+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	var before int
	if err := immutable.QueryRow(`SELECT COUNT(*) FROM telemetry_samples`).Scan(&before); err != nil {
		_ = immutable.Close()
		t.Fatal(err)
	}
	if err := immutable.Close(); err != nil {
		t.Fatal(err)
	}
	if before != 0 {
		t.Fatalf("telemetry WAL was already checkpointed while owner was open: %d main-db rows", before)
	}

	if err := manager.CheckpointIfDue(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("CheckpointIfDue: %v", err)
	}
	immutable, err = sql.Open("sqlite", "file:"+manager.path+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer immutable.Close()
	var after int
	if err := immutable.QueryRow(`SELECT COUNT(*) FROM telemetry_samples`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != 1 {
		t.Fatalf("owner checkpoint copied %d rows into telemetry.db, want 1", after)
	}
}

func TestTelemetryUpkeepFailureLogsAndDropsWithoutError(t *testing.T) {
	var report strings.Builder
	manager := &Telemetry{
		path:    filepath.Join(t.TempDir(), "not-a-database"),
		now:     time.Now,
		reportf: func(format string, args ...any) { _, _ = report.WriteString(format) },
	}
	if err := os.Mkdir(manager.path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := manager.Check(context.Background()); err != nil {
		t.Fatalf("Check error = %v; telemetry upkeep failure must be dropped", err)
	}
	if !strings.Contains(report.String(), "telemetry rollup upkeep failed") {
		t.Fatalf("failure report = %q", report.String())
	}
}

func TestTelemetryThresholdsMatchSlicePlan(t *testing.T) {
	if RawRetention != 24*time.Hour || MaxRawRows != 50_000 || SafetyCheck != 15*time.Minute {
		t.Fatalf("thresholds = (%s, %d, %s)", RawRetention, MaxRawRows, SafetyCheck)
	}
}
