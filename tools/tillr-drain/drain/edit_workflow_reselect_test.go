package drain

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// An operator's `tillr-item edit --workflow` must replace the workflow the planner
// selected before the edit. Otherwise the stored single-worker@v1 selection stays in force
// and the item never runs the workflow it now names.
func TestEditWorkflowReplacesStoredSelectionAtPlan(t *testing.T) {
	f, l := passFixture(t, "item-a")
	dir := filepath.Join(f.root, "config", "tillr", "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "charters", "git-lean", "workflows", "work-then-judge@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "work-then-judge@v1.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "config/tillr/workflows/work-then-judge@v1.json")
	runGit(t, f.root, "commit", "-m", "add work-then-judge workflow")

	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "review": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id,workflow,source,graph) VALUES('item-a','single-worker@v1','implicit','')`)
		return err
	})
	if d := decisionFor(t, l, "item-a").decision; d.SelectedWorkflow != "single-worker@v1" {
		t.Fatalf("stored selection not in force before the edit: %+v", d)
	}

	workflow := "work-then-judge@v1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.EditItem(t.Context(), tx, item.EditItemInput{
			ItemID:   "item-a",
			By:       "operator",
			Reason:   "switch workflow",
			At:       time.Now(),
			Workflow: &workflow,
		})
		return err
	})

	d := decisionFor(t, l, "item-a").decision
	if d.Action != ActionDispatch || d.SelectedWorkflow != "work-then-judge@v1" || d.Workflow == nil || d.Workflow.Name != "work-then-judge" {
		t.Fatalf("after editing --workflow the plan = action %s, selected %q, workflow %v; want dispatch of work-then-judge@v1",
			d.Action, d.SelectedWorkflow, d.Workflow != nil)
	}
}
