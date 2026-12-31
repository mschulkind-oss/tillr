package planner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestGraphSeatsReuseNodeSessionsAcrossRounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, tc := range []struct{ node, seat string }{
		{"check", "check"},
		{"judge", "judge"},
		{"answer", "build"},
		{"work", "build"},
	} {
		t.Run(tc.node, func(t *testing.T) {
			binding := flowgraph.NodeSessionBinding{
				ItemID: "item-a", NodeID: tc.node, Seat: tc.seat, Backend: "fixture", Route: "model-a",
				SessionID: "session-" + tc.node, LastRunID: "round-one-" + tc.node,
				TranscriptLocator: "/tmp/round-one.log", UpdatedAt: 1,
			}
			if err := db.WriteTx(ctx, func(tx *store.Tx) error {
				return flowgraph.WriteNodeSession(tx, binding)
			}); err != nil {
				t.Fatal(err)
			}
			d := Decision{
				ItemID: "item-a", Seat: tc.seat,
				Workflow:   &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{{ID: tc.node, Seat: tc.seat, Access: "write"}}},
				RunRequest: &run.Request{ItemID: "item-a", RunID: "round-two-" + tc.node, Backend: "fixture", Seat: tc.seat, Command: []string{"fixture", "--model", "model-a"}},
			}
			if err := db.ReadTx(ctx, func(r *store.Reader) error { return bindNodeSession(r, "", &d) }); err != nil {
				t.Fatal(err)
			}
			if d.NodeSession == nil || d.NodeSession.SessionID != binding.SessionID || !d.RunRequest.SessionTurn {
				t.Fatalf("round two did not resume binding: %+v", d)
			}
			if strings.Contains(d.RunRequest.ResumePrompt, "# Task") || strings.Contains(d.RunRequest.ResumePrompt, "Full brief") {
				t.Fatalf("round two replayed a full brief: %s", d.RunRequest.ResumePrompt)
			}
		})
	}
}

func TestConflictAnswerSessionContinuationIncludesNewConflictPayload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	binding := flowgraph.NodeSessionBinding{
		ItemID: "item-a", NodeID: "answer", Seat: "design", Backend: "fixture", Route: "model-a",
		SessionID: "designer-session", LastRunID: "old-design-run", TranscriptLocator: "old.log", UpdatedAt: 1,
	}
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return flowgraph.WriteNodeSession(tx, binding)
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	conflict := &item.Conflict{
		ConflictID: "conflict-new", ItemID: "item-a", RunID: "run-new-build",
		Text: "New 403 from /api/v5/license", Status: "raised", WaitingOn: "design",
	}
	for _, initial := range []string{"", "Continue after the prior contradiction."} {
		d := Decision{
			ItemID: "item-a", Seat: "design", BlockConflict: conflict,
			Workflow:   &flowgraph.Workflow{Name: "conflict-answer", Version: 1, Stages: []flowgraph.WorkflowStage{{ID: "answer", Seat: "design", Access: "write"}}},
			RunRequest: &run.Request{ItemID: "item-a", RunID: "new-design-run", Backend: "fixture", Seat: "design", Command: []string{"fixture", "--model", "model-a"}, ResumePrompt: initial},
		}
		if err := db.ReadTx(ctx, func(r *store.Reader) error { return bindNodeSession(r, root, &d) }); err != nil {
			t.Fatal(err)
		}
		prompt := d.RunRequest.ResumePrompt
		for _, want := range []string{
			"New conflict payload for conflict-new",
			`"conflict_id":"conflict-new"`,
			`"text":"New 403 from /api/v5/license"`,
			filepath.Join(root, ".tillr", "loop", "new-design-run", "conflict.json"),
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("continuation prompt missing %q:\n%s", want, prompt)
			}
		}
	}
}

func TestNodeSessionRouteChangeGetsCompactHandoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{ItemID: "item-a", NodeID: "judge", Seat: "judge", Backend: "fixture", Route: "model-a", SessionID: "old", LastRunID: "old-run", TranscriptLocator: "old.log", UpdatedAt: 1})
	}); err != nil {
		t.Fatal(err)
	}
	d := Decision{ItemID: "item-a", Seat: "judge", Workflow: &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{{ID: "judge", Seat: "judge"}}}, RunRequest: &run.Request{Backend: "fixture", Seat: "judge", Command: []string{"fixture", "--model", "model-b"}}}
	if err := db.ReadTx(ctx, func(r *store.Reader) error { return bindNodeSession(r, "", &d) }); err != nil {
		t.Fatal(err)
	}
	if d.NodeSession != nil || d.RunRequest.SessionTurn || !strings.Contains(d.SessionHandoff, "model-a") {
		t.Fatalf("route handoff = session=%+v turn=%v handoff=%q", d.NodeSession, d.RunRequest.SessionTurn, d.SessionHandoff)
	}
}

func TestNodeSessionContinuationNamesCurrentVerdictPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{ItemID: "item-a", NodeID: "judge", Seat: "review", Backend: "fixture", Route: "model-a", SessionID: "s1", LastRunID: "round-one", TranscriptLocator: "t.log", UpdatedAt: 1})
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	stage := flowgraph.WorkflowStage{ID: "judge", Seat: "review", Access: "read_only", Outputs: map[string]string{"verdict": "json"}}
	d := Decision{ItemID: "item-a", Seat: "review", Workflow: &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{stage}}, RunRequest: &run.Request{ItemID: "item-a", RunID: "round-two", Backend: "fixture", Seat: "review", Command: []string{"fixture", "--model", "model-a"}}}
	if err := db.ReadTx(ctx, func(r *store.Reader) error { return bindNodeSession(r, root, &d) }); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, ".tillr", "loop", "round-two", "artifacts", "verdict")
	if !strings.Contains(d.RunRequest.ResumePrompt, want) {
		t.Fatalf("continuation prompt does not name the current verdict path %q: %s", want, d.RunRequest.ResumePrompt)
	}
	if !strings.Contains(d.RunRequest.ResumePrompt, "round-one") {
		t.Fatalf("continuation prompt does not name the prior run as read-only: %s", d.RunRequest.ResumePrompt)
	}
}

func TestAmendedRequestDoesNotRebindVerifierSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{ItemID: "item-a", NodeID: "judge", Seat: "judge", Backend: "fixture", Route: "model-a", SessionID: "verifier", LastRunID: "judge-round-one", TranscriptLocator: "judge.log", UpdatedAt: 1})
	}); err != nil {
		t.Fatal(err)
	}
	// An amendment recorded after the binding replaced the criteria the session judged against.
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS request_amendments (amendment_id TEXT PRIMARY KEY, item_id TEXT, seq INTEGER, design_run_id TEXT, call_ids_json TEXT, statement_json TEXT, content_hash TEXT, created_at TEXT)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO request_amendments(amendment_id,item_id,seq,design_run_id,call_ids_json,statement_json,content_hash,created_at) VALUES('amend-item-a-1','item-a',1,'design-run','[]','{}','hash-1',?)`,
			time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	d := Decision{ItemID: "item-a", Seat: "judge", Workflow: &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{{ID: "judge", Seat: "judge"}}}, RunRequest: &run.Request{ItemID: "item-a", RunID: "round-two", Backend: "fixture", Seat: "judge", Command: []string{"fixture", "--model", "model-a"}}}
	if err := db.ReadTx(ctx, func(r *store.Reader) error { return bindNodeSession(r, "", &d) }); err != nil {
		t.Fatal(err)
	}
	if d.NodeSession != nil || d.RunRequest.SessionTurn || d.RunRequest.ResumePrompt != "" {
		t.Fatalf("amended request rebound the stale verifier: session=%+v turn=%v prompt=%q", d.NodeSession, d.RunRequest.SessionTurn, d.RunRequest.ResumePrompt)
	}
}

func TestNodeSessionContinuationInlinesPreviousReportWithoutDotTillrPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{
			ItemID: "item-a", NodeID: "work", Seat: "build", Backend: "fixture", Route: "model-a",
			SessionID: "s1", LastRunID: "run-item-a-a4-n1", TranscriptLocator: "t.log", UpdatedAt: 1,
		})
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	reportPath := filepath.Join(root, ".tillr", "loop", "run-item-a-a4-n1", "node-report.md")
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, []byte("Fix the piano core trunk threshold in config.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := Decision{
		ItemID:         "item-a",
		Seat:           "build",
		PreviousReport: reportPath,
		Workflow:       &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{{ID: "work", Seat: "build", Access: "write"}}},
		RunRequest:     &run.Request{ItemID: "item-a", RunID: "run-item-a-a4-n2", Backend: "fixture", Seat: "build", Command: []string{"fixture", "--model", "model-a"}},
	}
	if err := db.ReadTx(ctx, func(r *store.Reader) error { return bindNodeSession(r, root, &d) }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(d.RunRequest.ResumePrompt, ".tillr/") || strings.Contains(d.RunRequest.ResumePrompt, "node-report.md") {
		t.Fatalf("continuation prompt must not reference .tillr/ node-report.md path:\n%s", d.RunRequest.ResumePrompt)
	}
	if !strings.Contains(d.RunRequest.ResumePrompt, "Fix the piano core trunk threshold in config.") {
		t.Fatalf("continuation prompt must inline previous report contents:\n%s", d.RunRequest.ResumePrompt)
	}
}
