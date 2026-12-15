// Package postgatereview holds the loop-independent part of the post-gate review readers
// (docs/design/tillr-review-rules.md, Section 7): the deterministic decision of which
// readers a gated candidate needs, the concurrent read-only reader runner with its
// worktree-hygiene retry, and the routing of the verdicts to landing, a returned repair
// turn or an owner stop. It writes nothing to the store: the runner returns events and
// the loop records them.
//
// tillr-arch: layer=3 imports=contextdag,diffreview,reviewcheck
package postgatereview
