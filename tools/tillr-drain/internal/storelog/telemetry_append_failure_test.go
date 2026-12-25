package storelog

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/mschulkind-oss/tillr/store"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
)

// sampleInsertAttempts counts every firing of the sample-insert trigger in this
// process. A trigger-side counter table would roll back with the failed append
// transaction, so the count lives in a process-wide function the trigger calls.
var sampleInsertAttempts atomic.Int64

var registerAttemptCounter = sync.OnceValue(func() error {
	return sqlite.RegisterScalarFunction("storelog_test_count_insert_attempt", 0,
		func(_ *sqlite.FunctionContext, _ []driver.Value) (driver.Value, error) {
			sampleInsertAttempts.Add(1)
			return int64(1), nil
		})
})

// injectAppendFailure creates telemetry.db beside statePath, then installs a
// trigger that counts and rejects every sample insert.
func injectAppendFailure(t *testing.T, ctx context.Context, statePath string) {
	t.Helper()
	if err := registerAttemptCounter(); err != nil {
		t.Fatal(err)
	}
	sampleInsertAttempts.Store(0)
	db, err := telemetrydb.Open(ctx, telemetrydb.SiblingPath(statePath))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("sqlite", "file:"+telemetrydb.SiblingPath(statePath))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `CREATE TRIGGER fail_sample_insert BEFORE INSERT ON telemetry_samples BEGIN SELECT storelog_test_count_insert_attempt(); SELECT RAISE(ABORT, 'injected append failure'); END`); err != nil {
		t.Fatal(err)
	}
}

// TestBusyTelemetryAppendFailureIsReportedAndNotRetried: the sampler surfaces the
// append failure to its caller on the first failing sample and stops, rather than
// retrying into the write path.
// tillr:serial counts firings of the process-wide sampleInsertAttempts counter, which the
// sibling append-failure test also resets and increments.
func TestBusyTelemetryAppendFailureIsReportedAndNotRetried(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), "state.db")
	injectAppendFailure(t, ctx, statePath)
	pending := []StoreBusyFact{
		{Operation: "write", WaitedMS: 1, At: time.Now().UTC().Format(time.RFC3339Nano)},
		{Operation: "write", WaitedMS: 2, At: time.Now().UTC().Format(time.RFC3339Nano)},
	}
	err := AppendBusyTelemetry(ctx, statePath, "loop", pending, time.Now().UTC())
	if err == nil || !strings.Contains(err.Error(), "injected append failure") {
		t.Fatalf("AppendBusyTelemetry error = %v; want the injected append failure reported", err)
	}
	if n := sampleInsertAttempts.Load(); n != 1 {
		t.Fatalf("sample insert attempts = %d; want exactly 1 (stop on first failure, no retry)", n)
	}
}

// TestBusyWriteContinuesAfterTelemetryAppendFailure: a committed state.db write
// with a failing telemetry append still returns nil, so the operational loop continues.
// tillr:serial asserts an exact count on the process-wide sampleInsertAttempts counter, which
// the sibling append-failure test also resets and increments.
func TestBusyWriteContinuesAfterTelemetryAppendFailure(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, statePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	injectAppendFailure(t, ctx, statePath)
	pending := []StoreBusyFact{{Operation: "write", WaitedMS: 3, At: time.Now().UTC().Format(time.RFC3339Nano)}}
	restored := false
	var reported []string
	err = WriteTxWithBusyFacts(ctx, s,
		func() []StoreBusyFact { return pending },
		func([]StoreBusyFact) { restored = true },
		func() string { return "loop" },
		time.Now,
		func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) },
		func(*store.Tx) error { return nil },
	)
	if err != nil {
		t.Fatalf("WriteTxWithBusyFacts returned %v; telemetry failure must not fail the loop", err)
	}
	if restored {
		t.Fatalf("pending facts restored after a committed write; they must be dropped, not retried")
	}
	if len(reported) != 1 || !strings.Contains(reported[0], "injected append failure") {
		t.Fatalf("production path reported %q; want one diagnostic carrying the injected append failure", reported)
	}
	if n := sampleInsertAttempts.Load(); n != 1 {
		t.Fatalf("sample insert attempts = %d; want 1 with no retry", n)
	}
}
