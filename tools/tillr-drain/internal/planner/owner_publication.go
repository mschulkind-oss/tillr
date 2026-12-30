package planner

import "github.com/mschulkind-oss/tillr/store"

func ownerPublicationHolds(r *store.Reader) (map[string]bool, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='owner_notification_obligations')`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	rows, err := r.Query(`SELECT item_id FROM owner_notification_obligations WHERE state IN ('pending','failed') AND event_seq=0 AND last_error!=''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
