// Package outsidework settles worker-surfaced outside-work reports and self-blocks
// inside a single store.WriteTx with cycle detection, chain-depth bounds, and
// drain_runtime_config overrides.
//
// tillr-arch: layer=0
package outsidework
