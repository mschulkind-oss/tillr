package flowgraph

import (
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func WorkflowCandidatePolicy(w *Workflow) string {
	return workflow.WorkflowCandidatePolicy(w)
}

func validateWorkflowExit(w *Workflow) error {
	return workflow.ValidateWorkflowExit(w)
}

func WorkflowOutcomes(r *store.Reader, id string, attempt int) (map[string]string, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='node_runs')`).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return map[string]string{}, nil
	}
	rows, err := EffectiveNodeRuns(r, id, attempt)
	if err != nil {
		return nil, err
	}
	outcomes := map[string]string{}
	for _, n := range rows {
		outcomes[n.NodeID] = n.Outcome
	}
	return outcomes, nil
}

func WorkflowDone(w *Workflow, outcomes map[string]string) bool {
	return workflow.WorkflowDone(w, outcomes)
}

// Finish a graph only after its declared required nodes pass. A no-commit
// completion records its own evidence and mechanical verdicts, then uses the
// same item-state step as a landing without invoking gate, land, or verdict programs.
func CopyBlockConflict(c *item.Conflict, conflictID string) *item.Conflict {
	if c == nil {
		return nil
	}
	cp := *c
	if cp.ConflictID == "" {
		cp.ConflictID = conflictID
	}
	return &cp
}
