package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestConflictBuildReturnRetainsWorkStageAndRestartsOnSecondIdentical(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.currentPolicy().Seats = map[string]string{"plan": "fixture", "build": "fixture", "verify": "fixture"}
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	}
	// Simulate active land coordinator (D-TCC2).
	l.mu.Lock()
	l.gateLand.Land.Active = true
	l.mu.Unlock()

	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	wfJSON, err := os.ReadFile(filepath.Join("..", "..", "..", "config/tillr/workflows/planned-build@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/planned-build@v1.json"), string(wfJSON))
	runGit(t, f.root, "add", "config/tillr/workflows/planned-build@v1.json")
	runGit(t, f.root, "commit", "-qm", "add planned-build workflow")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	var wf Workflow
	if err := json.Unmarshal(wfJSON, &wf); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET seat='plan', workflow='planned-build@v1' WHERE item_id='item-a'`); err != nil {
			return err
		}
		for idx, id := range []string{"plan", "work", "verify"} {
			rid := "run-item-a-a1-n" + string(rune('1'+idx))
			req := &run.Request{RunID: rid, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}
			if err := appendEffect(tx, dispatchStartedKind, rid, pendingWork{Decision: Decision{ItemID: "item-a", LaneID: "lane-1", Attempt: 1, Workflow: &wf, NodeIndex: idx, RunRequest: req}}, l.cfg.Now()); err != nil {
				return err
			}
			ts := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
			if err := applyTerminal(tx, run.Record{RunID: rid, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: ts, FinishedAt: ts, ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit}); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',1,?,?,'passed')`, id, rid); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Create a candidate commit on lane-1 touching base.txt, and a conflicting trunk commit.
	target := l.laneTarget("lane-1")
	if err := l.cfg.Stage.Stage(ctx, StageSpec{
		LaneID: "lane-1", ItemID: "item-a", RunID: "run-item-a-a1-n3",
		Backend: "fixture", BaseSHA: base, WorkingDir: WorktreeDir, Policy: l.currentPolicy(),
	}); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(target, "base.txt"), "candidate change\n")
	runGit(t, target, "add", "base.txt")
	runGit(t, target, "commit", "-qm", "candidate")
	candHead := runGit(t, target, "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk change\n")
	runGit(t, f.root, "add", "base.txt")
	runGit(t, f.root, "commit", "-qm", "trunk move")
	trunkTip := runGit(t, f.root, "rev-parse", TrunkRef)

	cand := Candidate{
		ItemID: "item-a", LaneID: "lane-1", RunID: "run-item-a-a1-n3",
		Worktree: target, BaseSHA: base, HeadSHA: candHead, WorkerHeadSHA: candHead,
		Seat: "verify", Workflow: "planned-build@v1",
		Request: &run.Request{RunID: "run-item-a-a1-n3", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"},
	}
	if _, _, err := l.conflictFix(ctx, cand, LandOutcome{
		Result:        LandSquashConflict,
		TrunkBefore:   trunkTip,
		ConflictPaths: []string{"CONFLICT (content): Merge conflict in base.txt"},
	}, &LoopResult{}, &PassTiming{}); err != nil {
		fault, _ := faultOf(t, f, cand.ItemID)
		t.Fatalf("conflictFix: %v; fault=%+v", err, fault)
	}
	if got := runGit(t, target, "rev-parse", "HEAD"); got != trunkTip {
		t.Fatalf("lane remained at conflicted HEAD %s; want trunk %s", got, trunkTip)
	}
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		raw, err := os.ReadFile(filepath.Join(l.laneDirPath("lane-1"), name))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(raw)); got != trunkTip {
			t.Fatalf("%s after conflict = %s, want trunk %s", name, got, trunkTip)
		}
	}
	preserved := preservedPrefix + cand.RunID
	if got := runGit(t, f.root, "rev-parse", preserved+"^1"); got != candHead {
		t.Fatalf("%s retained %s as parent 1, want conflicted commit %s", preserved, got, candHead)
	}
	if err := l.markExamined(ctx, Decision{ItemID: "item-a", LaneID: "lane-1", RunRequest: cand.Request}); err != nil {
		t.Fatal(err)
	}

	// 1. First RefusalConflict under active land coordinator dispatches directly to work (never plan).
	plans := mustPlan(t, l)
	if len(plans) != 1 {
		t.Fatalf("planned %d items, want 1", len(plans))
	}
	d := plans[0].decision
	if d.Action != ActionDispatch || d.Reason != ReasonReturned {
		t.Fatalf("decision = %s/%s, want dispatch/returned", d.Action, d.Reason)
	}
	if d.Returned == nil || d.Returned.Cause != RefusalConflict || d.Returned.Restart {
		t.Fatalf("returned = %+v, want non-restart RefusalConflict", d.Returned)
	}
	if d.Workflow == nil || d.NodeIndex != 1 || d.Workflow.Stages[d.NodeIndex].ID != "work" {
		t.Fatalf("node = %d (%+v), want stage 1 (work), never plan", d.NodeIndex, d.Workflow)
	}
	if d.NodeBaseSHA != "" {
		t.Fatalf("NodeBaseSHA = %q, want empty so conflict repair stages on trunk tip", d.NodeBaseSHA)
	}
	// Verify the next pass stages without any manual lane repair and carries the conflict
	// evidence onto the trunk tip.
	markers := l.conflictReturnMarkers(ctx, d.Returned)
	if !strings.Contains(markers, "<<<<<<<") {
		t.Fatalf("conflictReturnMarkers missing merge markers:\n%s", markers)
	}
	spec := StageSpec{
		Policy: l.currentPolicy(), LaneID: d.LaneID, ItemID: d.ItemID, RunID: d.RunRequest.RunID,
		Backend: d.RunRequest.Backend, BaseSHA: trunkTip, WorkingDir: WorktreeDir,
		Node: &d.Workflow.Stages[d.NodeIndex], Returned: d.Returned, ConflictMarkers: markers,
	}
	if err := l.cfg.Stage.Stage(ctx, spec); err != nil {
		t.Fatalf("second pass Stage: %v", err)
	}
	if got := runGit(t, target, "rev-parse", "HEAD"); got != trunkTip {
		t.Fatalf("staged HEAD = %s, want trunkTip %s", got, trunkTip)
	}
	brief, err := os.ReadFile(filepath.Join(l.laneDirPath(d.LaneID), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"base.txt", pinRef("run-item-a-a1-n3"), "conflict-markers.txt"} {
		if !strings.Contains(string(brief), want) {
			t.Fatalf("brief missing %q:\n%s", want, string(brief))
		}
	}

	// Verify conflictRepairPriorRunID finds the conflicted predecessor for both work and verify nodes.
	s, err = store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d}, l.cfg.Now()); err != nil {
			return err
		}
		if err := carryReturnedNodeInputs(tx, d); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',?,'work',?,'passed')`, d.Attempt, d.RunRequest.RunID); err != nil {
			return err
		}
		verifyDec := Decision{ItemID: "item-a", LaneID: "lane-1", Attempt: d.Attempt, Reason: "workflow-next-node", Workflow: d.Workflow, NodeIndex: 2, RunRequest: &run.Request{RunID: "run-item-a-a2-n3", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}}
		return appendEffect(tx, dispatchStartedKind, "run-item-a-a2-n3", pendingWork{Decision: verifyDec}, l.cfg.Now())
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if got := l.conflictRepairPriorRunID(ctx, Candidate{ItemID: "item-a", RunID: d.RunRequest.RunID}); got != "run-item-a-a1-n3" {
		t.Fatalf("conflictRepairPriorRunID(work) = %q, want run-item-a-a1-n3", got)
	}
	if got := l.conflictRepairPriorRunID(ctx, Candidate{ItemID: "item-a", RunID: "run-item-a-a2-n3"}); got != "run-item-a-a1-n3" {
		t.Fatalf("conflictRepairPriorRunID(verify) = %q, want run-item-a-a1-n3", got)
	}

	// 2. Fallback when WorkerSession and Workflow are absent still picks work (never plan).
	if gw, gnode := buildStageForConflictReturn(&wf, -1); gw == nil || gnode != 1 || gw.Stages[gnode].ID != "work" {
		t.Fatalf("buildStageForConflictReturn fallback = (%v, %d), want stage 1 (work)", gw, gnode)
	}

	// 3. Second identical conflict (e.Restart == true) preserves D-JL12 restart at plan (stage 0).
	s, err = store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, RefusalKind, "run-item-a-a2-n3", refusalPayload{
			Step: RefusalConflict, ItemID: "item-a", Detail: "CONFLICT (content): Merge conflict in base.txt",
			ConflictPaths: []string{"CONFLICT (content): Merge conflict in base.txt"}, Restart: true,
		}, l.cfg.Now())
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := setStoreItemLatest(ctx, f.storePath, "item-a", "run-item-a-a2-n3", l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")); err != nil {
		t.Fatal(err)
	}
	if err := l.markExamined(ctx, Decision{ItemID: "item-a", LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-item-a-a2-n3", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	plans = mustPlan(t, l)
	if len(plans) != 1 {
		t.Fatalf("planned %d items on restart, want 1", len(plans))
	}
	rd := plans[0].decision
	if rd.Returned == nil || !rd.Returned.Restart {
		t.Fatalf("restart decision missing Restart=true: %+v", rd.Returned)
	}
	if rd.Workflow == nil || rd.NodeIndex != 0 || rd.Workflow.Stages[0].ID != "plan" {
		t.Fatalf("restart node = %d (%+v), want stage 0 (plan)", rd.NodeIndex, rd.Workflow)
	}
}

func setStoreItemLatest(ctx context.Context, storePath, itemID, runID, ts string) error {
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: runID, ItemID: itemID, LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: ts, FinishedAt: ts, ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit})
	})
}
