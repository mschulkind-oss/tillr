package gate

import "github.com/mschulkind-oss/tillr-gate/internal/storage"

// ResolveEphemeralDir selects the shared check-scratch root, honoring
// TILLR_EPHEMERAL_DIR and spilling to disk when Tier-1 headroom is low.
func ResolveEphemeralDir(fallbackDir string) string {
	return storage.ResolveEphemeralDir(fallbackDir)
}
