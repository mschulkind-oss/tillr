package item

import "github.com/mschulkind-oss/tillr-item/itemmeta"

// SQLExecutor is satisfied by *sql.DB and *sql.Tx so test builders can seed
// item rows inside an existing transaction or directly on a database.
type SQLExecutor = itemmeta.SQLExecutor

// SeedCriterion describes one criterion row to seed alongside a SeedItem.
type SeedCriterion = itemmeta.SeedCriterion

// SeedItem describes an item row and its criteria and dependency edges for tests.
type SeedItem = itemmeta.SeedItem

// SeedItems inserts test items, criteria, and dependency edges through item's own
// column encoding so consumer tests never hand-type INSERT INTO items statements.
func SeedItems(exec SQLExecutor, items ...SeedItem) error {
	return itemmeta.SeedItems(exec, items...)
}
