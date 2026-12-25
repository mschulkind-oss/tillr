package readiness

import (
	"strings"

	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

// QueueCandidates returns the inactive, edge-unblocked queue and the count of
// items blocked by state or by an edge. It does not classify planner holds.
func QueueCandidates(r *store.Reader, items []Item, activeItems map[string]bool) (ids []string, blocked int, err error) {
	for _, it := range items {
		switch it.State {
		case itemmeta.StateBlocked:
			blocked++
		case itemmeta.StateInQueue:
			if !activeItems[it.ItemID] {
				ids = append(ids, it.ItemID)
			}
		}
	}
	blockedByEdge, err := readBlockedInQueueItems(r, ids)
	if err != nil {
		return nil, 0, err
	}
	candidates := ids[:0]
	for _, id := range ids {
		if blockedByEdge[id] {
			blocked++
			continue
		}
		candidates = append(candidates, id)
	}
	return candidates, blocked, nil
}

func readBlockedInQueueItems(r *store.Reader, itemIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	var hasKind bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('item_edges') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		if IsMissingTable(err) {
			return out, nil
		}
		return nil, err
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, 0, len(batch)+3)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, itemmeta.StateLanded, itemmeta.StateResolvedElsewhere, itemmeta.StateClosed)
		query := `SELECT DISTINCT e.item_id
			FROM item_edges e
			JOIN items dep ON dep.item_id = e.blocked_by
			WHERE e.item_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",") + `)
			  AND dep.state NOT IN (?, ?, ?)`
		if hasKind {
			query += ` AND COALESCE(NULLIF(e.kind, ''), 'blocked_by') != 'derived_from'`
		}
		rows, err := r.Query(query, args...)
		if err != nil {
			if IsMissingTable(err) {
				return out, nil
			}
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// ReadIdleQueueCandidates returns unchanged, edge-clear items for the idle-lane
// audit. The auditor still restricts findings to actual planner offers.
func ReadIdleQueueCandidates(r *store.Reader, cutoff int64, hasEdges bool) ([]string, error) {
	query := `SELECT i.item_id FROM items i WHERE i.state = 'in-queue' AND i.waiting_on = '' AND i.updated_at <= ?`
	if hasEdges {
		query += ` AND NOT EXISTS (SELECT 1 FROM item_edges e JOIN items b ON b.item_id = e.blocked_by WHERE e.item_id = i.item_id AND COALESCE(NULLIF(e.kind, ''), 'blocked_by') != 'derived_from' AND b.state IN ('in-queue','blocked','in-progress'))`
	}
	rows, err := r.Query(query+` ORDER BY i.item_id`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
