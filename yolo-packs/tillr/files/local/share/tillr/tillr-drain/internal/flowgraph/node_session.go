package flowgraph

import (
	"database/sql"
	"errors"

	"github.com/mschulkind-oss/tillr/store"
)

// NodeSessionBinding is the durable conversation owned by one graph seat. A
// route is part of the key because transcripts cannot cross model boundaries.
type NodeSessionBinding struct {
	ItemID            string `json:"item_id"`
	NodeID            string `json:"node_id"`
	Seat              string `json:"seat"`
	Backend           string `json:"backend"`
	Route             string `json:"route"`
	SessionID         string `json:"session_id"`
	LastRunID         string `json:"last_run_id,omitempty"`
	TranscriptLocator string `json:"transcript_locator,omitempty"`
	UpdatedAt         int64  `json:"updated_at,omitempty"`
}

// ReadNodeSession returns the exact route's binding, if any.
func ReadNodeSession(r *store.Reader, itemID, nodeID, seat, backend, route string) (*NodeSessionBinding, error) {
	binding := &NodeSessionBinding{}
	err := r.QueryRow(`SELECT item_id,node_id,seat,backend,route,session_id,last_run_id,transcript_locator,updated_at
FROM node_sessions WHERE item_id=? AND node_id=? AND seat=? AND backend=? AND route=?`, itemID, nodeID, seat, backend, route).
		Scan(&binding.ItemID, &binding.NodeID, &binding.Seat, &binding.Backend, &binding.Route,
			&binding.SessionID, &binding.LastRunID, &binding.TranscriptLocator, &binding.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return binding, nil
}

// ReadPriorNodeSession returns the latest binding on another route for a compact
// cold-start handoff. Exact-route readers must use ReadNodeSession.
func ReadPriorNodeSession(r *store.Reader, itemID, nodeID, seat, backend, route string) (*NodeSessionBinding, error) {
	binding := &NodeSessionBinding{}
	err := r.QueryRow(`SELECT item_id,node_id,seat,backend,route,session_id,last_run_id,transcript_locator,updated_at
FROM node_sessions WHERE item_id=? AND node_id=? AND seat=? AND NOT (backend=? AND route=?)
ORDER BY updated_at DESC LIMIT 1`, itemID, nodeID, seat, backend, route).
		Scan(&binding.ItemID, &binding.NodeID, &binding.Seat, &binding.Backend, &binding.Route,
			&binding.SessionID, &binding.LastRunID, &binding.TranscriptLocator, &binding.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return binding, nil
}

// DeleteNodeSession drops the exact route's binding so the next dispatch starts a
// fresh session rather than resuming a conversation that ended on a tooling obstacle.
func DeleteNodeSession(tx *store.Tx, itemID, nodeID, seat, backend, route string) error {
	_, err := tx.Exec(`DELETE FROM node_sessions WHERE item_id=? AND node_id=? AND seat=? AND backend=? AND route=?`,
		itemID, nodeID, seat, backend, route)
	return err
}

// WriteNodeSession records the handle chosen during staging. A reset on the same
// key deliberately replaces the old binding with the newly minted session.
func WriteNodeSession(tx *store.Tx, binding NodeSessionBinding) error {
	_, err := tx.Exec(`INSERT INTO node_sessions(item_id,node_id,seat,backend,route,session_id,last_run_id,transcript_locator,updated_at)
VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(item_id,node_id,seat,backend,route) DO UPDATE SET
session_id=excluded.session_id,last_run_id=excluded.last_run_id,transcript_locator=excluded.transcript_locator,updated_at=excluded.updated_at`,
		binding.ItemID, binding.NodeID, binding.Seat, binding.Backend, binding.Route, binding.SessionID,
		binding.LastRunID, binding.TranscriptLocator, binding.UpdatedAt)
	return err
}
