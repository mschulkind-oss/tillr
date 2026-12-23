package telemetry

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"
)

// Bucket names one rollup width stored in telemetry_rollups.
type Bucket string

// Rollup widths. Raw samples are rolled into every width before they are pruned.
const (
	Bucket5m Bucket = "5m"
	Bucket1h Bucket = "1h"
	Bucket1d Bucket = "1d"
)

// Buckets lists every rollup width in coarse-to-fine order of pruning dependency.
var Buckets = []Bucket{Bucket5m, Bucket1h, Bucket1d}

// Width returns the duration of one bucket. An unknown bucket has width zero.
func (b Bucket) Width() time.Duration {
	switch b {
	case Bucket5m:
		return 5 * time.Minute
	case Bucket1h:
		return time.Hour
	case Bucket1d:
		return 24 * time.Hour
	}
	return 0
}

// PruneBatchRows bounds the rows deleted in one prune transaction.
const PruneBatchRows = 5000

// Sample is one raw telemetry observation.
type Sample struct {
	id         int64
	Kind       string
	SubjectKey string
	TSMillis   int64
	Value      float64
	IsError    bool
	Payload    string
}

// Rollup is the reduced statistics of the samples of one kind and subject in one bucket.
type Rollup struct {
	Bucket           Bucket
	Kind             string
	SubjectKey       string
	BucketStartMilli int64
	Count            int64
	Min              float64
	P50              float64
	P95              float64
	Max              float64
	Sum              float64
	ErrorCount       int64
	MaxPayloadSample string
}

// Reduce computes the rollup statistics of samples, which must share kind, subject
// and bucket. Percentiles are nearest-rank over the sorted values. MaxPayloadSample
// is the payload of the sample with the largest value, the earliest one on a tie.
// Reduce returns the zero Rollup for an empty input.
func Reduce(samples []Sample) Rollup {
	if len(samples) == 0 {
		return Rollup{}
	}
	values := make([]float64, len(samples))
	var sum float64
	var errs int64
	maxIdx := 0
	for i, s := range samples {
		values[i] = s.Value
		sum += s.Value
		if s.IsError {
			errs++
		}
		if s.Value > samples[maxIdx].Value {
			maxIdx = i
		}
	}
	sort.Float64s(values)
	return Rollup{
		Count:            int64(len(samples)),
		Min:              values[0],
		P50:              nearestRank(values, 0.50),
		P95:              nearestRank(values, 0.95),
		Max:              values[len(values)-1],
		Sum:              sum,
		ErrorCount:       errs,
		MaxPayloadSample: samples[maxIdx].Payload,
	}
}

func nearestRank(sorted []float64, p float64) float64 {
	rank := int(math.Ceil(p*float64(len(sorted)))) - 1
	return sorted[max(rank, 0)]
}

// floorTo returns the start of the bucket of width w that contains ms.
func floorTo(ms int64, w time.Duration) int64 {
	wm := w.Milliseconds()
	return ms - ((ms%wm)+wm)%wm
}

// Append records samples in one transaction.
var afterAppend struct {
	sync.RWMutex
	fn func(context.Context, *sql.DB)
}

// SetAfterAppendHook registers telemetry upkeep to run after committed sample batches.
func SetAfterAppendHook(fn func(context.Context, *sql.DB)) {
	afterAppend.Lock()
	afterAppend.fn = fn
	afterAppend.Unlock()
}

// NotifyAppend runs the optional upkeep hook after an externally managed append.
func NotifyAppend(ctx context.Context, db *sql.DB) {
	afterAppend.RLock()
	fn := afterAppend.fn
	afterAppend.RUnlock()
	if fn != nil {
		fn(ctx, db)
	}
}

func Append(ctx context.Context, db *sql.DB, samples []Sample) error {
	if len(samples) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("telemetry: begin append: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO telemetry_samples (kind, subject_key, ts_ms, value, is_error, payload) VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("telemetry: prepare append: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	var lastID int64
	for _, s := range samples {
		payload := s.Payload
		if payload == "" {
			payload = "{}"
		}
		res, err := stmt.ExecContext(ctx, s.Kind, s.SubjectKey, s.TSMillis, s.Value, boolInt(s.IsError), payload)
		if err != nil {
			return fmt.Errorf("telemetry: append %s: %w", s.Kind, err)
		}
		if lastID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("telemetry: read sample id for %s: %w", s.Kind, err)
		}
		if err := applyControlRoomSample(ctx, tx, Sample{Kind: s.Kind, TSMillis: s.TSMillis, Value: s.Value, IsError: s.IsError, Payload: payload}); err != nil {
			return fmt.Errorf("telemetry: project %s: %w", s.Kind, err)
		}
	}
	if _, err := tx.ExecContext(ctx, ControlRoomWatermarkSQL, fmt.Sprint(lastID)); err != nil {
		return fmt.Errorf("telemetry: record control-room watermark: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("telemetry: commit append: %w", err)
	}
	NotifyAppend(ctx, db)
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// RollupBefore writes the rollup of every complete bucket of width b that ends at or
// before before, and returns the number of source rows it read. The 5m tier reduces raw
// samples; the 1h tier folds 5m rows and the 1d tier folds 1h rows.
func RollupBefore(ctx context.Context, db *sql.DB, b Bucket, before time.Time) (int64, error) {
	switch b {
	case Bucket5m:
		return rollupRawBefore(ctx, db, b, before)
	case Bucket1h:
		return rollupFromFiner(ctx, db, Bucket1h, Bucket5m, before)
	case Bucket1d:
		return rollupFromFiner(ctx, db, Bucket1d, Bucket1h, before)
	}
	return 0, fmt.Errorf("telemetry: unknown bucket %q", b)
}

// rollupRawBefore reads raw samples for the 5m tier. Buckets with no samples write
// nothing, and the call reads only the first sample at or after before's bucket cursor,
// so an empty range costs one query.
func rollupRawBefore(ctx context.Context, db *sql.DB, b Bucket, before time.Time) (int64, error) {
	w := b.Width()
	if w == 0 {
		return 0, fmt.Errorf("telemetry: unknown bucket %q", b)
	}
	cutoff := floorTo(before.UnixMilli(), w)
	var rolled int64
	var cursor int64 = math.MinInt64
	for {
		var first sql.NullInt64
		err := db.QueryRowContext(ctx, `SELECT MIN(s.ts_ms) FROM telemetry_samples s WHERE s.ts_ms >= ? AND s.ts_ms < ? AND NOT EXISTS (SELECT 1 FROM telemetry_rollup_samples m WHERE m.sample_id=s.id AND m.bucket=?)`, cursor, cutoff, string(b)).Scan(&first)
		if err != nil {
			return rolled, fmt.Errorf("telemetry: find first sample for %s rollup: %w", b, err)
		}
		if !first.Valid {
			return rolled, nil
		}
		start := floorTo(first.Int64, w)
		n, err := rollupBucket(ctx, db, b, start, start+w.Milliseconds())
		if err != nil {
			return rolled, err
		}
		rolled += n
		cursor = start + w.Milliseconds()
	}
}

func rollupBucket(ctx context.Context, db *sql.DB, b Bucket, startMilli, endMilli int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("telemetry: begin %s rollup: %w", b, err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT s.id, s.kind, s.subject_key, s.ts_ms, s.value, s.is_error, s.payload FROM telemetry_samples s WHERE s.ts_ms >= ? AND s.ts_ms < ? AND NOT EXISTS (SELECT 1 FROM telemetry_rollup_samples m WHERE m.sample_id=s.id AND m.bucket=?) ORDER BY s.kind, s.subject_key, s.ts_ms, s.id`, startMilli, endMilli, string(b))
	if err != nil {
		return 0, fmt.Errorf("telemetry: read %s rollup window: %w", b, err)
	}
	var all []Sample
	for rows.Next() {
		var s Sample
		var isErr int
		if err := rows.Scan(&s.id, &s.Kind, &s.SubjectKey, &s.TSMillis, &s.Value, &isErr, &s.Payload); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("telemetry: scan %s rollup sample: %w", b, err)
		}
		s.IsError = isErr != 0
		all = append(all, s)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("telemetry: iterate %s rollup window: %w", b, err)
	}
	_ = rows.Close()
	if len(all) == 0 {
		return 0, nil
	}
	for i := 0; i < len(all); {
		j := i
		for j < len(all) && all[j].Kind == all[i].Kind && all[j].SubjectKey == all[i].SubjectKey {
			j++
		}
		r := Reduce(all[i:j])
		r.Bucket = b
		r.Kind = all[i].Kind
		r.SubjectKey = all[i].SubjectKey
		r.BucketStartMilli = startMilli
		if err := upsertRollup(ctx, tx, r); err != nil {
			return 0, err
		}
		i = j
	}
	mark, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO telemetry_rollup_samples(sample_id, bucket) VALUES (?, ?)`)
	if err != nil {
		return 0, fmt.Errorf("telemetry: prepare %s sample markers: %w", b, err)
	}
	for _, s := range all {
		if _, err := mark.ExecContext(ctx, s.id, string(b)); err != nil {
			_ = mark.Close()
			return 0, fmt.Errorf("telemetry: mark %s sample: %w", b, err)
		}
	}
	_ = mark.Close()
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("telemetry: commit %s rollup: %w", b, err)
	}
	return int64(len(all)), nil
}

func upsertRollup(ctx context.Context, tx *sql.Tx, r Rollup) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO telemetry_rollups
		(bucket, kind, subject_key, bucket_start_ms, count, min_value, p50_value, p95_value, max_value, sum_value, error_count, max_payload_sample)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(bucket, kind, subject_key, bucket_start_ms) DO UPDATE SET
		count = telemetry_rollups.count + excluded.count,
		min_value = MIN(telemetry_rollups.min_value, excluded.min_value),
		p50_value = (telemetry_rollups.p50_value * telemetry_rollups.count + excluded.p50_value * excluded.count) / (telemetry_rollups.count + excluded.count),
		p95_value = MAX(telemetry_rollups.p95_value, excluded.p95_value),
		max_value = MAX(telemetry_rollups.max_value, excluded.max_value),
		sum_value = telemetry_rollups.sum_value + excluded.sum_value,
		error_count = telemetry_rollups.error_count + excluded.error_count,
		max_payload_sample = CASE WHEN excluded.max_value > telemetry_rollups.max_value THEN excluded.max_payload_sample ELSE telemetry_rollups.max_payload_sample END`,
		string(r.Bucket), r.Kind, r.SubjectKey, r.BucketStartMilli, r.Count, r.Min, r.P50, r.P95, r.Max, r.Sum, r.ErrorCount, r.MaxPayloadSample)
	if err != nil {
		return fmt.Errorf("telemetry: write %s rollup for %s: %w", r.Bucket, r.Kind, err)
	}
	return nil
}

// changedFineFrom joins a finer tier's rows to the marks that record what each row had
// already folded into its coarser tier. A row is unfolded when it has no mark or a count
// above its mark. Finer rows only grow until they are pruned, and pruning deletes the mark.
const changedFineFrom = `FROM telemetry_rollups f LEFT JOIN telemetry_rollup_marks m ON m.bucket = f.bucket AND m.kind = f.kind AND m.subject_key = f.subject_key AND m.bucket_start_ms = f.bucket_start_ms`

// rollupFromFiner folds the finer tier's rows into the coarse bucket b for every complete
// coarse bucket ending at or before before. Finer rows are cumulative, so each fold adds
// only what the row gained since its mark, and the mark moves to the row's current totals
// in the same transaction. A late sample therefore adds to the coarse row once, and a
// repeated call with nothing new writes nothing.
func rollupFromFiner(ctx context.Context, db *sql.DB, coarse, fine Bucket, before time.Time) (int64, error) {
	w := coarse.Width()
	cutoff := floorTo(before.UnixMilli(), w)
	var folded int64
	var cursor int64 = math.MinInt64
	for {
		var first sql.NullInt64
		err := db.QueryRowContext(ctx, `SELECT MIN(f.bucket_start_ms) `+changedFineFrom+` WHERE f.bucket = ? AND f.bucket_start_ms >= ? AND f.bucket_start_ms < ? AND (m.count IS NULL OR m.count <> f.count)`, string(fine), cursor, cutoff).Scan(&first)
		if err != nil {
			return folded, fmt.Errorf("telemetry: find first %s row for %s rollup: %w", fine, coarse, err)
		}
		if !first.Valid {
			return folded, nil
		}
		start := floorTo(first.Int64, w)
		n, err := foldWindow(ctx, db, coarse, fine, start, start+w.Milliseconds())
		if err != nil {
			return folded, err
		}
		folded += n
		cursor = start + w.Milliseconds()
	}
}

// foldWindow folds the unfolded finer rows that start in [startMilli, endMilli) into the
// coarse row for that window, in one transaction.
func foldWindow(ctx context.Context, db *sql.DB, coarse, fine Bucket, startMilli, endMilli int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("telemetry: begin %s fold: %w", coarse, err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT f.kind, f.subject_key, f.bucket_start_ms, f.count, f.min_value, f.p50_value, f.p95_value, f.max_value, f.sum_value, f.error_count, f.max_payload_sample, COALESCE(m.count, 0), COALESCE(m.sum_value, 0), COALESCE(m.error_count, 0) `+changedFineFrom+` WHERE f.bucket = ? AND f.bucket_start_ms >= ? AND f.bucket_start_ms < ? AND (m.count IS NULL OR m.count <> f.count) ORDER BY f.bucket_start_ms, f.kind, f.subject_key`, string(fine), startMilli, endMilli)
	if err != nil {
		return 0, fmt.Errorf("telemetry: read %s rows for %s fold: %w", fine, coarse, err)
	}
	type unfolded struct {
		row        Rollup
		markCount  int64
		markSum    float64
		markErrors int64
	}
	var all []unfolded
	for rows.Next() {
		var u unfolded
		u.row.Bucket = fine
		if err := rows.Scan(&u.row.Kind, &u.row.SubjectKey, &u.row.BucketStartMilli, &u.row.Count, &u.row.Min, &u.row.P50, &u.row.P95, &u.row.Max, &u.row.Sum, &u.row.ErrorCount, &u.row.MaxPayloadSample, &u.markCount, &u.markSum, &u.markErrors); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("telemetry: scan %s row for %s fold: %w", fine, coarse, err)
		}
		all = append(all, u)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("telemetry: iterate %s rows for %s fold: %w", fine, coarse, err)
	}
	_ = rows.Close()
	mark, err := tx.PrepareContext(ctx, `INSERT INTO telemetry_rollup_marks (bucket, kind, subject_key, bucket_start_ms, count, sum_value, error_count) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(bucket, kind, subject_key, bucket_start_ms) DO UPDATE SET count = excluded.count, sum_value = excluded.sum_value, error_count = excluded.error_count`)
	if err != nil {
		return 0, fmt.Errorf("telemetry: prepare %s fold marks: %w", fine, err)
	}
	defer func() { _ = mark.Close() }()
	for _, u := range all {
		r := u.row
		deltaCount := r.Count - u.markCount
		if deltaCount <= 0 {
			return 0, fmt.Errorf("telemetry: %s row %s/%s at %d has count %d below its folded count %d", fine, r.Kind, r.SubjectKey, r.BucketStartMilli, r.Count, u.markCount)
		}
		delta := Rollup{
			Bucket:           coarse,
			Kind:             r.Kind,
			SubjectKey:       r.SubjectKey,
			BucketStartMilli: startMilli,
			Count:            deltaCount,
			Min:              r.Min,
			P50:              r.P50,
			P95:              r.P95,
			Max:              r.Max,
			Sum:              r.Sum - u.markSum,
			ErrorCount:       r.ErrorCount - u.markErrors,
			MaxPayloadSample: r.MaxPayloadSample,
		}
		if err := upsertRollup(ctx, tx, delta); err != nil {
			return 0, err
		}
		if _, err := mark.ExecContext(ctx, string(fine), r.Kind, r.SubjectKey, r.BucketStartMilli, r.Count, r.Sum, r.ErrorCount); err != nil {
			return 0, fmt.Errorf("telemetry: mark %s row for %s fold: %w", fine, coarse, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("telemetry: commit %s fold: %w", coarse, err)
	}
	return int64(len(all)), nil
}

// RetentionWindows sets how long each resolution tier is retained.
type RetentionWindows struct {
	Raw      time.Duration
	Rollup5m time.Duration
	Rollup1h time.Duration
}

// CompactResult reports committed rollup inputs and rows pruned at each tier.
type CompactResult struct {
	RolledUp  int64
	PrunedRaw int64
	Pruned5m  int64
	Pruned1h  int64
}

// Compact commits rollups before pruning their covered source rows. Each delete
// transaction is bounded by PruneBatchRows.
func Compact(ctx context.Context, db *sql.DB, before time.Time, retention RetentionWindows) (result CompactResult, err error) {
	for _, b := range Buckets {
		n, err := RollupBefore(ctx, db, b, before)
		if err != nil {
			return result, err
		}
		result.RolledUp += n
	}
	pruneRollups := func(bucket Bucket, cutoff int64) (int64, error) {
		var total int64
		for {
			tx, e := db.BeginTx(ctx, nil)
			if e != nil {
				return total, fmt.Errorf("telemetry: begin %s rollup prune: %w", bucket, e)
			}
			victims := `SELECT rowid FROM telemetry_rollups WHERE bucket=? AND bucket_start_ms < ? ORDER BY bucket_start_ms LIMIT ?`
			if _, e = tx.ExecContext(ctx, `DELETE FROM telemetry_rollup_marks WHERE bucket=? AND (kind, subject_key, bucket_start_ms) IN (SELECT kind, subject_key, bucket_start_ms FROM telemetry_rollups WHERE rowid IN (`+victims+`))`, string(bucket), string(bucket), cutoff, PruneBatchRows); e != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("telemetry: prune %s rollup marks: %w", bucket, e)
			}
			res, e := tx.ExecContext(ctx, `DELETE FROM telemetry_rollups WHERE rowid IN (`+victims+`)`, string(bucket), cutoff, PruneBatchRows)
			if e != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("telemetry: prune %s rollups: %w", bucket, e)
			}
			n, e := res.RowsAffected()
			if e != nil {
				_ = tx.Rollback()
				return total, e
			}
			if e = tx.Commit(); e != nil {
				return total, fmt.Errorf("telemetry: commit %s rollup prune: %w", bucket, e)
			}
			total += n
			if n == 0 {
				return total, nil
			}
		}
	}
	pruneRaw := func(cutoff int64) (int64, error) {
		var total int64
		for {
			tx, e := db.BeginTx(ctx, nil)
			if e != nil {
				return total, fmt.Errorf("telemetry: begin raw prune: %w", e)
			}
			ids := `SELECT id FROM telemetry_samples WHERE ts_ms < ? ORDER BY ts_ms, id LIMIT ?`
			if _, e = tx.ExecContext(ctx, `DELETE FROM telemetry_rollup_samples WHERE sample_id IN (`+ids+`)`, cutoff, PruneBatchRows); e != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("telemetry: prune raw sample markers: %w", e)
			}
			res, e := tx.ExecContext(ctx, `DELETE FROM telemetry_samples WHERE id IN (`+ids+`)`, cutoff, PruneBatchRows)
			if e != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("telemetry: prune raw samples: %w", e)
			}
			n, e := res.RowsAffected()
			if e != nil {
				_ = tx.Rollback()
				return total, e
			}
			if e = tx.Commit(); e != nil {
				return total, fmt.Errorf("telemetry: commit raw prune: %w", e)
			}
			total += n
			if n == 0 {
				return total, nil
			}
		}
	}
	rawCutoff := prunableBefore(before, retention.Raw, Bucket5m)
	if result.PrunedRaw, err = pruneRaw(rawCutoff); err != nil {
		return result, err
	}
	cut5 := prunableBefore(before, retention.Rollup5m, Bucket1h)
	if result.Pruned5m, err = pruneRollups(Bucket5m, cut5); err != nil {
		return result, err
	}
	cut1h := prunableBefore(before, retention.Rollup1h, Bucket1d)
	if result.Pruned1h, err = pruneRollups(Bucket1h, cut1h); err != nil {
		return result, err
	}
	return result, nil
}

// prunableBefore returns the start of the coarse buckets before which a tier may be
// pruned: the retention cutoff, clamped to the buckets the coarse tier has folded at before.
func prunableBefore(before time.Time, retention time.Duration, coarse Bucket) int64 {
	w := coarse.Width()
	base := before.UnixMilli()
	return min(floorTo(base-retention.Milliseconds(), w), floorTo(base, w))
}
