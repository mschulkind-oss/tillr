// tillr-arch: layer=1 imports=drainmodel,openquestions

// Package depgraph resolves inter-document question dependencies, transitive blockedOn
// target chains, external blockers, question-level dependency cycles, and missing target
// documents or fragments for tillr-drain.
package depgraph
