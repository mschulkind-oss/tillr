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
	root := t.TempDir()
	adapter := filepath.Join(root, "fixture")
	writeForkFile(t, adapter, "#!/bin/sh\n")
	writeForkFile(t, filepath.Join(root, "pause-kind"), "stops-where-it-stands\n")
	loop := &Loop{cfg: LoopConfig{Root: root, Store: path}}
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
			d := Decision{ItemID: "item-a", Seat: tc.seat, Workflow: &Workflow{Stages: []WorkflowStage{{ID: tc.node, Seat: tc.seat}}}, RunRequest: &run.Request{Backend: "fixture", Seat: tc.seat, Command: []string{adapter, "--model", "model-a"}}}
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

func TestStageNodeSessionStartsFreshForNonResumableAdapter(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "state.db")
	db, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	adapter := filepath.Join(root, "fixture")
	writeForkFile(t, adapter, "#!/bin/sh\n")
	writeForkFile(t, filepath.Join(root, "pause-kind"), "cannot-resume\n")
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{
			ItemID: "item-a", NodeID: "work", Seat: "build", Backend: "fixture", Route: "model-a",
			SessionID: "old-session", LastRunID: "old-run", UpdatedAt: 1,
		})
	}); err != nil {
		t.Fatal(err)
	}

	loop := &Loop{cfg: LoopConfig{Root: root, Store: path}}
	d := Decision{
		ItemID: "item-a", Seat: "build",
		Workflow:   &Workflow{Stages: []WorkflowStage{{ID: "work", Seat: "build"}}},
		RunRequest: &run.Request{Backend: "fixture", Seat: "build", Command: []string{adapter, "--model", "model-a"}, SessionTurn: true, ResumePrompt: "stale continuation"},
	}
	if err := loop.stageNodeSession(ctx, &d, &StageSpec{}); err != nil {
		t.Fatal(err)
	}
	if d.NodeSession != nil || d.RunRequest.SessionTurn || d.RunRequest.ResumePrompt != "" {
		t.Fatalf("non-resumable adapter kept node session: decision=%+v", d)
	}
}

func TestToolingObstacleForgetsNodeSessionForRoute(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	adapter := filepath.Join(root, "fixture")
	writeForkFile(t, adapter, "#!/bin/sh\n")
	binding := flowgraph.NodeSessionBinding{
		ItemID: "item-a", NodeID: "check", Seat: "check", Backend: "fixture", Route: "model-a",
		SessionID: "poisoned", LastRunID: "tooling-run", TranscriptLocator: "tooling-run.log", UpdatedAt: 1,
	}
	if err := db.WriteTx(ctx, func(tx *store.Tx) error { return flowgraph.WriteNodeSession(tx, binding) }); err != nil {
		t.Fatal(err)
	}
	d := Decision{ItemID: "item-a", Seat: "check", Workflow: &Workflow{Stages: []WorkflowStage{{ID: "check", Seat: "check"}}}, RunRequest: &run.Request{RunID: "tooling-run", Backend: "fixture", Seat: "check", Command: []string{adapter, "--model", "model-a"}}}
	loop := &Loop{cfg: LoopConfig{Root: root, Store: path}}
	if err := loop.forgetNodeSession(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		got, err := flowgraph.ReadNodeSession(r, "item-a", "check", "check", "fixture", d.RunRequest.Route())
		if err != nil {
			return err
		}
		if got != nil {
			t.Fatalf("binding survived a tooling obstacle: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
