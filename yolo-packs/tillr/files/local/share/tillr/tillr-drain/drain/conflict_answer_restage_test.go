package drain

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFreshConflictAnswerStagesOnTrunkInsteadOfFailingObjectorHead(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	lastTakeIn := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")

	runGit(t, lane, "checkout", "-q", "--detach", lastTakeIn)
	writeForkFile(t, filepath.Join(lane, "failing-objector.txt"), "deliberately failing build\n")
	runGit(t, lane, "add", "failing-objector.txt")
	runGit(t, lane, "commit", "-qm", "build: deliberately failing objector")
	objectorHead := runGit(t, lane, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(f.root, "current-trunk.txt"), "current trunk\n")
	runGit(t, f.root, "add", "current-trunk.txt")
	runGit(t, f.root, "commit", "-qm", "main: advance after objector failure")
	trunkHead := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a1",
			Text: "answer the build objection", Status: "raised", WaitingOn: "design",
			ObjectorHeadSHA: objectorHead, LastTakeInSHA: lastTakeIn,
		}, l.cfg.Now().UTC())
	})
	l.cfg.Lanes = []string{"lane-1"}

	p := decisionFor(t, l, "item-a")
	if p.decision.NodeBaseSHA != "" {
		t.Fatalf("planned NodeBaseSHA = %s, want current trunk base", p.decision.NodeBaseSHA)
	}
	if !p.decision.ConflictAnswerOnTrunk {
		t.Fatal("fresh conflict answer did not select trunk mode")
	}
	ok, work, err := l.applyPlan(ctx, p, trunkHead, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{work.Decision}, trunkHead, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches: staged=%d err=%v", len(staged), err)
	}
	if got := runGit(t, lane, "rev-parse", "HEAD"); got != trunkHead {
		t.Fatalf("lane HEAD = %s, want current trunk %s (not objector %s)", got, trunkHead, objectorHead)
	}
	if _, err := os.Stat(filepath.Join(lane, "current-trunk.txt")); err != nil {
		t.Fatalf("current trunk file missing from design worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(lane, "failing-objector.txt")); !os.IsNotExist(err) {
		t.Fatalf("failing objector commit reached the design worktree: %v", err)
	}
}

// A conflict-answer run returned by OBSTACLE: trunk must be restaged from the trunk tip
// on every retry. The stale objector commit is a base, not work this retry should restore.
func TestConflictAnswerRestageAfterTrunkObstacleDoesNotRestoreStaleObjectorWork(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)
	wf := &Workflow{
		Name: "conflict-answer", Version: 1,
		Stages: []WorkflowStage{
			{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
			{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
		},
	}
	if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != c.HeadSHA {
		t.Fatalf("lane starts at %s, want stale objector candidate %s", got, c.HeadSHA)
	}
	unlanded := Decision{
		Workflow: wf,
		BlockConflict: &item.Conflict{
			ObjectorHeadSHA: c.HeadSHA, LastTakeInSHA: oldBase,
		},
		Returned: &ReturnedEnding{Cause: RefusalNoOp, Detail: "RESULT: no_change\nThe answer commit is missing."},
	}
	if conflictAnswerSkipsObjectorHead(unlanded) {
		t.Fatal("an unrelated no-op must preserve a genuinely unlanded first-attempt objector")
	}

	var previousBase = oldBase
	for retry := 1; retry <= 3; retry++ {
		name := "trunk-" + strconv.Itoa(retry) + ".txt"
		writeForkFile(t, filepath.Join(f.root, name), "trunk advanced\n")
		runGit(t, f.root, "add", name)
		runGit(t, f.root, "commit", "-qm", "docs: trunk advances before retry")
		tip := runGit(t, f.root, "rev-parse", TrunkRef)
		if tip == previousBase {
			t.Fatalf("retry %d: trunk did not advance", retry)
		}

		d := Decision{
			Action:     ActionDispatch,
			ItemID:     c.ItemID,
			LaneID:     c.LaneID,
			Workflow:   wf,
			NodeIndex:  0,
			Attempt:    retry + 1,
			Reason:     ReasonConflictAnswered,
			ConflictID: "conflict-1",
			BlockConflict: &item.Conflict{
				ItemID: c.ItemID, ConflictID: "conflict-1", Status: "raised", WaitingOn: "design",
				ObjectorHeadSHA: c.HeadSHA, LastTakeInSHA: oldBase,
			},
			Returned: &ReturnedEnding{
				RunID: c.RunID, Cause: RefusalNoOp,
				Detail: "OBSTACLE: trunk\n\nThe stale conflict base is not current trunk.",
			},
			RunRequest: &run.Request{
				RunID:  "run-" + c.ItemID + "-a" + strconv.Itoa(retry+1) + "-n1",
				ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"},
			},
		}
		if !conflictAnswerSkipsObjectorHead(d) {
			t.Fatalf("retry %d: trunk obstacle still pins stale objector head %s", retry, c.HeadSHA)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: tip}, l.cfg.Now())
		})
		staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{})
		if err != nil {
			t.Fatalf("retry %d stageDispatches: %v\n%s", retry, err, report.String())
		}
		if len(staged) != 1 {
			t.Fatalf("retry %d staged %d decisions, want 1\n%s", retry, len(staged), report.String())
		}
		if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != tip {
			t.Fatalf("retry %d lane HEAD = %s, want current trunk %s", retry, got, tip)
		}
		if _, err := os.Stat(filepath.Join(c.Worktree, "feature.txt")); !os.IsNotExist(err) {
			t.Fatalf("retry %d restored stale objector work feature.txt (stat err=%v)", retry, err)
		}
		for _, file := range []string{BaseSHAFile, ItemBaseSHAFile} {
			if got := l.laneFile(c.LaneID, file); got != tip {
				t.Fatalf("retry %d recorded %s = %s, want %s", retry, file, got, tip)
			}
		}
		previousBase = tip
	}
}

func TestFreshConflictAnswerRejectsObjectorWhoseTakeInBaseIsOffTrunk(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	oldTip := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")

	// Build an objector on a recorded take-in base which trunk has since moved past
	// without containing that base.
	runGit(t, lane, "checkout", "-q", "--detach", oldTip)
	writeForkFile(t, filepath.Join(lane, "off-trunk-base.txt"), "old branch base\n")
	runGit(t, lane, "add", "off-trunk-base.txt")
	runGit(t, lane, "commit", "-qm", "branch: off-trunk base")
	lastTakeIn := runGit(t, lane, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(lane, "build.txt"), "objector build work\n")
	runGit(t, lane, "add", "build.txt")
	runGit(t, lane, "commit", "-qm", "branch: objector build work")
	objectorHead := runGit(t, lane, "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(f.root, "trunk-only.txt"), "current trunk\n")
	runGit(t, f.root, "add", "trunk-only.txt")
	runGit(t, f.root, "commit", "-qm", "main: advance independently")
	mainSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	stale, err := l.freshAnswerObjectorStale(ctx, Decision{
		ItemID: "item-a",
		BlockConflict: &item.Conflict{
			ObjectorHeadSHA: objectorHead,
			LastTakeInSHA:   lastTakeIn,
		},
	}, mainSHA)
	if err != nil {
		t.Fatalf("freshAnswerObjectorStale: %v", err)
	}
	if !stale {
		t.Fatal("off-trunk LastTakeInSHA did not invalidate the objector head")
	}

	wf := &Workflow{
		Name: "conflict-answer", Version: 1,
		Stages: []WorkflowStage{
			{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
			{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
		},
	}
	d := Decision{
		Action: ActionDispatch, ItemID: "item-a", LaneID: "lane-1", Workflow: wf,
		NodeIndex: 0, NodeBaseSHA: objectorHead, Attempt: 2, Reason: ReasonConflictDesign,
		ConflictID: "conflict-item-a",
		BlockConflict: &item.Conflict{
			ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a1-n1",
			Text: "needs design clarification", Status: "raised", WaitingOn: "design", ObjectorHeadSHA: objectorHead,
			LastTakeInSHA: lastTakeIn,
		},
		RunRequest: &run.Request{
			RunID: "run-item-a-a2-n1", ItemID: "item-a", LaneID: "lane-1",
			Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"},
		},
	}
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, *d.BlockConflict, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: mainSHA}, l.cfg.Now())
	})
	staged, err := l.stageDispatches(ctx, []Decision{d}, mainSHA, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches = (%d, %v), want one decision", len(staged), err)
	}
	if !staged[0].ConflictAnswerOnTrunk {
		t.Fatal("staged decision did not enter trunk mode")
	}
	if got := runGit(t, lane, "rev-parse", "HEAD"); got != mainSHA {
		t.Fatalf("lane HEAD = %s, want current trunk %s", got, mainSHA)
	}
}

// A conflict whose objector made no commit records ObjectorHeadSHA == LastTakeInSHA, the
// trunk tip the objection was raised on. When the design document then moves on trunk,
// the conflict-answer@v1 retry must plan and stage on the current trunk tip, keep check's
// diff base aligned with the staged base, and land without repeating the merge conflict.
func TestConflictAnswerWithNoObjectorCommitsStagesOnMovedTrunkTipAndLands(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:      "conflict-item-a",
			ItemID:          "item-a",
			RunID:           "run-item-a-a1",
			BodyRef:         "briefs/item-a.md#build-item-a",
			Text:            "needs design clarification",
			Status:          "raised",
			WaitingOn:       "design",
			ObjectorHeadSHA: oldBase,
			LastTakeInSHA:   oldBase,
		}, l.cfg.Now().UTC())
	})

	// Move the target design doc on trunk after the objection was raised.
	writeForkFile(t, filepath.Join(f.root, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** moved on trunk\n")
	runGit(t, f.root, "add", "briefs/item-a.md")
	runGit(t, f.root, "commit", "-qm", "docs: design doc moves on trunk")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	if tip == oldBase {
		t.Fatal("trunk did not move")
	}

	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s' '{"index":{"documents":[{"path":"briefs/item-a.md","questions":[]}]}}'`}
	l.questions = &VantageQuestions{Root: f.root, Command: l.cfg.QuestionsCmd}

	// Plan and stage node 0 (answer): must not pin NodeBaseSHA or KeptHeadSHA to oldBase.
	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch || p.decision.Workflow == nil || p.decision.Workflow.Name != "conflict-answer" || p.decision.NodeIndex != 0 {
		t.Fatalf("expected conflict-answer@v1 node 0, got %+v", p.decision)
	}
	if p.decision.NodeBaseSHA != "" {
		t.Fatalf("NodeBaseSHA = %s, want empty (trunk tip) when ObjectorHeadSHA == LastTakeInSHA", p.decision.NodeBaseSHA)
	}
	if !conflictAnswerSkipsObjectorHead(p.decision) {
		t.Fatal("expected conflictAnswerSkipsObjectorHead to be true when ObjectorHeadSHA == LastTakeInSHA")
	}
	// Apply plan and stage node 0 (answer): must not pin NodeBaseSHA or KeptHeadSHA to oldBase.
	ok, work, err := l.applyPlan(ctx, p, tip, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan answer: ok=%v err=%v", ok, err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{work.Decision}, tip, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches answer: err=%v staged=%d", err, len(staged))
	}
	lane := l.lanePath(p.decision.LaneID)
	if got := runGit(t, lane, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("lane HEAD = %s, want trunk tip %s (stale objector head %s)", got, tip, oldBase)
	}
	if b, err := os.ReadFile(filepath.Join(lane, "briefs", "item-a.md")); err != nil || !strings.Contains(string(b), "moved on trunk") {
		t.Fatalf("lane lacks the trunk's moved design doc: %q %v", b, err)
	}

	d := work.Decision
	answerRunID := d.RunRequest.RunID
	seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), answerRunID, "", tip)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** moved on trunk, clarified by design\n")
	runGit(t, lane, "add", "briefs/item-a.md")
	runGit(t, lane, "commit", "-qm", "design answer on trunk tip")
	answerHead := runGit(t, lane, "rev-parse", "HEAD")

	reportPath := filepath.Join(t.TempDir(), "answer-report.md")
	if err := os.WriteFile(reportPath, []byte("Updated item-a block.\nRESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := l.cfg.Now().UTC()
	answerRec := run.Record{
		RunID: answerRunID, ItemID: "item-a", LaneID: d.LaneID, Backend: d.RunRequest.Backend,
		State: run.StateExited, ExitCode: countPtr(0),
		StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		EndCause:     run.EndNormalExit,
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, answerRec); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})
	var result LoopResult
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("answer settle pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)

	// Pass 2 dispatches the check stage.
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)

	// Verify node 1 (check) was queued with ConflictAnswerOnTrunk and its brief does not
	// tell check to diff oldBase..HEAD.
	var checkWork *pendingWork
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		checkWork = works["item-a"]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if checkWork == nil || checkWork.Decision.RunRequest == nil || checkWork.Decision.NodeIndex != 1 {
		t.Fatalf("expected check stage pending work, got %+v", checkWork)
	}
	if !checkWork.Decision.ConflictAnswerOnTrunk {
		t.Fatal("check decision lost ConflictAnswerOnTrunk")
	}
	checkRunID := checkWork.Decision.RunRequest.RunID
	checkSpec := StageSpec{
		RunID:                 checkRunID,
		ItemID:                "item-a",
		LaneID:                d.LaneID,
		Node:                  &checkWork.Decision.Workflow.Stages[checkWork.Decision.NodeIndex],
		BlockConflict:         checkWork.Decision.BlockConflict,
		ConflictAnswerOnTrunk: conflictAnswerSkipsObjectorHead(checkWork.Decision),
	}
	checkBrief, err := (&LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}).workflowNodeBrief(checkSpec, "", true, "")
	if err != nil {
		t.Fatalf("workflowNodeBrief check: %v", err)
	}
	if strings.Contains(checkBrief, oldBase+"..HEAD") {
		t.Fatalf("check brief still tells check to diff stale objector_head_sha %s..HEAD:\n%s", oldBase, checkBrief)
	}

	// Write a passing verdict artifact for check and settle/gate/land on trunk.
	verdictPath := filepath.Join(nodeOutputsDir(f.root, checkRunID), "verdict")
	if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verdictPath, []byte(`{"verdict":"pass","read_paths":["briefs/item-a.md"],"contradictions":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	checkReportPath := filepath.Join(t.TempDir(), "check-report.md")
	if err := os.WriteFile(checkReportPath, []byte("Checked item-a answer: pass.\nRESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checkRec := run.Record{
		RunID: checkRunID, ItemID: "item-a", LaneID: d.LaneID, Backend: checkWork.Decision.RunRequest.Backend,
		State: run.StateExited, ExitCode: countPtr(0),
		StartedAt: at.Add(time.Second).Format(time.RFC3339), FinishedAt: at.Add(time.Second).Format(time.RFC3339),
		EndCause:     run.EndNormalExit,
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: checkReportPath}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, checkRec); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})
	l.mu.Lock()
	l.gateLand.Gate.Active = true
	l.gateLand.Land.Active = true
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.gateLand.Gate.Active = false
		l.gateLand.Land.Active = false
		l.mu.Unlock()
	}()
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("check settle pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)
	l.scanAndGate(ctx, &result)
	l.examinations.Wait()
	l.scanAndLand(ctx, &result)
	l.examinations.Wait()
	for {
		comp, ok := l.tryRecvCompletion()
		if !ok {
			break
		}
		if comp.outcome.err != nil || comp.outcome.stop != "" {
			t.Fatalf("coordinator completion: step=%s stop=%q err=%v", comp.step, comp.outcome.stop, comp.outcome.err)
		}
	}
	if steps.lands.Load() != 1 {
		t.Fatalf("land calls = %d, want 1", steps.lands.Load())
	}
	newTip := runGit(t, f.root, "rev-parse", TrunkRef)
	if newTip == tip {
		t.Fatal("trunk tip did not advance after landing conflict-answer")
	}
	if c, ok := conflictOf(t, f, "item-a"); !ok || c.Status != "answered" || c.WaitingOn != "build" {
		t.Fatalf("conflict after landing = %+v (ok=%v), want answered/build", c, ok)
	}
	_ = answerHead
}

func TestConflictAnswerAfterTrunkObstacleReturnSkipsOnlyStaleObjectorHead(t *testing.T) {
	d := Decision{
		Workflow: &Workflow{Name: "conflict-answer", Version: 1},
		BlockConflict: &item.Conflict{
			ObjectorHeadSHA: "unlanded-objector",
			LastTakeInSHA:   "older-trunk",
		},
		Returned: &ReturnedEnding{Cause: RefusalNoOp, Detail: "OBSTACLE: trunk\n\ntrunk advanced"},
	}
	if !conflictAnswerSkipsObjectorHead(d) {
		t.Fatal("a conflict retry returned from a trunk obstacle must not re-pin stale objector_head_sha")
	}
	d.Returned.Detail = "RESULT: no_change\nThe answer commit is missing."
	if conflictAnswerSkipsObjectorHead(d) {
		t.Fatal("an unrelated no-op must preserve a genuinely unlanded objector head")
	}
}

// When ObjectorHeadSHA has unlanded build commits on top of LastTakeInSHA, the first
// conflict-answer@v1 dispatch preserves ObjectorHeadSHA. If that candidate is then
// refused at landing with RefusalConflict, the retry must advance to current trunk tip
// instead of re-pinning to the stale ObjectorHeadSHA.
func TestConflictAnswerAfterLandingConflictRefusalStagesOnTrunkTip(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	lastTakeIn := runGit(t, f.root, "rev-parse", TrunkRef)

	// Create an unlanded build commit on top of lastTakeIn to represent ObjectorHeadSHA.
	lane := l.lanePath("lane-1")
	runGit(t, lane, "checkout", "-q", "--detach", lastTakeIn)
	writeForkFile(t, filepath.Join(lane, "build.txt"), "objector build commit\n")
	runGit(t, lane, "add", "build.txt")
	runGit(t, lane, "commit", "-qm", "wip: objector build commit")
	objectorHead := runGit(t, lane, "rev-parse", "HEAD")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:      "conflict-item-a",
			ItemID:          "item-a",
			RunID:           "run-item-a-a1",
			BodyRef:         "briefs/item-a.md#build-item-a",
			Text:            "needs design clarification",
			Status:          "raised",
			WaitingOn:       "design",
			ObjectorHeadSHA: objectorHead,
			LastTakeInSHA:   lastTakeIn,
		}, l.cfg.Now().UTC())
	})
	l.cfg.Lanes = []string{"lane-1"}

	// A fresh answer starts on trunk even when ObjectorHeadSHA carries build commits.
	p1 := decisionFor(t, l, "item-a")
	if p1.decision.NodeBaseSHA != "" {
		t.Fatalf("before RefusalConflict: NodeBaseSHA = %s, want current trunk", p1.decision.NodeBaseSHA)
	}
	if !p1.decision.ConflictAnswerOnTrunk {
		t.Fatal("before RefusalConflict: fresh answer did not select trunk mode")
	}

	// Simulate attempt 2 failing at landing with RefusalConflict after trunk moved.
	writeForkFile(t, filepath.Join(f.root, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** moved on trunk\n")
	runGit(t, f.root, "add", "briefs/item-a.md")
	runGit(t, f.root, "commit", "-qm", "docs: design doc moves on trunk")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	at := l.cfg.Now().UTC()
	refusedRun := "run-item-a-a2-n2"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{
			RunID: refusedRun, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
			EndCause: run.EndNormalExit,
		}); err != nil {
			return err
		}
		return appendEffect(tx, RefusalKind, refusedRun, refusalPayload{
			Step:          RefusalConflict,
			ItemID:        "item-a",
			LaneID:        "lane-1",
			ConflictPaths: []string{"CONFLICT (content): Merge conflict in briefs/item-a.md"},
			Detail:        "CONFLICT (content): Merge conflict in briefs/item-a.md",
		}, at)
	})

	// After RefusalConflict: the retry must NOT pin to ObjectorHeadSHA and must stage on tip.
	p2 := decisionFor(t, l, "item-a")
	if p2.decision.NodeBaseSHA != "" {
		t.Fatalf("after RefusalConflict: NodeBaseSHA = %s, want empty (trunk tip)", p2.decision.NodeBaseSHA)
	}
	if !conflictAnswerSkipsObjectorHead(p2.decision) {
		t.Fatal("after RefusalConflict: expected conflictAnswerSkipsObjectorHead to be true")
	}
	ok, work2, err := l.applyPlan(ctx, p2, tip, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan after RefusalConflict: ok=%v err=%v", ok, err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{work2.Decision}, tip, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches after RefusalConflict: err=%v staged=%d", err, len(staged))
	}
	if got := runGit(t, lane, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("lane HEAD after RefusalConflict = %s, want trunk tip %s (stale objector head %s)", got, tip, objectorHead)
	}
}
