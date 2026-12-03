package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

// TestPolicyIntegrationEndingsFlowThroughGraphstore runs a real graph item through the
// loop and reads back the item graph the graphstore writer holds: each node the drain
// recorded is claimed and done, and the policy function's own additions are in fog with
// the ending they answer recorded as a premise.
func TestPolicyIntegrationEndingsFlowThroughGraphstore(t *testing.T) {
	f, l, _ := restartGraphFixture(t)
	result := &LoopResult{}
	graphPass(t, l, result)
	graphPass(t, l, result)

	w := graphwire.Writer{Path: f.storePath}
	g, err := w.ReadGraph(context.Background(), "item-a")
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	first, ok := g.Nodes[graphwire.NodeID(1, "one")]
	if !ok || first.CurrentState() != graphstore.StateDone || first.Ending == nil || first.Ending.Cause != "submitted" {
		t.Fatalf("node one = %+v, want done submitted", first)
	}
	if first.Claim == nil || first.Claim.By == "" {
		t.Fatalf("node one has no claim record: %+v", first.Claim)
	}
	// The policy function is idempotent over what the drain stored.
	if tr, _ := graphpolicy.Evaluate(g, graphpolicy.Facts{}); !tr.Empty() {
		t.Fatalf("policy still has work after the drain applied it: %+v", tr.Add)
	}
	for _, id := range g.NodeIDs() {
		n := g.Nodes[id]
		if n.Rule == "" || n.Rule == "imported" {
			continue
		}
		if len(n.Premises) == 0 || n.CurrentState() != graphstore.StateFog {
			t.Fatalf("rule-added node %s must be in fog with premises: %+v", id, n)
		}
	}
}

// TestPolicyIntegrationStoreRefusesSecondAndOffListEnding covers refusal 8 (a second ending, and a cause outside the kind's list)
// through the one writer the drain uses.
func TestPolicyIntegrationStoreRefusesSecondAndOffListEnding(t *testing.T) {
	f, _, _ := restartGraphFixture(t)
	ctx := context.Background()
	w := graphwire.Writer{Path: f.storePath}
	s := graphwire.Stage{ItemID: "item-r", Attempt: 1, StageID: "one", RunID: "run-r1", Kind: graphstore.KindWork, Seat: "build", Write: true}
	if err := w.Record(ctx, s, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Record(ctx, s, graphstore.Ending{Cause: "missing-output"}); err != nil {
		t.Fatalf("a repeated record must be a no-op, got %v", err)
	}
	g, _ := w.ReadGraph(ctx, "item-r")
	if got := g.Nodes[graphwire.NodeID(1, "one")].Ending.Cause; got != "submitted" {
		t.Fatalf("second ending replaced the first: %q", got)
	}
	if err := w.Record(ctx, s, graphstore.Ending{Cause: "pass"}); err == nil {
		t.Fatal("an ending outside the kind's list was accepted")
	}
}

// TestImportLegacyRunsAsDoneNodes imports runs recorded before the policy function as
// done nodes in order, marked imported, and the rule table then answers the last ending.
func TestImportLegacyRunsAsDoneNodes(t *testing.T) {
	f, _, _ := restartGraphFixture(t)
	ctx := context.Background()
	st, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome,seat) VALUES('item-old',1,'build','run-o1','passed','build')`,
			`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome,seat) VALUES('item-old',1,'verify','run-o2','refused','verify')`,
			`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome,seat) VALUES('item-old',2,'build','run-o3','running','build')`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	})
	_ = st.Close()
	if err != nil {
		t.Fatal(err)
	}
	w := graphwire.Writer{Path: f.storePath}
	n, err := w.ImportLegacyRuns(ctx, "item-old")
	if err != nil || n != 2 {
		t.Fatalf("ImportLegacyRuns = %d, %v; want 2 (the running run is not terminal)", n, err)
	}
	if again, err := w.ImportLegacyRuns(ctx, "item-old"); err != nil || again != 0 {
		t.Fatalf("second import = %d, %v; want 0", again, err)
	}
	g, err := w.ReadGraph(ctx, "item-old")
	if err != nil {
		t.Fatal(err)
	}
	b, v := g.Nodes[graphwire.NodeID(1, "build")], g.Nodes[graphwire.NodeID(1, "verify")]
	if b.CurrentState() != graphstore.StateDone || b.Ending.Cause != "submitted" || b.Rule != "imported" {
		t.Fatalf("build = %+v", b)
	}
	if v.Ending == nil || v.Ending.Cause != "refused-by-check" {
		t.Fatalf("verify = %+v", v)
	}
	var order bool
	for _, e := range g.Edges {
		if e.Type == graphstore.EdgeAfter && e.From == b.ID && e.To == v.ID {
			order = true
		}
	}
	if !order {
		t.Fatalf("imported nodes are not in run order: %+v", g.Edges)
	}
	waits, err := w.Apply(ctx, "item-old", graphpolicy.Facts{})
	if err != nil || len(waits) != 0 {
		t.Fatalf("Apply = %v, %v", waits, err)
	}
	g, _ = w.ReadGraph(ctx, "item-old")
	if r, ok := g.Nodes["resume-of-"+v.ID]; !ok || r.Rule != "row-5" || r.CurrentState() != graphstore.StateFog {
		t.Fatalf("an imported refused-by-check ending is not answered by row 5: %+v", g.NodeIDs())
	}
}
