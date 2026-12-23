package upkeep

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
)

// tableExists reports whether table is present in the SQLite file at path.
func tableExists(t *testing.T, path, table string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// TestTelemetryWritesNeverTouchStateDB enforces the no-cross-database invariant:
// Tier-2 samples land only in telemetry.db, and state.db never gains a telemetry table.
func TestTelemetryWritesNeverTouchStateDB(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	m, err := OpenTelemetry(ctx, statePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := telemetrydb.AppendSample(ctx, statePath, telemetrydb.Sample{TS: time.Now().UnixMilli(), Kind: "drain.loop-pass"}); err != nil {
		t.Fatal(err)
	}
	if tableExists(t, statePath, "telemetry_samples") {
		t.Fatalf("telemetry_samples leaked into state.db")
	}
	if !tableExists(t, TelemetryPath(statePath), "telemetry_samples") {
		t.Fatalf("telemetry_samples missing from telemetry.db")
	}
}

// TestTelemetryOpenFailureIsReportedNotFatal covers the open/write failure path:
// AppendSample reports an error to its caller, and upkeep drops it with a diagnostic.
func TestTelemetryOpenFailureIsReportedNotFatal(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.db")
	// A directory at the telemetry path makes telemetry.db unopenable.
	if err := mkdirAll(TelemetryPath(statePath)); err != nil {
		t.Fatal(err)
	}
	if _, err := telemetrydb.AppendSample(ctx, statePath, telemetrydb.Sample{TS: time.Now().UnixMilli(), Kind: "drain.loop-pass"}); err == nil {
		t.Fatalf("AppendSample into an unopenable telemetry.db returned nil error")
	}
	var report strings.Builder
	m := &Telemetry{
		path:    TelemetryPath(statePath),
		now:     time.Now,
		reportf: func(format string, args ...any) { _, _ = report.WriteString(format) },
	}
	if err := m.Check(ctx); err != nil {
		t.Fatalf("Check error = %v; failure must be dropped", err)
	}
	if !strings.Contains(report.String(), "telemetry rollup upkeep failed") {
		t.Fatalf("no diagnostic reported: %q", report.String())
	}
}

func mkdirAll(path string) error { return os.MkdirAll(path, 0o755) }

// TestTelemetryAppendSucceedsWhileStateWriteTxHeld holds an uncommitted write
// transaction on state.db and proves the Tier-2 append neither waits on nor
// touches it: the sample lands in telemetry.db while state.db's writer lock is held.
func TestTelemetryAppendSucceedsWhileStateWriteTxHeld(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	m, err := OpenTelemetry(ctx, statePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	stateDB, err := sql.Open("sqlite", "file:"+statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()
	conn, err := stateDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatalf("hold state.db write lock: %v", err)
	}
	const kind = "drain.loop-pass"
	if _, err := telemetrydb.AppendSample(ctx, statePath, telemetrydb.Sample{TS: time.Now().UnixMilli(), Kind: kind}); err != nil {
		_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		t.Fatalf("Tier-2 append blocked or failed while state.db write tx held: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatalf("rollback state.db tx: %v", err)
	}
	var n int
	ro, err := sql.Open("sqlite", "file:"+TelemetryPath(statePath)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.QueryRow(`SELECT COUNT(*) FROM telemetry_samples WHERE kind = ?`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("telemetry.db rows for %s = %d, want 1", kind, n)
	}
}
