// Package trunkland holds the loop-free trunk-repair rules for tillr-drain: the trunk
// fixer id and fence, the rolling cadence constants, the open-trunk-red notice, the
// red-path intersection, the check-log joiners and the per-process trunk history state.
// The Loop-, Candidate- and ProcessSteps-bound trunk observation, repair and rolling
// glue stays in the drain package.
//
// tillr-arch: layer=9 imports=drainmodel,docintake
package trunkland
