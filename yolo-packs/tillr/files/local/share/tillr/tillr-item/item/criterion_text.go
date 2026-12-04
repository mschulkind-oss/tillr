package item

import (
	"errors"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// ErrCriterionMissing is returned by SetCriterionText when the item has no such criterion.
var ErrCriterionMissing = errors.New("item criterion not found")

// SetCriterionText replaces the text of one criterion of an item inside the caller's
// transaction, leaving its state, its order and every other row alone. It is the one write
// path other utilities use to extend an open repair item's brief; it appends no event, and
// the caller owns the transaction's commit. A criterion that does not exist is an
// ErrCriterionMissing error, never a silent no-op.
func SetCriterionText(tx *store.Tx, itemID, criterionID, text string) error {
	if strings.TrimSpace(itemID) == "" || strings.TrimSpace(criterionID) == "" {
		return Usagef("SetCriterionText needs an item id and a criterion id")
	}
	res, err := tx.Exec(`UPDATE item_criteria SET text = ? WHERE item_id = ? AND criterion_id = ?`, text, itemID, criterionID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrCriterionMissing
	}
	return nil
}
