// tillr-arch: layer=1 imports=evidencenorm

// Package graphpolicy is the pure policy function of the item graph
// (docs/design/tillr-graph-is-the-path.md, Section 5): Evaluate reads one item's
// graph and a closed set of facts and returns the transformation to apply and the
// waits that remain. It holds no clock, store handle, file or process, so the same
// inputs always give the same output, and it is distinct from the stateful backend
// seat-policy package (internal/policy).
package graphpolicy
