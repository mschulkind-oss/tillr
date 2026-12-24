package telemetrydb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestOpenPragmasAndMissingReadOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)

	// Missing telemetry.db on OpenRead returns empty results without creating any file.
	r, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("OpenRead missing: %v", err)
	}
	if got, err := r.ReadByKind(ctx, "drain.loop-pass"); err != nil || len(got) != 0 {
		t.Fatalf("ReadByKind missing = (%v, %v), want empty nil", got, err)
	}
	if got, err := r.ReadWindow(ctx, 0, time.Now().UnixMilli(), "drain.loop-pass"); err != nil || len(got) != 0 {
		t.Fatalf("ReadWindow missing = (%v, %v), want empty nil", got, err)
	}
	if n, err := r.Count(ctx, ""); err != nil || n != 0 {
		t.Fatalf("Count missing = (%d, %v), want (0, nil)", n, err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close missing reader: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("OpenRead created %s unexpectedly (stat err=%v)", path, err)
	}

	// Open writable DB and verify WAL, synchronous=NORMAL (1), busy_timeout=5000.
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	var mode string
	if err := db.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	var syncMode int
	if err := db.db.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&syncMode); err != nil {
		t.Fatal(err)
	}
	if syncMode != 1 {
		t.Fatalf("synchronous = %d, want 1 (NORMAL)", syncMode)
	}
	var busyMS int
	if err := db.db.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busyMS); err != nil {
		t.Fatal(err)
	}
	if busyMS != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", busyMS)
	}
}

func TestAppendReadAndWindowFiltering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), "state.db")
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	seq1, err := AppendSample(ctx, statePath, Sample{
		TS:         t0.UnixMilli(),
		Kind:       "drain.loop-pass",
		ObjectType: "session",
		ObjectID:   "sess-1",
		Payload:    []byte(`{"wall_ms":12}`),
	})
	if err != nil || seq1 != 1 {
		t.Fatalf("first AppendSample = (%d, %v), want (1, nil)", seq1, err)
	}
	seq2, err := AppendSample(ctx, statePath, Sample{
		TS:         t0.Add(time.Minute).UnixMilli(),
		Kind:       "drain.process-cpu",
		ObjectType: "session",
		ObjectID:   "sess-1",
		Payload:    []byte(`{"self_cpu_percent":4}`),
	})
	if err != nil || seq2 != 2 {
		t.Fatalf("second AppendSample = (%d, %v), want (2, nil)", seq2, err)
	}
	seq3, err := AppendSample(ctx, statePath, Sample{
		TS:         t0.Add(2 * time.Minute).UnixMilli(),
		Kind:       "drain.tmp-usage",
		ObjectType: "session",
		ObjectID:   "sess-1",
		Payload:    []byte(`{"tmp_used_bytes":4096}`),
	})
	if err != nil || seq3 != 3 {
		t.Fatalf("third AppendSample = (%d, %v), want (3, nil)", seq3, err)
	}

	r, err := OpenRead(ctx, SiblingPath(statePath))
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer r.Close()

	passSamples, err := r.ReadByKind(ctx, "drain.loop-pass")
	if err != nil || len(passSamples) != 1 {
		t.Fatalf("ReadByKind(loop-pass) = (%+v, %v), want 1 sample", passSamples, err)
	}
	if passSamples[0].ObjectID != "sess-1" || passSamples[0].SubjectKey != "sess-1" || string(passSamples[0].Payload) != `{"wall_ms":12}` {
		t.Fatalf("unexpected sample: %+v", passSamples[0])
	}

	win, err := r.ReadWindow(ctx, t0.Add(30*time.Second).UnixMilli(), t0.Add(2*time.Minute).UnixMilli(), "drain.process-cpu", "drain.tmp-usage")
	if err != nil || len(win) != 2 {
		t.Fatalf("ReadWindow = (%d samples, %v), want 2", len(win), err)
	}
	if win[0].Kind != "drain.process-cpu" || win[1].Kind != "drain.tmp-usage" {
		t.Fatalf("unexpected window kinds: %+v", win)
	}

	total, err := r.Count(ctx, "")
	if err != nil || total != 3 {
		t.Fatalf("Count('') = (%d, %v), want 3", total, err)
	}
	cpuCount, err := r.Count(ctx, "drain.process-cpu")
	if err != nil || cpuCount != 1 {
		t.Fatalf("Count(process-cpu) = (%d, %v), want 1", cpuCount, err)
	}
}

func TestReaderReadsUnmigratedLegacySchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(`CREATE TABLE telemetry_samples (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  ts INTEGER NOT NULL,
  kind TEXT NOT NULL,
  object_type TEXT NOT NULL DEFAULT '',
  object_id TEXT NOT NULL DEFAULT '',
  subject_key TEXT NOT NULL DEFAULT '',
  payload TEXT NOT NULL DEFAULT '{}'
);
INSERT INTO telemetry_samples (ts, kind, object_type, object_id, subject_key, payload)
VALUES (1700000000123, 'drain.capacity', 'session', 'sess-1', 'drain-loop', '{"lane_cap":2}')`)
	if err != nil {
		_ = legacy.Close()
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	r, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("OpenRead legacy: %v", err)
	}
	defer r.Close()
	byKind, err := r.ReadByKind(ctx, "drain.capacity")
	if err != nil || len(byKind) != 1 {
		t.Fatalf("ReadByKind legacy = (%+v, %v), want one sample", byKind, err)
	}
	if byKind[0].Seq != 1 || byKind[0].TS != 1700000000123 || byKind[0].ObjectID != "sess-1" {
		t.Fatalf("ReadByKind legacy sample = %+v", byKind[0])
	}
	window, err := r.ReadWindow(ctx, 1700000000000, 1700000001000, "drain.capacity")
	if err != nil || len(window) != 1 {
		t.Fatalf("ReadWindow legacy = (%+v, %v), want one sample", window, err)
	}
	latest, ok, err := r.Latest(ctx, "drain.capacity")
	if err != nil || !ok || latest.Seq != 1 || latest.TS != 1700000000123 {
		t.Fatalf("Latest legacy = (%+v, %v, %v), want seq 1", latest, ok, err)
	}
}

func TestReaderHandlesSliceOneSchemaWithoutCompatColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE telemetry_samples (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL,
  subject_key TEXT NOT NULL DEFAULT '',
  ts_ms INTEGER NOT NULL,
  value REAL NOT NULL DEFAULT 0,
  is_error INTEGER NOT NULL DEFAULT 0,
  payload TEXT NOT NULL DEFAULT '{}'
);
INSERT INTO telemetry_samples (kind, subject_key, ts_ms, payload)
VALUES ('drain.fast-gate-timing', 'run-1', 1700000000123, '{"wall_ms":42}')`)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	r, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("OpenRead slice-one schema: %v", err)
	}
	defer r.Close()
	for name, read := range map[string]func() ([]Sample, error){
		"kind":   func() ([]Sample, error) { return r.ReadByKind(ctx, "drain.fast-gate-timing") },
		"window": func() ([]Sample, error) { return r.ReadWindow(ctx, 1700000000000, 1700000001000) },
		"latest": func() ([]Sample, error) {
			s, ok, err := r.Latest(ctx, "drain.fast-gate-timing")
			if !ok {
				return nil, err
			}
			return []Sample{s}, err
		},
	} {
		samples, err := read()
		if err != nil || len(samples) != 1 {
			t.Fatalf("%s = (%+v, %v), want one sample", name, samples, err)
		}
		if samples[0].Seq != 1 || samples[0].TS != 1700000000123 || samples[0].ObjectType != "" || samples[0].ObjectID != "" {
			t.Fatalf("%s sample = %+v", name, samples[0])
		}
	}
}

func TestRollupPruningKeepsRawRowsUntilCovered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	db, err := Open(ctx, path,
		WithMaxRows(25),
		WithMaxAge(24*time.Hour),
		WithPruneEvery(10),
	)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	// Insert samples across complete buckets. Appends never delete raw rows before rollup.
	for i := 0; i < 60; i++ {
		_, err := db.Append(ctx, Sample{
			TS:         base.Add(time.Duration(i) * time.Minute).UnixMilli(),
			Kind:       "drain.loop-pass",
			ObjectType: "session",
			ObjectID:   "sess-prune",
			Payload:    []byte(fmt.Sprintf(`{"n":%d}`, i)),
		})
		if err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}

	r, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer r.Close()

	samples, err := r.ReadByKind(ctx, "drain.loop-pass")
	if err != nil {
		t.Fatalf("ReadByKind: %v", err)
	}
	if len(samples) != 60 {
		t.Fatalf("after 60 appends before compaction: got %d rows, want 60", len(samples))
	}
	if samples[0].Seq != 1 || samples[len(samples)-1].Seq != 60 {
		t.Fatalf("pre-compaction seq range = [%d..%d], want [1..60]", samples[0].Seq, samples[len(samples)-1].Seq)
	}

	// Expired raw data is pruned only after its covering rollup is committed.
	deleted, err := db.Prune(ctx, base.Add(24*time.Hour+45*time.Minute))
	if err != nil {
		t.Fatalf("Prune by age: %v", err)
	}
	if deleted < 45 {
		t.Fatalf("age prune deleted = %d, want at least 45 expired raw rows", deleted)
	}
	remaining, err := r.Count(ctx, "")
	if err != nil || remaining != 15 {
		t.Fatalf("remaining after age prune = (%d, %v), want 15", remaining, err)
	}
	var rollups int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM telemetry_rollups WHERE bucket='5m'`).Scan(&rollups); err != nil || rollups == 0 {
		t.Fatalf("covering rollups = (%d, %v), want at least one", rollups, err)
	}
}

func TestConcurrentQueryOnlyReadersDoNotBlockWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	db, err := Open(ctx, path, WithMaxRows(1000), WithPruneEvery(50))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	// Seed one row so the WAL is initialized before readers attach.
	if _, err := db.Append(ctx, Sample{
		TS:      base.UnixMilli(),
		Kind:    "drain.loop-pass",
		Payload: []byte(`{"seed":true}`),
	}); err != nil {
		t.Fatalf("seed Append: %v", err)
	}

	// Verify read-only reader rejects mutations (PRAGMA query_only = ON).
	roCheck, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if _, err := roCheck.db.ExecContext(ctx, `INSERT INTO telemetry_samples (ts, kind, payload) VALUES (1, 'x', '{}')`); err == nil {
		roCheck.Close()
		t.Fatal("expected PRAGMA query_only = ON reader to reject INSERT, but it succeeded")
	}
	roCheck.Close()

	const (
		numReaders = 4
		numWrites  = 150
	)
	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup
	readerErrs := make(chan error, numReaders)

	for i := 0; i < numReaders; i++ {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			r, err := OpenRead(ctx, path)
			if err != nil {
				readerErrs <- err
				return
			}
			defer r.Close()
			for {
				select {
				case <-stopReaders:
					return
				default:
					if _, err := r.ReadWindow(ctx, base.UnixMilli(), base.Add(time.Hour).UnixMilli(), "drain.loop-pass"); err != nil {
						readerErrs <- err
						return
					}
				}
			}
		}()
	}

	for i := 1; i <= numWrites; i++ {
		if _, err := db.Append(ctx, Sample{
			TS:      base.Add(time.Duration(i) * time.Second).UnixMilli(),
			Kind:    "drain.loop-pass",
			Payload: []byte(fmt.Sprintf(`{"i":%d}`, i)),
		}); err != nil {
			close(stopReaders)
			readerWG.Wait()
			t.Fatalf("writer Append %d failed under concurrent readers: %v", i, err)
		}
	}

	close(stopReaders)
	readerWG.Wait()
	close(readerErrs)
	for err := range readerErrs {
		t.Fatalf("concurrent reader error: %v", err)
	}

	r, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("final OpenRead: %v", err)
	}
	defer r.Close()
	got, err := r.Count(ctx, "drain.loop-pass")
	if err != nil || got != numWrites+1 {
		t.Fatalf("final Count = (%d, %v), want %d", got, err, numWrites+1)
	}
}

func TestSiblingPathTier2StoragePrecedence(t *testing.T) {
	root := t.TempDir()
	statePath := filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[storage]\nscratch_dir = \"scratch\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_SCRATCH_DIR", "")
	path := SiblingPath(statePath)
	want := filepath.Join(root, "scratch", settings.RepoStorageScope(root), FileName)
	if path != want {
		t.Fatalf("SiblingPath = %q, want %q", path, want)
	}
	envScratch := t.TempDir()
	t.Setenv("TILLR_SCRATCH_DIR", envScratch)
	want = filepath.Join(envScratch, settings.RepoStorageScope(root), FileName)
	if got := SiblingPath(statePath); got != want {
		t.Fatalf("env SiblingPath = %q, want %q", got, want)
	}
}

func TestOpenAndReadRelativePath(t *testing.T) {
	ctx := context.Background()
	t.Chdir(t.TempDir())

	relPath := filepath.Join(".tillr", FileName)
	db, err := Open(ctx, relPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", relPath, err)
	}
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if _, err := db.Append(ctx, Sample{
		TS:      t0.UnixMilli(),
		Kind:    "drain.loop-pass",
		Payload: []byte(`{"wall_ms":7}`),
	}); err != nil {
		db.Close()
		t.Fatalf("Append(%q): %v", relPath, err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	r, err := OpenRead(ctx, relPath)
	if err != nil {
		t.Fatalf("OpenRead(%q): %v", relPath, err)
	}
	defer r.Close()
	got, err := r.ReadByKind(ctx, "drain.loop-pass")
	if err != nil {
		t.Fatalf("ReadByKind(%q): %v", relPath, err)
	}
	if len(got) != 1 {
		t.Fatalf("ReadByKind(%q) = %d rows, want 1", relPath, len(got))
	}
}

func TestLatestReturnsNewestSampleOfKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)

	missing, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("OpenRead missing: %v", err)
	}
	if _, ok, err := missing.Latest(ctx, "drain.capacity"); err != nil || ok {
		t.Fatalf("Latest missing = (ok=%v, %v), want (false, nil)", ok, err)
	}

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	if _, err := db.Append(ctx, Sample{Kind: "drain.capacity", TS: 1, Payload: []byte(`{"lane_cap":1}`)}); err != nil {
		t.Fatalf("Append first: %v", err)
	}
	if _, err := db.Append(ctx, Sample{Kind: "drain.capacity", TS: 2, Payload: []byte(`{"lane_cap":2}`)}); err != nil {
		t.Fatalf("Append second: %v", err)
	}
	if _, err := db.Append(ctx, Sample{Kind: "drain.loop-pass", TS: 3, Payload: []byte(`{}`)}); err != nil {
		t.Fatalf("Append other kind: %v", err)
	}

	r, err := OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer r.Close()
	got, ok, err := r.Latest(ctx, "drain.capacity")
	if err != nil || !ok || string(got.Payload) != `{"lane_cap":2}` {
		t.Fatalf("Latest = (%q, ok=%v, %v), want newest drain.capacity payload", got.Payload, ok, err)
	}
	if _, ok, err := r.Latest(ctx, "drain.slot-idle"); err != nil || ok {
		t.Fatalf("Latest absent kind = (ok=%v, %v), want (false, nil)", ok, err)
	}
}
