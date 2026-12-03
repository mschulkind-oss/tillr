package liverun

import (
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

// FailedItemSet answers the ids of items whose live-run failure is still being repaired:
// an item that carries a live-run refusal and has not finished passing live proof since,
// because it is back in the queue (or any other unfinished state) awaiting its forward fix,
// or it re-landed and its rerun is still owed. states is each item's current state.
func FailedItemSet(r *store.Reader, states map[string]string) (map[string]bool, error) {
	rows, err := r.Query(`SELECT DISTINCT COALESCE(json_extract(payload, '$.item_id'), '')
		FROM events WHERE kind = ? AND json_extract(payload, '$.step') = ?`,
		storelog.RefusalKind, runhistory.RefusalLiveRun)
	if err != nil {
		return nil, fmt.Errorf("reading live-run refusals: %w", err)
	}
	var reopened []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		if id != "" {
			reopened = append(reopened, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(reopened) == 0 {
		return nil, nil
	}
	owed, err := OwedItemSet(r)
	if err != nil {
		return nil, err
	}
	failed := map[string]bool{}
	for _, id := range reopened {
		switch states[id] {
		case drainmodel.StateLanded:
			failed[id] = owed[id]
		case "closed", "resolved-elsewhere", "":
		default:
			failed[id] = true
		}
	}
	return failed, nil
}
