package main

import "github.com/mschulkind-oss/tillr/store"

type waitingRecovery struct {
	id, outcome, delivery string
	blocking              *bool
}

func readWaitingRecovery(r *store.Reader) (map[string]waitingRecovery, error) {
	var episodes, obligations bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='recovery_episodes'),
 EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='owner_notification_obligations')`).Scan(&episodes, &obligations); err != nil || !episodes {
		return nil, err
	}
	query := `SELECT e.item_id,e.episode_id,e.outcome,NULL,'' FROM recovery_episodes e`
	if obligations {
		query = `SELECT e.item_id,e.episode_id,e.outcome,n.blocking,COALESCE(n.state,'') FROM recovery_episodes e LEFT JOIN owner_notification_obligations n USING(episode_id)`
	}
	rows, err := r.Query(query + ` ORDER BY (e.consumed_at=0) DESC,e.created_at DESC,e.rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]waitingRecovery{}
	for rows.Next() {
		var id string
		var e waitingRecovery
		if err := rows.Scan(&id, &e.id, &e.outcome, &e.blocking, &e.delivery); err != nil {
			return nil, err
		}
		if _, seen := out[id]; !seen {
			out[id] = e
		}
	}
	return out, rows.Err()
}
