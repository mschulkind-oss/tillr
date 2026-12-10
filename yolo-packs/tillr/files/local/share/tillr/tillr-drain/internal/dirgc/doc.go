// tillr-arch: layer=1 imports=drainmodel

// Package dirgc implements safe, bounded retention and garbage collection for
// stale terminal lane directories, clean idle/terminal per-item worktrees, and
// stale/completed per-lane scratch/ directories under .tillr/lanes and
// .tillr/items, plus expired terminal run log directories under
// .tillr/loop/run-*.
//
// It never removes active/in-flight lanes, worktrees with active holds or dirty
// uncommitted changes, active run scratch, non-run loop files, or
// .tillr/state.db.
package dirgc
