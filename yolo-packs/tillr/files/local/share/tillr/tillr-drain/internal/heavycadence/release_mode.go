package heavycadence

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

// ReleaseModeKey is the drain_runtime_config key for v1 release stabilization mode.
const ReleaseModeKey = heavy.ReleaseModeKey

// ReleaseModeState is the persisted release/stabilization mode state.
type ReleaseModeState = heavy.ReleaseModeState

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
		if previous != nil && *previous == enabled {
			return nil
		}
		val := "false"
		if enabled {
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
			return onChanged(tx, previous, enabled)
		}
		return nil
	})
	return changed, err
}
