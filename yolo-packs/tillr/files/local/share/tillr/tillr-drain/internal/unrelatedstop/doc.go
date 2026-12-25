// tillr-arch: layer=4 imports=drainmodel,holdcause

// Package unrelatedstop stops new dispatch when one failure holds two items that share no
// file. Such a failure is far more often the machinery's than either item's, so the loop
// files one defect item for it and dispatches nothing new until that item lands. The
// failure is the stage and normalized error of the hold-cause statements internal/holdcause
// records. See docs/reference/tillr-convergence.md (D-TC3).
package unrelatedstop
