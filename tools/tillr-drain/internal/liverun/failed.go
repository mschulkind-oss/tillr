package liverun

import (
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
)

// FailedItemSet answers the ids of items whose live-run failure is still being repaired:
// an item that carries a live-run refusal and has not finished passing live proof since,
// because it is back in the queue (or any other unfinished state) awaiting its forward fix,
// or it re-landed and its rerun is still owed. states is each item's current state.
func FailedItemSet(r *store.Reader, states map[string]string) (map[string]bool, error) {
	candidates := make([]string, 0, len(states))
	for id, st := range states {
		if id == "" || st == "closed" || st == "resolved-elsewhere" || st == "" {
			continue
		}
		candidates = append(candidates, id)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	var reopened []string
	seen := map[string]bool{}
	const chunk = 400
	for start := 0; start < len(candidates); start += chunk {
		end := start + chunk
		if end > len(candidates) {
			end = len(candidates)
		}
		batch := candidates[start:end]
		args := make([]any, 0, len(batch)+1)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, runhistory.RefusalLiveRun)
		values := strings.TrimSuffix(strings.Repeat("(?),", len(batch)), ",")
		rows, err := r.Query(`WITH want(id) AS (VALUES `+values+`)
			SELECT DISTINCT want.id
			FROM want
			CROSS JOIN events e ON e.kind='drain.refusal' AND json_valid(e.payload) AND json_extract(e.payload, '$.item_id') = want.id
			WHERE json_extract(e.payload, '$.step') = ?`, args...)
		if err != nil {
			return nil, fmt.Errorf("reading live-run refusals: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			if id != "" && !seen[id] {
				seen[id] = true
				reopened = append(reopened, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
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
