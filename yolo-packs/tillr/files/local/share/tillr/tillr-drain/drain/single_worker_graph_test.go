package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSingleWorkerGraphTemplateLintAndExpansion(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	wfPath := filepath.Join(root, "config", "tillr", "workflows", "single-worker@v1.json")
	var out bytes.Buffer
	if !CheckWorkflows(root, wfPath, &out) {
		t.Fatalf("CheckWorkflows(%s) failed:\n%s", wfPath, out.String())
	}
	if !strings.Contains(out.String(), "nodes=1 depth=1 fan-out=0") {
		t.Fatalf("unexpected CheckWorkflows summary: %s", out.String())
	}

	w, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, itemRow{
		ItemID: "item-design-default",
		Seat:   "design",
	}, nil, nil)
	if err != nil {
		t.Fatalf("selectWorkflowFromStored: %v", err)
	}
	if selected != singleWorkerWorkflow || source != "implicit" {
		t.Fatalf("selected=%q source=%q, want (%q, %q)", selected, source, singleWorkerWorkflow, "implicit")
	}
	if w == nil || w.Name != "single-worker" || w.Version != 1 || len(w.Stages) != 1 || len(w.Edges) != 0 {
		t.Fatalf("expanded workflow = %+v, want single work stage", w)
	}
	if w.Stages[0].ID != "work" || w.Stages[0].Kind != "agent" || w.Stages[0].Seat != "design" || w.Stages[0].Access != "write" {
		t.Fatalf("stage[0] = %+v, want work/agent/design/write", w.Stages[0])
	}
}

func TestSingleWorkerGraphDefaultExecution(t *testing.T) {
	f, l, steps := defaultWorkflowFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat='build', workflow='' WHERE item_id='item-a'`)
		return err
	})
	plans := mustPlan(t, l)
	var found bool
	for _, p := range plans {
		if p.decision.ItemID != "item-a" {
			continue
		}
		found = true
		d := p.decision
		if d.Action != ActionDispatch || d.Workflow == nil || d.Workflow.Name != "single-worker" || len(d.Workflow.Stages) != 1 {
			t.Fatalf("initial plan = %+v, want dispatch on single-worker@v1", d)
		}
		if d.NodeIndex != 0 || d.RunRequest == nil || d.RunRequest.NodeID != "work" || !strings.HasSuffix(d.RunRequest.RunID, "-n1") {
			t.Fatalf("initial request = %+v, want node work with -n1", d.RunRequest)
		}
	}
	if !found {
		t.Fatal("item-a not found in plans")
	}

	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if len(steps.runs) != 1 || !strings.HasSuffix(steps.runs[0].RunID, "-n1") {
		t.Fatalf("runs = %+v, want single graph node run -n1", steps.runs)
	}
	if result.Landed != 1 {
		t.Fatalf("result.Landed = %d, want 1 (result=%+v)", result.Landed, result)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		env, err := item.Show(tx.Reader(), "item-a", f.root)
		if err != nil {
			return err
		}
		var payload struct {
			SelectedWorkflow string `json:"selected_workflow"`
			WorkflowSource   string `json:"workflow_source"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		if payload.SelectedWorkflow != singleWorkerWorkflow || payload.WorkflowSource != "implicit" {
			t.Fatalf("selection = %+v, want (%q, %q)", payload, singleWorkerWorkflow, "implicit")
		}
		var nodeID, outcome string
		if err := tx.QueryRow(`SELECT node_id, outcome FROM node_runs WHERE item_id='item-a' AND attempt=1`).Scan(&nodeID, &outcome); err != nil {
			return err
		}
		if nodeID != "work" || outcome != "passed" {
			t.Fatalf("node_runs = (%q, %q), want (work, passed)", nodeID, outcome)
		}
		return nil
	})
}
