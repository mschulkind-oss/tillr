// Package runrecovery routes run-recovery dispositions (breaker holds,
// missing or unjudged run rows, repeating calls) through the generated
// run-recovery state machine. Its handlers are pure and import no other
// internal package.
//
// tillr-arch: layer=0 imports=
package runrecovery
