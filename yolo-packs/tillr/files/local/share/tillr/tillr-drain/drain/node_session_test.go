package drain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// A resumed read-only review continuation names the current run's writable verdict path and
// marks the prior run's output directory read-only, whether the staged prompt is the empty
// fallback or a prepopulated prompt that names only the prior run's path.
func TestStageNodeSessionContinuationNamesCurrentVerdictPath(t *testing.T) {
	for _, tc := range []struct {
		name, prompt string
	}{
		{"empty-prompt", ""},
		{"prior-path-only", "Continue the review from run round-one; its verdict is " + filepath.Join("round-one", "artifacts", "verdict") + "."},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			writeForkFile(t, filepath.Join(root, "pause-kind"), "stops-where-it-stands\n")
			if err := db.WriteTx(ctx, func(tx *store.Tx) error {
				return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{
					ItemID: "item-a", NodeID: "judge", Seat: "review", Backend: "fixture", Route: "model-a",
					SessionID: "session-judge", LastRunID: "round-one", TranscriptLocator: "round-one.log", UpdatedAt: 1,
				})
			}); err != nil {
				t.Fatal(err)
			}
			stage := WorkflowStage{ID: "judge", Seat: "review", Access: "read_only", Outputs: map[string]string{"verdict": "json"}}
			d := Decision{
				ItemID: "item-a", Seat: "review",
				Workflow:   &Workflow{Stages: []WorkflowStage{stage}},
				RunRequest: &run.Request{RunID: "round-two", Backend: "fixture", Seat: "review", Access: "read_only", Command: []string{adapter, "--model", "model-a"}, ResumePrompt: tc.prompt},
			}
			loop := &Loop{cfg: LoopConfig{Root: root, Store: path}}
			if err := loop.stageNodeSession(ctx, &d, &StageSpec{}); err != nil {
				t.Fatal(err)
			}
			if !d.RunRequest.SessionTurn {
				t.Fatalf("staging did not keep the node session: %+v", d.RunRequest)
			}
			current := nodeOutputsDir(root, "round-two")
			verdict := filepath.Join(current, "verdict")
			prompt := d.RunRequest.ResumePrompt
			if !strings.Contains(prompt, verdict) {
				t.Fatalf("continuation prompt does not name the current verdict path %s:\n%s", verdict, prompt)
			}
			if !strings.Contains(prompt, "The output directory of prior run round-one is read-only") {
				t.Fatalf("continuation prompt does not mark the prior output directory read-only:\n%s", prompt)
			}
		})
	}
}

func TestStageNodeSessionInvalidatesVerifierBoundBeforeAmendment(t *testing.T) {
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
	writeForkFile(t, filepath.Join(root, "pause-kind"), "stops-where-it-stands\n")
	// The verifier session was bound at t=1ms, before the amendment below excluded
	// findings the bound session was still judging against.
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{
			ItemID: "item-a", NodeID: "judge", Seat: "judge", Backend: "fixture", Route: "model-a",
			SessionID: "stale-verifier", LastRunID: "judge-round-one", TranscriptLocator: "judge-round-one.log", UpdatedAt: 1,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS request_amendments (amendment_id TEXT PRIMARY KEY, item_id TEXT, seq INTEGER, design_run_id TEXT, call_ids_json TEXT, statement_json TEXT, content_hash TEXT, created_at TEXT)`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO request_amendments(amendment_id,item_id,seq,design_run_id,call_ids_json,statement_json,content_hash,created_at) VALUES('amend-item-a-1','item-a',1,'design-run','[]','{}','hash-1',?)`,
			time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	loop := &Loop{cfg: LoopConfig{Root: root, Store: path}}
	d := Decision{
		ItemID: "item-a", Seat: "judge",
		Workflow:   &Workflow{Stages: []WorkflowStage{{ID: "judge", Seat: "judge"}}},
		RunRequest: &run.Request{Backend: "fixture", Seat: "judge", Command: []string{adapter, "--model", "model-a"}},
	}
	spec := StageSpec{}
	if err := loop.stageNodeSession(ctx, &d, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.SessionID != "" || d.NodeSession != nil || d.RunRequest.SessionTurn {
		t.Fatalf("amended criteria reached a stale verifier session: spec=%+v decision=%+v", spec, d)
	}
}

func TestStageNodeSessionClearsPlannerBoundContinuationAfterAmendment(t *testing.T) {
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
	writeForkFile(t, filepath.Join(root, "pause-kind"), "stops-where-it-stands\n")
	binding := flowgraph.NodeSessionBinding{
		ItemID: "item-a", NodeID: "judge", Seat: "judge", Backend: "fixture", Route: "model-a",
		SessionID: "stale-verifier", LastRunID: "judge-round-one", TranscriptLocator: "judge-round-one.log", UpdatedAt: 1,
	}
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return flowgraph.WriteNodeSession(tx, binding)
	}); err != nil {
		t.Fatal(err)
	}
	// The planner bound this session and set the continuation fields; the amendment
	// is recorded afterwards, before the decision reaches staging.
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS request_amendments (amendment_id TEXT PRIMARY KEY, item_id TEXT, seq INTEGER, design_run_id TEXT, call_ids_json TEXT, statement_json TEXT, content_hash TEXT, created_at TEXT)`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO request_amendments(amendment_id,item_id,seq,design_run_id,call_ids_json,statement_json,content_hash,created_at) VALUES('amend-item-a-1','item-a',1,'design-run','[]','{}','hash-1',?)`,
			time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	loop := &Loop{cfg: LoopConfig{Root: root, Store: path}}
	bound := binding
	d := Decision{
		ItemID: "item-a", Seat: "judge",
		Workflow:    &Workflow{Stages: []WorkflowStage{{ID: "judge", Seat: "judge"}}},
		NodeSession: &bound,
		RunRequest: &run.Request{
			Backend: "fixture", Seat: "judge", Command: []string{adapter, "--model", "model-a"},
			SessionTurn: true, ResumePrompt: "Continue node judge from run judge-round-one. Review only the current delta.",
		},
	}
	spec := StageSpec{}
	if err := loop.stageNodeSession(ctx, &d, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.SessionID != "" || d.NodeSession != nil || d.RunRequest.SessionTurn || d.RunRequest.ResumePrompt != "" {
		t.Fatalf("planner-bound continuation survived an amendment: spec=%+v decision=%+v", spec, d)
	}
}
