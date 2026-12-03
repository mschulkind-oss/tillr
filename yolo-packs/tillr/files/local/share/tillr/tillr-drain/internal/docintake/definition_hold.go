package docintake

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// ClearCurrentFault clears fault when it is still the item's current hold for its reason;
// a newer hold written since it was read stands, and a cleared one is not cleared twice.
func ClearCurrentFault(tx *store.Tx, fault runhistory.ItemFault, at time.Time) error {
	var held, cleared int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(CASE WHEN kind = ? THEN seq END), 0), COALESCE(MAX(CASE WHEN kind = ? THEN seq END), 0) FROM events WHERE kind IN (?, ?) AND object_type = 'item' AND object_id = ? AND json_extract(payload, '$.reason') = ?`,
		runhistory.ItemFaultKind, runhistory.ItemFaultClearedKind, runhistory.ItemFaultKind, runhistory.ItemFaultClearedKind, fault.ItemID, fault.Reason).Scan(&held, &cleared); err != nil {
		return err
	}
	if held != fault.Seq || cleared > held {
		return nil
	}
	body, err := json.Marshal(fault)
	if err != nil {
		return err
	}
	id := fault.ItemID
	if _, err = tx.Append(event.Event{Kind: runhistory.ItemFaultClearedKind, ObjectType: "item", ObjectID: &id, Payload: body, At: at}); err != nil {
		return err
	}
	return item.ClearActiveHoldsByCause(tx, fault.ItemID, item.HoldCauseItemFault, "operator", "", at)
}

// ExaminedLanding answers the head a run landed and whether the loop has examined it: a
// landing whose settlement already ran (and held its answer), not one in flight.
func ExaminedLanding(r *store.Reader, itemID, runID string) (string, bool, error) {
	var head string
	err := r.QueryRow(`SELECT head_sha FROM landings WHERE item_id = ? AND run_id = ? AND result = 'landed' ORDER BY event_seq DESC LIMIT 1`, itemID, runID).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) || err != nil && strings.Contains(err.Error(), "no such table") {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var examined bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM events WHERE kind = ? AND object_id = ?)`, runhistory.ExaminationDoneKind, runID).Scan(&examined); err != nil {
		return "", false, err
	}
	return head, examined, nil
}
