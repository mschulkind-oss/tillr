// tillr-arch: layer=0 imports=

// Package sharedlanedeps reuses configured dependency directories from the main checkout
// inside lane worktrees while every lockfile is byte-identical. Lane-owned real directories
// and foreign symlinks are never replaced.
package sharedlanedeps
