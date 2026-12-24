package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A landing offer whose recorded base is a trunk commit newer than the item base makes the
// judge brief name that rebased base as Base sha, so the trunk commits already landed between
// the two are not judged again. The item base stays the brief's base when no offer records one.
func TestJudgeBriefRendersTheRebasedOfferBaseAsBaseSHA(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	const itemID = "item-judge-rebased-base"
	writerRun := "run-" + itemID + "-w1"
	_, wt, _, _, _ := stageFixtureItemDir(t, f, itemID, writerRun)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'criterion 1', 'open')`, itemID)
		return err
	})
	itemBase := runGit(t, wt, "rev-parse", "HEAD~1")
	work := runGit(t, wt, "rev-parse", "HEAD")

	// Trunk lands a commit on top of the item base; the writer's work is rebased onto it.
	runGit(t, wt, "checkout", "-q", "--detach", itemBase)
	if err := os.WriteFile(filepath.Join(wt, "landed.txt"), []byte("landed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt, "add", "landed.txt")
	runGit(t, wt, "commit", "-qm", "trunk landed commit")
	rebased := runGit(t, wt, "rev-parse", "HEAD")
	runGit(t, wt, "cherry-pick", work)
	head := runGit(t, wt, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", "refs/heads/"+TrunkRef, rebased)

	// The writer's landing offer records the rebased base and the offered commit.
	writerDurable := run.DurableDir(filepath.Join(f.laneRoot, itemID), writerRun)
	if err := os.MkdirAll(writerDurable, 0o755); err != nil {
		t.Fatal(err)
	}
	offer := `{"call_id":"c1","base":"` + rebased + `","commit":"` + head + `"}`
	if err := os.WriteFile(filepath.Join(writerDurable, landingOfferFile), []byte(offer), 0o644); err != nil {
		t.Fatal(err)
	}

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
		BaseSHA: head, ItemBaseSHA: itemBase, PreviousRunID: writerRun, Continue: true, Node: &node,
	}); err != nil {
		t.Fatalf("staging the judge: %v", err)
	}
	brief, err := os.ReadFile(filepath.Join(RunDir(f.root, judgeRun), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := "- **Base sha:** " + rebased; !strings.Contains(string(brief), want) {
		t.Fatalf("judge brief does not carry %q (item base is %s):\n%s", want, itemBase, brief)
	}
	if stale := "- **Base sha:** " + itemBase; strings.Contains(string(brief), stale) {
		t.Fatalf("judge brief still names the stale item base %s", itemBase)
	}
	for _, path := range []string{
		filepath.Join(f.laneRoot, itemID, ItemBaseSHAFile),
		filepath.Join(RunDir(f.root, judgeRun), ItemBaseSHAFile),
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading staged item base %s: %v", path, err)
		}
		if got := strings.TrimSpace(string(raw)); got != rebased {
			t.Errorf("staged item_base_sha in %s = %s, want rebased base %s", path, got, rebased)
		}
	}
}

// An offer that records a newer trunk base but no offered commit does not move the judge
// brief's Base sha: the rebased base is used only when it is an ancestor of the offered commit.
func TestJudgeBriefKeepsItemBaseSHAWhenTheOfferHasNoCommit(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	const itemID = "item-judge-rebased-no-commit"
	writerRun := "run-" + itemID + "-w1"
	_, wt, _, _, _ := stageFixtureItemDir(t, f, itemID, writerRun)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'criterion 1', 'open')`, itemID)
		return err
	})
	itemBase := runGit(t, wt, "rev-parse", "HEAD~1")
	work := runGit(t, wt, "rev-parse", "HEAD")

	runGit(t, wt, "checkout", "-q", "--detach", itemBase)
	if err := os.WriteFile(filepath.Join(wt, "landed.txt"), []byte("landed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt, "add", "landed.txt")
	runGit(t, wt, "commit", "-qm", "trunk landed commit")
	rebased := runGit(t, wt, "rev-parse", "HEAD")
	runGit(t, wt, "cherry-pick", work)
	head := runGit(t, wt, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", "refs/heads/"+TrunkRef, rebased)

	writerDurable := run.DurableDir(filepath.Join(f.laneRoot, itemID), writerRun)
	if err := os.MkdirAll(writerDurable, 0o755); err != nil {
		t.Fatal(err)
	}
	offer := `{"call_id":"c1","base":"` + rebased + `"}`
	if err := os.WriteFile(filepath.Join(writerDurable, landingOfferFile), []byte(offer), 0o644); err != nil {
		t.Fatal(err)
	}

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
		BaseSHA: head, ItemBaseSHA: itemBase, PreviousRunID: writerRun, Continue: true, Node: &node,
	}); err != nil {
		t.Fatalf("staging the judge: %v", err)
	}
	brief, err := os.ReadFile(filepath.Join(RunDir(f.root, judgeRun), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	if want := "- **Base sha:** " + itemBase; !strings.Contains(string(brief), want) {
		t.Fatalf("judge brief does not carry item base %q:\n%s", itemBase, brief)
	}
	if rebasedLine := "- **Base sha:** " + rebased; strings.Contains(string(brief), rebasedLine) {
		t.Fatalf("judge brief names the rebased base %s although the offer has no commit", rebased)
	}
}
