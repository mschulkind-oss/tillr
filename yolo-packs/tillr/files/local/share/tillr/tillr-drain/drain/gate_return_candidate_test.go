package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestGateRefusalOnExpandedPiecesStagesWholeBuildOnCandidate(t *testing.T) {
	ctx := context.Background()
	f, l, _ := plannedFixture(t)
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.Policy.Seats["design"] = "fixture"
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wf := &Workflow{
		Name: "planned-build", Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "work/piece-one", Parent: "work", Kind: "agent", Seat: "edit", Access: "write", WriteScope: WorkflowScope{Paths: []string{"tools/item-a/one.txt"}}, Prompt: "write one"},
			{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only"},
		},
		Edges: []WorkflowEdge{
			{From: "plan", To: "work/piece-one"},
			{From: "work/piece-one", To: "verify"},
		},
		Exit: &WorkflowExit{RequiresNodes: []string{"plan", "work/piece-one", "verify"}, EvaluatorSlot: "verify"},
	}

	lane1Worktree := l.laneTarget("lane-1")
	runGit(t, lane1Worktree, "reset", "--hard", "-q", base)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), BaseSHAFile), base+"\n")
	if err := os.MkdirAll(filepath.Join(lane1Worktree, "tools/item-a"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane1Worktree, "tools/item-a/one.txt"), "piece one\n")
	runGit(t, lane1Worktree, "add", "tools/item-a/one.txt")
	runGit(t, lane1Worktree, "commit", "-qm", "piece one")
	candHead := runGit(t, lane1Worktree, "rev-parse", "HEAD")

	writerRunID := "run-item-a-a1-n2"
	verifyRunID := "run-item-a-a1-n3"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		dWriter := Decision{
			ItemID: "item-a", LaneID: "lane-1", Attempt: 1,
			Action: ActionDispatch, Reason: ReasonReady, Seat: "edit",
			SelectedWorkflow: "planned-build@v1", Workflow: wf, NodeIndex: 1, NodeBaseSHA: base,
			RunRequest: &run.Request{ItemID: "item-a", LaneID: "lane-1", RunID: writerRunID, Backend: "fixture", WorkingDir: WorktreeDir},
		}
		dVerify := Decision{
			ItemID: "item-a", LaneID: "lane-1", Attempt: 1,
			Action: ActionDispatch, Reason: "workflow-next-node", Seat: "verify",
			SelectedWorkflow: "planned-build@v1", Workflow: wf, NodeIndex: 2, NodeBaseSHA: candHead,
			RunRequest: &run.Request{ItemID: "item-a", LaneID: "lane-1", RunID: verifyRunID, Backend: "reviewer", WorkingDir: WorktreeDir},
		}
		for _, rec := range []struct {
			id string
			d  Decision
		}{{writerRunID, dWriter}, {verifyRunID, dVerify}} {
			if err := appendEffect(tx, dispatchStartedKind, rec.id, &pendingWork{Decision: rec.d, BaseSHA: base, Done: true}, l.cfg.Now()); err != nil {
				return err
			}
			r := run.Record{RunID: rec.id, ItemID: "item-a", LaneID: "lane-1", Backend: rec.d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-25T07:30:00Z", FinishedAt: "2026-11-25T07:35:00Z"}
			if err := applyTerminal(tx, r); err != nil {
				return err
			}
		}
		for _, nr := range []struct{ node, runID string }{{"plan", "run-item-a-a1-n1"}, {"work/piece-one", writerRunID}, {"verify", verifyRunID}} {
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,?,?,'passed')`, nr.node, nr.runID); err != nil {
				return err
			}
		}
		return nil
	})

	// Simulate lane released for replay during gate failure settlement, so captureWorkerSession returns nil.
	const refusalWords = "pack-sync check failed on tools/item-a"
	cand := Candidate{
		ItemID: "item-a", LaneID: "lane-1", RunID: verifyRunID,
		Worktree: lane1Worktree, BaseSHA: base, HeadSHA: candHead,
		RefusalDetail: refusalWords,
		Writers:       []JudgeWriter{{NodeID: "work/piece-one", RunID: writerRunID, Backend: "fixture"}},
		ReplayRelease: &replayLaneRelease{Released: true},
	}
	if err := l.recordRefusal(ctx, cand, RefusalGate); err != nil {
		t.Fatalf("recordRefusal: %v", err)
	}
	if err := l.markExamined(ctx, Decision{ItemID: "item-a", LaneID: "lane-1", RunRequest: &run.Request{RunID: verifyRunID}}); err != nil {
		t.Fatalf("markExamined: %v", err)
	}
	if c, ok := conflictOf(t, f, "item-a"); ok {
		t.Fatalf("the writer projection of the first gate refusal is not a repeat: %+v", c)
	}

	l.cfg.Lanes = []string{"lane-2"}
	var p plannedApplication
	for _, candPlan := range mustPlan(t, l) {
		if candPlan.decision.ItemID == "item-a" {
			p = candPlan
			break
		}
	}
	if p.decision.Workflow == nil {
		t.Fatalf("expected retained workflow on gate refusal: %+v", p.decision)
	}
	stage := p.decision.Workflow.Stages[p.decision.NodeIndex]
	if stage.ID != verifyReturnWorkStage || stage.Seat != "build" || stage.WriteScope.Paths != nil {
		t.Fatalf("staged node = %+v, want unscoped build stage %q", stage, verifyReturnWorkStage)
	}
	d := applyReturnedTurn(t, l, p, base)
	if got := runGit(t, l.laneTarget("lane-2"), "rev-parse", "HEAD"); got != candHead {
		t.Fatalf("lane-2 HEAD = %s, want candidate %s", got, candHead)
	}
	if d.NodeBaseSHA != candHead {
		t.Fatalf("NodeBaseSHA = %s, want candidate %s", d.NodeBaseSHA, candHead)
	}
}

func TestGateRefusalNonWorkflowSessionMissingStagesOnCandidate(t *testing.T) {
	_, l, _, base := returnedSessionFixture(t, RefusalGate)
	target := l.laneTarget("lane-1")
	candHead := runGit(t, target, "rev-parse", "HEAD")
	if candHead == base {
		t.Fatal("fixture did not create a candidate commit")
	}
	if err := os.Remove(filepath.Join(l.laneDirPath("lane-1"), SessionIDFile)); err != nil {
		t.Fatal(err)
	}
	p := mustPlan(t, l)[0]
	// A lost session is recovered, not held: the returned brief starts a fresh session.
	if p.decision.Action != ActionDispatch || p.decision.WorkerSessionReason != ReasonSessionLost || p.decision.RunRequest == nil || p.decision.RunRequest.SessionTurn {
		t.Fatalf("expected a fresh-session dispatch after session-lost, got %+v", p.decision)
	}
}
