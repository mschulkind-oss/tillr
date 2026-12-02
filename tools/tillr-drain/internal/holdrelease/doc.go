// tillr-arch: layer=2 imports=storelog

// Package holdrelease detects open items whose last recorded hold reason no
// longer applies on the first pass after a loop start, and records one
// drain.hold-released event per released reason.
package holdrelease
