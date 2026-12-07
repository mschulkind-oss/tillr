package heavyproof

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

func seedAttributedItem(t *testing.T, ctx context.Context, w graphwire.Writer, itemID string) {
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
	if err := w.Execute(ctx, itemID, "work", graphwire.Execution{Run: "run-1"}, graphstore.Ending{Cause: "submitted"}); err != nil {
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

func TestRunRevertLandedTriggersRow22(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	seedAttributedItem(t, ctx, w, "item-culprit")

	if _, err := w.RecordTrunkRed(ctx, "red-1", graphstore.TrunkRedFact{
		CheckID:             "chk-k",
		Status:              graphstore.TrunkRedStatusRed,
		RedCommitSHA:        "tip-red",
		ProofNodeID:         "proof-full-tip-red",
		OutputExcerpt:       "FAIL TestBroken",
		Attribution:         graphstore.AttributionAttributed,
		AttributedLandingID: "land-culprit",
		AttributedItemID:    "item-culprit",
		AttributedCommitSHA: "sha-culprit",
		RemedyKind:          graphstore.RemedyNone,
	}); err != nil {
		t.Fatalf("RecordTrunkRed: %v", err)
	}

	res, err := RunRevert(ctx, w, "chk-k", "tip-red", RevertExecutor{
		IsRemedyLanding:  func(context.Context, string, string) (bool, error) { return false, nil },
		LandedDependents: func(context.Context, string) ([]string, error) { return nil, nil },
		ApplyInverse:     func(context.Context, string, string) (string, []string, error) { return "sha-rev", nil, nil },
		RunFastGate:      func(context.Context, string) (bool, string, error) { return true, "", nil },
		RunCheckK:        func(context.Context, string, string) (bool, string, error) { return true, "", nil },
		LandRevert:       func(context.Context, string, string) (string, []string, error) { return "sha-rev-landed", nil, nil },
	})
	if err != nil {
		t.Fatalf("RunRevert: %v", err)
	}
	if res.Cause != "landed" || res.RevertCommitSHA != "sha-rev-landed" || !res.ResumedProducer {
		t.Fatalf("RunRevert = %+v, want landed + ResumedProducer", res)
	}

	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	node, ok := findQueueNode(q.Nodes, res.NodeID)
	if !ok || node.Kind != graphstore.KindLandAttempt || node.Revert == nil || node.Revert.Target != "revert" || node.Ending == nil || node.Ending.Cause != "landed" {
		t.Fatalf("revert queue node = (%+v, %v)", node, ok)
	}

	g, err := w.ReadGraph(ctx, "item-culprit")
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	var resumeNode graphstore.Node
	for _, n := range g.Nodes {
		if n.Kind == graphstore.KindResume && n.Rule == "row-22" {
			resumeNode = n
		}
	}
	if resumeNode.ID == "" || !strings.Contains(resumeNode.Brief, "chk-k") || !strings.Contains(resumeNode.Brief, "FAIL TestBroken") {
		t.Fatalf("row-22 resume node = %+v, want check K and output", resumeNode)
	}
}

func TestRunRevertPreconditionsAndMechanicDeduplication(t *testing.T) {
	cases := []struct {
		name     string
		exec     RevertExecutor
		wantCaus string
		wantCode string
	}{
		{
			name: "remedy-landing",
			exec: RevertExecutor{
				IsRemedyLanding: func(context.Context, string, string) (bool, error) { return true, nil },
			},
			wantCaus: "refused",
			wantCode: RefusalRemedyLanding,
		},
		{
			name: "landed-dependent",
			exec: RevertExecutor{
				IsRemedyLanding:  func(context.Context, string, string) (bool, error) { return false, nil },
				LandedDependents: func(context.Context, string) ([]string, error) { return []string{"item-dep"}, nil },
			},
			wantCaus: "refused",
			wantCode: RefusalLandedDependent,
		},
		{
			name: "conflict",
			exec: RevertExecutor{
				IsRemedyLanding:  func(context.Context, string, string) (bool, error) { return false, nil },
				LandedDependents: func(context.Context, string) ([]string, error) { return nil, nil },
				ApplyInverse: func(context.Context, string, string) (string, []string, error) {
					return "", []string{"a.go", "b.go"}, nil
				},
			},
			wantCaus: "conflict",
		},
		{
			name: "fast-gate-failed",
			exec: RevertExecutor{
				IsRemedyLanding:  func(context.Context, string, string) (bool, error) { return false, nil },
				LandedDependents: func(context.Context, string) ([]string, error) { return nil, nil },
				ApplyInverse:     func(context.Context, string, string) (string, []string, error) { return "sha-rev", nil, nil },
				RunFastGate:      func(context.Context, string) (bool, string, error) { return false, "format failed", nil },
			},
			wantCaus: "refused",
			wantCode: RefusalFastGateFailed,
		},
		{
			name: "check-k-still-fails",
			exec: RevertExecutor{
				IsRemedyLanding:  func(context.Context, string, string) (bool, error) { return false, nil },
				LandedDependents: func(context.Context, string) ([]string, error) { return nil, nil },
				ApplyInverse:     func(context.Context, string, string) (string, []string, error) { return "sha-rev", nil, nil },
				RunFastGate:      func(context.Context, string) (bool, string, error) { return true, "", nil },
				RunCheckK:        func(context.Context, string, string) (bool, string, error) { return false, "still red", nil },
			},
			wantCaus: "refused",
			wantCode: RefusalCheckKStillFails,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
			seedAttributedItem(t, ctx, w, "item-ordinary")

			if _, err := w.RecordTrunkRed(ctx, "red-1", graphstore.TrunkRedFact{
				CheckID:             "chk-k",
				Status:              graphstore.TrunkRedStatusRed,
				RedCommitSHA:        "tip-red",
				ProofNodeID:         "proof-full-tip-red",
				Attribution:         graphstore.AttributionAttributed,
				AttributedLandingID: "land-1",
				AttributedItemID:    "item-ordinary",
				AttributedCommitSHA: "sha-1",
				RemedyKind:          graphstore.RemedyNone,
			}); err != nil {
				t.Fatalf("RecordTrunkRed: %v", err)
			}

			res, err := RunRevert(ctx, w, "chk-k", "tip-red", tc.exec)
			if err != nil {
				t.Fatalf("RunRevert: %v", err)
			}
			if res.Cause != tc.wantCaus || res.PreconditionCode != tc.wantCode {
				t.Fatalf("RunRevert = %+v, want cause=%q code=%q", res, tc.wantCaus, tc.wantCode)
			}
			if !res.MechanicFiled || res.MechanicItemID == "" {
				t.Fatalf("expected mechanic item filed, got %+v", res)
			}

			// Re-running must deduplicate (no second open mechanic item).
			res2, err := RunRevert(ctx, w, "chk-k", "tip-red", tc.exec)
			if err != nil {
				t.Fatalf("second RunRevert: %v", err)
			}
			if res2.MechanicFiled || res2.MechanicItemID != res.MechanicItemID {
				t.Fatalf("second RunRevert should deduplicate: %+v vs %+v", res2, res)
			}

			q, err := w.ReadQueue(ctx)
			if err != nil {
				t.Fatalf("ReadQueue: %v", err)
			}
			reds, err := graphstore.TrunkRedFacts(q.Facts)
			if err != nil {
				t.Fatalf("TrunkRedFacts: %v", err)
			}
			red := findRedFact(reds, "chk-k")
			if red.RemedyKind != graphstore.RemedyMechanic || red.RemedyItemID != res.MechanicItemID {
				t.Fatalf("trunk-red remedy = %+v, want mechanic %q", red, res.MechanicItemID)
			}
			var mechRank, ordRank int64
			for _, it := range q.Items {
				if it.ItemID == res.MechanicItemID {
					mechRank = it.Rank
				}
				if it.ItemID == "item-ordinary" {
					ordRank = it.Rank
				}
			}
			if mechRank >= ordRank {
				t.Fatalf("mechanic rank %d must outrank ordinary item rank %d", mechRank, ordRank)
			}
		})
	}
}

func TestRunRevertWrongJudgeFilesDeduplicatedMechanic(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	seedAttributedItem(t, ctx, w, "item-ordinary")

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

	res1, err := RunRevert(ctx, w, "chk-wj", "tip-wj", RevertExecutor{})
	if err != nil {
		t.Fatalf("RunRevert wrong-judge: %v", err)
	}
	if !res1.MechanicFiled || res1.MechanicItemID == "" {
		t.Fatalf("expected mechanic filed for wrong-judge, got %+v", res1)
	}
	res2, err := RunRevert(ctx, w, "chk-wj", "tip-wj", RevertExecutor{})
	if err != nil {
		t.Fatalf("second RunRevert wrong-judge: %v", err)
	}
	if res2.MechanicFiled || res2.MechanicItemID != res1.MechanicItemID {
		t.Fatalf("expected deduplicated mechanic on second call, got %+v", res2)
	}
}
