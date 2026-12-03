// Package stager holds the loop-free staging rules for tillr-drain: the brief
// fence and file names, the staged-item reader, retry-brief answer helpers,
// fork checkout refusals, fork-check triage reading, fork drift observations,
// fork-leftover reports, and the held-lane and held-fork records. The
// Loop-, Candidate-, StageSpec- and pendingWork-bound wrappers stay in the
// drain package until the flowgraph extraction.
//
// tillr-arch: layer=6 imports=drainmodel,boundary,briefending,docintake,lanepool,policy,runhistory,triage
package stager
