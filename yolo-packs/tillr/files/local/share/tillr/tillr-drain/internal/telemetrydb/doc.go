// tillr-arch: layer=0 imports=

// Package telemetrydb owns the Tier-2 SQLite ring-buffer database (telemetry.db)
// for high-frequency ephemeral drain loop heartbeats (drain.loop-pass,
// drain.process-cpu, drain.tmp-usage), keeping them isolated from state.db's
// append-only events table and WAL.
package telemetrydb
