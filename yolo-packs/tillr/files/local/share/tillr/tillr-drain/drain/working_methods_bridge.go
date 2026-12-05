package drain

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/workingmethods"
	"github.com/mschulkind-oss/tillr/settings"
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

type workingMethodsSelectResult = workingmethods.SelectResult

func selectStageWorkingMethods(ctx context.Context, root, dbPath, itemID, runID string, fence, taskPaths []string) (string, workingMethodsSelectResult) {
	cfg, _ := settings.Read(root)
	rendered, res, err := workingmethods.StageMethodText(ctx, dbPath, workingmethods.StageContext{
		ItemID: itemID, RunID: runID, EffectiveFence: fence, TaskPaths: taskPaths, Quote: quoteBriefLines,
	}, cfg.WorkingMethods.BriefScope)
	if err != nil {
		return "", workingMethodsSelectResult{}
	}
	return rendered, res
}

func recordStageWorkingMethodDeliveries(ctx context.Context, dbPath, runID, itemID string, res workingMethodsSelectResult, at time.Time) {
	_ = workingmethods.RecordBriefDeliveries(ctx, dbPath, runID, itemID, res, at)
}

func extractTaskPathsForMethod(texts ...string) []string {
	return workingmethods.ExtractTaskPaths(texts...)
}

func (l *Loop) checkToolingObstacleMethod(ctx context.Context, itemID, runID string, o Obstacle) (workingmethods.ObstacleCheckResult, error) {
	return workingmethods.CheckToolingObstacle(ctx, l.cfg.Store, itemID, runID, o.Field("COMMAND"), o.List("PATHS"), o.Field("EVIDENCE"), l.postLandingSettings().WorkingMethods, l.cfg.Now())
}
