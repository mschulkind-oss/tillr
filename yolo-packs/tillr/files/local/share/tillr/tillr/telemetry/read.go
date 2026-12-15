package telemetry

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ReadTelemetryWindow returns the raw samples in [since, until), optionally limited
// to kinds, ordered by timestamp. A missing telemetry.db reads as empty and creates
// no file.
func ReadTelemetryWindow(ctx context.Context, path string, since, until time.Time, kinds ...string) ([]Sample, error) {
	db, ok, err := OpenReadOnly(ctx, path)
	if err != nil || !ok {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	var mainColumns int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('telemetry_samples') WHERE name IN ('id', 'ts_ms')`).Scan(&mainColumns); err != nil {
		return nil, fmt.Errorf("telemetry: inspect window %s: %w", path, err)
	}
	query := `SELECT kind, subject_key, ts, 0.0, 0, payload FROM telemetry_samples WHERE ts >= ? AND ts < ?`
	orderBy := ` ORDER BY ts, seq`
	if mainColumns == 2 {
		query = `SELECT kind, subject_key, ts_ms, value, is_error, payload FROM telemetry_samples WHERE ts_ms >= ? AND ts_ms < ?`
		orderBy = ` ORDER BY ts_ms, id`
	}
	args := []any{since.UnixMilli(), until.UnixMilli()}
	if len(kinds) > 0 {
		query += ` AND kind IN (` + placeholders(len(kinds)) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	query += orderBy
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		if strings.Contains(err.Error(), "no such table: telemetry_samples") {
			return []Sample{}, nil
		}
		return nil, fmt.Errorf("telemetry: read window %s: %w", path, err)
	}
	defer func() { _ = rows.Close() }()
	var out []Sample
	for rows.Next() {
		var s Sample
		var isErr int
		if err := rows.Scan(&s.Kind, &s.SubjectKey, &s.TSMillis, &s.Value, &isErr, &s.Payload); err != nil {
			return nil, fmt.Errorf("telemetry: scan window %s: %w", path, err)
		}
		s.IsError = isErr != 0
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("telemetry: iterate window %s: %w", path, err)
	}
	return out, nil
}

// ReadRollups returns the rollups of bucket b whose bucket starts fall in [since, until),
// ordered by bucket start, kind and subject. A missing telemetry.db reads as empty and
// creates no file.
func ReadRollups(ctx context.Context, path string, b Bucket, since, until time.Time) ([]Rollup, error) {
	if b.Width() == 0 {
		return nil, fmt.Errorf("telemetry: unknown bucket %q", b)
	}
	db, ok, err := OpenReadOnly(ctx, path)
	if err != nil || !ok {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, `SELECT bucket, kind, subject_key, bucket_start_ms, count, min_value, p50_value, p95_value, max_value, sum_value, error_count, max_payload_sample
		FROM telemetry_rollups WHERE bucket = ? AND bucket_start_ms >= ? AND bucket_start_ms < ? ORDER BY bucket_start_ms, kind, subject_key`,
		string(b), since.UnixMilli(), until.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("telemetry: read rollups %s: %w", path, err)
	}
	defer func() { _ = rows.Close() }()
	var out []Rollup
	for rows.Next() {
		var r Rollup
		var bucket string
		if err := rows.Scan(&bucket, &r.Kind, &r.SubjectKey, &r.BucketStartMilli, &r.Count, &r.Min, &r.P50, &r.P95, &r.Max, &r.Sum, &r.ErrorCount, &r.MaxPayloadSample); err != nil {
			return nil, fmt.Errorf("telemetry: scan rollups %s: %w", path, err)
		}
		r.Bucket = Bucket(bucket)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("telemetry: iterate rollups %s: %w", path, err)
	}
	return out, nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}
