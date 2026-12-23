// Package telemetry owns .tillr/telemetry.db, the tier-2 store for high-frequency
// drain samples. It keeps raw samples, rolls them into 5m, 1h and 1d buckets, and
// prunes raw samples only after their rollups commit.
// Design: docs/design/tiered-storage-and-event-compaction.md (Sections 3.2 and 4.2).
package telemetry

// SchemaDDL creates the telemetry tables. meta is required by store.OwnCheckpoints,
// which runs independent WAL checkpoint cycles on this file.
const SchemaDDL = `
CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS telemetry_samples (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  kind        TEXT NOT NULL,
  subject_key TEXT NOT NULL DEFAULT '',
  ts_ms       INTEGER NOT NULL,
  value       REAL NOT NULL,
  is_error    INTEGER NOT NULL DEFAULT 0,
  payload     TEXT NOT NULL DEFAULT '{}',
  seq         INTEGER NOT NULL DEFAULT 0,
  ts          INTEGER NOT NULL DEFAULT 0,
  object_type TEXT NOT NULL DEFAULT '',
  object_id   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS telemetry_samples_kind_subject_ts
  ON telemetry_samples (kind, subject_key, ts_ms);
CREATE INDEX IF NOT EXISTS telemetry_samples_ts
  ON telemetry_samples (ts_ms, id);
CREATE TABLE IF NOT EXISTS telemetry_rollups (
  bucket            TEXT NOT NULL,
  kind              TEXT NOT NULL,
  subject_key       TEXT NOT NULL DEFAULT '',
  bucket_start_ms   INTEGER NOT NULL,
  count             INTEGER NOT NULL,
  min_value         REAL NOT NULL,
  p50_value         REAL NOT NULL,
  p95_value         REAL NOT NULL,
  max_value         REAL NOT NULL,
  sum_value         REAL NOT NULL,
  error_count       INTEGER NOT NULL,
  max_payload_sample TEXT NOT NULL DEFAULT '{}',
  PRIMARY KEY (bucket, kind, subject_key, bucket_start_ms)
);
CREATE INDEX IF NOT EXISTS telemetry_rollups_bucket_start
  ON telemetry_rollups (bucket, bucket_start_ms);
CREATE TABLE IF NOT EXISTS telemetry_rollup_samples (
  sample_id INTEGER NOT NULL,
  bucket TEXT NOT NULL,
  PRIMARY KEY (sample_id, bucket)
);
CREATE TABLE IF NOT EXISTS control_room_rollups (
  bucket          TEXT NOT NULL CHECK (bucket IN ('hour','day')),
  bucket_start_ms INTEGER NOT NULL,
  kind            TEXT NOT NULL,
  sample_count    INTEGER NOT NULL DEFAULT 0,
  sum_value       REAL NOT NULL DEFAULT 0,
  min_value       REAL NOT NULL DEFAULT 0,
  max_value       REAL NOT NULL DEFAULT 0,
  error_count     INTEGER NOT NULL DEFAULT 0,
  values_json     TEXT NOT NULL DEFAULT '[]',
  PRIMARY KEY (bucket, bucket_start_ms, kind)
);
CREATE TABLE IF NOT EXISTS telemetry_rollup_marks (
  bucket          TEXT NOT NULL,
  kind            TEXT NOT NULL,
  subject_key     TEXT NOT NULL,
  bucket_start_ms INTEGER NOT NULL,
  count           INTEGER NOT NULL,
  sum_value       REAL NOT NULL,
  error_count     INTEGER NOT NULL,
  PRIMARY KEY (bucket, kind, subject_key, bucket_start_ms)
);
`
