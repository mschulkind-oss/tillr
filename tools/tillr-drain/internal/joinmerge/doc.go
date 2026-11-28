// tillr-arch: layer=2 imports=boundary,drainmodel,runhistory

// Package joinmerge implements in-process three-way tree folding, mirror-only
// conflict filtering, combined commit formatting, and conflict-key computation
// for kind: "join" stages, and the worktree-free replay of kept commits onto a
// moved base (ReplayRange).
package joinmerge
