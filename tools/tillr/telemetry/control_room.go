package telemetry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Control Room efficiency projection. control_room_rollups lives in telemetry.db next
// to telemetry_samples and is maintained by Go-side helpers in the same transaction as
// every sample write. It keeps exactly ControlRoomHourBuckets hourly and
// ControlRoomDayBuckets daily buckets per kind; nothing else is retained.
// Design: docs/design/constant-time-critical-paths.md (Sections 3.3 and 4.2).

const (
	controlHour = "hour"
	controlDay  = "day"

	// ControlRoomHourBuckets is the fixed number of hourly buckets retained.
	ControlRoomHourBuckets = 24
	// ControlRoomDayBuckets is the fixed number of daily buckets retained.
	ControlRoomDayBuckets = 7
	// controlRoomMaxValues bounds the raw values kept per bucket and kind for percentile reads.
	controlRoomMaxValues = 1024

	// ControlRoomRollupSampleKey is the meta key holding the telemetry_samples id whose
	// effect the rollups include. It is telemetry-local and never a state.db watermark.
	ControlRoomRollupSampleKey = "control_room_rollup_sample_id"
)

// controlRoomKinds lists the telemetry kinds that feed the Control Room efficiency buckets.
var controlRoomKinds = map[string]bool{
	"drain.fast-gate-timing": true,
	"drain.lane-cpu":         true,
}

// ControlRoomRollup is one bounded efficiency bucket of one kind.
type ControlRoomRollup struct {
	Bucket           Bucket
	BucketStartMilli int64
	Kind             string
	Count            int64
	Sum              float64
	Min              float64
	Max              float64
	ErrorCount       int64
	// Values holds the most recent raw values of the bucket, at most controlRoomMaxValues.
	Values []float64
}

func controlBucketStart(ts int64, day bool) int64 {
	w := int64(time.Hour / time.Millisecond)
	if day {
		w = int64(24 * time.Hour / time.Millisecond)
	}
	return ts - ((ts%w)+w)%w
}

// ApplyControlRoomSample folds one sample into the control-room buckets inside tx. It is
// the single projection step shared by every telemetry writer, so a sample write and its
// rollup update commit or roll back together.
func ApplyControlRoomSample(ctx context.Context, tx *sql.Tx, kind string, ts int64, value float64, isError bool, payload string) error {
	return applyControlRoomSample(ctx, tx, Sample{Kind: kind, TSMillis: ts, Value: value, IsError: isError, Payload: payload})
}

// ControlRoomWatermarkSQL records the telemetry-local watermark inside tx.
const ControlRoomWatermarkSQL = `INSERT INTO meta(key,value) VALUES('` + ControlRoomRollupSampleKey + `',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`

func applyControlRoomSample(ctx context.Context, tx *sql.Tx, s Sample) error {
	if !controlRoomKinds[s.Kind] {
		return nil
	}
	switch s.Kind {
	case "drain.fast-gate-timing":
		var p struct {
			Total *int64 `json:"total_cpu_ms"`
		}
		if json.Unmarshal([]byte(s.Payload), &p) != nil || p.Total == nil {
			return nil
		}
		s.Value = float64(*p.Total)
	case "drain.lane-cpu":
		var p struct {
			Category string `json:"category"`
			CPU      int64  `json:"cpu_time_ms"`
		}
		if json.Unmarshal([]byte(s.Payload), &p) != nil || (p.Category != "pre-gate" && p.Category != "post-gate") {
			return nil
		}
		s.Value = float64(p.CPU)
	}
	for _, b := range []struct {
		name  string
		start int64
		keep  int
	}{
		{controlHour, controlBucketStart(s.TSMillis, false), ControlRoomHourBuckets},
		{controlDay, controlBucketStart(s.TSMillis, true), ControlRoomDayBuckets},
	} {
		var existing string
		err := tx.QueryRowContext(ctx, `SELECT values_json FROM control_room_rollups WHERE bucket=? AND bucket_start_ms=? AND kind=?`, b.name, b.start, s.Kind).Scan(&existing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var values []float64
		if existing != "" {
			if err := json.Unmarshal([]byte(existing), &values); err != nil {
				return fmt.Errorf("decode control-room values: %w", err)
			}
		}
		values = append(values, s.Value)
		if len(values) > controlRoomMaxValues {
			values = values[len(values)-controlRoomMaxValues:]
		}
		encoded, err := json.Marshal(values)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO control_room_rollups(bucket,bucket_start_ms,kind,sample_count,sum_value,min_value,max_value,error_count,values_json) VALUES(?,?,?,1,?,?,?,?,?)
			ON CONFLICT(bucket,bucket_start_ms,kind) DO UPDATE SET
			sample_count=sample_count+1,
			sum_value=sum_value+excluded.sum_value,
			min_value=MIN(min_value,excluded.min_value),
			max_value=MAX(max_value,excluded.max_value),
			error_count=error_count+excluded.error_count,
			values_json=excluded.values_json`,
			b.name, b.start, s.Kind, s.Value, s.Value, s.Value, boolInt(s.IsError), string(encoded)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM control_room_rollups WHERE bucket=? AND bucket_start_ms NOT IN (SELECT bucket_start_ms FROM (SELECT DISTINCT bucket_start_ms FROM control_room_rollups WHERE bucket=? ORDER BY bucket_start_ms DESC LIMIT ?))`, b.name, b.name, b.keep); err != nil {
			return err
		}
	}
	return nil
}

// RebuildControlRoomRollups deterministically replaces control_room_rollups from the
// retained telemetry_samples in one telemetry.db transaction and records the newest
// sample id as the watermark. The whole projection is cleared before replay, so an
// oldest retained sample is counted exactly once whether or not it sits on a bucket
// boundary.
func RebuildControlRoomRollups(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("telemetry: begin control-room rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM control_room_rollups`); err != nil {
		return fmt.Errorf("telemetry: clear control-room rollups: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, kind, ts_ms, value, is_error, payload FROM telemetry_samples WHERE kind IN ('drain.fast-gate-timing','drain.lane-cpu') ORDER BY id`)
	if err != nil {
		return fmt.Errorf("telemetry: scan samples for control-room rebuild: %w", err)
	}
	var samples []Sample
	for rows.Next() {
		var e int
		var s Sample
		if err := rows.Scan(&s.id, &s.Kind, &s.TSMillis, &s.Value, &e, &s.Payload); err != nil {
			_ = rows.Close()
			return fmt.Errorf("telemetry: scan sample for control-room rebuild: %w", err)
		}
		s.IsError = e != 0
		samples = append(samples, s)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var head int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM telemetry_samples`).Scan(&head); err != nil {
		return fmt.Errorf("telemetry: read sample head: %w", err)
	}
	for _, s := range samples {
		if err := applyControlRoomSample(ctx, tx, s); err != nil {
			return fmt.Errorf("telemetry: rebuild control-room sample %d: %w", s.id, err)
		}
	}
	if _, err := tx.ExecContext(ctx, ControlRoomWatermarkSQL, fmt.Sprint(head)); err != nil {
		return fmt.Errorf("telemetry: record control-room watermark: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("telemetry: commit control-room rebuild: %w", err)
	}
	return nil
}

// ControlRoomRollupCount returns the number of retained control-room buckets.
func ControlRoomRollupCount(ctx context.Context, db *sql.DB) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM control_room_rollups`).Scan(&n)
	return n, err
}

// migrateControlRoomRollups is the first-writable backfill: it rebuilds the projection
// unless the recorded watermark already equals the newest retained sample id.
func migrateControlRoomRollups(ctx context.Context, db *sql.DB) error {
	var head int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM telemetry_samples`).Scan(&head); err != nil {
		return err
	}
	var recorded string
	err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, ControlRoomRollupSampleKey).Scan(&recorded)
	if err == nil && recorded == fmt.Sprint(head) {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return RebuildControlRoomRollups(ctx, db)
}

// ReadControlRoomRollups returns the bounded efficiency buckets whose bucket starts fall in
// [since, until). It reads at most the fixed retained bucket set and never scans raw
// samples. A missing telemetry.db or an unmigrated database reads as empty and creates
// no file.
func ReadControlRoomRollups(ctx context.Context, path string, since, until time.Time) ([]ControlRoomRollup, error) {
	db, ok, err := OpenReadOnly(ctx, path)
	if err != nil || !ok {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, `SELECT bucket, bucket_start_ms, kind, sample_count, sum_value, min_value, max_value, error_count, values_json
		FROM control_room_rollups WHERE bucket_start_ms >= ? AND bucket_start_ms < ? ORDER BY bucket_start_ms, bucket, kind`,
		since.UnixMilli(), until.UnixMilli())
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return []ControlRoomRollup{}, nil
		}
		return nil, fmt.Errorf("telemetry: read control-room rollups %s: %w", path, err)
	}
	defer func() { _ = rows.Close() }()
	out := []ControlRoomRollup{}
	for rows.Next() {
		var r ControlRoomRollup
		var bucket, valuesJSON string
		if err := rows.Scan(&bucket, &r.BucketStartMilli, &r.Kind, &r.Count, &r.Sum, &r.Min, &r.Max, &r.ErrorCount, &valuesJSON); err != nil {
			return nil, fmt.Errorf("telemetry: scan control-room rollups %s: %w", path, err)
		}
		if bucket == controlHour {
			r.Bucket = Bucket1h
		} else {
			r.Bucket = Bucket1d
		}
		if err := json.Unmarshal([]byte(valuesJSON), &r.Values); err != nil {
			return nil, fmt.Errorf("telemetry: decode control-room values %s: %w", path, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("telemetry: iterate control-room rollups %s: %w", path, err)
	}
	return out, nil
}
