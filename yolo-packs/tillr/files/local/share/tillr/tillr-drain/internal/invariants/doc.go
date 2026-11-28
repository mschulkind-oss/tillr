// tillr-arch: layer=0 imports=

// Package invariants checks the state the drain and its keeper own and files one
// deduplicated defect item per violation, without repairing what it found.
//
// An invariant here is a statement the program makes about its own state: every
// registered worktree it owns exists, every lock it reads has a live holder, every run an
// in-progress item waits on is live or has a recorded ending, no cycle of blocked_by
// edges exists, and no lane sits idle while an unheld item is ready. A violation is a
// state the program put itself in and has no transition out of, so it is a defect in the
// program, and the program that finds it files the item (docs/design/operator-decisions-inside-tillr.md,
// section 5.5). Nothing here mutates the state it observes: the only writes are the
// defect item and the blocked_by edges that make the stalled items wait on it.
package invariants
