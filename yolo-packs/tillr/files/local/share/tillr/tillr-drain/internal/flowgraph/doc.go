// Package flowgraph holds the loop-free workflow-graph rules for tillr-drain: the
// workflow loader, expander and binder over the workflow package, the default and
// single-worker workflow lookups, output-wiring and exit validation, proposal graph
// replacement, effective node-run readers, worker-session reasons and the stamped-gate
// fault readers. The Loop-, Decision-, Candidate- and itemRow-bound pass and settlement
// glue stays in the drain package until the judge-settlement extraction.
//
// tillr-arch: layer=7 imports=drainmodel,boundary,runhistory,conflictcheck,policy,splitclosing
package flowgraph
