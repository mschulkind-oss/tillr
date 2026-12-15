// tillr-arch: layer=0 imports=

// Package telemetrydb owns the Tier-2 SQLite ring-buffer database (telemetry.db)
// for high-frequency ephemeral drain loop heartbeats (drain.loop-pass,
// drain.process-cpu, drain.tmp-usage), keeping them isolated from state.db's
// append-only events table and WAL.
//
// Migrated writers: drain.process-cpu, drain.read-face-timing, drain.cgroup-pids,
// drain.tmp-usage, drain.lane-cpu, drain.loop-pass, drain.capacity, drain.slot-idle,
// drain.slot-idle-cleared, and drain.store-busy.
//
// Kinds still on state.db because live domain readers in state.db decide on them:
// drain.backend-probe (policy/backend_outcomes, planner/backend_availability,
// alarms/closed_mover, alarms/alarms), drain.heavy-progress (alarms/trunk_proof),
// drain.ci-probe-ok and drain.ci-probe-error (hostedci, ciwatch), drain.live-env-ok
// and drain.live-env-error (tillr-view serveread), and drain.fast-gate-timing
// (drain/live_scale AIMD signals, gatespans slow-check drift and median window).
// Move one of these only together with its domain readers.
package telemetrydb
