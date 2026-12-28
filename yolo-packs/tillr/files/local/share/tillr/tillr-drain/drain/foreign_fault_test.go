package drain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// TestForeignPolicyFaultReported runs a declared graph-policy hook that fails on the gate
// refusal entry point: the report must carry the hook's stderr and the tooling mover, and
// the graph must not change (no built-in rule nodes after a hook fault).
func TestForeignPolicyFaultReported(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	script := filepath.Join(root, "policy.sh")
	body := "#!/bin/sh\nif [ \"$1\" = describe ]; then printf '%s\\n' '{\"hooks\":{\"graph-policy\":[]}}'; exit 0; fi\ncat >/dev/null\necho boom-from-hook >&2\nexit 3\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "graph.db")
	gs, err := graphstore.OpenSQLite(ctx, path, graphwire.Policy())
	if err != nil {
		t.Fatal(err)
	}
	defer gs.Close()
	if result, err := gs.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: "create", ItemID: "item"}); err != nil || !result.Applied {
		t.Fatal(result, err)
	}
	before, err := gs.ReadItem(ctx, "item", 0)
	if err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{Root: root}
	steps.ConfigureHooks(&definition.Hooks{Argv: []string{script}, Names: []string{"graph-policy"}}, nil)
	var report bytes.Buffer
	l := &Loop{cfg: LoopConfig{Store: path, Report: &report, Steps: steps}}
	_ = l.graphWriter().RecordGateRefusal(ctx, "item", "run", "evidence", true)
	out := report.String()
	for _, want := range []string{"graph-policy fault on item", "(mover tooling)", "boom-from-hook"} {
		if !strings.Contains(out, want) {
			t.Fatalf("report %q missing %q", out, want)
		}
	}
	after, err := gs.ReadItem(ctx, "item", 0)
	if err != nil || len(after.Graph.Nodes) != len(before.Graph.Nodes) || after.Revision != before.Revision {
		t.Fatalf("hook fault changed graph: %v, %v", after, err)
	}

	// The owner and early-cut entry point reports the same fault through the same writer.
	report.Reset()
	l.recordEarlyCutGraph(ctx, "item", "run", "refused", "evidence")
	if out := report.String(); !strings.Contains(out, "(mover tooling)") || !strings.Contains(out, "boom-from-hook") {
		t.Fatalf("early-cut report %q", out)
	}
	after, err = gs.ReadItem(ctx, "item", 0)
	if err != nil || len(after.Graph.Nodes) != len(before.Graph.Nodes) || after.Revision != before.Revision {
		t.Fatalf("early-cut hook fault changed graph: %v, %v", after, err)
	}
}
