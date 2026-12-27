// tillr-arch: layer=1 imports=conflictcache

// Package escalation routes escalations along worker -> designer -> whale (if
// active) -> owner. RouteEscalation and WhaleActive pick a whale or owner
// conflict disposition, PromoteWhaleBound is drain:whaleBoundPromote, and
// PromoteOwnerHoldInTx promotes direct owner-only obstacles (D-OD13
// obstacle-access and OBSTACLE: owner after NEXT-ACTOR: owner) to Rung 3 owner
// escalation with tillr notify dispatch.
package escalation
