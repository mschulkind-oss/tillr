package planner

import (
	"maps"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// PostGateConflictPrefix identifies conflicts staged by post-gate review when a
// designer objection must be repaired before the worker's return.
const PostGateConflictPrefix = "post-gate-"

// IsPostGateConflict reports whether c was staged by post-gate review.
func IsPostGateConflict(c item.Conflict) bool {
	return strings.HasPrefix(c.ConflictID, PostGateConflictPrefix)
}

// IsOpenPostGateConflict reports whether c is an unresolved post-gate-* conflict.
func IsOpenPostGateConflict(c item.Conflict) bool {
	return IsPostGateConflict(c) && c.Status != "answered" && c.Status != "closed"
}

// PostGateConflictSuperseded reports whether an open post-gate-* conflict's
// originating run/attempt has been superseded by a later landed commit for the
// same item.
func PostGateConflictSuperseded(r *store.Reader, c item.Conflict) (bool, error) {
	if r == nil || c.ItemID == "" || !IsOpenPostGateConflict(c) {
		return false, nil
	}
	var raisedSeq int64
	if err := r.QueryRow(
		`SELECT COALESCE(MIN(seq), 0) FROM events WHERE kind = ? AND object_id = ? AND json_extract(payload, '$.conflict_id') = ?`,
		item.ConflictKind, c.ItemID, c.ConflictID,
	).Scan(&raisedSeq); err != nil {
		return false, err
	}
	rows, err := r.Query(
		`SELECT COALESCE(run_id, ''), COALESCE(event_seq, 0) FROM landings WHERE item_id = ? AND result = 'landed'`,
		c.ItemID,
	)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "no such table") || strings.Contains(msg, "no such column") {
			return false, nil
		}
		return false, err
	}
	defer rows.Close()

	cAttempt := drainmodel.AttemptFromRunID(c.ItemID, c.RunID)
	for rows.Next() {
		var landRunID string
		var landSeq int64
		if err := rows.Scan(&landRunID, &landSeq); err != nil {
			return false, err
		}
		if landRunID != "" && landRunID == c.RunID {
			continue
		}
		if raisedSeq > 0 && landSeq > raisedSeq {
			return true, nil
		}
		if cAttempt > 0 && landRunID != "" {
			if lAttempt := drainmodel.AttemptFromRunID(c.ItemID, landRunID); lAttempt > cAttempt {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}

// filterSupersededPostGateConflicts drops open post-gate-* conflicts whose
// originating run/attempt has been superseded by a later landing for the same
// item. It never mutates the caller's map.
func filterSupersededPostGateConflicts(r *store.Reader, conflicts map[string]item.Conflict) (map[string]item.Conflict, map[string]bool, error) {
	if r == nil || len(conflicts) == 0 {
		return conflicts, nil, nil
	}
	var openIDs []string
	for id, c := range conflicts {
		if IsOpenPostGateConflict(c) {
			openIDs = append(openIDs, id)
		}
	}
	if len(openIDs) == 0 {
		return conflicts, nil, nil
	}
	var filtered map[string]item.Conflict
	var superseded map[string]bool
	for _, id := range openIDs {
		ok, err := PostGateConflictSuperseded(r, conflicts[id])
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		if filtered == nil {
			filtered = maps.Clone(conflicts)
			superseded = map[string]bool{}
		}
		delete(filtered, id)
		superseded[id] = true
	}
	if filtered == nil {
		return conflicts, nil, nil
	}
	return filtered, superseded, nil
}
