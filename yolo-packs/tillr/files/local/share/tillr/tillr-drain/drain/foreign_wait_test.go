package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
)

// TestForeignPolicyWaitOutsideRecordEnding drives the early-cut entry point, which is not
// recordGraphEnding, with a declared hook that succeeds and derives a wait: the wait must
// reach the report even though no caller of that entry point reads the waits.
func TestForeignPolicyWaitOutsideRecordEnding(t *testing.T) {
	const response = `{"transformation":{"rule":"foreign-wait","facts":[],"add":[],"add_edges":[],"remove":[],"remove_edges":[]},"waits":[{"reason":"owner","mover":"owner-x","node":"cut"}]}`
	f, l, report := foreignHookLoop(t, "cat >/dev/null\nprintf '%s' '"+response+"'\n")
	ctx := context.Background()
	const item = "item-foreign-wait"
	submitProducer(t, graphwire.Writer{Path: f.storePath}, item)
	l.recordEarlyCutGraph(ctx, item, "run-wait", "cut", "")
	if got := report.String(); !strings.Contains(got, "graph-policy wait on "+item+": reason=owner mover=owner-x") {
		t.Fatalf("successful wait not reported:\n%s", got)
	}
}
