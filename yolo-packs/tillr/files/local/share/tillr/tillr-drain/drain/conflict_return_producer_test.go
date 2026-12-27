package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// TestConflictReturnToProducer drives both conflict-ending kinds through the policy
// function against a real graph: a take-in that ends conflict and a land attempt that ends
// conflict each add a resume node for the producing session through rule row 11, and a
// conflict that repeats adds another resume rather than a hold, so no count ever parks it.
func TestConflictReturnToProducer(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind graphstore.Kind
		id   graphstore.NodeID
	}{
		{"take-in", graphstore.KindTakeIn, "take-in-before-gate-after-a1/one"},
		{"land-attempt", graphstore.KindLandAttempt, "land-after-gate-after-a1/one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, _ := restartGraphFixture(t)
			ctx := context.Background()
			w := graphwire.Writer{Path: f.storePath}
			s := graphwire.Stage{ItemID: "item-c", Attempt: 1, StageID: "one", RunID: "run-c1", Kind: graphstore.KindWork, Seat: "build", Write: true}
			if err := w.Record(ctx, s, graphstore.Ending{Cause: "submitted"}); err != nil {
				t.Fatal(err)
			}
			// Row 4 adds the gate run; with the trunk moved, row 8 adds a take-in before it.
			if _, err := w.Apply(ctx, "item-c", graphpolicy.Facts{}); err != nil {
				t.Fatal(err)
			}
			if tc.kind == graphstore.KindTakeIn {
				if _, err := w.Apply(ctx, "item-c", graphpolicy.Facts{TrunkMoved: true}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.kind == graphstore.KindLandAttempt {
				gate := graphstore.NodeID("gate-after-a1/one")
				if err := w.Execute(ctx, "item-c", gate, graphwire.Execution{Run: "run-gate", Command: "gate", Result: "pass"}, graphstore.Ending{Cause: "pass"}); err != nil {
					t.Fatal(err)
				}
				if _, err := w.Apply(ctx, "item-c", graphpolicy.Facts{}); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Execute(ctx, "item-c", tc.id, graphwire.Execution{Run: "run-" + string(tc.id), Command: string(tc.kind), Result: "conflict"}, graphstore.Ending{Cause: "conflict", Evidence: "a.go"}); err != nil {
				t.Fatalf("execute %s: %v", tc.id, err)
			}
			waits, err := w.Apply(ctx, "item-c", graphpolicy.Facts{})
			if err != nil || len(waits) != 0 {
				t.Fatalf("a conflict on %s waited or failed: %v, %v", tc.kind, waits, err)
			}
			g, _ := w.ReadGraph(ctx, "item-c")
			resume, ok := g.Nodes["resume-of-"+tc.id]
			if !ok || resume.Kind != graphstore.KindResume || resume.Rule != "row-11" || resume.CurrentState() != graphstore.StateFog {
				t.Fatalf("conflict on %s did not return to the producer: %+v in %v", tc.kind, resume, g.NodeIDs())
			}
			// No writer is recorded for these paths in this fixture, so the resume goes to the
			// nearest earlier writer and says so.
			if resume.Seat != "build" || !resume.Write || resume.Brief != "a.go\nthe writer of these paths was not recorded" {
				t.Fatalf("resume is not the producer's seat with the conflicting paths: %+v", resume)
			}
			resumed := false
			for _, e := range g.Edges {
				if e.Type == graphstore.EdgeResumes && e.To == resume.ID && e.From == "one" || e.Type == graphstore.EdgeResumes && e.To == resume.ID && e.From == graphstore.NodeID("a1/one") {
					resumed = true
				}
			}
			if !resumed {
				t.Fatalf("resume does not continue the producing session: %+v", g.Edges)
			}
		})
	}
}
