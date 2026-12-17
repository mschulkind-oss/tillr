package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// The judge reviews the writer's committed work, so its brief's Base sha is the item base the
// diff starts from, never the writer's head: a head base makes `git diff <Base sha>...HEAD`
// empty.
func TestJudgeBriefBaseSHAIsTheItemBaseNotTheWritersHead(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	const itemID = "item-judge-base"
	runID := "run-" + itemID + "-w1"
	_, wt, _, _, head := stageFixtureItemDir(t, f, itemID, runID)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'criterion 1', 'open')`, itemID)
		return err
	})
	// The fixture's worktree commit is the writer's work; the trunk commit it was cut from is the item base.
	itemBase := runGit(t, wt, "rev-parse", "HEAD~1")
	w, err := loadWorkflow(filepath.Join("..", "..", ".."), "work-then-judge@v1", &Policy{Seats: map[string]string{"build": "x", "review": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	tpl := filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")
	stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: tpl}
	judgeRun := "run-" + itemID + "-j1"
	node := w.Stages[1]
	if err := stager.Stage(ctx, StageSpec{
		ItemID: itemID, RunID: judgeRun, LaneID: itemID, WorkingDir: WorktreeDir,
		BaseSHA: head, ItemBaseSHA: itemBase, Continue: true, Node: &node,
	}); err != nil {
		t.Fatalf("staging the judge: %v", err)
	}
	brief, err := os.ReadFile(filepath.Join(RunDir(f.root, judgeRun), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := "- **Base sha:** " + itemBase; !strings.Contains(string(brief), want) {
		t.Fatalf("judge brief does not carry %q (head is %s):\n%s", want, head, brief)
	}
}
