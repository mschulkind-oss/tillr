package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestConflictAnswerAdvanceClearsContinuation pins that advancing from the conflict answer to
// its check drops the answer's design continuation (so stage.go does not reset the checkout to
// the stale head) and names the answer run the check is staged with.
func TestConflictAnswerAdvanceClearsContinuation(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	itemID := "item-a"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET title = 'fix: answer', category = 'fix', intake_source = 'request', seat = 'design', workflow = 'conflict-answer@v1' WHERE item_id = ?`, itemID)
		return err
	})
	l := f.loop(t, &recordingSteps{}, &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")})
	l.cfg.Policy.Seats = map[string]string{"design": "fixture", "review": "fixture"}
	ctx := context.Background()
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wf := &Workflow{
		Name:    "conflict-answer",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "answer", Seat: "design", Kind: "agent", Access: "write"},
			{ID: "check", Seat: "review", Kind: "agent", Access: "read_only"},
		},
		Edges: []WorkflowEdge{{From: "answer", To: "check"}},
	}
	const answerRun = "run-item-a-a1-n1"
	d := Decision{
		ItemID: itemID, LaneID: "lane-1", Action: ActionDispatch, Attempt: 1,
		Workflow: wf, NodeIndex: 0, NodeBaseSHA: base,
		BlockConflict:          &item.Conflict{ConflictID: "conflict-a", ItemID: itemID, RunID: "run-item-a-a0-n1", Text: "# run report", WaitingOn: "design", Status: "raised"},
		DesignContinuationFrom: answerRun, DesignContinuationHead: base,
		RunRequest: &run.Request{ItemID: itemID, LaneID: "lane-1", RunID: answerRun, Backend: "fixture", WorkingDir: WorktreeDir},
	}
	if err := l.advanceNode(ctx, d, base, ""); err != nil {
		t.Fatalf("advanceNode: %v", err)
	}
	w := advancedWork(t, f)
	if w.Decision.DesignContinuationFrom != "" || w.Decision.DesignContinuationHead != "" {
		t.Fatalf("check decision keeps continuation %q/%q, want both cleared", w.Decision.DesignContinuationFrom, w.Decision.DesignContinuationHead)
	}
	if w.Decision.AnswerRunID != answerRun {
		t.Fatalf("check AnswerRunID = %q, want %q", w.Decision.AnswerRunID, answerRun)
	}
}

// TestConflictCheckInputsStageAmendment pins that the check stages the answer's
// amendment-statement.json beside statement.md, read from the answer run's durable directory.
func TestConflictCheckInputsStageAmendment(t *testing.T) {
	laneRoot := t.TempDir()
	const lane, answerRun = "lane-1", "run-item-a-a1-n1"
	const amendment = `{"criteria":["amended"]}`
	durable := run.DurableDir(filepath.Join(laneRoot, lane), answerRun)
	if err := os.MkdirAll(durable, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(durable, amendmentStatementFile), []byte(amendment), 0o644); err != nil {
		t.Fatal(err)
	}
	const split = `{"split":[{"title":"part"}]}`
	if err := os.WriteFile(filepath.Join(durable, splitStatementFile), []byte(split), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &LaneStager{LaneRoot: laneRoot}
	spec := StageSpec{LaneID: lane, AnswerRunID: answerRun}
	inputs, err := s.conflictCheckInputs(context.Background(), spec, stagedItem{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, in := range inputs {
		if in[0] == amendmentStatementFile {
			got = in[1]
		}
	}
	if got != amendment {
		t.Fatalf("staged %s = %q, want %q (inputs %v)", amendmentStatementFile, got, amendment, inputs)
	}
	got = ""
	for _, in := range inputs {
		if in[0] == splitStatementFile {
			got = in[1]
		}
	}
	if got != split {
		t.Fatalf("staged %s = %q, want %q (inputs %v)", splitStatementFile, got, split, inputs)
	}

	// Without an answer run there is nothing to stage beyond the statement.
	inputs, err = s.conflictCheckInputs(context.Background(), StageSpec{LaneID: lane}, stagedItem{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 1 || inputs[0][0] != "statement.md" {
		t.Fatalf("inputs without an answer run = %v, want only statement.md", inputs)
	}
}
