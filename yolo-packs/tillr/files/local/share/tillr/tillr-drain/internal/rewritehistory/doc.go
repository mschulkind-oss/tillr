// tillr-arch: layer=2 imports=drainmodel,storelog,runhistory,procguard

// Package rewritehistory is the Git plumbing behind carrying unlanded work across a trunk
// history rewrite: it reads the commit map `git filter-repo` writes, replays a candidate's
// commits onto the rewritten base without touching any ref, finds Markdown citations of
// commits the rewrite orphaned, and executes in-place store, candidate, worktree, and
// scrub-safe ref migration (`tillr drain rewrite-history`).
package rewritehistory
