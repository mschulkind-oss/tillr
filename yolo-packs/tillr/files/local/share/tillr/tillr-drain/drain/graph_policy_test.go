package drain

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func setGraphPolicy(t *testing.T, f refusalLoopFixture, policy *definition.GraphPolicy) {
	t.Helper()
	def, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	def.GraphPolicy = policy
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := definition.SetTx(context.Background(), tx, raw)
		return err
	})
}

func settleInsert(t *testing.T, raw string, policy *definition.GraphPolicy, change func(*testing.T, refusalLoopFixture, *Decision)) (Decision, []WorkflowStage, string, int) {
	t.Helper()
	f, l, d := proposalFixture(t)
	setGraphPolicy(t, f, policy)
	if change != nil {
		change(t, f, &d)
	}
	started := append([]WorkflowStage(nil), d.Workflow.Stages...)
	artifact := proposalArtifact(t, f.root, d.RunRequest.RunID, raw)
	if err := l.acceptNodeSettlement(context.Background(), &d, []nodeArtifact{artifact}); err != nil {
		t.Fatal(err)
	}
	var rule string
	var after int
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT rule,after_nodes FROM graph_revisions WHERE proposing_run='proposal-run'`).Scan(&rule, &after)
	})
	return d, started, rule, after
}

func TestGraphPolicyDownstreamInsert(t *testing.T) {
	const insert = `{"target":"two","insert":"downstream","workflow":"replacement@v1"}`
	// The proposer declares no may_replace: the charter policy alone allows it.
	noReplace := func(t *testing.T, f refusalLoopFixture, d *Decision) { d.Workflow.Stages[1].MayReplace = nil }
	d, before, rule, nodes := settleInsert(t, insert, &definition.GraphPolicy{AllowDownstreamInsert: true}, noReplace)
	if rule != "" || nodes != 6 {
		t.Fatalf("rule=%q nodes=%d", rule, nodes)
	}
	ids := []string{}
	for _, s := range d.Workflow.Stages {
		ids = append(ids, s.ID)
	}
	want := []string{"one", "two", "two+downstream/scout", "two+downstream/join", "three", "four"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("stages %v, want %v", ids, want)
	}
	if !reflect.DeepEqual(d.Workflow.Stages[1], before[1]) {
		t.Fatal("proposer's own node was altered")
	}
	for _, e := range d.Workflow.Edges {
		if e.From == "two" && e.To == "three" && !slices.Contains(e.RequiresPassed, "two+downstream/join") {
			t.Fatalf("three does not wait for the insertion: %+v", e)
		}
	}

	for name, tc := range map[string]struct {
		raw    string
		policy *definition.GraphPolicy
		rule   string
	}{
		"policy off":   {insert, &definition.GraphPolicy{}, "proposal-insert-not-allowed"},
		"no policy":    {insert, nil, "proposal-insert-not-allowed"},
		"other target": {`{"target":"three","insert":"downstream","workflow":"replacement@v1"}`, &definition.GraphPolicy{AllowDownstreamInsert: true}, "proposal-insert-target"},
		"unknown mode": {`{"target":"two","insert":"upstream","workflow":"replacement@v1"}`, &definition.GraphPolicy{AllowDownstreamInsert: true}, "proposal-insert-not-allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			d, before, rule, nodes := settleInsert(t, tc.raw, tc.policy, nil)
			if rule != tc.rule || nodes != 4 || !reflect.DeepEqual(d.Workflow.Stages, before) {
				t.Fatalf("rule=%q nodes=%d", rule, nodes)
			}
		})
	}
}

func TestGraphPolicyDownstreamInsertShape(t *testing.T) {
	const insert = `{"target":"two","insert":"downstream","workflow":"replacement@v1"}`
	// three reads "findings" from two; an insertion that does not export it is refused.
	typed := func(t *testing.T, f refusalLoopFixture, d *Decision) {
		d.Workflow.Stages[1].MayReplace = nil
		d.Workflow.Stages[2].Inputs = map[string]string{"findings": "markdown"}
		d.Workflow.Edges[1].FromOutput, d.Workflow.Edges[1].ToInput = "findings", "findings"
	}
	_, _, rule, nodes := settleInsert(t, insert, &definition.GraphPolicy{AllowDownstreamInsert: true}, typed)
	if rule != "proposal-output-promise" || nodes != 4 {
		t.Fatalf("rule=%q nodes=%d", rule, nodes)
	}
}

func TestGraphPolicyDownstreamInsertInputWiring(t *testing.T) {
	base := &Workflow{
		Stages: []WorkflowStage{
			{ID: "proposer", Outputs: map[string]string{"brief": "markdown"}},
			{ID: "after"},
		},
		Edges: []WorkflowEdge{{From: "proposer", To: "after"}},
	}
	t.Run("multiple consumers", func(t *testing.T) {
		inner := &Workflow{
			Inputs: map[string]string{"brief": "markdown"},
			Stages: []WorkflowStage{
				{ID: "a", Inputs: map[string]string{"brief": "markdown"}},
				{ID: "b", Inputs: map[string]string{"brief": "markdown"}},
			},
			Exit: &WorkflowExit{},
		}
		got, err := flowgraph.InsertGraph(base, flowgraph.InsertDownstream, "proposer", inner)
		if err != nil {
			t.Fatal(err)
		}
		wired := map[string]bool{}
		for _, e := range got.Edges {
			if e.From == "proposer" && e.FromOutput == "brief" && e.ToInput == "brief" {
				wired[e.To] = true
			}
		}
		if !wired["proposer+downstream/a"] || !wired["proposer+downstream/b"] {
			t.Fatalf("expected both stages wired from proposer, got %v (edges=%+v)", wired, got.Edges)
		}
	})
	t.Run("internal edge before external consumer", func(t *testing.T) {
		inner := &Workflow{
			Inputs: map[string]string{"brief": "markdown"},
			Stages: []WorkflowStage{
				{ID: "producer", Outputs: map[string]string{"brief": "markdown"}},
				{ID: "internal", Inputs: map[string]string{"brief": "markdown"}},
				{ID: "external", Inputs: map[string]string{"brief": "markdown"}},
			},
			Edges: []WorkflowEdge{
				{From: "producer", To: "internal", FromOutput: "brief", ToInput: "brief"},
			},
			Exit: &WorkflowExit{},
		}
		got, err := flowgraph.InsertGraph(base, flowgraph.InsertDownstream, "proposer", inner)
		if err != nil {
			t.Fatal(err)
		}
		wired := map[string]bool{}
		for _, e := range got.Edges {
			if e.From == "proposer" && e.FromOutput == "brief" && e.ToInput == "brief" {
				wired[e.To] = true
			}
		}
		if wired["proposer+downstream/internal"] || !wired["proposer+downstream/external"] {
			t.Fatalf("expected only external wired from proposer, got %v (edges=%+v)", wired, got.Edges)
		}
	})
	t.Run("all consumers fed internally rejects unused input", func(t *testing.T) {
		inner := &Workflow{
			Inputs: map[string]string{"brief": "markdown"},
			Stages: []WorkflowStage{
				{ID: "producer", Outputs: map[string]string{"brief": "markdown"}},
				{ID: "internal", Inputs: map[string]string{"brief": "markdown"}},
			},
			Edges: []WorkflowEdge{
				{From: "producer", To: "internal", FromOutput: "brief", ToInput: "brief"},
			},
			Exit: &WorkflowExit{},
		}
		if _, err := flowgraph.InsertGraph(base, flowgraph.InsertDownstream, "proposer", inner); err == nil || !strings.Contains(err.Error(), "proposal-input-promise") {
			t.Fatalf("expected proposal-input-promise, got %v", err)
		}
	})
}

func TestGraphPolicyAppendAfterFinished(t *testing.T) {
	const appendRaw = `{"target":"two","insert":"append","workflow":"replacement@v1"}`
	policy := &definition.GraphPolicy{AllowAppendAfterFinished: true}
	// Without a prior finished state the item was never reopened.
	_, _, rule, _ := settleInsert(t, appendRaw, policy, nil)
	if rule != "proposal-insert-not-allowed" {
		t.Fatalf("first attempt: %q", rule)
	}
	// An ordinary retry (attempt > 1 with prior node_runs) without a finished state is still refused.
	retryOnly := func(t *testing.T, f refusalLoopFixture, d *Decision) {
		d.Attempt = 2
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',2,'one','retry-first','passed'),('item-a',2,'two','proposal-run-2','running')`)
			return err
		})
	}
	_, _, rule, _ = settleInsert(t, appendRaw, policy, retryOnly)
	if rule != "proposal-insert-not-allowed" {
		t.Fatalf("ordinary retry without finished state: %q", rule)
	}
	// A genuinely reopened item (had a finished state event, now non-finished) is allowed even with no prior node_runs.
	reopened := func(t *testing.T, f refusalLoopFixture, d *Decision) {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,revision,payload) VALUES(1,'item.updated','item','item-a',1,'{"item_id":"item-a","state":"landed"}'),(2,'item.updated','item','item-a',1,'{"item_id":"item-a","state":"ready-to-run"}')`)
			return err
		})
	}
	d, before, rule, nodes := settleInsert(t, appendRaw, policy, reopened)
	if rule != "" || nodes != 6 || !reflect.DeepEqual(d.Workflow.Stages[:4], before) || d.Workflow.Stages[4].ID != "two+append/scout" {
		t.Fatalf("append: rule=%q nodes=%d stages=%+v", rule, nodes, d.Workflow.Stages)
	}
	// The flag off refuses even a reopened item.
	_, _, rule, _ = settleInsert(t, appendRaw, &definition.GraphPolicy{}, reopened)
	if rule != "proposal-insert-not-allowed" {
		t.Fatalf("flag off: %q", rule)
	}
}

func TestWorkflowSizeBudgetHoldsPlannedItem(t *testing.T) {
	for name, tc := range map[string]struct {
		max  int
		hold bool
	}{"over budget": {1, true}, "at budget": {2, false}, "unlimited": {0, false}} {
		t.Run(name, func(t *testing.T) {
			f, l, steps := workflowLoopFixture(t, "")
			setGraphPolicy(t, f, &definition.GraphPolicy{MaxExpandedNodes: tc.max})
			found := false
			for _, p := range mustPlan(t, l) {
				if p.decision.ItemID != "item-a" {
					continue
				}
				found = true
				held := p.decision.Action == ActionHold && strings.HasPrefix(p.decision.Reason, ReasonWorkflowSizeBudget+": ") && p.decision.RunRequest == nil
				if held != tc.hold {
					t.Fatalf("held=%v want %v: %s %s stages=%d", held, tc.hold, p.decision.Action, p.decision.Reason, len(p.decision.Workflow.Stages))
				}
				if held {
					rule := holdrules.For(p.decision.Reason)
					if rule.Class != "needs you" || !strings.Contains(rule.Mover, "owner") {
						t.Fatalf("holdrules.For(%q) = %+v, want owner-moved needs-you rule", p.decision.Reason, rule)
					}
				}
			}
			if !found || (tc.hold && len(steps.runs) != 0) {
				t.Fatalf("found=%v runs=%d", found, len(steps.runs))
			}
		})
	}
}
