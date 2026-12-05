package drain

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/workingmethods"
	"github.com/mschulkind-oss/tillr/store"
)

func (l *Loop) settleLandedWorkingMethods(ctx context.Context, itemID, runID, landedSHA string) {
	if l.cfg.Store == "" {
		return
	}
	if err := workingmethods.SettleLandedRun(ctx, l.cfg.Store, itemID, runID, landedSHA, l.postLandingSettings().WorkingMethods, l.cfg.Now()); err != nil {
		l.reportf("loop: working methods settle for %s (%s): %v\n", itemID, runID, err)
	}
}

func (l *Loop) settleLandedWorkingMethodsInTx(ctx context.Context, tx *store.Tx, itemID, runID string, at time.Time) error {
	return workingmethods.SettleLandedRunInTx(ctx, tx, itemID, runID, "", l.postLandingSettings().WorkingMethods, at)
}
