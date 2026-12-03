// Package judgesettle holds the loop-free judge-settlement value types for
// tillr-drain: the Candidate one item's work on one lane is carried as through the
// gate, land and verdict steps, the judge receipt it retains, the flake claims a
// worker submits, and the verify-refusal feedback and piece-scope escape records.
// The Loop-bound judge, parallel, landing-call and gate-recovery orchestration stays
// in the drain package and reaches these types through drain/judgesettle_bridge.go.
//
// tillr-arch: layer=8 imports=runhistory,stager,steps,flowgraph
package judgesettle
