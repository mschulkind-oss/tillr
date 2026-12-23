package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type commandRefusalTestSteps struct {
	*countingJudgeSteps
	onRun func(context.Context, run.Request) (run.Record, string, error)
}

func (s *commandRefusalTestSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if s.onRun != nil {
		return s.onRun(ctx, req)
	}
	return s.countingJudgeSteps.Run(ctx, req)
}

func seedParallelJoinedPiecesFixture(t *testing.T, f refusalLoopFixture, l *Loop, itemID, laneID string) (string, *Workflow, Decision) {
	t.Helper()
	ctx := context.Background()
	wfRaw := `{"name":"parallel-pieces","version":1,"stages":[
		{"id":"work-p1","kind":"agent","seat":"build","access":"write","write_scope":["tools/tillr-drain/","yolo-packs/tillr/"]},
		{"id":"work-p2","kind":"agent","seat":"build","access":"write","write_scope":["tools/tillr-drain/","yolo-packs/tillr/"]},
		{"id":"join","kind":"join","access":"write"},
		{"id":"verify","kind":"agent","seat":"verify","access":"read_only"}
	],"edges":[
		{"from_node":"work-p1","to_node":"join"},
		{"from_node":"work-p2","to_node":"join"},
		{"from_node":"join","to_node":"verify"}
	],"exit":{"requires_nodes":["verify"],"requires_candidate":"commit_required","evaluator_slot":"verify"}}`
	wf := &Workflow{}
	if err := json.Unmarshal([]byte(wfRaw), wf); err != nil {
		t.Fatalf("unmarshal workflow: %v", err)
	}
	writePackFixture(t, f.root, "config/tillr/workflows/parallel-pieces@v1.json", wfRaw)
	runGit(t, f.root, "add", "config/tillr/workflows/parallel-pieces@v1.json")
	runGit(t, f.root, "commit", "-m", "add parallel-pieces workflow")
	base := runGit(t, f.root, "rev-parse", "HEAD")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='parallel-pieces@v1', allowed_paths = '["tools/tillr-drain/","yolo-packs/tillr/"]' WHERE item_id = ?`, itemID); err != nil {
			return err
		}
		if err := recordWorkflowSelection(tx, Decision{ItemID: itemID, SelectedWorkflow: "parallel-pieces@v1", Workflow: wf, WorkflowSource: "explicit"}); err != nil {
			return err
		}
		d1 := Decision{
			ItemID: itemID, LaneID: laneID, Attempt: 1, Workflow: wf, NodeIndex: 0,
			NodeBaseSHA: base,
			RunRequest:  &run.Request{RunID: "run-" + itemID + "-a1-n1", ItemID: itemID, LaneID: laneID, Backend: "fixture", WorkingDir: WorktreeDir},
		}
		d2 := Decision{
			ItemID: itemID, LaneID: laneID, Attempt: 1, Workflow: wf, NodeIndex: 1,
			NodeBaseSHA: base,
			RunRequest:  &run.Request{RunID: "run-" + itemID + "-a1-n2", ItemID: itemID, LaneID: laneID, Backend: "fixture", WorkingDir: WorktreeDir},
		}
		if err := startNode(tx, d1); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE node_runs SET outcome='passed' WHERE run_id=?`, d1.RunRequest.RunID); err != nil {
			return err
		}
		if err := startNode(tx, d2); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE node_runs SET outcome='passed' WHERE run_id=?`, d2.RunRequest.RunID); err != nil {
			return err
		}
		return nil
	})

	// Stage two parallel writer checkouts touching tools/tillr-drain/ and pin them.
	wt1 := nodeWorktreePath(l.cfg.LaneRoot, itemID, "work-p1")
	wt2 := nodeWorktreePath(l.cfg.LaneRoot, itemID, "work-p2")
	for _, spec := range []struct {
		wt, node, file, body string
		runID                string
	}{
		{wt1, "work-p1", "tools/tillr-drain/piece1.txt", "piece 1\n", "run-" + itemID + "-a1-n1"},
		{wt2, "work-p2", "tools/tillr-drain/piece2.txt", "piece 2\n", "run-" + itemID + "-a1-n2"},
	} {
		if err := os.MkdirAll(filepath.Dir(spec.wt), 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(t, f.root, "worktree", "add", "--detach", spec.wt, base)
		writePackFixture(t, spec.wt, spec.file, spec.body)
		runGit(t, spec.wt, "add", ".")
		runGit(t, spec.wt, "commit", "-qm", "feat: "+spec.node)
		sha := runGit(t, spec.wt, "rev-parse", "HEAD")
		if err := l.pinNodeCommit(ctx, laneID, itemID, spec.node, spec.runID, sha); err != nil {
			t.Fatalf("pinNodeCommit %s: %v", spec.node, err)
		}
	}

	joinDec := Decision{
		ItemID:    itemID,
		LaneID:    laneID,
		Attempt:   1,
		Workflow:  wf,
		NodeIndex: 2,
		RunRequest: &run.Request{
			RunID:      "run-" + itemID + "-a1-n3",
			ItemID:     itemID,
			LaneID:     laneID,
			Backend:    "command",
			WorkingDir: WorktreeDir,
		},
	}
	return base, wf, joinDec
}

func TestParallelPiecesJoinCommitsBeforePackSyncCommandStep(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	writePackFixture(t, f.root, "yolo-packs/tillr/pack.json", "{}\n")
	writePackFixture(t, f.root, "tools/tillr-drain/existing.txt", "base\n")
	writePackFixture(t, f.root, tillrMirrorRoot+"tillr-drain/existing.txt", "base\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-m", "pack manifest and existing drain file")

	if err := l.resetLane(ctx, "lane-1"); err != nil {
		t.Fatal(err)
	}
	base, _, joinDec := seedParallelJoinedPiecesFixture(t, f, l, "item-a", "lane-1")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return startNode(tx, joinDec)
	})

	rec, log, err := l.runJoinStage(ctx, joinDec, time.Now().UTC(), &LoopResult{})
	if err != nil {
		t.Fatalf("runJoinStage failed (expected merged pieces committed before pack-sync): %v", err)
	}
	if rec.Backend != "command" || !strings.Contains(log, "RESULT: done") {
		t.Fatalf("unexpected join rec/log: %+v / %q", rec, log)
	}

	primaryWT := l.laneTarget("lane-1")
	if dirty := strings.TrimSpace(runGit(t, primaryWT, "status", "--porcelain", "--untracked-files=all")); dirty != "" {
		t.Fatalf("expected clean primary worktree after join, got:\n%s", dirty)
	}
	joinedHead := runGit(t, primaryWT, "rev-parse", "HEAD")
	if joinedHead == base {
		t.Fatal("expected primary worktree HEAD to advance after join")
	}
	for _, wantPath := range []string{
		"tools/tillr-drain/piece1.txt",
		"tools/tillr-drain/piece2.txt",
		tillrMirrorRoot + "tillr-drain/piece1.txt",
		tillrMirrorRoot + "tillr-drain/piece2.txt",
	} {
		if _, err := os.Stat(filepath.Join(primaryWT, wantPath)); err != nil {
			t.Fatalf("missing %s in joined worktree: %v", wantPath, err)
		}
	}
}

func TestCommandStepRefusalHoldsItemAndNeverEndsLoop(t *testing.T) {
	t.Run("join pack-sync refusal holds only that item", func(t *testing.T) {
		ctx := context.Background()
		f, l := passFixture(t, "item-a", "item-b")
		steps := &countingJudgeSteps{storePath: f.storePath}
		l.cfg.Steps = steps
		writePackFixture(t, f.root, "yolo-packs/tillr/pack.json", "{}\n")
		if err := os.Symlink("missing", filepath.Join(f.root, "yolo-packs/tillr/files")); err != nil {
			t.Fatal(err)
		}
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-m", "pack with symlinked mirror root")

		l.cfg.Lanes = []string{"lane-1", "lane-2"}
		for _, id := range l.cfg.Lanes {
			if err := l.resetLane(ctx, id); err != nil {
				t.Fatal(err)
			}
		}

		_, _, _ = seedParallelJoinedPiecesFixture(t, f, l, "item-a", "lane-1")
		// Adding the parallel workflow advanced trunk after the initial reset.
		// Cut item-b's candidate from the base its dispatch will record.
		if err := l.resetLane(ctx, "lane-2"); err != nil {
			t.Fatal(err)
		}
		var d2 Decision
		d2.ItemID, d2.LaneID, d2.Attempt = "item-a", "lane-1", 1
		d2.NodeIndex = 1
		d2.NodeBaseSHA = runGit(t, f.root, "rev-parse", "HEAD")
		d2.RunRequest = &run.Request{RunID: "run-item-a-a1-n2", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", WorkingDir: WorktreeDir}
		var wf Workflow
		rawWF, err := os.ReadFile(filepath.Join(f.root, "config/tillr/workflows/parallel-pieces@v1.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(rawWF, &wf); err != nil {
			t.Fatal(err)
		}
		d2.Workflow = &wf
		if err := os.MkdirAll(RunDir(f.root, d2.RunRequest.RunID), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := l.advanceNode(ctx, d2, d2.NodeBaseSHA, ""); err != nil {
			t.Fatal(err)
		}
		stageFinishedCandidateOnLane(t, f, l, "item-b", "lane-2")

		var result LoopResult
		stop, err := l.pass(ctx, &result)
		if err != nil || stop != "" {
			t.Fatalf("command step refusal ended the loop: stop=%q err=%v", stop, err)
		}
		drainOwned(t, l, &result)
		if result.Landed != 1 {
			t.Fatalf("expected item-b to land while item-a is held, got %+v", result)
		}

		if err := l.readStore(ctx, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault, ok := faults["item-a"]
			if !ok || fault.Reason != ReasonPackSyncFailed {
				t.Fatalf("item-a fault = (%v, %+v), want %s", ok, fault, ReasonPackSyncFailed)
			}
			if _, heldB := faults["item-b"]; heldB {
				t.Fatalf("item-b should not be faulted: %+v", faults["item-b"])
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		var second LoopResult
		stop, err = l.pass(ctx, &second)
		if err != nil || (stop != "" && stop != StopLanesLeased && stop != StopQueueDrained) || second.Dispatched != 0 {
			t.Fatalf("subsequent pass re-dispatched or errored: stop=%q err=%v second=%+v", stop, err, second)
		}
	})

	t.Run("command node error holds only that item", func(t *testing.T) {
		ctx := context.Background()
		f, l := passFixture(t, "item-a", "item-b")
		wfRaw := `{"name":"cmd-step","version":1,"stages":[
			{"id":"check","kind":"command","command_ref":"check","access":"read_only"},
			{"id":"work","kind":"agent","seat":"build","access":"write"}
		],"edges":[{"from_node":"check","to_node":"work"}],"exit":{"requires_nodes":["work"],"requires_candidate":"commit_required"}}`
		wf := &Workflow{}
		if err := json.Unmarshal([]byte(wfRaw), wf); err != nil {
			t.Fatal(err)
		}
		writePackFixture(t, f.root, "config/tillr/workflows/cmd-step@v1.json", wfRaw)
		writePackFixture(t, f.root, "config/tillr/commands.json", `{"check":{"argv":["true"]}}`)
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-m", "add command registry")

		l.cfg.Lanes = []string{"lane-1", "lane-2"}
		for _, id := range l.cfg.Lanes {
			if err := l.resetLane(ctx, id); err != nil {
				t.Fatal(err)
			}
		}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET workflow='cmd-step@v1' WHERE item_id='item-a'`); err != nil {
				return err
			}
			return recordWorkflowSelection(tx, Decision{ItemID: "item-a", SelectedWorkflow: "cmd-step@v1", Workflow: wf, WorkflowSource: "explicit"})
		})
		stageFinishedCandidateOnLane(t, f, l, "item-b", "lane-2")

		baseSteps := &countingJudgeSteps{storePath: f.storePath}
		l.cfg.Steps = &commandRefusalTestSteps{
			countingJudgeSteps: baseSteps,
			onRun: func(_ context.Context, req run.Request) (run.Record, string, error) {
				if req.ItemID == "item-a" && req.Backend == "command" {
					return run.Record{}, "", drainmodel.Externalf("command step refused: dirty worktree")
				}
				return run.Record{}, "", nil
			},
		}

		var result LoopResult
		stop, err := l.pass(ctx, &result)
		if err != nil || stop != "" {
			t.Fatalf("command step refusal ended the loop: stop=%q err=%v", stop, err)
		}
		drainOwned(t, l, &result)
		if result.Landed != 1 {
			t.Fatalf("expected item-b to land while item-a is held, got %+v", result)
		}

		if err := l.readStore(ctx, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault, ok := faults["item-a"]
			if !ok || fault.Reason != ReasonSettleFailed || !strings.Contains(fault.Detail, "command step refused") {
				t.Fatalf("item-a fault = (%v, %+v), want %s with command refusal detail", ok, fault, ReasonSettleFailed)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
