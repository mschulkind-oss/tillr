// Package runtimeconfig reads and writes the operator's runtime overrides in
// drain_runtime_config (D-LD3, D-LD6). Every write or reset runs in one write
// transaction and appends a drain.config-changed event naming the key, the
// previous and new value, the source, the actor and whether a loop was running.
//
// tillr-arch: layer=2 imports=storelog,runhistory
package runtimeconfig
