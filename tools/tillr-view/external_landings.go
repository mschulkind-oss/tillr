package main

import (
	"database/sql"
	"errors"

	"github.com/mschulkind-oss/tillr/store"
)

// externalLandingKind is the event kind the origin reconciliation pass emits once per
// external origin commit it settles an item against (design: external-origin-commit-lifecycles).
const externalLandingKind = "land.external-observed"

// originCursorView is the origin reconciliation cursor: the trunk commit through which
// external origin commits have been reconciled, and when it last advanced.
type originCursorView struct {
	CursorSHA string `json:"cursor_sha"`
	UpdatedAt int64  `json:"updated_at"`
}

// readOriginCursor reads the singleton origin cursor. A store that predates the table,
// or whose table has no row yet, has no cursor to report, so it answers nil with no error.
func readOriginCursor(r *store.Reader) (*originCursorView, error) {
	var have bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='origin_reconcile_cursor')`).Scan(&have); err != nil {
		return nil, err
	}
	if !have {
		return nil, nil
	}
	var c originCursorView
	err := r.QueryRow(`SELECT cursor_sha, updated_at FROM origin_reconcile_cursor WHERE id = 1`).Scan(&c.CursorSHA, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// readExternalLandingCount counts the external landing events the store holds.
func readExternalLandingCount(r *store.Reader) (int, error) {
	var n int
	err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, externalLandingKind).Scan(&n)
	return n, err
}
