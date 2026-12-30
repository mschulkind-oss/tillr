// tillr-arch: layer=1 imports=sharedlanedeps

// Package detachedpool provides a shared warm detached-worktree pool placed on
// Tier 1 (TILLR_EPHEMERAL_DIR / os.TempDir()) with conservative statfs-based
// spillover to Tier 2 (TILLR_SCRATCH_DIR / <lane-root>/.pool-detached).
package detachedpool
