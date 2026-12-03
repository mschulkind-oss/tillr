package flowgraph

import (
	"fmt"

	"github.com/mschulkind-oss/tillr/store"
)

// StartNode records a workflow node as running under the given run, seat and route,
// refusing a node that already finished in the attempt. An interrupted or still-running
// row is taken over, which is how a restart replaces the run.
func StartNode(tx *store.Tx, itemID string, attempt int, nodeID, runID, seat, route string) error {
	result, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome,seat,model) VALUES(?,?,?,?, 'running',?,?)
 ON CONFLICT(item_id,attempt,node_id) DO UPDATE SET run_id=excluded.run_id,outcome='running',seat=excluded.seat,model=excluded.model WHERE node_runs.outcome IN ('running','interrupted')`, itemID, attempt, nodeID, runID, seat, route)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("workflow node %s already finished in attempt %d", nodeID, attempt)
	}
	return nil
}
