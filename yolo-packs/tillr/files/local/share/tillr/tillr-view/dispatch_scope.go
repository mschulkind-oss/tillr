package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/mschulkind-oss/tillr/store"
)

func readDispatchIntakeSourcesFromReader(r *store.Reader) ([]string, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	var raw string
	if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='dispatch_intake_sources'`).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var sources []string
	if err := json.Unmarshal([]byte(raw), &sources); err != nil {
		return nil, err
	}
	return sources, nil
}

func readDispatchIntakeSources(ctx context.Context, storePath string) ([]string, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer s.Close()
	var sources []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		sources, readErr = readDispatchIntakeSourcesFromReader(r)
		return readErr
	})
	return sources, err
}
