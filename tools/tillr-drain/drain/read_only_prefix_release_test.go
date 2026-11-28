package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// advancedWork reads the pending work the last node advance recorded for runID.
func advancedWork(t *testing.T, f refusalLoopFixture) pendingWork {
	t.Helper()
	var w pendingWork
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var payload string
		if err := tx.Reader().QueryRow(`SELECT payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, nodeAdvancedKind).Scan(&payload); err != nil {
			return err
		}
		return json.Unmarshal([]byte(payload), &w)
	})
	return w
}

func advanceReadOnlyStage(t *testing.T, commit bool) pendingWork {
	t.Helper()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &LaneStager{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	})
	ctx := context.Background()
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.laneTarget("lane-1")
	if commit {
		writeForkFile(t, filepath.Join(lane, "x.txt"), "x\n")
		runGit(t, lane, "add", "x.txt")
		runGit(t, lane, "commit", "-qm", "work")
	}
	wf := &Workflow{Name: "plan-build", Version: 1, Stages: []WorkflowStage{
		{ID: "plan", Seat: "plan", Kind: "agent", Access: "read_only"},
		{ID: "work", Seat: "build", Kind: "agent", Access: "write"},
	}}
	d := Decision{
		ItemID: "item-a", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1,
		Workflow: wf, NodeIndex: 0, NodeBaseSHA: base,
		RunRequest: &run.Request{ItemID: "item-a", LaneID: "lane-1", RunID: "run-item-a-a1-n1", Backend: "fixture", WorkingDir: WorktreeDir},
	}
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture"}
	if err := l.advanceNode(ctx, d, base, ""); err != nil {
		t.Fatalf("advanceNode: %v", err)
	}
	return advancedWork(t, f)
}

func TestReadOnlyPrefixLaneReleaseWithoutDependencyHold(t *testing.T) {
	w := advanceReadOnlyStage(t, false)
	if !w.LaneReleased || !w.Decision.FreshNodeStage || w.BaseSHA != "" || w.Decision.NodeBaseSHA != "" {
		t.Fatalf("uncommitted read-only prefix: released=%v fresh=%v base=%q node=%q, want released fresh and cleared bases",
			w.LaneReleased, w.Decision.FreshNodeStage, w.BaseSHA, w.Decision.NodeBaseSHA)
	}
}

func TestReadOnlyPrefixKeepsLaneWhenSomethingCommitted(t *testing.T) {
	w := advanceReadOnlyStage(t, true)
	if w.LaneReleased || w.Decision.FreshNodeStage || w.Decision.NodeBaseSHA == "" {
		t.Fatalf("committed prefix: released=%v fresh=%v node=%q, want lane kept", w.LaneReleased, w.Decision.FreshNodeStage, w.Decision.NodeBaseSHA)
	}
}

func TestFreshNodeStageFirstWriteBaseRefreshesToTrunkTipAtLaterIndex(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &LaneStager{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	})
	ctx := context.Background()
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	old := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "trunk moved")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	if tip == old {
		t.Fatal("trunk did not move")
	}
	wf := &Workflow{Name: "open-scout-build", Version: 1, Stages: []WorkflowStage{
		{ID: "open", Seat: "scout", Kind: "agent", Access: "read_only"},
		{ID: "scout", Seat: "scout", Kind: "agent", Access: "read_only"},
		{ID: "work", Seat: "build", Kind: "agent", Access: "write"},
	}}
	d := Decision{
		ItemID: "item-a", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Reason: "workflow-next-node",
		Workflow: wf, NodeIndex: 2, FreshNodeStage: true,
		RunRequest: &run.Request{ItemID: "item-a", LaneID: "lane-1", RunID: "run-item-a-a1-n3", Backend: "fixture", WorkingDir: WorktreeDir},
	}
	if err := appendJudgment(ctx, f.storePath, dispatchStartedKind, "run", d.RunRequest.RunID, pendingWork{Decision: d}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches = %d, %v", len(staged), err)
	}
	if got := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD"); got != tip {
		t.Fatalf("lane HEAD = %s, want trunk tip %s", got, tip)
	}
	if staged[0].NodeBaseSHA != tip {
		t.Fatalf("NodeBaseSHA = %q, want trunk tip %q", staged[0].NodeBaseSHA, tip)
	}
	raw, err := os.ReadFile(filepath.Join(RunDir(f.root, d.RunRequest.RunID), ItemBaseSHAFile))
	if err != nil || strings.TrimSpace(string(raw)) != tip {
		t.Fatalf("item_base_sha = %q (%v), want %s", raw, err, tip)
	}
}
