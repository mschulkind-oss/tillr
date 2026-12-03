package fixerloop

import (
	"database/sql"
	"errors"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr/store"
)

// NamedChecks answers the checks a fixer's trunk-green criterion names, or none when the
// fixer has no such criterion.
func NamedChecks(r *store.Reader, fixerID string) ([]string, error) {
	var text string
	err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, fixerID).Scan(&text)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return fixer.FixerChecks(text), nil
}
