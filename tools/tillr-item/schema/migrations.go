package schema

import (
	"context"
	"fmt"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// archivedJudgeGrants is the event the library registers for the retired grant table's
// archive; item's schema-6 step appends it.
const archivedJudgeGrants = "store.judge-grants-archived"

func init() {
	if err := store.RegisterVersionMigration("item", 6, archiveJudgeGrants); err != nil {
		panic(err)
	}
	if err := definition.RegisterOccupiedStatesChecker("item", occupiedStates); err != nil {
		panic(err)
	}
}

// archiveJudgeGrants is item's step of the schema-6 migration: it archives the retired
// item_grants table as one event and drops it, in the migration's transaction.
func archiveJudgeGrants(ctx context.Context, tx store.MigrationExec) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='item_grants'`).Scan(&n); err != nil || n == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO events(ts, kind, object_type, object_id, payload)
SELECT unixepoch('subsec')*1000, ?, 'store', 'judge-grants',
       json_object('rows', json_group_array(json_object(
         'grant_id', grant_id, 'claim_classes', claim_classes, 'grantor', grantor,
         'issued_at', issued_at, 'expires_at', expires_at)))
FROM (SELECT * FROM item_grants ORDER BY grant_id);`, archivedJudgeGrants); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DROP TABLE item_grants`)
	return err
}

// occupiedStates names every item whose current state the replacement definition
// drops, for definition.SetTx. A store that predates the kind column reads every item
// as the default kind.
func occupiedStates(r *store.Reader, next definition.Definition) ([]string, error) {
	var hasKind int
	if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name = 'kind'`).Scan(&hasKind); err != nil {
		return nil, err
	}
	query := `SELECT item_id, '', state FROM items ORDER BY item_id`
	if hasKind != 0 {
		query = `SELECT item_id, COALESCE(kind, ''), state FROM items ORDER BY item_id`
	}
	rows, err := r.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var occupied []string
	for rows.Next() {
		var id, kind, state string
		if err := rows.Scan(&id, &kind, &state); err != nil {
			return nil, err
		}
		lc, ok := next.LifecycleFor(kind)
		if ok && lc.HasState(state) {
			continue
		}
		if kind == "" {
			occupied = append(occupied, fmt.Sprintf("%s (%s)", id, state))
		} else {
			occupied = append(occupied, fmt.Sprintf("%s (%s: %s)", id, kind, state))
		}
	}
	return occupied, rows.Err()
}
