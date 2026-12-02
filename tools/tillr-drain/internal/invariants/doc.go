// tillr-arch: layer=0 imports=

// Package invariants checks the state the drain and its keeper own, repairs
// drain-owned dead-PID missing worktree registrations on startup per OQ-OD1
// (Option A), and routes remaining findings between deduplicated defect items and
// operator alerts (docs/design/operator-decisions-inside-tillr.md, section 5.5, D-OD8).
//
// Loop-cleared transient states wait one full pass before acting. Persistent
// tillr-code defects (run-not-live, idle-lane, closed-store) in a tillr-source
// repository file one deduplicated defect-* item (with blocked_by edges for stalled
// items on run-not-live and idle-lane). Host, Git, store, and external-tool states
// (worktree-missing, lock-dead-holder, blocked-cycle), closed-store restart notices,
// and all findings in consumer repositories emit deduplicated drain.invariant-alert
// (and drain.invariant-alert-cleared once gone) carrying a concrete remedy command,
// with zero defect-* items and zero blocked_by edges.
package invariants
