package flowgraph

import (
	"github.com/mschulkind-oss/tillr-drain/workflow"
)

// JudgeWriter is the retained identity and route of a writing node's run.
type JudgeWriter struct {
	NodeID    string `json:"node_id"`
	RunID     string `json:"run_id"`
	SessionID string `json:"session_id"`
	Backend   string `json:"backend"`
	Route     string `json:"route"`
}

func EvaluatorSlot(w *Workflow) string {
	return workflow.EvaluatorSlot(w)
}

func ValidateEvaluator(w *Workflow) error {
	return workflow.ValidateEvaluator(w)
}

// Evaluator receipts keep their existing string-valued input format. Repeated
// inputs list every accepted producer's file on its own line in copy order.
func EvaluatorInputFiles(inputs map[string][]NodeInput) map[string]string {
	return workflow.EvaluatorInputFiles(inputs)
}
