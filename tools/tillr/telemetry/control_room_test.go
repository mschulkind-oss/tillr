package telemetry

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fastGateSample(ts, cpu int64) Sample {
	return Sample{Kind: "drain.fast-gate-timing", TSMillis: ts, Payload: fmt.Sprintf(`{"total_cpu_ms":%d}`, cpu)}
}

func laneCPUSample(ts, cpu int64, category string) Sample {
	return Sample{Kind: "drain.lane-cpu", TSMillis: ts, Payload: fmt.Sprintf(`{"category":%q,"cpu_time_ms":%d}`, category, cpu)}
}

// dumpControlRoom renders every control_room_rollups row in a stable order so two
// projections can be compared byte for byte.
func dumpControlRoom(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT bucket, bucket_start_ms, kind, sample_count, sum_value, min_value, max_value, error_count, values_json
		FROM control_room_rollups ORDER BY bucket, bucket_start_ms, kind`)
	if err != nil {
		t.Fatalf("dump control_room_rollups: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var b strings.Builder
	for rows.Next() {
		var bucket, kind, values string
		var start, count, errs int64
		var sum, lo, hi float64
		if err := rows.Scan(&bucket, &start, &kind, &count, &sum, &lo, &hi, &errs, &values); err != nil {
			t.Fatalf("scan dump: %v", err)
		}
		fmt.Fprintf(&b, "%s|%d|%s|%d|%g|%g|%g|%d|%s\n", bucket, start, kind, count, sum, lo, hi, errs, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate dump: %v", err)
	}
	return b.String()
}

func controlRoomWatermark(t *testing.T, db *sql.DB) string {
	t.Helper()
	var v string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key=?`, ControlRoomRollupSampleKey).Scan(&v); err != nil {
		t.Fatalf("read control-room watermark: %v", err)
	}
	return v
}

func bucketCount(t *testing.T, db *sql.DB, bucket string, start int64, kind string) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow(`SELECT COALESCE((SELECT sample_count FROM control_room_rollups WHERE bucket=? AND bucket_start_ms=? AND kind=?),0)`, bucket, start, kind).Scan(&n); err != nil {
		t.Fatalf("bucket count: %v", err)
	}
	return n
}

// TestControlRoomRebuildCountsOldestSampleOffBoundaryOnce is the inherited c4 regression:
// the oldest retained sample sits at 10:15, inside the 10:00 hourly and day buckets, and
// repeated rebuilds must not count it again.
func TestControlRoomRebuildCountsOldestSampleOffBoundaryOnce(t *testing.T) {
	t.Parallel()
	db, _ := openTestDB(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC).UnixMilli()
	samples := []Sample{
		fastGateSample(base+15*60_000, 5),
		fastGateSample(base+30*60_000, 7),
		laneCPUSample(base+45*60_000, 9, "post-gate"),
	}
	if err := Append(ctx, db, samples); err != nil {
		t.Fatalf("Append: %v", err)
	}
	want := dumpControlRoom(t, db)
	if got := bucketCount(t, db, "hour", base, "drain.fast-gate-timing"); got != 2 {
		t.Fatalf("hour fast-gate count = %d, want 2", got)
	}
	if got := bucketCount(t, db, "day", base-10*60*60_000, "drain.fast-gate-timing"); got != 2 {
		t.Fatalf("day fast-gate count = %d, want 2", got)
	}
	for i := 0; i < 3; i++ {
		if err := RebuildControlRoomRollups(ctx, db); err != nil {
			t.Fatalf("rebuild %d: %v", i, err)
		}
		if got := dumpControlRoom(t, db); got != want {
			t.Fatalf("rebuild %d changed projection:\n got %s\nwant %s", i, got, want)
		}
	}
	if got := controlRoomWatermark(t, db); got != "3" {
		t.Fatalf("watermark = %q, want 3", got)
	}
}

func TestControlRoomIncrementalMatchesRebuild(t *testing.T) {
	t.Parallel()
	db, _ := openTestDB(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 8, 3, 40, 0, 0, time.UTC).UnixMilli()
	batch := []Sample{
		fastGateSample(base, 11),
		laneCPUSample(base+1_000, 4, "pre-gate"),
		laneCPUSample(base+2_000, 6, "bogus"),
		{Kind: "drain.fast-gate-timing", TSMillis: base + 3_000, Payload: `{"not":"a cpu"}`},
		{Kind: "drain.process-cpu", TSMillis: base + 4_000, Payload: `{"total_cpu_ms":99}`},
		fastGateSample(base+90*60_000, 13),
	}
	if err := Append(ctx, db, batch); err != nil {
		t.Fatalf("Append: %v", err)
	}
	incremental := dumpControlRoom(t, db)
	if err := RebuildControlRoomRollups(ctx, db); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if got := dumpControlRoom(t, db); got != incremental {
		t.Fatalf("rebuild differs from incremental:\n got %s\nwant %s", got, incremental)
	}
}

func TestControlRoomRetainsFixedHourlyAndDailyBuckets(t *testing.T) {
	t.Parallel()
	db, path := openTestDB(t)
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	var samples []Sample
	for h := int64(0); h < 30; h++ {
		samples = append(samples, fastGateSample(start+h*3_600_000, h))
	}
	if err := Append(ctx, db, samples); err != nil {
		t.Fatalf("Append hours: %v", err)
	}
	var dayBatch []Sample
	for d := int64(0); d < 10; d++ {
		dayBatch = append(dayBatch, fastGateSample(start+(40+d)*24*3_600_000, d))
	}
	if err := Append(ctx, db, dayBatch); err != nil {
		t.Fatalf("Append days: %v", err)
	}
	var hours, days int
	if err := db.QueryRow(`SELECT COUNT(DISTINCT bucket_start_ms) FROM control_room_rollups WHERE bucket='hour'`).Scan(&hours); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(DISTINCT bucket_start_ms) FROM control_room_rollups WHERE bucket='day'`).Scan(&days); err != nil {
		t.Fatal(err)
	}
	if hours != ControlRoomHourBuckets {
		t.Fatalf("hourly buckets = %d, want %d", hours, ControlRoomHourBuckets)
	}
	if days != ControlRoomDayBuckets {
		t.Fatalf("daily buckets = %d, want %d", days, ControlRoomDayBuckets)
	}
	// The day batch is newer than every first-batch hour, so the 24 hourly buckets kept
	// are the 10 day-batch hours plus hours 16..29 of the first batch; hours 0..15 are evicted.
	if got := bucketCount(t, db, "hour", start+15*3_600_000, "drain.fast-gate-timing"); got != 0 {
		t.Fatalf("hour 15 should be evicted, count %d", got)
	}
	if got := bucketCount(t, db, "hour", start+16*3_600_000, "drain.fast-gate-timing"); got != 1 {
		t.Fatalf("hour 16 should be kept, count %d", got)
	}
	// Seven daily buckets are kept: the 10 day-batch starts keep days 3..9.
	if got := bucketCount(t, db, "day", start+(40+2)*24*3_600_000, "drain.fast-gate-timing"); got != 0 {
		t.Fatalf("day 2 should be evicted, count %d", got)
	}
	if got := bucketCount(t, db, "day", start+(40+3)*24*3_600_000, "drain.fast-gate-timing"); got != 1 {
		t.Fatalf("day 3 should be kept, count %d", got)
	}
	read, err := ReadControlRoomRollups(ctx, path, time.UnixMilli(start), time.UnixMilli(start+100*24*3_600_000))
	if err != nil {
		t.Fatalf("ReadControlRoomRollups: %v", err)
	}
	if len(read) > ControlRoomHourBuckets+ControlRoomDayBuckets {
		t.Fatalf("read returned %d rows, exceeding the fixed bucket set", len(read))
	}
}

func TestControlRoomRollbackLeavesSampleAndWatermarkUnchanged(t *testing.T) {
	t.Parallel()
	db, _ := openTestDB(t)
	ctx := context.Background()
	ts := time.Date(2026, 12, 9, 10, 15, 0, 0, time.UTC).UnixMilli()
	if err := Append(ctx, db, []Sample{fastGateSample(ts, 3)}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE control_room_rollups`); err != nil {
		t.Fatalf("drop projection: %v", err)
	}
	if err := Append(ctx, db, []Sample{fastGateSample(ts+60_000, 4)}); err == nil {
		t.Fatal("Append succeeded without its projection table")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM telemetry_samples`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("failed append left %d samples, want 1", n)
	}
	if got := controlRoomWatermark(t, db); got != "1" {
		t.Fatalf("failed append moved watermark to %q, want 1", got)
	}
	if _, err := db.Exec(SchemaDDL); err != nil {
		t.Fatalf("restore schema: %v", err)
	}
	if err := RebuildControlRoomRollups(ctx, db); err != nil {
		t.Fatalf("rebuild after restore: %v", err)
	}
	if got := bucketCount(t, db, "hour", controlBucketStart(ts, false), "drain.fast-gate-timing"); got != 1 {
		t.Fatalf("restored hour count = %d, want 1", got)
	}
}

func TestControlRoomEmptyStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), ".tillr", "telemetry.db")
	rows, err := ReadControlRoomRollups(ctx, missing, time.UnixMilli(0), time.UnixMilli(1<<40))
	if err != nil {
		t.Fatalf("read missing store: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("missing store read %d rows", len(rows))
	}
	if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
		t.Fatalf("reading a missing store created %s", missing)
	}
	db, _ := openTestDB(t)
	if n, err := ControlRoomRollupCount(ctx, db); err != nil || n != 0 {
		t.Fatalf("empty store count = %d, %v; want 0", n, err)
	}
	if err := RebuildControlRoomRollups(ctx, db); err != nil {
		t.Fatalf("rebuild empty store: %v", err)
	}
	if n, _ := ControlRoomRollupCount(ctx, db); n != 0 {
		t.Fatalf("empty rebuild produced %d rows", n)
	}
	if got := controlRoomWatermark(t, db); got != "0" {
		t.Fatalf("empty watermark = %q, want 0", got)
	}
	if err := Append(ctx, db, nil); err != nil {
		t.Fatalf("empty append: %v", err)
	}
}
