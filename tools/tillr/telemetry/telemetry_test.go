package telemetry

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func openTestDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".tillr", "telemetry.db")
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, path
}

func TestReduceComputesNearestRankStatistics(t *testing.T) {
	t.Parallel()
	var samples []Sample
	for i := 1; i <= 10; i++ {
		samples = append(samples, Sample{Kind: "drain.process-cpu", Value: float64(i), IsError: i%5 == 0, Payload: fmt.Sprintf("p%d", i)})
	}
	got := Reduce(samples)
	if got.Count != 10 || got.Min != 1 || got.Max != 10 || got.Sum != 55 {
		t.Fatalf("Reduce = %+v, want count 10 min 1 max 10 sum 55", got)
	}
	if got.P50 != 5 || got.P95 != 10 {
		t.Fatalf("percentiles p50=%v p95=%v, want 5 and 10", got.P50, got.P95)
	}
	if got.ErrorCount != 2 {
		t.Fatalf("ErrorCount = %d, want 2", got.ErrorCount)
	}
	if got.MaxPayloadSample != "p10" {
		t.Fatalf("MaxPayloadSample = %q, want the payload of the largest value", got.MaxPayloadSample)
	}
}

func TestReduceEmptyInputIsZero(t *testing.T) {
	t.Parallel()
	if got := Reduce(nil); got != (Rollup{}) {
		t.Fatalf("Reduce(nil) = %+v, want zero", got)
	}
}

func TestOpenMigratesLegacyTelemetrySamples(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), ".tillr", "telemetry.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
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
CREATE INDEX idx_telemetry_samples_kind_subject_ts ON telemetry_samples(kind, subject_key, ts);
INSERT INTO telemetry_samples(seq, ts, kind, object_type, object_id, subject_key, payload)
VALUES (7, 1700000000123, 'drain.capacity', 'pass', 'pass-7', 'drain-loop', '{"lane_cap":2}')`)
	if err != nil {
		_ = legacy.Close()
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open legacy telemetry.db: %v", err)
	}
	defer db.Close()
	var id, tsMS, seq, ts, value, isError int64
	var kind, objectType, objectID, subjectKey, payload string
	if err := db.QueryRowContext(ctx, `SELECT id, ts_ms, seq, ts, value, is_error, kind, object_type, object_id, subject_key, payload FROM telemetry_samples`).Scan(
		&id, &tsMS, &seq, &ts, &value, &isError, &kind, &objectType, &objectID, &subjectKey, &payload,
	); err != nil {
		t.Fatal(err)
	}
	if id != 7 || seq != 7 || tsMS != 1700000000123 || ts != 1700000000123 || value != 0 || isError != 0 || kind != "drain.capacity" || objectType != "pass" || objectID != "pass-7" || subjectKey != "drain-loop" || payload != `{"lane_cap":2}` {
		t.Fatalf("migrated legacy row = (%d, %d, %d, %d, %d, %d, %q, %q, %q, %q, %q)", id, tsMS, seq, ts, value, isError, kind, objectType, objectID, subjectKey, payload)
	}
}

func TestReadTelemetryWindowReadsUnmigratedLegacySchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "telemetry.db")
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
INSERT INTO telemetry_samples (ts, kind, subject_key, payload)
VALUES (1700000000123, 'drain.capacity', 'drain-loop', '{"lane_cap":2}')`)
	if err != nil {
		_ = legacy.Close()
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := ReadTelemetryWindow(ctx, path, time.UnixMilli(1700000000000), time.UnixMilli(1700000001000), "drain.capacity")
	if err != nil {
		t.Fatalf("ReadTelemetryWindow: %v", err)
	}
	if len(got) != 1 || got[0].Kind != "drain.capacity" || got[0].SubjectKey != "drain-loop" || got[0].TSMillis != 1700000000123 || got[0].Value != 0 || got[0].IsError || got[0].Payload != `{"lane_cap":2}` {
		t.Fatalf("legacy window = %+v, want one read-only legacy sample", got)
	}
}

func TestReadTelemetryWindowMissingTableIsEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "telemetry.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := ReadTelemetryWindow(ctx, path, time.UnixMilli(0), time.UnixMilli(1))
	if err != nil || len(got) != 0 {
		t.Fatalf("ReadTelemetryWindow missing table = (%+v, %v), want empty", got, err)
	}
}

func TestOpenAddsSlice1CompatibilityColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "telemetry.db")
	slice1, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = slice1.Exec(`CREATE TABLE telemetry_samples (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL,
  subject_key TEXT NOT NULL DEFAULT '',
  ts_ms INTEGER NOT NULL,
  value REAL NOT NULL,
  is_error INTEGER NOT NULL DEFAULT 0,
  payload TEXT NOT NULL DEFAULT '{}'
)`)
	if err != nil {
		_ = slice1.Close()
		t.Fatal(err)
	}
	if err := slice1.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open Slice-1 telemetry.db: %v", err)
	}
	defer db.Close()
	for _, column := range []string{"seq", "ts", "object_type", "object_id"} {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('telemetry_samples') WHERE name=?`, column).Scan(&n); err != nil || n != 1 {
			t.Fatalf("compatibility column %s = (%d, %v), want present", column, n, err)
		}
	}
}

func TestOpenCreatesSchemaIdempotently(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, path := openTestDB(t)
	_ = db.Close()
	db2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = db2.Close() }()
	for _, table := range []string{"meta", "telemetry_samples", "telemetry_rollups"} {
		var n int
		if err := db2.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s present = %d, err %v; want 1", table, n, err)
		}
	}
}

func TestReadFacadesTreatMissingFileAsEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "absent", "telemetry.db")
	since, until := testNow.Add(-time.Hour), testNow
	samples, err := ReadTelemetryWindow(ctx, path, since, until)
	if err != nil || len(samples) != 0 {
		t.Fatalf("ReadTelemetryWindow = %v, %v; want empty and no error", samples, err)
	}
	rollups, err := ReadRollups(ctx, path, Bucket5m, since, until)
	if err != nil || len(rollups) != 0 {
		t.Fatalf("ReadRollups = %v, %v; want empty and no error", rollups, err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("read created %s; stat err = %v", path, statErr)
	}
}

func TestReadTelemetryWindowFiltersByKindAndWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, path := openTestDB(t)
	ms := testNow.UnixMilli()
	if err := Append(ctx, db, []Sample{
		{Kind: "drain.process-cpu", SubjectKey: "lane-a", TSMillis: ms - 2000, Value: 1},
		{Kind: "drain.loop-pass", TSMillis: ms - 1000, Value: 2},
		{Kind: "drain.process-cpu", TSMillis: ms, Value: 3},
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	got, err := ReadTelemetryWindow(ctx, path, testNow.Add(-time.Hour), testNow, "drain.process-cpu")
	if err != nil {
		t.Fatalf("ReadTelemetryWindow: %v", err)
	}
	if len(got) != 1 || got[0].SubjectKey != "lane-a" || got[0].Value != 1 {
		t.Fatalf("filtered window = %+v, want only the lane-a process-cpu sample before until", got)
	}
	all, err := ReadTelemetryWindow(ctx, path, testNow.Add(-time.Hour), testNow.Add(time.Second))
	if err != nil || len(all) != 3 {
		t.Fatalf("unfiltered window = %d samples, err %v; want 3", len(all), err)
	}
}

func TestCompactRollsUpAndPrunesOnlyCoveredRawSamples(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, path := openTestDB(t)
	old := testNow.Add(-48 * time.Hour).UnixMilli()
	var batch []Sample
	for i := 0; i < 10; i++ {
		batch = append(batch, Sample{Kind: "drain.loop-pass", TSMillis: old + int64(i)*1000, Value: float64(i)})
	}
	batch = append(batch, Sample{Kind: "drain.loop-pass", TSMillis: testNow.UnixMilli(), Value: 99})
	if err := Append(ctx, db, batch); err != nil {
		t.Fatalf("Append: %v", err)
	}
	result, err := Compact(ctx, db, testNow, RetentionWindows{Raw: 24 * time.Hour, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if result.PrunedRaw != 10 {
		t.Fatalf("pruned = %d, want 10 old raw samples", result.PrunedRaw)
	}
	raw, err := ReadTelemetryWindow(ctx, path, time.UnixMilli(0), testNow.Add(time.Hour))
	if err != nil || len(raw) != 1 || raw[0].Value != 99 {
		t.Fatalf("raw after compact = %+v, err %v; want only the current sample", raw, err)
	}
	for _, b := range Buckets {
		rolled, err := ReadRollups(ctx, path, b, time.UnixMilli(0), testNow.Add(time.Hour))
		if err != nil {
			t.Fatalf("ReadRollups %s: %v", b, err)
		}
		if len(rolled) != 1 || rolled[0].Count != 10 || rolled[0].Max != 9 || rolled[0].Sum != 45 {
			t.Fatalf("%s rollups = %+v, want one bucket with count 10 max 9 sum 45", b, rolled)
		}
	}
}

func TestCompactPrunesExpiredFineRollups(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	for _, age := range []time.Duration{20 * 24 * time.Hour, 100 * 24 * time.Hour} {
		if err := Append(ctx, db, []Sample{{Kind: "drain.heartbeat", TSMillis: testNow.Add(-age).UnixMilli(), Value: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	result, err := Compact(ctx, db, testNow, RetentionWindows{Raw: 24 * time.Hour, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.Pruned5m != 2 || result.Pruned1h != 1 {
		t.Fatalf("fine rollup prune = %+v; want two 5m rows and one 1h row", result)
	}
}

func TestCompactConcurrentWithAppend(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if err := Append(ctx, db, []Sample{{Kind: "drain.lane-cpu", SubjectKey: fmt.Sprint(worker), TSMillis: testNow.Add(-time.Hour).UnixMilli() + int64(i), Value: float64(i)}}); err != nil {
					t.Errorf("Append: %v", err)
					return
				}
				if _, err := Compact(ctx, db, testNow, RetentionWindows{Raw: 24 * time.Hour, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour}); err != nil {
					t.Errorf("Compact: %v", err)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
}

func TestCompactWithNothingEligibleIsNoOp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, path := openTestDB(t)
	if err := Append(ctx, db, []Sample{{Kind: "drain.heartbeat", TSMillis: testNow.UnixMilli(), Value: 1}}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	result, err := Compact(ctx, db, testNow, RetentionWindows{Raw: 24 * time.Hour, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour})
	if err != nil || result.PrunedRaw != 0 || result.RolledUp != 0 {
		t.Fatalf("Compact = %+v, %v; want no work and no error", result, err)
	}
	result, err = Compact(ctx, db, testNow, RetentionWindows{Raw: 24 * time.Hour, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour})
	if err != nil || result.RolledUp != 0 {
		t.Fatalf("repeated Compact = %+v, %v; want O(1) zero-work", result, err)
	}
	rolled, err := ReadRollups(ctx, path, Bucket5m, time.UnixMilli(0), testNow.Add(time.Hour))
	if err != nil || len(rolled) != 0 {
		t.Fatalf("rollups for uncovered data = %+v, err %v; want none", rolled, err)
	}
}

func TestCompactPrunesInBoundedBatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, _ := openTestDB(t)
	start := testNow.Add(-72 * time.Hour).UnixMilli()
	batch := make([]Sample, 0, 1000)
	total := 0
	for total < PruneBatchRows+1000 {
		batch = batch[:0]
		for i := 0; i < 1000; i++ {
			batch = append(batch, Sample{Kind: "drain.process-cpu", TSMillis: start + int64(total+i)*100, Value: 1})
		}
		if err := Append(ctx, db, batch); err != nil {
			t.Fatalf("Append: %v", err)
		}
		total += len(batch)
	}
	result, err := Compact(ctx, db, testNow, RetentionWindows{Raw: 24 * time.Hour, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if result.PrunedRaw != int64(total) {
		t.Fatalf("pruned = %d, want all %d raw samples across batches", result.PrunedRaw, total)
	}
}

func TestOpenRejectsEmptyPaths(t *testing.T) {
	if _, err := Open(context.Background(), ""); err == nil {
		t.Fatal("Open accepted empty path")
	}
	if _, _, err := OpenReadOnly(context.Background(), ""); err == nil {
		t.Fatal("OpenReadOnly accepted empty path")
	}
}

func TestReadRollupsRejectsUnknownBucket(t *testing.T) {
	if _, err := ReadRollups(context.Background(), "missing.db", Bucket("7m"), testNow, testNow); err == nil {
		t.Fatal("ReadRollups accepted unknown bucket")
	}
}

func TestLateSampleMergesIntoCommittedRollup(t *testing.T) {
	ctx := context.Background()
	db, path := openTestDB(t)
	ms := testNow.Add(-time.Hour).UnixMilli()
	if err := Append(ctx, db, []Sample{{Kind: "drain.loop-pass", TSMillis: ms, Value: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := RollupBefore(ctx, db, Bucket5m, testNow); err != nil {
		t.Fatal(err)
	}
	if err := Append(ctx, db, []Sample{{Kind: "drain.loop-pass", TSMillis: ms + 1000, Value: 3}}); err != nil {
		t.Fatal(err)
	}
	if _, err := RollupBefore(ctx, db, Bucket5m, testNow); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRollups(ctx, path, Bucket5m, time.UnixMilli(ms), testNow)
	if err != nil || len(got) != 1 || got[0].Count != 2 || got[0].Sum != 4 {
		t.Fatalf("late merge = %+v, %v; want count 2 sum 4", got, err)
	}
}

func TestRollupIncludesAllFiveTS1Kinds(t *testing.T) {
	ctx := context.Background()
	db, path := openTestDB(t)
	kinds := []string{"drain.process-cpu", "drain.read-face-timing", "drain.loop-pass", "drain.lane-cpu", "drain.heartbeat"}
	var samples []Sample
	for _, kind := range kinds {
		samples = append(samples, Sample{Kind: kind, TSMillis: testNow.Add(-time.Hour).UnixMilli(), Value: 1})
	}
	if err := Append(ctx, db, samples); err != nil {
		t.Fatal(err)
	}
	if _, err := RollupBefore(ctx, db, Bucket5m, testNow); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRollups(ctx, path, Bucket5m, testNow.Add(-2*time.Hour), testNow)
	if err != nil || len(got) != len(kinds) {
		t.Fatalf("rollups = %d, %v; want %d kinds", len(got), err, len(kinds))
	}
}

func TestRollupBeforeRejectsUnknownBucket(t *testing.T) {
	t.Parallel()
	db, _ := openTestDB(t)
	if _, err := RollupBefore(context.Background(), db, Bucket("7m"), testNow); err == nil {
		t.Fatal("RollupBefore accepted an unknown bucket")
	}
}

// formatRollups renders rollups as "offset-seconds count sum min max errors" so a test
// can compare a whole tier at once. The offset is measured from origin.
func formatRollups(rows []Rollup, origin time.Time) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%ds count=%d sum=%g min=%g max=%g errors=%d", (r.BucketStartMilli-origin.UnixMilli())/1000, r.Count, r.Sum, r.Min, r.Max, r.ErrorCount))
	}
	return out
}

func TestStagedRollupsFoldFinerTiersWithoutDoubleCounting(t *testing.T) {
	ctx := context.Background()
	db, path := openTestDB(t)
	const kind = "drain.loop-pass"
	origin := testNow.Add(-48 * time.Hour)
	at := func(d time.Duration) int64 { return origin.Add(d).UnixMilli() }
	tier := func(b Bucket) []string {
		t.Helper()
		rows, err := ReadRollups(ctx, path, b, time.UnixMilli(0), testNow.Add(time.Hour))
		if err != nil {
			t.Fatalf("ReadRollups %s: %v", b, err)
		}
		return formatRollups(rows, origin)
	}
	retention := RetentionWindows{Raw: 24 * time.Hour, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour}
	if err := Append(ctx, db, []Sample{
		{Kind: kind, TSMillis: at(10 * time.Second), Value: 1},
		{Kind: kind, TSMillis: at(100 * time.Second), Value: 2, IsError: true},
		{Kind: kind, TSMillis: at(200 * time.Second), Value: 4},
	}); err != nil {
		t.Fatal(err)
	}

	// Only the 5m window at origin is complete, so the raw samples prune and 1h and 1d stay empty.
	result, err := Compact(ctx, db, origin.Add(5*time.Minute), RetentionWindows{Raw: 0, Rollup5m: retention.Rollup5m, Rollup1h: retention.Rollup1h})
	if err != nil || result.PrunedRaw != 3 {
		t.Fatalf("first Compact = %+v, %v; want 3 raw samples pruned", result, err)
	}
	if got, want := tier(Bucket5m), []string{"0s count=3 sum=7 min=1 max=4 errors=1"}; !slices.Equal(got, want) {
		t.Fatalf("5m after raw prune = %q, want %q", got, want)
	}
	if got := tier(Bucket1h); len(got) != 0 {
		t.Fatalf("1h before the hour completes = %q, want none", got)
	}

	// With raw gone, the 1h and 1d tiers build from the surviving 5m row.
	if _, err := Compact(ctx, db, testNow, retention); err != nil {
		t.Fatal(err)
	}
	if got, want := tier(Bucket1h), []string{"0s count=3 sum=7 min=1 max=4 errors=1"}; !slices.Equal(got, want) {
		t.Fatalf("1h from surviving 5m = %q, want %q", got, want)
	}
	if got, want := tier(Bucket1d), []string{"-43200s count=3 sum=7 min=1 max=4 errors=1"}; !slices.Equal(got, want) {
		t.Fatalf("1d from surviving 1h = %q, want %q", got, want)
	}

	// A late sample into the already-folded window and a sample in the next hour arrive
	// together. The late sample must add once to 5m, 1h and 1d, and nothing may be replaced.
	if err := Append(ctx, db, []Sample{
		{Kind: kind, TSMillis: at(250 * time.Second), Value: 8},
		{Kind: kind, TSMillis: at(2 * time.Hour), Value: 16},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Compact(ctx, db, testNow, retention); err != nil {
		t.Fatal(err)
	}
	if got, want := tier(Bucket5m), []string{"0s count=4 sum=15 min=1 max=8 errors=1", "7200s count=1 sum=16 min=16 max=16 errors=0"}; !slices.Equal(got, want) {
		t.Fatalf("5m after late sample = %q, want %q", got, want)
	}
	if got, want := tier(Bucket1h), []string{"0s count=4 sum=15 min=1 max=8 errors=1", "7200s count=1 sum=16 min=16 max=16 errors=0"}; !slices.Equal(got, want) {
		t.Fatalf("1h after late sample = %q, want %q", got, want)
	}
	if got, want := tier(Bucket1d), []string{"-43200s count=5 sum=31 min=1 max=16 errors=1"}; !slices.Equal(got, want) {
		t.Fatalf("1d after late sample = %q, want %q", got, want)
	}

	// Compacting again with nothing new must neither add counts nor read any rows to fold.
	again, err := Compact(ctx, db, testNow, retention)
	if err != nil || again.RolledUp != 0 {
		t.Fatalf("repeated Compact = %+v, %v; want no rows folded", again, err)
	}
	if got, want := tier(Bucket1d), []string{"-43200s count=5 sum=31 min=1 max=16 errors=1"}; !slices.Equal(got, want) {
		t.Fatalf("1d after repeated Compact = %q, want %q", got, want)
	}
}
