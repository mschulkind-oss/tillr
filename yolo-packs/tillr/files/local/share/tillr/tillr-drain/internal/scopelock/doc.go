// tillr-arch: layer=0 imports=

// Package scopelock holds the cooperative ownership leases of scoped drains: one
// exclusive flock JSON file per drain and tool, so two drains whose [scope] owns globs
// overlap refuse to run at once, while disjoint drains run side by side.
package scopelock
