// tillr-arch: layer=2 imports=drainmodel,runhistory,storelog

// Package liverun implements the post-landing live-environment coordinator:
// per-environment exclusive lease serialization outside worker lanes, detached
// live worktree management, tip coalescing, log2(k) failure bisection,
// pre-existing failure attribution, EX_TEMPFAIL/stall backoff probes, and
// secret-scrubbed bounded live logs under .tillr/loop/live-logs/.
package liverun
