// Package drainstate projects the public, read-only drain state needed by consumers
// that must not import tillr-drain internal packages.
package drainstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/mschulkind-oss/tillr/store"
)

// Mode is one active drain dispatch mode.
type Mode string

const (
	ModeAll    Mode = "all"
	ModeScoped Mode = "scoped"
	ModeOnly   Mode = "only"
	ModeNone   Mode = "none"
)

// ProjectActiveMode resolves the existing dispatch rows without interpreting
// any adapter-specific or drain-internal policy.
func ProjectActiveMode(sources []string, sourcesSet bool, roadmaps []string) Mode {
	if sourcesSet {
		if len(sources) == 0 {
			return ModeNone
		}
		return ModeOnly
	}
	if len(roadmaps) > 0 {
		return ModeScoped
	}
	return ModeAll
}

// ActiveMode reads the active dispatch mode from storePath. A missing store or
// missing runtime table means the default all mode.
func ActiveMode(ctx context.Context, storePath string) (Mode, error) {
	if storePath == "" {
		return ModeAll, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ModeAll, nil
		}
		return "", err
	}
	defer s.Close()
	var mode Mode
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		mode, readErr = ActiveModeFromReader(r)
		return readErr
	})
	return mode, err
}

// ActiveModeFromReader projects the mode inside an existing read transaction.
func ActiveModeFromReader(r *store.Reader) (Mode, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return ModeAll, err
	}

	sources, sourcesSet, err := readStringArrayRow(r, "dispatch_intake_sources")
	if err != nil {
		return "", err
	}
	roadmaps, _, err := readStringArrayRow(r, "dispatch_roadmap_focus")
	if err != nil {
		return "", err
	}
	return ProjectActiveMode(sources, sourcesSet, roadmaps), nil
}

func readStringArrayRow(r *store.Reader, key string) ([]string, bool, error) {
	var raw string
	err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, false, fmt.Errorf("drainstate: decode %s: %w", key, err)
	}
	return values, true, nil
}
