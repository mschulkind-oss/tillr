// tillr-arch: layer=3 imports=drainmodel,runhistory

// Package holdcause records a cause statement beside each post-run hold: the stage that
// failed, the error in a form two runs can share, and the inputs the held run was
// dispatched with. See docs/reference/tillr-convergence.md (D-TC3).
package holdcause
