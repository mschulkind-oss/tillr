// tillr-arch: layer=5 imports=lanepool
//
// Package trunkgreen manages the monotonic <lane>/trunk-green.json status file
// written outside <lane>/worktree when a lane started on an unproved or red
// trunk base sees refs/tillr/green advance or a named check repaired on the tip.
package trunkgreen
