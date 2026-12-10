// tillr-arch: layer=2 imports=drainmodel,procguard,detachedpool

// Package mechanic computes the live readings that sit beside the fixed [mechanic]
// escalation thresholds (D-MC5): per-item counts over the current convergence epoch
// read from the store's events, and the trunk's unproved-landing count read from git.
// It only observes; no routing reads its output yet.
package mechanic
