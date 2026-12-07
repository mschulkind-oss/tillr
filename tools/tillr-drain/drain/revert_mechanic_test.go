package drain

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func seedLandedItemInDrain(t *testing.T, ctx context.Context, w graphwire.Writer, itemID string) {
	t.Helper()
	gs, err := graphstore.OpenSQLite(ctx, w.Path, graphwire.Policy())
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer gs.Close()
	res, err := gs.CreateItem(ctx, graphstore.CreateItemRequest{
		RequestID:  "create:" + itemID,
		ItemID:     itemID,
		Definition: graphstore.Definition{Title: itemID},
	})
	if err != nil || res.Refusal != nil {
		t.Fatalf("CreateItem: %v / %v", err, res.Refusal)
	}
	if tres, err := gs.Transform(ctx, graphstore.TransformRequest{
		RequestID: "seed:" + itemID,
		ItemID:    itemID,
		Base:      res.Revision,
		Rule:      "row-2",
		Add:       []graphstore.Node{{ID: "work", Kind: graphstore.KindWork, Seat: "build", Write: true}},
	}); err != nil || tres.Refusal != nil {
		t.Fatalf("Transform: %v / %v", err, tres.Refusal)
	}
	if err := w.Execute(ctx, itemID, "work", graphwire.Execution{Run: "run-work"}, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatalf("Execute work: %v", err)
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{}); err != nil {
		t.Fatalf("Apply work: %v", err)
	}
	if err := w.Execute(ctx, itemID, "gate-after-work", graphwire.Execution{Run: "run-gate", Command: "gate", Result: "pass"}, graphstore.Ending{Cause: "pass"}); err != nil {
		t.Fatalf("Execute gate: %v", err)
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{}); err != nil {
		t.Fatalf("Apply gate: %v", err)
	}
	if err := w.Execute(ctx, itemID, "land-after-gate-after-work", graphwire.Execution{Run: "run-land", Command: "land", Result: "landed"}, graphstore.Ending{Cause: "landed"}); err != nil {
		t.Fatalf("Execute land: %v", err)
	}
}

func TestRevertAndMechanic(t *testing.T) {
	ctx := context.Background()

	t.Run("attributed revert landed", func(t *testing.T) {
		f, l := passFixture(t)
		w := graphwire.Writer{Path: f.storePath}
		seedLandedItemInDrain(t, ctx, w, "item-culprit")

		if _, err := w.RecordTrunkRed(ctx, "red-1", graphstore.TrunkRedFact{
			CheckID:             "chk-k",
			Status:              graphstore.TrunkRedStatusRed,
			RedCommitSHA:        "tip-red",
			ProofNodeID:         "proof-full-tip-red",
			OutputExcerpt:       "FAIL TestBroken",
			Attribution:         graphstore.AttributionAttributed,
			AttributedLandingID: "L-culprit",
			AttributedItemID:    "item-culprit",
			AttributedCommitSHA: "sha-culprit",
			RemedyKind:          graphstore.RemedyNone,
		}); err != nil {
			t.Fatalf("RecordTrunkRed: %v", err)
		}

		res, err := l.runQueueRevert(ctx, "chk-k", "tip-red", QueueRevertExecutor{
			IsRemedyLanding:  func(context.Context, string, string) (bool, error) { return false, nil },
			LandedDependents: func(context.Context, string) ([]string, error) { return nil, nil },
			ApplyInverse:     func(context.Context, string, string) (string, []string, error) { return "sha-rev", nil, nil },
			RunFastGate:      func(context.Context, string) (bool, string, error) { return true, "", nil },
			RunCheckK:        func(context.Context, string, string) (bool, string, error) { return true, "", nil },
			LandRevert:       func(context.Context, string, string) (string, []string, error) { return "sha-rev-landed", nil, nil },
		})
		if err != nil {
			t.Fatalf("runQueueRevert: %v", err)
		}
		if res.Cause != "landed" || res.RevertCommitSHA != "sha-rev-landed" || !res.ResumedProducer {
			t.Fatalf("res = %+v, want landed + ResumedProducer", res)
		}
	})

	t.Run("refused and conflict file deduplicated mechanic", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			exec QueueRevertExecutor
			want string
		}{
			{
				name: "conflict",
				exec: QueueRevertExecutor{
					ApplyInverse: func(context.Context, string, string) (string, []string, error) { return "", []string{"x.go"}, nil },
				},
				want: "conflict",
			},
			{
				name: "check-k-still-fails",
				exec: QueueRevertExecutor{
					ApplyInverse: func(context.Context, string, string) (string, []string, error) { return "sha-rev", nil, nil },
					RunFastGate:  func(context.Context, string) (bool, string, error) { return true, "", nil },
					RunCheckK:    func(context.Context, string, string) (bool, string, error) { return false, "still failing", nil },
				},
				want: "refused",
			},
			{
				name: "fast-gate-failed",
				exec: QueueRevertExecutor{
					ApplyInverse: func(context.Context, string, string) (string, []string, error) { return "sha-rev", nil, nil },
					RunFastGate:  func(context.Context, string) (bool, string, error) { return false, "fmt failed", nil },
				},
				want: "refused",
			},
			{
				name: "landed-dependent",
				exec: QueueRevertExecutor{
					LandedDependents: func(context.Context, string) ([]string, error) { return []string{"item-dep"}, nil },
				},
				want: "refused",
			},
			{
				name: "remedy-landing",
				exec: QueueRevertExecutor{
					IsRemedyLanding: func(context.Context, string, string) (bool, error) { return true, nil },
				},
				want: "refused",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, l := passFixture(t)
				w := graphwire.Writer{Path: f.storePath}
				seedLandedItemInDrain(t, ctx, w, "item-ordinary")

				if _, err := w.RecordTrunkRed(ctx, "red-1", graphstore.TrunkRedFact{
					CheckID:             "chk-k",
					Status:              graphstore.TrunkRedStatusRed,
					RedCommitSHA:        "tip-red",
					ProofNodeID:         "proof-full-tip-red",
					Attribution:         graphstore.AttributionAttributed,
					AttributedLandingID: "L-1",
					AttributedItemID:    "item-ordinary",
					AttributedCommitSHA: "sha-1",
					RemedyKind:          graphstore.RemedyNone,
				}); err != nil {
					t.Fatalf("RecordTrunkRed: %v", err)
				}

				res, err := l.runQueueRevert(ctx, "chk-k", "tip-red", tc.exec)
				if err != nil {
					t.Fatalf("runQueueRevert: %v", err)
				}
				if res.Cause != tc.want || !res.MechanicFiled || res.MechanicItemID == "" {
					t.Fatalf("res = %+v, want cause=%q + mechanic", res, tc.want)
				}
				res2, err := l.runQueueRevert(ctx, "chk-k", "tip-red", tc.exec)
				if err != nil {
					t.Fatalf("second runQueueRevert: %v", err)
				}
				if res2.MechanicFiled || res2.MechanicItemID != res.MechanicItemID {
					t.Fatalf("second runQueueRevert should deduplicate: %+v", res2)
				}
			})
		}
	})

	t.Run("wrong-judge files deduplicated mechanic", func(t *testing.T) {
		f, l := passFixture(t)
		w := graphwire.Writer{Path: f.storePath}
		if _, err := w.RecordTrunkRed(ctx, "red-wj", graphstore.TrunkRedFact{
			CheckID:      "chk-wj",
			Status:       graphstore.TrunkRedStatusRed,
			RedCommitSHA: "tip-wj",
			ProofNodeID:  "proof-full-tip-wj",
			Attribution:  graphstore.AttributionWrongJudge,
			RemedyKind:   graphstore.RemedyNone,
		}); err != nil {
			t.Fatalf("RecordTrunkRed: %v", err)
		}
		res, err := l.runQueueRevert(ctx, "chk-wj", "tip-wj", QueueRevertExecutor{})
		if err != nil || !res.MechanicFiled || res.MechanicItemID == "" {
			t.Fatalf("runQueueRevert wrong-judge = (%+v, %v)", res, err)
		}
		q, err := w.ReadQueue(ctx)
		if err != nil {
			t.Fatalf("ReadQueue: %v", err)
		}
		reds, err := graphstore.TrunkRedFacts(q.Facts)
		if err != nil {
			t.Fatalf("TrunkRedFacts: %v", err)
		}
		if len(reds) != 1 || reds[0].RemedyKind != graphstore.RemedyMechanic || reds[0].RemedyItemID != res.MechanicItemID {
			t.Fatalf("trunk-red = %+v, want mechanic %q", reds, res.MechanicItemID)
		}
	})
}

func TestRuleRow22(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	w := graphwire.Writer{Path: f.storePath}
	seedLandedItemInDrain(t, ctx, w, "item-culprit")

	if _, err := w.RecordTrunkRed(ctx, "red-22", graphstore.TrunkRedFact{
		CheckID:             "go-test-tillr",
		Status:              graphstore.TrunkRedStatusRed,
		RedCommitSHA:        "tip-red",
		ProofNodeID:         "proof-full-tip-red",
		OutputExcerpt:       "FAIL TestContract",
		Attribution:         graphstore.AttributionAttributed,
		AttributedLandingID: "L-22",
		AttributedItemID:    "item-culprit",
		AttributedCommitSHA: "sha-22",
		RemedyKind:          graphstore.RemedyNone,
	}); err != nil {
		t.Fatalf("RecordTrunkRed: %v", err)
	}

	res, err := l.runQueueRevert(ctx, "go-test-tillr", "tip-red", heavyproof.RevertExecutor{
		ApplyInverse: func(context.Context, string, string) (string, []string, error) { return "sha-rev", nil, nil },
		RunFastGate:  func(context.Context, string) (bool, string, error) { return true, "", nil },
		RunCheckK:    func(context.Context, string, string) (bool, string, error) { return true, "", nil },
		LandRevert:   func(context.Context, string, string) (string, []string, error) { return "sha-rev-landed", nil, nil },
	})
	if err != nil || res.Cause != "landed" || !res.ResumedProducer {
		t.Fatalf("runQueueRevert = (%+v, %v)", res, err)
	}

	ids, _, err := l.requiredChecks(ctx, "item-culprit")
	if err != nil {
		t.Fatalf("requiredChecks: %v", err)
	}
	if !slices.Contains(ids, "go-test-tillr") {
		t.Fatalf("requiredChecks = %v, want go-test-tillr", ids)
	}

	g, err := w.ReadGraph(ctx, "item-culprit")
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	var resumeID graphstore.NodeID
	for _, n := range g.Nodes {
		if n.Kind == graphstore.KindResume && n.Rule == "row-22" {
			resumeID = n.ID
			if !strings.Contains(n.Brief, "FAIL TestContract") {
				t.Fatalf("row-22 resume brief = %q, want check K output", n.Brief)
			}
		}
	}
	if resumeID == "" {
		t.Fatalf("missing row-22 KindResume node in %+v", g.Nodes)
	}

	if err := w.Execute(ctx, "item-culprit", resumeID, graphwire.Execution{Run: "run-resume"}, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatalf("Execute resume: %v", err)
	}
	if _, err := w.Apply(ctx, "item-culprit", graphpolicy.Facts{}); err != nil {
		t.Fatalf("Apply resume: %v", err)
	}
	g, err = w.ReadGraph(ctx, "item-culprit")
	if err != nil {
		t.Fatalf("ReadGraph after submit: %v", err)
	}
	gateID := graphstore.NodeID("gate-after-" + string(resumeID))
	gateNode, ok := g.Nodes[gateID]
	if !ok || gateNode.Kind != graphstore.KindGateRun || !strings.Contains(gateNode.Brief, "go-test-tillr") {
		t.Fatalf("next gate node = (%+v, %v), want KindGateRun including go-test-tillr", gateNode, ok)
	}

	// Once the item passes its gate and lands again, requiredChecks no longer returns the spent check.
	if err := w.Execute(ctx, "item-culprit", gateID, graphwire.Execution{Run: "run-gate-2"}, graphstore.Ending{Cause: "pass"}); err != nil {
		t.Fatalf("Execute gate: %v", err)
	}
	if _, err := w.Apply(ctx, "item-culprit", graphpolicy.Facts{}); err != nil {
		t.Fatalf("Apply gate: %v", err)
	}
	landID := graphstore.NodeID("land-after-" + string(gateID))
	if err := w.Execute(ctx, "item-culprit", landID, graphwire.Execution{Run: "run-land-2"}, graphstore.Ending{Cause: "landed"}); err != nil {
		t.Fatalf("Execute land: %v", err)
	}
	if ids, _, err := l.requiredChecks(ctx, "item-culprit"); err != nil || len(ids) != 0 {
		t.Fatalf("requiredChecks after relanding = (%v, %v), want empty", ids, err)
	}

	// Mechanic items (KindWork with Rule "mechanic-remedy") also carry check K into their gate run until landed.
	mechID, created, err := w.FileMechanicItem(ctx, "go-test-tillr", graphstore.AttributionWrongJudge, "tip-red", "fix go-test-tillr", "wrong-judge output")
	if err != nil || !created {
		t.Fatalf("FileMechanicItem = (%q, %v, %v)", mechID, created, err)
	}
	if ids, _, err := l.requiredChecks(ctx, mechID); err != nil || !slices.Contains(ids, "go-test-tillr") {
		t.Fatalf("mechanic requiredChecks before gate = (%v, %v), want go-test-tillr", ids, err)
	}
	if err := w.Execute(ctx, mechID, "work", graphwire.Execution{Run: "run-mech-1"}, graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatalf("Execute mechanic work: %v", err)
	}
	if _, err := w.Apply(ctx, mechID, graphpolicy.Facts{}); err != nil {
		t.Fatalf("Apply mechanic work: %v", err)
	}
	mg, err := w.ReadGraph(ctx, mechID)
	if err != nil {
		t.Fatalf("ReadGraph mechanic: %v", err)
	}
	mechGate, ok := mg.Nodes["gate-after-work"]
	if !ok || mechGate.Kind != graphstore.KindGateRun || !strings.Contains(mechGate.Brief, "check:go-test-tillr") {
		t.Fatalf("mechanic gate node = (%+v, %v), want KindGateRun with check:go-test-tillr", mechGate, ok)
	}
	if err := w.Execute(ctx, mechID, "gate-after-work", graphwire.Execution{Run: "run-mech-gate"}, graphstore.Ending{Cause: "pass"}); err != nil {
		t.Fatalf("Execute mechanic gate: %v", err)
	}
	if _, err := w.Apply(ctx, mechID, graphpolicy.Facts{}); err != nil {
		t.Fatalf("Apply mechanic gate: %v", err)
	}
	if err := w.Execute(ctx, mechID, "land-after-gate-after-work", graphwire.Execution{Run: "run-mech-land"}, graphstore.Ending{Cause: "landed"}); err != nil {
		t.Fatalf("Execute mechanic land: %v", err)
	}
	if ids, _, err := l.requiredChecks(ctx, mechID); err != nil || len(ids) != 0 {
		t.Fatalf("mechanic requiredChecks after landing = (%v, %v), want empty", ids, err)
	}
}
