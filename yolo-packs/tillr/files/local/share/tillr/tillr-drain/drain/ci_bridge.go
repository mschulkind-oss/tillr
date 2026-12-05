package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/hostedci"
	"github.com/mschulkind-oss/tillr/store"
)

// HostedCITarget is one target's read-only hosted CI status (D-CI7 status surface).
type HostedCITarget = hostedci.Target

// ReadHostedCIStatus reads the per-target hosted CI status; nil when none is configured or recorded.
func ReadHostedCIStatus(ctx context.Context, r *store.Reader, root string) ([]HostedCITarget, error) {
	return hostedci.Read(ctx, r, root)
}
