package item

import (
	"encoding/json"

	"github.com/mschulkind-oss/tillr/store"
)

// currentMechanicReadings answers `mechanic_readings` verbatim from the item's newest
// drain.refusal in its current convergence epoch that carries it, or nil. The drain
// computes and records the object; this module cannot import the drain, so it only
// re-exposes the stored bytes. The epoch resets on the same events the drain's readings
// reset on: item.add, a split filing (item.update with waiting_on.source "split" or an
// item.split-answer of status "split"), an answered item.conflict that records an answer
// the item has not recorded before (AnswerEpochs, D-MC11), drain.stale-base and
// item.wait-released.
func currentMechanicReadings(r *store.Reader, id string) (json.RawMessage, error) {
	rows, err := r.Query(`SELECT kind, COALESCE(object_id,''), payload FROM events
 WHERE kind IN ('item.add','item.update','item.split-answer','item.conflict','item.wait-released','drain.stale-base','drain.refusal')
   AND (object_id = ? OR (json_valid(payload) AND json_extract(payload,'$.item_id') = ?))
 ORDER BY seq`, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var latest json.RawMessage
	var answers AnswerEpochs
	for rows.Next() {
		var kind, objectID string
		var raw []byte
		if err := rows.Scan(&kind, &objectID, &raw); err != nil {
			return nil, err
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			continue
		}
		text := func(key string) string {
			var s string
			_ = json.Unmarshal(fields[key], &s)
			return s
		}
		reset := false
		switch kind {
		case "drain.refusal":
			if text("item_id") == id {
				if readings := fields["mechanic_readings"]; len(readings) != 0 && string(readings) != "null" {
					latest = readings
				}
			}
			continue
		case "item.add", "item.wait-released":
			reset = objectID == id
		case "item.update":
			var waiting struct {
				Source string `json:"source"`
			}
			_ = json.Unmarshal(fields["waiting_on"], &waiting)
			reset = objectID == id && waiting.Source == "split"
		case "item.split-answer":
			reset = objectID == id && text("status") == "split"
		case "item.conflict":
			reset = objectID == id && answers.Starts(raw)
		case "drain.stale-base":
			reset = text("item_id") == id
		}
		if reset {
			latest = nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return latest, nil
}
