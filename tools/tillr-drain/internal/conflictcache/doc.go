// tillr-arch: layer=0 imports=

// Package conflictcache provides a bounded incremental cache for item conflicts
// so recurring drain readers avoid re-scanning the conflicts table on every pass.
package conflictcache
