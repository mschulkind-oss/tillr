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

// foreignPolicySteps supplies a declared graph-policy hook to the loop's graph writer
// while every other step is the restart fixture's.
type foreignPolicySteps struct {
	*restartWorkflowSteps
	policy *ProcessSteps
}

func (s foreignPolicySteps) GraphPolicyInvoke() func(context.Context, []byte) ([]byte, error) {
	return s.policy.GraphPolicyInvoke()
}

// foreignHookLoop installs a real graph-policy hook script (its body is the hook's
// behaviour on every invocation) and returns the loop, the report it writes to, and the
// fixture's store.
func foreignHookLoop(t *testing.T, body string) (refusalLoopFixture, *Loop, *bytes.Buffer) {
	t.Helper()
	f, l, old := restartGraphFixture(t)
	script := filepath.Join(t.TempDir(), "policy.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	policy := &ProcessSteps{Root: t.TempDir()}
	policy.ConfigureHooks(&definition.Hooks{Argv: []string{script}, Names: []string{"graph-policy"}}, nil)
	l.cfg.Steps = foreignPolicySteps{restartWorkflowSteps: old, policy: policy}
	var report bytes.Buffer
	l.cfg.Report = &report
	return f, l, &report
}

// ruleNodes lists graph nodes a built-in policy rule added (those carry a rule name).
func ruleNodes(g graphstore.Graph) []graphstore.NodeID {
	var out []graphstore.NodeID
	for id, n := range g.Nodes {
		if n.Rule != "" {
			out = append(out, id)
		}
	}
	return out
}

// TestForeignPolicyDrainGateRefusal drives the gate-refusal entry point with a declared
// hook that faults: the report names the stderr diagnostic and the tooling mover, and no
// built-in rule node is added.
func TestForeignPolicyDrainGateRefusal(t *testing.T) {
	f, l, report := foreignHookLoop(t, "echo 'diagnostic: gate hook unreadable' >&2\nexit 7\n")
	ctx := context.Background()
	w := graphwire.Writer{Path: f.storePath}
	const item = "item-foreign-gate"
	submitProducer(t, w, item)
	before, err := w.ReadGraph(ctx, item)
	if err != nil {
		t.Fatal(err)
	}
	cand := Candidate{ItemID: item, RunID: "run-gate-foreign", RefusalDetail: "gate output"}
	if err := l.refuse(ctx, cand, &LoopResult{}, RefusalGate); err != nil {
		t.Fatal(err)
	}
	if got := report.String(); !strings.Contains(got, "diagnostic: gate hook unreadable") || !strings.Contains(got, "mover tooling") {
		t.Fatalf("report lacks stderr or tooling mover:\n%s", got)
	}
	after, err := w.ReadGraph(ctx, item)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Nodes) != len(before.Nodes) || len(ruleNodes(after)) != len(ruleNodes(before)) {
		t.Fatalf("hook fault changed the graph: before %v after %v", before.NodeIDs(), after.NodeIDs())
	}
}

// TestForeignPolicyDrainRecordEnding drives recordGraphEnding with a declared hook that
// faults: the report names the diagnostic and tooling mover, and no rule node is added.
func TestForeignPolicyDrainRecordEnding(t *testing.T) {
	f, l, report := foreignHookLoop(t, "echo 'diagnostic: ending hook unreadable' >&2\nexit 7\n")
	ctx := context.Background()
	w := graphwire.Writer{Path: f.storePath}
	const item = "item-foreign-ending"
	d := Decision{ItemID: item, Attempt: 1, Workflow: &Workflow{Stages: []WorkflowStage{{ID: "one", Kind: "agent", Seat: "build", Access: "write"}}}, NodeIndex: 0}
	l.recordGraphEnding(ctx, d, "run-ending-foreign", graphstore.KindWork, graphstore.Ending{Cause: "submitted"})
	if got := report.String(); !strings.Contains(got, "diagnostic: ending hook unreadable") || !strings.Contains(got, "mover tooling") {
		t.Fatalf("report lacks stderr or tooling mover:\n%s", got)
	}
	g, err := w.ReadGraph(ctx, item)
	if err != nil {
		t.Fatal(err)
	}
	if len(ruleNodes(g)) != 0 {
		t.Fatalf("hook fault added rule nodes %v", ruleNodes(g))
	}
}
