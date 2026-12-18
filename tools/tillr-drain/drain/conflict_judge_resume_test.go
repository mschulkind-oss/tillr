package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestConflictAnswerOnAJudgeObstacleResumesTheProducingWorkNode pins TILLR-207: a conflict
// answer that settles an obstacle the judge raised resumes the work stage that produced the
// candidate, never the read-only judge node the blocked run was on.
func TestConflictAnswerOnAJudgeObstacleResumesTheProducingWorkNode(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.currentPolicy().Seats = map[string]string{"build": "fixture", "review": "fixture"}

	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	wfJSON, err := os.ReadFile(filepath.Join("..", "..", "..", "config/tillr/charters/git-lean/workflows/work-then-judge@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/work-then-judge@v1.json"), string(wfJSON))
	runGit(t, f.root, "add", "config/tillr/workflows/work-then-judge@v1.json")
	runGit(t, f.root, "commit", "-qm", "add work-then-judge workflow")

	var wf Workflow
	if err := json.Unmarshal(wfJSON, &wf); err != nil {
		t.Fatal(err)
	}
	const judgeRun = "run-item-a-a1-n2"
	const objectorHead = "0123456789abcdef0123456789abcdef01234567"

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='blocked', seat='build', workflow='work-then-judge@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		for idx, id := range []string{"work", "judge"} {
			rid := "run-item-a-a1-n" + string(rune('1'+idx))
			req := &run.Request{RunID: rid, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}
			if err := appendEffect(tx, dispatchStartedKind, rid, pendingWork{Decision: Decision{ItemID: "item-a", LaneID: "lane-1", Attempt: 1, Workflow: &wf, NodeIndex: idx, RunRequest: req}}, l.cfg.Now()); err != nil {
				return err
			}
			ts := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
			if err := applyTerminal(tx, run.Record{RunID: rid, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: ts, FinishedAt: ts, ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit}); err != nil {
				return err
			}
			outcome := map[string]string{"work": "passed", "judge": "passed"}[id]
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,?,?,?)`, id, rid, outcome); err != nil {
				return err
			}
		}
		judgeDec := Decision{ItemID: "item-a", LaneID: "lane-1", Attempt: 1, Workflow: &wf, NodeIndex: 1, RunRequest: &run.Request{RunID: judgeRun, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}}
		if err := appendEffect(tx, inputRecordedKind, judgeRun, judgeDec, l.cfg.Now()); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-item-a", ItemID: "item-a", RunID: judgeRun,
			BodyRef: "docs/work.md#work", Text: "judge raised a definition obstacle",
			Status: "answered", WaitingOn: "build", AnswerHead: objectorHead, ObjectorHeadSHA: objectorHead,
		}, l.cfg.Now())
	})

	if err := l.markExamined(ctx, Decision{ItemID: "item-a", LaneID: "lane-1", RunRequest: &run.Request{RunID: judgeRun, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	plans := mustPlan(t, l)
	if len(plans) != 1 {
		t.Fatalf("planned %d items, want 1", len(plans))
	}
	d := plans[0].decision

	if d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		t.Fatalf("decision workflow = %+v, node = %d", d.Workflow, d.NodeIndex)
	}
	if got := d.Workflow.Stages[d.NodeIndex]; got.ID != "work" {
		t.Fatalf("resumed node = %q (index %d), want producing work node, not judge", got.ID, d.NodeIndex)
	}
}
