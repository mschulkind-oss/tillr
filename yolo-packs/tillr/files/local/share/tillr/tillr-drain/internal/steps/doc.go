// tillr-arch: layer=4 imports=drainmodel,runhistory,gatespans,scratchclean

// Package steps holds the Layer-4 value types and standalone primitives of the
// drain's gate, land and run steps: the gate outcome, the inherited-failure
// record, the failing-check reader and the run-output readers. The
// Candidate-bound ProcessSteps stays in the drain package.
package steps
