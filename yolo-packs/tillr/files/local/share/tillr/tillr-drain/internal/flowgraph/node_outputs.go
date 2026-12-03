package flowgraph

import (
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/workflow"
)

func outputNameValid(name string) bool {
	return workflow.OutputNameValid(name)
}

func outputTypeValid(typ string) bool {
	return workflow.OutputTypeValid(typ)
}

func SortedNames[V any](m map[string]V) []string {
	return workflow.SortedNames(m)
}

func ValidateOutputWiring(w *Workflow) error {
	return workflow.ValidateOutputWiring(w)
}

func WorkflowHasNamedFiles(w *Workflow) bool {
	for _, s := range w.Stages {
		if len(s.Inputs) > 0 || len(s.Outputs) > 0 {
			return true
		}
	}
	return false
}

// Input paths come from the accepted producer row, not a guessed run id: a
// restarted producer may have a different run id from its original dispatch.
type NodeInput = workflow.NodeInput

type NodeArtifact struct{ Name, Type, SHA256, Location string }

type NodeOutputAccepted struct {
	ItemID   string `json:"item_id"`
	Attempt  int    `json:"attempt"`
	NodeID   string `json:"node_id"`
	RunID    string `json:"run_id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	SHA256   string `json:"sha256"`
	Location string `json:"location"`
}

// Token traversal keeps object keys at every depth; unmarshaling into a map
// would silently replace the first occurrence of a duplicate key.
func UniqueJSON(raw []byte) error {
	return splitclosing.UniqueJSON(raw)
}
