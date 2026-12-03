package flowgraph

import (
	"fmt"
)

// ReportMissingDetail is the refusal's words for a node that left no readable report twice.
func ReportMissingDetail(node, runID string) string {
	return fmt.Sprintf("node %s: run %s exited 0 without a readable RESULT footer, and the one restart this node gets for an unreadable report had already run", node, runID)
}
