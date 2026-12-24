package item

import (
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// checkTimeoutMS refuses a wall timeout no run could use. Runs take whole seconds, and 0
// means the item sets no timeout of its own.
func checkTimeoutMS(itemID string, ms int64) error {
	if ms != 0 && ms < time.Second.Milliseconds() {
		return Rejectionf("invalid-timeout", itemID, "timeout_ms must be 0 (no item timeout) or at least 1000, got %d", ms)
	}
	return nil
}

// timeoutColumn returns the select expression for items.timeout_ms, which is 0 in a read-only
// store that predates the column.
func timeoutColumn(r *store.Reader) (string, error) {
	var present bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'timeout_ms')`).Scan(&present); err != nil {
		return "", Internalf("checking timeout metadata: %v", err)
	}
	if !present {
		return "0 AS timeout_ms", nil
	}
	return "timeout_ms", nil
}

// readTimeoutMS answers 0 for a read-only store that predates items.timeout_ms.
func readTimeoutMS(r *store.Reader, id string) (int64, error) {
	column, err := timeoutColumn(r)
	if err != nil {
		return 0, err
	}
	var ms int64
	if err := r.QueryRow(`SELECT `+column+` FROM items WHERE item_id = ?`, id).Scan(&ms); err != nil {
		return 0, Internalf("reading timeout metadata: %v", err)
	}
	return ms, nil
}
