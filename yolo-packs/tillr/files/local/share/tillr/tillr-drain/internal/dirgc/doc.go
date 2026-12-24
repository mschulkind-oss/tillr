// tillr-arch: layer=1 imports=drainmodel,lanelock,scratchclean,worktreebudget

// Package dirgc implements safe, bounded retention and garbage collection for
// stale terminal lane directories, clean idle/terminal per-item worktrees, and
// stale/completed per-lane scratch/ directories under .tillr/lanes and
// .tillr/items, expired or over-budget terminal run log directories under
// .tillr/loop/run-*, cache/tillr/bin and cache/tillr/repo-gate (or configured
// cache directories), and stale sibling-cache / go-shards temporary directories.
//
// It never removes active/in-flight lanes, worktrees with active holds or dirty
// uncommitted changes, active run scratch, pinned current-* cache entries,
// persistent go-shards-slots pools, non-run loop files, or .tillr/state.db.
package dirgc
