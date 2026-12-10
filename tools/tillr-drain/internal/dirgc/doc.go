// tillr-arch: layer=1 imports=drainmodel

// Package dirgc implements safe, bounded retention and garbage collection for
// stale terminal lane directories under .tillr/lanes (and .tillr/items) and
// expired terminal run log directories under .tillr/loop/run-*.
//
// It never removes active/in-flight lanes, dirty worktrees, non-run loop files,
// or .tillr/state.db.
package dirgc
