// Package heavyproof holds the loop-free heavy-proof rules for tillr-drain: the heavy
// status line, the revert and disable landing ids and payloads, the red-cap event and
// its error, the explicit fixer-link rules, and the per-process heavy-proof state one
// loop keeps. The Loop- and ProcessSteps-bound proof scheduling, revert, disable and
// fixer-link glue stays in the drain package.
//
// tillr-arch: layer=10 imports=drainmodel,mechanicjob,boundary,gatespans,fixerloop,trunkland,graphwire,graphpolicy,storelog,detachedpool
package heavyproof
