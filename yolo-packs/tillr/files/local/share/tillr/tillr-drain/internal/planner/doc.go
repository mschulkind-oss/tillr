// Package planner holds the core planner types (Pass, Decision, LaneLease, ItemRow,
// PendingWork, and their direct hold/value types) and the pending-history fold and
// cache for tillr-drain.
//
// tillr-arch: layer=11 imports=diagnosis,drainmodel,worktreebudget,boundary,runhistory,storelog,procguard,gatespans,policy,bgactors,holdalert,holdcause,lanepool,steps,desk,stager,flowgraph,judgesettle,heavyproof
package planner
