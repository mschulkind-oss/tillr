package drain

import (
	"context"
	"errors"
	"os/user"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/heavycadence"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr/store"
)

var errReleaseModeHeld = errors.New("landing held while release stabilization mode is active")

// SetReleaseMode persists v1 release/stabilization mode in drain_runtime_config.
func SetReleaseMode(ctx context.Context, path string, enabled bool) (bool, error) {
	operator, err := user.Current()
	if err != nil {
		return false, err
	}
	return setReleaseModeWithActor(ctx, path, enabled, operator.Username, time.Now().UTC(), "")
}

func setReleaseModeWithActor(ctx context.Context, path string, enabled bool, actor string, at time.Time, reason string) (bool, error) {
	return heavycadence.SetReleaseMode(ctx, path, enabled, "operator", actor, at, func(tx *store.Tx, prev *bool, next bool) error {
		payload := map[string]any{"key": heavycadence.ReleaseModeKey, "previous": prev, "value": next, "source": "operator", "updated_by": actor}
		if reason != "" {
			payload["reason"] = reason
		}
		return appendEffectOn(tx, configChangedKind, "drain-config", heavycadence.ReleaseModeKey, payload, at)
	})
}

// ReadReleaseMode reads the persisted v1 release/stabilization mode state.
func ReadReleaseMode(ctx context.Context, path string) (heavycadence.ReleaseModeState, error) {
	return heavycadence.ReadReleaseMode(ctx, path)
}

// SetReleaseCutoff persists a Stage 1 release priority cutoff in drain_runtime_config.
func SetReleaseCutoff(ctx context.Context, path, target string) (heavycadence.ReleaseCutoff, bool, error) {
	operator, err := user.Current()
	if err != nil {
		return heavycadence.ReleaseCutoff{}, false, err
	}
	return setReleaseCutoffWithActor(ctx, path, target, operator.Username, time.Now().UTC())
}

func setReleaseCutoffWithActor(ctx context.Context, path, target, actor string, at time.Time) (heavycadence.ReleaseCutoff, bool, error) {
	return heavycadence.SetReleaseCutoff(ctx, path, target, "operator", actor, at, func(tx *store.Tx, prev *heavycadence.ReleaseCutoff, next heavycadence.ReleaseCutoff) error {
		payload := map[string]any{"key": heavycadence.ReleaseCutoffKey, "previous": prev, "value": next, "source": "operator", "updated_by": actor}
		return appendEffectOn(tx, configChangedKind, "drain-config", heavycadence.ReleaseCutoffKey, payload, at)
	})
}

// ClearReleaseCutoff removes any active Stage 1 release priority cutoff.
func ClearReleaseCutoff(ctx context.Context, path string) (bool, error) {
	operator, err := user.Current()
	if err != nil {
		return false, err
	}
	return clearReleaseCutoffWithActor(ctx, path, operator.Username, time.Now().UTC())
}

func clearReleaseCutoffWithActor(ctx context.Context, path, actor string, at time.Time) (bool, error) {
	return heavycadence.ClearReleaseCutoff(ctx, path, func(tx *store.Tx, prev *heavycadence.ReleaseCutoff) error {
		payload := map[string]any{"key": heavycadence.ReleaseCutoffKey, "previous": prev, "value": nil, "source": "operator", "updated_by": actor}
		return appendEffectOn(tx, configChangedKind, "drain-config", heavycadence.ReleaseCutoffKey, payload, at)
	})
}

func (l *Loop) isReleaseMode(ctx context.Context) bool {
	if l == nil || l.cfg.Store == "" {
		return false
	}
	st, err := heavycadence.ReadReleaseMode(ctx, l.cfg.Store)
	return err == nil && st.Enabled
}

func heavyWatermarkUnjudgedWithoutFailures(status HeavyStatus) bool {
	return status.Result == "unjudged" && len(status.FailingChecks) == 0
}

func (l *Loop) heavyWatermarkUnjudged(ctx context.Context) bool {
	if l == nil || l.cfg.Root == "" {
		return false
	}
	status, err := ReadHeavyStatusForBranch(ctx, l.cfg.Root, l.cfg.Store, l.trunkRef())
	if err != nil {
		return false
	}
	return heavyWatermarkUnjudgedWithoutFailures(status)
}

func (l *Loop) unjudgedReleaseNeedsProof(ctx context.Context, tip string) bool {
	if l == nil || l.cfg.Root == "" || !l.isReleaseMode(ctx) {
		return false
	}
	status, err := ReadHeavyStatusForBranch(ctx, l.cfg.Root, l.cfg.Store, l.trunkRef())
	if err != nil || !heavyWatermarkUnjudgedWithoutFailures(status) {
		return false
	}
	if tip != "" {
		return status.GreenCommit != tip
	}
	return status.GreenCommit == "" || status.GreenCommit != status.TipCommit
}

func (l *Loop) resetAttemptedForUnjudgedReleaseMode(tip string) {
	if l == nil {
		return
	}
	l.heavyState.Mu.Lock()
	if !l.heavyState.Running && (tip == "" || l.heavyState.Attempted == tip) {
		l.heavyState.Attempted = ""
	}
	l.heavyState.Mu.Unlock()
}

func isRequestOrInterruptLanding(itemID, intakeSource string, express bool) bool {
	if express {
		return true
	}
	if strings.HasPrefix(itemID, "item-request-") || strings.HasPrefix(itemID, "item-interrupt-") {
		return true
	}
	return slices.Contains(runtimeconfig.InterruptIntakeSources, intakeSource)
}

func readItemReleaseLandingMeta(r *store.Reader, itemID, fallbackIntakeSource string) (string, bool) {
	intakeSource := fallbackIntakeSource
	if r == nil || itemID == "" {
		return intakeSource, false
	}
	var expressInt int
	var hasIntakeSource bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name = 'intake_source')`).Scan(&hasIntakeSource); err == nil && hasIntakeSource {
		var dbSource string
		if err := r.QueryRow(`SELECT COALESCE(intake_source, ''), COALESCE(express, 0) FROM items WHERE item_id = ?`, itemID).Scan(&dbSource, &expressInt); err == nil {
			if dbSource != "" {
				intakeSource = dbSource
			}
		}
		return intakeSource, expressInt != 0
	}
	_ = r.QueryRow(`SELECT COALESCE(express, 0) FROM items WHERE item_id = ?`, itemID).Scan(&expressInt)
	return intakeSource, expressInt != 0
}

func workCandidateIntakeSource(work *pendingWork) string {
	if work == nil {
		return ""
	}
	if work.Candidate != nil && work.Candidate.IntakeSource != "" {
		return work.Candidate.IntakeSource
	}
	return work.Decision.IntakeSource
}

func (l *Loop) releaseModeHoldsItemWithStatus(r *store.Reader, itemID, intakeSource string, releaseUnjudged bool) bool {
	if IsReleaseStabilizationItem(itemID) {
		return false
	}
	if releaseUnjudged {
		src, express := readItemReleaseLandingMeta(r, itemID, intakeSource)
		if isRequestOrInterruptLanding(itemID, src, express) {
			return false
		}
	}
	return true
}

func (l *Loop) releaseModeHoldsLanding(ctx context.Context, r *store.Reader, itemID, intakeSource string) bool {
	if IsReleaseStabilizationItem(itemID) {
		return false
	}
	if !l.isReleaseMode(ctx) {
		return false
	}
	if !l.heavyWatermarkUnjudged(ctx) {
		return true
	}
	if r != nil {
		return l.releaseModeHoldsItemWithStatus(r, itemID, intakeSource, true)
	}
	if l.cfg.Store != "" {
		if s, err := store.OpenRead(ctx, l.cfg.Store); err == nil {
			defer s.Close()
			held := true
			_ = s.ReadTx(ctx, func(rd *store.Reader) error {
				held = l.releaseModeHoldsItemWithStatus(rd, itemID, intakeSource, true)
				return nil
			})
			return held
		}
	}
	return !isRequestOrInterruptLanding(itemID, intakeSource, false)
}

func (l *Loop) clearReleaseModeOnGreen(ctx context.Context, tip string) {
	if l != nil && l.cfg.Store != "" {
		if ok, _, err := heavy.ShouldClearReleaseModeOnGreen(ctx, l.isReleaseMode(ctx), "green", tip); err == nil && ok {
			if changed, err := setReleaseModeWithActor(ctx, l.cfg.Store, false, "tillr-drain", l.nowTimeUTC(), "heavy-gate-green"); err == nil && changed {
				l.reportf("loop: release mode cleared: heavy gate passed at %s\n", shortSHA(tip))
				l.signalPassWake()
			}
		}
	}
}

func (l *Loop) heavyCadenceDue(ctx context.Context, tip string) (bool, string) {
	return heavycadence.CheckDue(ctx, l.cfg.Root, l.cfg.Store, l.gatePolicy.HeavyCadence, tip, l.nowTimeUTC())
}

func (l *Loop) recordHeavyCadenceRun(ctx context.Context, run HeavyRun) {
	heavycadence.RecordRun(ctx, l.cfg.Root, run.TipSHA, run.Result, l.nowTimeUTC())
}

func (l *Loop) decoupleHeavyFailures(ctx context.Context) bool {
	if l == nil {
		return false
	}
	out, err := heavy.EvaluateReleaseGate(ctx, l.isReleaseMode(ctx), false, l.gatePolicy.HeavyCadence.DecoupleTrunk)
	return err == nil && out.DecoupleHeavyFailures
}

func (l *Loop) holdReleaseMode(ctx context.Context, candidate Candidate) error {
	l.reportf("loop: %s held from landing by release stabilization mode\n", candidate.ItemID)
	return errReleaseModeHeld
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
	})
}
