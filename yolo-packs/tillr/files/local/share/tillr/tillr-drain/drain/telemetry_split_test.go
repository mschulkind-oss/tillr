package drain

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHighFrequencyHeartbeatsRouteToTelemetryDBNotStateDB(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Steps = &recordingSteps{}
	l.sessionID = "session-wal-split"
	l.sessionInitialized = true
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	fakeProc := filepath.Join(t.TempDir(), "proc")
	if err := os.MkdirAll(fakeProc, 0o755); err != nil {
		t.Fatal(err)
	}
	l.procRoot = fakeProc
	l.selfPID = 1001
	writeFakeProcEntry(t, fakeProc, 1001, "tillr-drain", "R", 100, 20, 5000, "/usr/local/bin/tillr-drain", "loop")
	if err := os.WriteFile(filepath.Join(fakeProc, "stat"), []byte("cpu  100 0 50 200 50 0 0 0 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeTmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.MkdirAll(filepath.Join(fakeTmp, "run-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeTmp, "run-1", "blob.bin"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	l.cfg.TmpUsagePath = fakeTmp
	l.cfg.TmpUsageStatfs = func(string) (TmpStatfs, error) {
		return TmpStatfs{FSType: "tmpfs", FSUsedBytes: 1 << 20, FSTotalBytes: 4 << 30}, nil
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	l.cfg.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	setNow := func(next time.Time) {
		mu.Lock()
		now = next
		mu.Unlock()
	}

	// At t0, prime the heartbeat baselines and record a loop pass.
	l.primeProcessCPU()
	if err := l.runPasses(ctx, &LoopResult{}); err != nil {
		t.Fatalf("first runPasses: %v", err)
	}

	// At t0 + 1m, record a second pass and a due heartbeat sample.
	setNow(now.Add(time.Minute))
	writeFakeProcEntry(t, fakeProc, 1001, "tillr-drain", "R", 400, 80, 5000, "/usr/local/bin/tillr-drain", "loop")
	if err := os.WriteFile(filepath.Join(fakeProc, "stat"), []byte("cpu  300 0 100 300 100 0 0 0 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := l.runPasses(ctx, &LoopResult{}); err != nil {
		t.Fatalf("second runPasses: %v", err)
	}
	l.recordProcessCPUSync(ctx)

	// Verify all three heartbeat kinds landed in sibling telemetry.db.
	tr, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(f.storePath))
	if err != nil {
		t.Fatalf("OpenRead telemetry.db: %v", err)
	}
	defer tr.Close()

	passCount, err := tr.Count(ctx, LoopPassKind)
	if err != nil || passCount != 2 {
		t.Fatalf("telemetry.db %s count = (%d, %v), want 2", LoopPassKind, passCount, err)
	}
	cpuCount, err := tr.Count(ctx, ProcessCPUKind)
	if err != nil || cpuCount != 1 {
		t.Fatalf("telemetry.db %s count = (%d, %v), want 1", ProcessCPUKind, cpuCount, err)
	}
	sysCPUCount, err := tr.Count(ctx, SystemCPUKind)
	if err != nil || sysCPUCount != 1 {
		t.Fatalf("telemetry.db %s count = (%d, %v), want 1", SystemCPUKind, sysCPUCount, err)
	}
	tmpCount, err := tr.Count(ctx, TmpUsageKind)
	if err != nil || tmpCount != 1 {
		t.Fatalf("telemetry.db %s count = (%d, %v), want 1", TmpUsageKind, tmpCount, err)
	}

	// Verify ZERO rows of these high-frequency kinds were appended to state.db's events table.
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatalf("OpenRead state.db: %v", err)
	}
	defer s.Close()
	var stateTelemetryRows int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(
			`SELECT COUNT(*) FROM events WHERE kind IN (?, ?, ?, ?)`,
			LoopPassKind, ProcessCPUKind, SystemCPUKind, TmpUsageKind,
		).Scan(&stateTelemetryRows)
	}); err != nil {
		t.Fatalf("query state.db events: %v", err)
	}
	if stateTelemetryRows != 0 {
		t.Fatalf("state.db events table has %d heartbeat rows, want 0", stateTelemetryRows)
	}
}
