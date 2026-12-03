package heavy

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// ReleaseModeKey is the drain_runtime_config key for v1 release stabilization mode.
const ReleaseModeKey = "release_mode"

// ReleaseModeState is the persisted release/stabilization mode state.
type ReleaseModeState struct {
	Enabled   bool   `json:"enabled"`
	Source    string `json:"source,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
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
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	enabled, parseErr := ParseReleaseModeBool(raw)
	if parseErr != nil {
		return parseErr
	}
	out.Enabled = enabled
	out.Source = source
	out.UpdatedAt = updatedAt
	out.UpdatedBy = updatedBy
	return nil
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
