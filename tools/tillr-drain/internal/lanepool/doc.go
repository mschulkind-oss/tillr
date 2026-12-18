// tillr-arch: layer=4 imports=drainmodel,dirgc,detachedpool,endeddispose,worktreebudget,procguard,boundary,storelog,runhistory,gatespans,splitclosing,docintake,rewritehistory

// Package lanepool manages lane rotation, per-item lane cleanup (selective clean and
// dependency sync), preserved-work snapshots, ended-item lane reclamation, dirty/stale-base
// holds, and branch/ref sweeps.
package lanepool
