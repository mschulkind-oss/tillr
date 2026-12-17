package item

import (
	"github.com/mschulkind-oss/tillr-item/workflowmeta"
	"github.com/mschulkind-oss/tillr/store"
)

// ReadWorkflowSelection reads drain's stored reference, source, and graph.
// The reader is shared with the observatory through a package that registers
// no schema; linking a read-only utility must not migrate a legacy store.
func ReadWorkflowSelection(r *store.Reader, id string) (workflow, source, graph string, err error) {
	return workflowmeta.ReadSelection(r, id)
}

// ClearWorkflowSelection drops drain's stored selection for one item, so the next plan
// selects the item's workflow afresh. An explicit workflow edit must not leave a
// selection made before the edit (for example single-worker@v1) in force. A store with
// no workflow_selections table has no selection to drop.
func ClearWorkflowSelection(tx *store.Tx, id string) error {
	var exists bool
	if err := tx.Reader().QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='workflow_selections')`).Scan(&exists); err != nil {
		return Internalf("reading workflow_selections for %s: %v", id, err)
	}
	if !exists {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM workflow_selections WHERE item_id = ?`, id); err != nil {
		return Internalf("clearing the workflow selection of %s: %v", id, err)
	}
	return nil
}
