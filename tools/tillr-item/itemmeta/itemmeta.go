// Package itemmeta reads item metadata, states, stored waits, and idea-words paths
// without registering any schema. Observatory readers must remain safe to link when
// opening legacy stores.
package itemmeta

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// Item states declared by the default landing definition.
const (
	StateNotStarted        = "not-started"
	StateBlocked           = "blocked"
	StateInQueue           = "in-queue"
	StateLanded            = "landed"
	StateResolvedElsewhere = "resolved-elsewhere"
	StateClosed            = "closed"
)

// AllStates returns the closed set of item states.
func AllStates() []string {
	return []string{
		StateNotStarted,
		StateBlocked,
		StateInQueue,
		StateLanded,
		StateResolvedElsewhere,
		StateClosed,
	}
}

// IsFinished reports whether state is a terminal item state.
func IsFinished(state string) bool {
	return state == StateLanded || state == StateResolvedElsewhere || state == StateClosed
}

// InOrder reports whether an item in state participates in the queue order.
// Parked and finished items have no place.
func InOrder(state string) bool {
	return state != StateNotStarted && !IsFinished(state)
}

// WaitingOn records who must act and why an item is blocked. Waiter is owner,
// design, plan, or item:<id> for an item held by the same store.
type WaitingOn struct {
	Waiter string `json:"waiter"`
	Reason string `json:"reason"`
	// Source distinguishes a state write from a conflict-owned wait. Empty is legacy.
	Source string `json:"source,omitempty"`
}

// ReadWaitingOn reads blocked metadata for one item without migrating a legacy store.
// Missing columns mean the old writer never recorded it, not a failed new state write.
func ReadWaitingOn(r *store.Reader, id string) (*WaitingOn, string, error) {
	var raw, underlying string
	err := r.QueryRow(`SELECT waiting_on, underlying_state FROM items WHERE item_id = ?`, id).Scan(&raw, &underlying)
	if err != nil && strings.Contains(err.Error(), "no such column") {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if raw == "" {
		return nil, underlying, nil
	}
	var waiting WaitingOn
	if err := json.Unmarshal([]byte(raw), &waiting); err != nil {
		return nil, "", fmt.Errorf("reading blocked metadata for %q: %w", id, err)
	}
	return &waiting, underlying, nil
}

// ReadBlockedWaitingOn reads waiting_on for all currently blocked items without
// migrating a legacy store.
func ReadBlockedWaitingOn(r *store.Reader) (map[string]WaitingOn, error) {
	rows, err := r.Query(`SELECT item_id, COALESCE(waiting_on, '') FROM items WHERE state = ?`, StateBlocked)
	if err != nil && strings.Contains(err.Error(), "no such column") {
		return map[string]WaitingOn{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]WaitingOn{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if raw == "" {
			continue
		}
		var w WaitingOn
		if err := json.Unmarshal([]byte(raw), &w); err != nil {
			return nil, fmt.Errorf("item %s blocked metadata: %w", id, err)
		}
		out[id] = w
	}
	return out, rows.Err()
}

// ReadBlockedWaitingOnForItems reads waiting_on for the named items that are
// currently blocked, without migrating a legacy store.
func ReadBlockedWaitingOnForItems(r *store.Reader, itemIDs []string) (map[string]WaitingOn, error) {
	out := map[string]WaitingOn{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := min(start+chunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, 0, len(batch)+1)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, StateBlocked)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, COALESCE(waiting_on, '') FROM items WHERE item_id IN (`+placeholders+`) AND state = ?`, args...)
		if err != nil && strings.Contains(err.Error(), "no such column") {
			return map[string]WaitingOn{}, nil
		}
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			if raw == "" {
				continue
			}
			var w WaitingOn
			if err := json.Unmarshal([]byte(raw), &w); err != nil {
				rows.Close()
				return nil, fmt.Errorf("item %s blocked metadata: %w", id, err)
			}
			out[id] = w
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// IdeaWordsFileName returns the relative filename for a preserved idea's words.
func IdeaWordsFileName(id string) string {
	return id + ".txt"
}

// IdeaWordsPath returns the store-adjacent path where an unassigned or
// uncommitted idea's words are stored: <store-dir>/intake/<id>.txt.
func IdeaWordsPath(storePath, id string) string {
	return filepath.Join(filepath.Dir(storePath), "intake", IdeaWordsFileName(id))
}
