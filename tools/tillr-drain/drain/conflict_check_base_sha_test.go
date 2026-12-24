package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A conflict-answer check must stage the answer commit and the statement that explains it.
func TestConflictCheckStagesAnswerHeadAndAmendmentStatement(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	const itemID = "item-check-handoff"
	answerRun := "run-" + itemID + "-a1-n1"
	_, wt, answerDurable, _, answerHead := stageFixtureItemDir(t, f, itemID, answerRun)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'criterion 1', 'open')`, itemID)
		return err
	})
	itemBase := runGit(t, wt, "rev-parse", "HEAD~1")
	statement := []byte(`{"criteria":{"c6":{"action":"keep"}}}` + "\n")
	if err := os.WriteFile(filepath.Join(answerDurable, amendmentStatementFile), statement, 0o644); err != nil {
		t.Fatal(err)
	}

	w, err := loadWorkflow(filepath.Join("..", "..", ".."), "conflict-answer@v1", &Policy{Seats: map[string]string{"design": "x", "review": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	stager := &LaneStager{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	}
	checkRun := "run-" + itemID + "-a1-n2"
	node := w.Stages[1]
	conflict := &item.Conflict{
		ItemID: itemID, ConflictID: "conflict-" + itemID, Status: "raised", WaitingOn: "design",
		DesignAnswerRunID: answerRun,
	}
	if err := stager.Stage(ctx, StageSpec{
		ItemID: itemID, RunID: checkRun, LaneID: itemID, WorkingDir: WorktreeDir,
		BaseSHA: answerHead, ItemBaseSHA: itemBase, Continue: true, Node: &node,
		BlockConflict: conflict, DesignContinuationHead: itemBase,
	}); err != nil {
		t.Fatalf("staging the conflict-answer check: %v", err)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != answerHead {
		t.Fatalf("check staging reset answer HEAD from %s to %s", answerHead, got)
	}
	staged, err := os.ReadFile(filepath.Join(RunDir(f.root, checkRun), amendmentStatementFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(staged) != string(statement) {
		t.Fatalf("staged %s = %q, want %q", amendmentStatementFile, staged, statement)
	}
	brief, err := os.ReadFile(filepath.Join(RunDir(f.root, checkRun), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := "Staged input amendment-statement.json: " + filepath.Join(RunDir(f.root, checkRun), amendmentStatementFile); !strings.Contains(string(brief), want) {
		t.Fatalf("check brief omits %q:\n%s", want, brief)
	}
}

// A conflict-answer@v1 check diffs the item base to the answer's candidate head. When the
// answer committed B on top of item_base_sha A, the brief must name A as Base sha, never B:
// `git diff B..HEAD` is empty and reads as a false contradiction.
func TestConflictCheckBriefBaseSHAIsTheItemBaseNotTheAnswersHead(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	const itemID = "item-check-base"
	runID := "run-" + itemID + "-a1"
	_, wt, _, _, head := stageFixtureItemDir(t, f, itemID, runID)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'criterion 1', 'open')`, itemID)
		return err
	})
	// The fixture's worktree commit is the answer (B); the trunk commit it was cut from is the item base (A).
	itemBase := runGit(t, wt, "rev-parse", "HEAD~1")
	if itemBase == head {
		t.Fatal("fixture has no item base below the answer")
	}
	w, err := loadWorkflow(filepath.Join("..", "..", ".."), "conflict-answer@v1", &Policy{Seats: map[string]string{"design": "x", "review": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	tpl := filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")
	stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: tpl}
	checkRun := "run-" + itemID + "-a1-n2"
	node := w.Stages[1]
	if err := stager.Stage(ctx, StageSpec{
		ItemID: itemID, RunID: checkRun, LaneID: itemID, WorkingDir: WorktreeDir,
		BaseSHA: head, ItemBaseSHA: itemBase, Continue: true, Node: &node,
		BlockConflict: &item.Conflict{ItemID: itemID, ConflictID: "conflict-" + itemID, Status: "raised", WaitingOn: "design"},
	}); err != nil {
		t.Fatalf("staging the conflict-answer check: %v", err)
	}
	brief, err := os.ReadFile(filepath.Join(RunDir(f.root, checkRun), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := "- **Base sha:** " + itemBase + "\n"; !strings.Contains(string(brief), want) {
		t.Fatalf("check brief does not render item base %q as Base sha (answer head is %s):\n%s", itemBase, head, brief)
	}
	if strings.Contains(string(brief), "- **Base sha:** "+head+"\n") {
		t.Fatalf("check brief renders the answer head %s as Base sha:\n%s", head, brief)
	}
	if want := "Candidate HEAD (the answer's committed head, not the Base sha): " + head; !strings.Contains(string(brief), want) {
		t.Fatalf("check brief does not label candidate HEAD %q:\n%s", head, brief)
	}
}
