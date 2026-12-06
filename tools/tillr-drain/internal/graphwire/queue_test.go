package graphwire

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/graphstore"
)

func TestQueueProofHelpersRoundTrip(t *testing.T) {
	ctx := context.Background()
	w := Writer{Path: filepath.Join(t.TempDir(), "store.db")}

	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	node := graphstore.QueueNode{
		ID:      "proof-full-abc",
		Kind:    graphstore.KindProof,
		Command: "proof",
		Rule:    "proof-unproven-tip",
		Facts:   []string{"trunk-check"},
		Proof: &graphstore.ProofSpec{
			Mode:      "full",
			CommitSHA: "abc",
			Checks:    []string{"chk-a"},
		},
	}
	res, err := w.TransformQueue(ctx, graphstore.TransformQueueRequest{
		RequestID: "add-proof",
		Base:      q.Revision,
		Rule:      "proof-unproven-tip",
		Add:       []graphstore.QueueNode{node},
	})
	if err != nil {
		t.Fatalf("TransformQueue: %v", err)
	}
	if _, err := w.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{
		RequestID: "claim-proof",
		NodeID:    node.ID,
		Base:      res.Revision,
		By:        "drain",
		Lane:      "proof",
	}); err != nil {
		t.Fatalf("ClaimQueueNode: %v", err)
	}
	if _, err := w.NoteQueueNode(ctx, graphstore.NoteQueueNodeRequest{
		RequestID: "note-progress",
		NodeID:    node.ID,
		Note: graphstore.NoteRecord{
			Kind: graphstore.NoteProgress,
			Progress: &graphstore.ProofProgressNote{
				CheckID: "chk-a",
				Status:  "pass",
			},
		},
	}); err != nil {
		t.Fatalf("NoteQueueNode: %v", err)
	}
	endRes, err := w.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: "end-proof",
		NodeID:    node.ID,
		Ending: graphstore.Ending{
			Cause: "green",
			Proof: &graphstore.ProofEnding{
				CommitSHA:    "abc",
				ChecksPassed: []string{"chk-a"},
			},
		},
	})
	if err != nil {
		t.Fatalf("EndQueueNode: %v", err)
	}
	if _, err := w.RecordTrunkGreen(ctx, "green-abc", "main", graphstore.TrunkGreenFact{
		CommitSHA:   "abc",
		ProofNodeID: node.ID,
		ProvedSeq:   endRes.Revision,
	}); err != nil {
		t.Fatalf("RecordTrunkGreen: %v", err)
	}
	created, err := w.CreateDefectItem(ctx, "defect-1", graphstore.Definition{Title: "defect"})
	if err != nil || !created {
		t.Fatalf("CreateDefectItem first = (%v, %v), want (true, nil)", created, err)
	}
	createdAgain, err := w.CreateDefectItem(ctx, "defect-1", graphstore.Definition{Title: "defect"})
	if err != nil || createdAgain {
		t.Fatalf("CreateDefectItem second = (%v, %v), want (false, nil)", createdAgain, err)
	}
}
