package heavycadence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

// ReleaseModeKey is the drain_runtime_config key for v1 release stabilization mode.
const ReleaseModeKey = heavy.ReleaseModeKey

// ReleaseCutoffKey is the drain_runtime_config key for Stage 1 release priority cutoff.
const ReleaseCutoffKey = heavy.ReleaseCutoffKey

// ReleaseModeState is the persisted release/stabilization mode state.
type ReleaseModeState = heavy.ReleaseModeState

// ReleaseCutoff is the persisted Stage 1 release priority cutoff.
type ReleaseCutoff = heavy.ReleaseCutoff

// ReadReleaseMode reads release_mode from drain_runtime_config.
func ReadReleaseMode(ctx context.Context, storePath string) (ReleaseModeState, error) {
	return heavy.ReadReleaseMode(ctx, storePath)
}

// ReadReleaseModeFromReader reads release_mode inside an existing read transaction.
func ReadReleaseModeFromReader(r *store.Reader, out *ReleaseModeState) error {
	return heavy.ReadReleaseModeFromReader(r, out)
}

// SetReleaseMode writes release_mode to drain_runtime_config and invokes onChanged
// inside the same write transaction when the value actually changed.
func SetReleaseMode(
	ctx context.Context,
	storePath string,
	enabled bool,
	source, updatedBy string,
	at time.Time,
	onChanged func(tx *store.Tx, previous *bool, next bool) error,
) (bool, error) {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return false, err
	}
	defer s.Close()
	changed := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RuntimeConfigSchema); err != nil {
			return err
		}
		var prevRaw string
		var previous *bool
		scanErr := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, ReleaseModeKey).Scan(&prevRaw)
		if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		if scanErr == nil {
			b, err := heavy.ParseReleaseModeBool(prevRaw)
			if err != nil {
				return err
			}
			previous = &b
		}
		currentEnabled := previous != nil && *previous
		trOut, _, trErr := heavy.TransitionReleaseMode(ctx, currentEnabled, enabled, source, updatedBy, "")
		if trErr != nil {
			return trErr
		}
		if previous != nil && !trOut.Changed {
			return nil
		}
		val := "false"
		if trOut.Enabled {
			val = "true"
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES(?,?,?,?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`,
			ReleaseModeKey, val, source, at.UTC().Format(time.RFC3339Nano), updatedBy); err != nil {
			return err
		}
		changed = true
		if onChanged != nil {
			return onChanged(tx, previous, trOut.Enabled)
		}
		return nil
	})
	return changed, err
}

// SetReleaseCutoff resolves target (item ID, synced ## milestone heading/prefix, or rank
// token), persists release_cutoff in drain_runtime_config, and invokes onChanged when changed.
func SetReleaseCutoff(
	ctx context.Context,
	storePath, target, source, updatedBy string,
	at time.Time,
	onChanged func(tx *store.Tx, previous *ReleaseCutoff, next ReleaseCutoff) error,
) (ReleaseCutoff, bool, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return ReleaseCutoff{}, false, fmt.Errorf("release-mode: --stop-after requires a non-empty target")
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return ReleaseCutoff{}, false, err
	}
	defer s.Close()
	var resolved ReleaseCutoff
	changed := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RuntimeConfigSchema); err != nil {
			return err
		}
		var rErr error
		resolved, rErr = resolveReleaseCutoff(tx.Reader(), target)
		if rErr != nil {
			return rErr
		}
		var prevRaw string
		var previous *ReleaseCutoff
		scanErr := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, ReleaseCutoffKey).Scan(&prevRaw)
		if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		if scanErr == nil {
			var prev ReleaseCutoff
			if err := json.Unmarshal([]byte(prevRaw), &prev); err == nil {
				previous = &prev
			}
		}
		if previous != nil && previous.Target == resolved.Target && previous.Kind == resolved.Kind &&
			previous.Rank == resolved.Rank && previous.ItemID == resolved.ItemID && previous.Milestone == resolved.Milestone {
			return nil
		}
		raw, err := json.Marshal(resolved)
		if err != nil {
			return err
		}
		stamp := at.UTC().Format(time.RFC3339Nano)
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES(?,?,?,?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`,
			ReleaseCutoffKey, string(raw), source, stamp, updatedBy); err != nil {
			return err
		}
		resolved.Source = source
		resolved.UpdatedAt = stamp
		resolved.UpdatedBy = updatedBy
		changed = true
		if onChanged != nil {
			return onChanged(tx, previous, resolved)
		}
		return nil
	})
	return resolved, changed, err
}

// ClearReleaseCutoff removes any active release_cutoff from drain_runtime_config.
func ClearReleaseCutoff(
	ctx context.Context,
	storePath string,
	onChanged func(tx *store.Tx, previous *ReleaseCutoff) error,
) (bool, error) {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return false, err
	}
	defer s.Close()
	changed := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
			return err
		}
		var prevRaw string
		scanErr := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, ReleaseCutoffKey).Scan(&prevRaw)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return nil
		}
		if scanErr != nil {
			return scanErr
		}
		var prev ReleaseCutoff
		var previous *ReleaseCutoff
		if err := json.Unmarshal([]byte(prevRaw), &prev); err == nil {
			previous = &prev
		}
		if _, err := tx.Exec(`DELETE FROM drain_runtime_config WHERE key=?`, ReleaseCutoffKey); err != nil {
			return err
		}
		changed = true
		if onChanged != nil {
			return onChanged(tx, previous)
		}
		return nil
	})
	return changed, err
}

func resolveReleaseCutoff(r *store.Reader, target string) (ReleaseCutoff, error) {
	var hasItems bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='items')`).Scan(&hasItems); err != nil {
		return ReleaseCutoff{}, err
	}
	hasMilestoneCol := false
	if hasItems {
		var cnt int
		if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_milestone'`).Scan(&cnt); err == nil && cnt > 0 {
			hasMilestoneCol = true
		}
		var itemID, rank, milestone string
		query := `SELECT item_id, COALESCE(rank, ''), '' FROM items WHERE item_id = ?`
		if hasMilestoneCol {
			query = `SELECT item_id, COALESCE(rank, ''), COALESCE(roadmap_milestone, '') FROM items WHERE item_id = ?`
		}
		err := r.QueryRow(query, target).Scan(&itemID, &rank, &milestone)
		if err == nil {
			if rank == "" {
				return ReleaseCutoff{}, fmt.Errorf("release-mode: item %q has no rank; cannot use as release cutoff", itemID)
			}
			return ReleaseCutoff{
				Target:    target,
				Kind:      "item",
				Rank:      rank,
				ItemID:    itemID,
				Milestone: milestone,
			}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return ReleaseCutoff{}, err
		}
	}

	if hasMilestoneCol {
		norm := strings.TrimSpace(strings.TrimLeft(target, "#"))
		if norm != "" {
			rows, err := r.Query(`SELECT DISTINCT roadmap_milestone FROM items WHERE roadmap_milestone != '' ORDER BY roadmap_milestone`)
			if err != nil {
				return ReleaseCutoff{}, err
			}
			var milestones []string
			for rows.Next() {
				var m string
				if err := rows.Scan(&m); err != nil {
					rows.Close()
					return ReleaseCutoff{}, err
				}
				milestones = append(milestones, m)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return ReleaseCutoff{}, err
			}
			if matched, err := matchMilestoneHeading(milestones, norm); err != nil {
				return ReleaseCutoff{}, err
			} else if matched != "" {
				var itemID, rank string
				err := r.QueryRow(
					`SELECT item_id, rank FROM items WHERE roadmap_milestone = ? AND rank != '' ORDER BY rank DESC, item_id DESC LIMIT 1`,
					matched,
				).Scan(&itemID, &rank)
				if errors.Is(err, sql.ErrNoRows) {
					return ReleaseCutoff{}, fmt.Errorf("release-mode: milestone %q has no ranked items", matched)
				}
				if err != nil {
					return ReleaseCutoff{}, err
				}
				return ReleaseCutoff{
					Target:    target,
					Kind:      "milestone",
					Rank:      rank,
					ItemID:    itemID,
					Milestone: matched,
				}, nil
			}
		}
	}

	if strings.HasPrefix(target, "#") {
		return ReleaseCutoff{}, fmt.Errorf("release-mode: %q did not match any synced ## milestone heading", target)
	}
	if isValidRankToken(target) {
		return ReleaseCutoff{
			Target: target,
			Kind:   "rank",
			Rank:   target,
		}, nil
	}
	return ReleaseCutoff{}, fmt.Errorf("release-mode: --stop-after %q did not match any item, synced milestone, or valid rank token", target)
}

func matchMilestoneHeading(milestones []string, norm string) (string, error) {
	var boundary, prefix []string
	for _, m := range milestones {
		if m == norm {
			return m, nil
		}
		if strings.HasPrefix(m, norm) {
			prefix = append(prefix, m)
			if len(m) > len(norm) {
				switch m[len(norm)] {
				case ':', ' ', '-', '/':
					boundary = append(boundary, m)
				}
			}
		}
	}
	if len(boundary) == 1 {
		return boundary[0], nil
	}
	if len(boundary) > 1 {
		return "", fmt.Errorf("release-mode: milestone prefix %q is ambiguous (%s)", norm, strings.Join(boundary, ", "))
	}
	if len(prefix) == 1 {
		return prefix[0], nil
	}
	if len(prefix) > 1 {
		return "", fmt.Errorf("release-mode: milestone prefix %q is ambiguous (%s)", norm, strings.Join(prefix, ", "))
	}
	return "", nil
}

func isValidRankToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z')) {
			return false
		}
	}
	return true
}

// HeavyWatermarkUnjudgedWithoutFailures reports whether the heavy watermark is
// unjudged with no failing checks.
func HeavyWatermarkUnjudgedWithoutFailures(status heavy.HeavyStatus) bool {
	return status.Result == "unjudged" && len(status.FailingChecks) == 0
}

// UnjudgedReleaseNeedsProof reports whether an active release mode with an
// unjudged heavy watermark still needs a proof run at tip.
func UnjudgedReleaseNeedsProof(ctx context.Context, root, storePath, trunkRef, tip string, releaseMode bool) bool {
	if root == "" || !releaseMode {
		return false
	}
	status, err := heavyrun.ReadHeavyStatusForBranch(ctx, root, storePath, trunkRef)
	if err != nil || !HeavyWatermarkUnjudgedWithoutFailures(status) {
		return false
	}
	if tip != "" {
		return status.GreenCommit != tip
	}
	return status.GreenCommit == "" || status.GreenCommit != status.TipCommit
}

// IsRequestOrInterruptLanding reports whether an item is an express, request,
// or interrupt-intake item permitted to land while release mode is unjudged.
func IsRequestOrInterruptLanding(itemID, intakeSource string, express bool) bool {
	if express {
		return true
	}
	if strings.HasPrefix(itemID, "item-request-") || strings.HasPrefix(itemID, "item-interrupt-") {
		return true
	}
	return slices.Contains(runtimeconfig.InterruptIntakeSources, intakeSource)
}

// ReadItemReleaseLandingMeta reads intake_source and express metadata for itemID
// from the store reader, falling back to fallbackIntakeSource when absent.
func ReadItemReleaseLandingMeta(r *store.Reader, itemID, fallbackIntakeSource string) (string, bool) {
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

// ReleaseModeHoldsItemWithStatus reports whether release mode holds itemID from
// landing given whether the heavy watermark is currently unjudged.
func ReleaseModeHoldsItemWithStatus(r *store.Reader, itemID, intakeSource string, releaseUnjudged bool) bool {
	if drainmodel.IsReleaseStabilizationItem(itemID) {
		return false
	}
	if releaseUnjudged {
		src, express := ReadItemReleaseLandingMeta(r, itemID, intakeSource)
		if IsRequestOrInterruptLanding(itemID, src, express) {
			return false
		}
	}
	return true
}

// ReleaseModeHoldsLanding reports whether release mode holds itemID from landing,
// checking heavy watermark status and store metadata as needed.
func ReleaseModeHoldsLanding(ctx context.Context, root, storePath, trunkRef string, r *store.Reader, itemID, intakeSource string, releaseMode bool) bool {
	if drainmodel.IsReleaseStabilizationItem(itemID) {
		return false
	}
	if !releaseMode {
		return false
	}
	unjudged := false
	if root != "" {
		if status, err := heavyrun.ReadHeavyStatusForBranch(ctx, root, storePath, trunkRef); err == nil {
			unjudged = HeavyWatermarkUnjudgedWithoutFailures(status)
		}
	}
	if !unjudged {
		return true
	}
	if r != nil {
		return ReleaseModeHoldsItemWithStatus(r, itemID, intakeSource, true)
	}
	if storePath != "" {
		if s, err := store.OpenRead(ctx, storePath); err == nil {
			defer s.Close()
			held := true
			_ = s.ReadTx(ctx, func(rd *store.Reader) error {
				held = ReleaseModeHoldsItemWithStatus(rd, itemID, intakeSource, true)
				return nil
			})
			return held
		}
	}
	return !IsRequestOrInterruptLanding(itemID, intakeSource, false)
}
