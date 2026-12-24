package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/detachedrecovery"
)

const detachedSlotRecoveryKind = detachedrecovery.Kind

type DetachedSlotRecovery = detachedrecovery.Recovery

// RecoverAbandonedDetachedSlots runs one fail-closed detached-slot recovery pass.
func RecoverAbandonedDetachedSlots(ctx context.Context, opts detachedpool.RecoverOptions) (detachedpool.RecoveryReport, error) {
	return detachedrecovery.Recover(ctx, opts)
}
