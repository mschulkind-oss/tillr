package telemetrydb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestRingBufferPruningBoundsRowsAndAge(t *testing.T) {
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

	// Insert 60 samples spaced 1 minute apart; automatic prune runs every 10 appends.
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
	if len(samples) != 25 {
		t.Fatalf("after 60 appends with MaxRows=25, PruneEvery=10: got %d rows, want 25", len(samples))
	}
	// Oldest surviving row should be seq 36 (the 36th of 60, 1-indexed).
	if samples[0].Seq != 36 || samples[len(samples)-1].Seq != 60 {
		t.Fatalf("surviving seq range = [%d..%d], want [36..60]", samples[0].Seq, samples[len(samples)-1].Seq)
	}

	// Age-based pruning: advance now past 24h + 45m so rows before +45m are pruned.
	deleted, err := db.Prune(ctx, base.Add(24*time.Hour+45*time.Minute))
	if err != nil {
		t.Fatalf("Prune by age: %v", err)
	}
	if deleted != 10 {
		t.Fatalf("age prune deleted = %d, want 10 (seqs 36..45)", deleted)
	}
	remaining, err := r.Count(ctx, "")
	if err != nil || remaining != 15 {
		t.Fatalf("remaining after age prune = (%d, %v), want 15", remaining, err)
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
