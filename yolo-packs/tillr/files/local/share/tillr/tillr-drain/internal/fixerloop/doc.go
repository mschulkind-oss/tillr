// Package fixerloop holds the loop-free trunk-fixer rules for tillr-drain: the
// fixer-path expansion, the fixer rebase-conflict value, the resolved-fixer run
// settlement row, the live-fixer and waiting-candidate store readers, the disabled-list
// diff the repair gate reads, and the flaky-repair name and file helpers. The Loop-,
// Candidate- and ProcessSteps-bound gate, resolve and quarantine glue stays in the drain
// package.
//
// tillr-arch: layer=8 imports=drainmodel,boundary,storelog,runhistory,procguard
package fixerloop
