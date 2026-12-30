package drain

import (
	"context"
	"os/user"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/heavycadence"
	"github.com/mschulkind-oss/tillr/store"
)

// ReadCutoff reads the persisted milestone cutoff state.
func ReadCutoff(ctx context.Context, path string) (heavycadence.CutoffState, error) {
	return heavycadence.ReadCutoff(ctx, path)
}

// SetCutoff persists a milestone cutoff in drain_runtime_config.
func SetCutoff(ctx context.Context, path, target string) (heavycadence.MilestoneCutoff, bool, error) {
	operator, err := user.Current()
	if err != nil {
		return heavycadence.MilestoneCutoff{}, false, err
	}
	return setMilestoneCutoffWithActor(ctx, path, target, operator.Username, time.Now().UTC())
}

func setMilestoneCutoffWithActor(ctx context.Context, path, target, actor string, at time.Time) (heavycadence.MilestoneCutoff, bool, error) {
	return heavycadence.SetCutoff(ctx, path, target, "operator", actor, at, func(tx *store.Tx, prev *heavycadence.MilestoneCutoff, next heavycadence.MilestoneCutoff) error {
		payload := map[string]any{"key": heavycadence.CutoffKey, "previous": prev, "value": next, "source": "operator", "updated_by": actor}
		return appendEffectOn(tx, configChangedKind, "drain-config", heavycadence.CutoffKey, payload, at)
	})
}

// ClearCutoff removes any active milestone cutoff.
func ClearCutoff(ctx context.Context, path string) (bool, error) {
	operator, err := user.Current()
	if err != nil {
		return false, err
	}
	return clearMilestoneCutoffWithActor(ctx, path, operator.Username, time.Now().UTC())
}

func clearMilestoneCutoffWithActor(ctx context.Context, path, actor string, at time.Time) (bool, error) {
	return heavycadence.ClearCutoff(ctx, path, func(tx *store.Tx, prev *heavycadence.MilestoneCutoff) error {
		payload := map[string]any{"key": heavycadence.CutoffKey, "previous": prev, "value": nil, "source": "operator", "updated_by": actor}
		return appendEffectOn(tx, configChangedKind, "drain-config", heavycadence.CutoffKey, payload, at)
	})
}

func (l *Loop) heavyCadenceDue(ctx context.Context, tip string) (bool, string) {
	return heavycadence.CheckDue(ctx, l.cfg.Root, l.cfg.Store, l.gatePolicy.HeavyCadence, tip, l.nowTimeUTC())
}

func (l *Loop) recordHeavyCadenceRun(ctx context.Context, run HeavyRun) {
	heavycadence.RecordRun(ctx, l.cfg.Root, run.TipSHA, run.Result, l.nowTimeUTC())
}

func (l *Loop) decoupleHeavyFailures(context.Context) bool {
	return l != nil && l.gatePolicy.HeavyCadence.DecoupleTrunk
}

// HeavyRepairBaseID answers the deterministic item id prefix (`heavy-repair-<slug>`).
func HeavyRepairBaseID(key string) string {
	return heavycadence.HeavyRepairBaseID(key)
}

func (l *Loop) fileBestEffortHeavyRepairs(ctx context.Context, sha string, checks []HeavyCheck) error {
	if l == nil || l.cfg.Store == "" || len(checks) == 0 {
		return nil
	}
	return heavycadence.FileBestEffortRepairs(ctx, heavycadence.RepairInput{
		Root: l.cfg.Root, StorePath: l.cfg.Store, TrunkRef: l.trunkRef(), TipSHA: sha, Checks: checks,
		Now: l.nowTimeUTC(), LogPathFor: l.heavyLog, ExpandPaths: l.expandFixerPaths,
		FinishedFunc: finishedState, Reportf: l.reportf,
		LinkObligations: func(tx *store.Tx, child string, checks []string) error {
			for _, check := range checks {
				if err := admitHeavyCheck(tx, sha, check, child, l.nowTimeUTC()); err != nil {
					return err
				}
			}
			return nil
		},
	})
}
