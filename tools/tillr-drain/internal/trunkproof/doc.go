// tillr-arch: layer=0 imports=

// Package trunkproof declares the Trunk proof state machine (unproved, proving, proved,
// failed) keyed by (trunk_sha, proof_epoch), and evaluates deterministic release of
// trunk-red holds when a descendant tip reaches proved.
package trunkproof
