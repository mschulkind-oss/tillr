package drain

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStageNodeSessionPinsSeatHandleAcrossRounds(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	loop := &Loop{cfg: LoopConfig{Store: path}}
	for _, tc := range []struct{ node, seat string }{
		{"check", "check"}, {"judge", "judge"}, {"answer", "build"}, {"work", "build"},
	} {
		t.Run(tc.node, func(t *testing.T) {
			want := "session-" + tc.node
			if err := db.WriteTx(ctx, func(tx *store.Tx) error {
				return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{
					ItemID: "item-a", NodeID: tc.node, Seat: tc.seat, Backend: "fixture", Route: "model-a",
					SessionID: want, LastRunID: "round-one", TranscriptLocator: "round-one.log", UpdatedAt: 1,
				})
			}); err != nil {
				t.Fatal(err)
			}
			d := Decision{ItemID: "item-a", Seat: tc.seat, Workflow: &Workflow{Stages: []WorkflowStage{{ID: tc.node, Seat: tc.seat}}}, RunRequest: &run.Request{Backend: "fixture", Seat: tc.seat, Command: []string{"fixture", "--model", "model-a"}}}
			spec := StageSpec{}
			if err := loop.stageNodeSession(ctx, &d, &spec); err != nil {
				t.Fatal(err)
			}
			if spec.SessionID != want || !d.RunRequest.SessionTurn {
				t.Fatalf("staging did not pin %s: spec=%+v request=%+v", want, spec, d.RunRequest)
			}
		})
	}
}
