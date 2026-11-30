// tillr-arch: layer=0 imports=

// Package rewritehistory is the Git plumbing behind carrying unlanded work across a trunk
// history rewrite: it reads the commit map `git filter-repo` writes, replays a candidate's
// commits onto the rewritten base without touching any ref, and finds Markdown citations of
// commits the rewrite orphaned. It reads and writes Git objects only; refs, the store and
// worktrees belong to the caller.
package rewritehistory
