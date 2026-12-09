package heavy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// ReleaseModeKey is the drain_runtime_config key for v1 release stabilization mode.
const ReleaseModeKey = "release_mode"

// ReleaseCutoffKey is the drain_runtime_config key for Stage 1 release priority cutoff.
const ReleaseCutoffKey = "release_cutoff"

// ReleaseCutoff is the persisted Stage 1 release priority cutoff.
type ReleaseCutoff struct {
	Target    string `json:"target"`
	Kind      string `json:"kind"`
	Rank      string `json:"rank"`
	ItemID    string `json:"item_id,omitempty"`
	Milestone string `json:"milestone,omitempty"`
	Source    string `json:"source,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
}

// ReleaseModeState is the persisted release/stabilization mode state.
type ReleaseModeState struct {
	Enabled   bool           `json:"enabled"`
	Source    string         `json:"source,omitempty"`
	UpdatedAt string         `json:"updated_at,omitempty"`
	UpdatedBy string         `json:"updated_by,omitempty"`
	Cutoff    *ReleaseCutoff `json:"cutoff,omitempty"`
}

// ReadReleaseMode reads release_mode from drain_runtime_config.
// An absent table or absent row returns Enabled=false, err=nil.
func ReadReleaseMode(ctx context.Context, storePath string) (ReleaseModeState, error) {
	if storePath == "" {
		return ReleaseModeState{}, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return ReleaseModeState{}, err
	}
	defer s.Close()
	var out ReleaseModeState
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return ReadReleaseModeFromReader(r, &out)
	})
	return out, err
}

// ReadReleaseModeFromReader reads release_mode inside an existing read transaction.
func ReadReleaseModeFromReader(r *store.Reader, out *ReleaseModeState) error {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return err
	}
	var raw, source, updatedAt, updatedBy string
	err := r.QueryRow(`SELECT value_json, source, updated_at, updated_by FROM drain_runtime_config WHERE key=?`, ReleaseModeKey).
		Scan(&raw, &source, &updatedAt, &updatedBy)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		enabled, parseErr := ParseReleaseModeBool(raw)
		if parseErr != nil {
			return parseErr
		}
		out.Enabled = enabled
		out.Source = source
		out.UpdatedAt = updatedAt
		out.UpdatedBy = updatedBy
	}

	var cutoffRaw, cSource, cUpdatedAt, cUpdatedBy string
	cErr := r.QueryRow(`SELECT value_json, source, updated_at, updated_by FROM drain_runtime_config WHERE key=?`, ReleaseCutoffKey).
		Scan(&cutoffRaw, &cSource, &cUpdatedAt, &cUpdatedBy)
	if errors.Is(cErr, sql.ErrNoRows) {
		return nil
	}
	if cErr != nil {
		return cErr
	}
	var cutoff ReleaseCutoff
	if err := json.Unmarshal([]byte(cutoffRaw), &cutoff); err != nil {
		return err
	}
	if cutoff.Source == "" {
		cutoff.Source = cSource
	}
	if cutoff.UpdatedAt == "" {
		cutoff.UpdatedAt = cUpdatedAt
	}
	if cutoff.UpdatedBy == "" {
		cutoff.UpdatedBy = cUpdatedBy
	}
	if err := resolveDynamicReleaseCutoff(r, &cutoff); err != nil {
		return err
	}
	out.Cutoff = &cutoff
	return nil
}

// resolveDynamicReleaseCutoff refreshes a milestone or item release cutoff against the
// current items table so newly added or re-ranked items inside the same milestone (or
// before a re-ranked anchor item) are evaluated against live ranks rather than the rank
// snapshotted when --stop-after was activated.
func resolveDynamicReleaseCutoff(r *store.Reader, cutoff *ReleaseCutoff) error {
	if cutoff == nil {
		return nil
	}
	switch cutoff.Kind {
	case "milestone":
		if cutoff.Milestone == "" {
			return nil
		}
		var hasItems bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='items')`).Scan(&hasItems); err != nil || !hasItems {
			return err
		}
		var hasMilestone int
		if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_milestone'`).Scan(&hasMilestone); err != nil || hasMilestone == 0 {
			return err
		}
		var itemID, rank string
		err := r.QueryRow(
			`SELECT item_id, rank FROM items WHERE roadmap_milestone = ? AND rank != '' ORDER BY rank DESC, item_id DESC LIMIT 1`,
			cutoff.Milestone,
		).Scan(&itemID, &rank)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		cutoff.ItemID = itemID
		cutoff.Rank = rank
		return nil
	case "item":
		if cutoff.ItemID == "" {
			return nil
		}
		var hasItems bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='items')`).Scan(&hasItems); err != nil || !hasItems {
			return err
		}
		var hasMilestone int
		if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_milestone'`).Scan(&hasMilestone); err != nil {
			return err
		}
		query := `SELECT COALESCE(rank, ''), '' FROM items WHERE item_id = ?`
		if hasMilestone > 0 {
			query = `SELECT COALESCE(rank, ''), COALESCE(roadmap_milestone, '') FROM items WHERE item_id = ?`
		}
		var rank, milestone string
		err := r.QueryRow(query, cutoff.ItemID).Scan(&rank, &milestone)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if rank != "" {
			cutoff.Rank = rank
		}
		if hasMilestone > 0 {
			cutoff.Milestone = milestone
		}
		return nil
	default:
		return nil
	}
}

// ParseReleaseModeBool parses a stored boolean or 0/1 value for release_mode.
func ParseReleaseModeBool(raw string) (bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "1" {
		return true, nil
	}
	if trimmed == "0" {
		return false, nil
	}
	return strconv.ParseBool(trimmed)
}

// TransitionReleaseMode routes a release-mode enable/disable transition through
// the statemap-generated Step router.
func TransitionReleaseMode(ctx context.Context, currentEnabled bool, targetEnabled bool, source, actor, reason string) (SetReleaseModeOutput, State, error) {
	tr, err := Step(
		ctx,
		ReleaseModeStateForEnabled(currentEnabled),
		EventSetReleaseMode,
		SetReleaseModeInput{
			Enabled: targetEnabled,
			Source:  source,
			Actor:   actor,
			Reason:  reason,
		},
		DefaultHandlers{},
	)
	if err != nil {
		return SetReleaseModeOutput{}, "", err
	}
	out, _ := tr.Output.(SetReleaseModeOutput)
	return out, tr.To, nil
}

// ShouldClearReleaseModeOnGreen routes the heavy-gate-green release-mode clear
// decision through the statemap-generated Step router.
func ShouldClearReleaseModeOnGreen(ctx context.Context, currentEnabled bool, runResult, tipSHA string) (bool, State, error) {
	tr, err := Step(
		ctx,
		ReleaseModeStateForEnabled(currentEnabled),
		EventClearReleaseModeOnGreen,
		ClearReleaseModeOnGreenInput{
			RunResult: runResult,
			TipSHA:    tipSHA,
		},
		DefaultHandlers{},
	)
	if err != nil {
		return false, "", err
	}
	out, _ := tr.Output.(ClearReleaseModeOnGreenOutput)
	return out.ShouldClear, tr.To, nil
}

// EvaluateReleaseGate routes landing admission and heavy-failure decoupling
// through the statemap-generated Step router.
func EvaluateReleaseGate(ctx context.Context, currentEnabled, isStabilizationItem, decoupleTrunkPolicy bool) (EvaluateReleaseGateOutput, error) {
	tr, err := Step(
		ctx,
		ReleaseModeStateForEnabled(currentEnabled),
		EventEvaluateReleaseGate,
		EvaluateReleaseGateInput{
			IsStabilizationItem: isStabilizationItem,
			DecoupleTrunkPolicy: decoupleTrunkPolicy,
		},
		DefaultHandlers{},
	)
	if err != nil {
		return EvaluateReleaseGateOutput{}, err
	}
	out, _ := tr.Output.(EvaluateReleaseGateOutput)
	return out, nil
}
