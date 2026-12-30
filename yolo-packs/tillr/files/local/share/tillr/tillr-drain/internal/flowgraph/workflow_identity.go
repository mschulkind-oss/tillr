package flowgraph

import (
	"strconv"

	"github.com/mschulkind-oss/tillr-item/item"
)

// CanonicalWorkflowRef returns the versioned reference of a named graph, or "" if it has none.
func CanonicalWorkflowRef(w *Workflow) string {
	if w == nil || w.Name == "" || w.Version < 1 {
		return ""
	}
	return w.Name + "@v" + strconv.Itoa(w.Version)
}

// WorkflowMatchesSelection reports whether a versioned selection names this graph.
func WorkflowMatchesSelection(selected string, w *Workflow) bool {
	return item.WorkflowRefValid(selected) && selected == CanonicalWorkflowRef(w)
}
