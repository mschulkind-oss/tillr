// tillr-arch: layer=1 imports=lanelease

// Package statepartition is the read-only cross-table reconciler and the one shared
// snapshot partition behind the state-machine design
// (docs/design/tillr-state-machines.md, "The reconciler and the shared snapshot
// partition").
//
// A reconciler is a check that reads one consistent SQLite read snapshot and names the
// cross-table tuples that cannot be true together, such as a blocked item with a live
// running attempt. A partition places every item in exactly one bucket: terminal, active,
// settling, held, ready, not-ready, or invalid-tuple (the reconciler flagged it).
//
// Nothing here writes a row, kills a worker or changes what the drain dispatches. The
// package runs in shadow mode: its only output is a structured mismatch diagnostic that a
// caller may record, and a failure to read or to record is never a reason to stop work.
package statepartition
