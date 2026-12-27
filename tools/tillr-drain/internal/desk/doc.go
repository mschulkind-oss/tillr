// Package desk holds the loop-free designer-session, comment-desk and design-run
// reading rules for tillr-drain: the saved designer rows, comment-arrival
// recording, the failed-resume test, transport-error parsing and block sections.
// The Decision- and Loop-bound wrappers stay in the drain package.
//
// tillr-arch: layer=5 imports=drainmodel,statedending,boundary,storelog,runhistory,policy,conflictcheck,steps,triage
package desk
