package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A read-only reader whose restart again leaves no readable report is refused through the
// report-missing route and is not restarted a second time; the lane is released and the
// examination completes rather than the group advancing or restarting without end.
func TestParallelReaderUnreadTwiceIsRefusedNotRestartedAgain(t *testing.T) {
	for _, tc := range []struct{ name, suffix string }{{"sibling reader", "-n2"}, {"primary reader", "-n1"}} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, steps := parallelFixture(t)
			steps.writerAfter = 5
			steps.badReportNode = tc.suffix
			steps.badReport = "no report footer\n"
			steps.badReports = map[string]string{tc.suffix + "-restart": "[Pi's last assistant turn had no text or tool call.]\n"}
			result := &LoopResult{}
			for i := 0; i < 6; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			if steps.started != 5 || steps.builders != 0 {
				t.Fatalf("started=%d builders=%d, want four readers and exactly one restart, no writer", steps.started, steps.builders)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var restarts int
				if err := r.QueryRow(`SELECT COUNT(*) FROM runs WHERE run_id LIKE '%-restart' OR run_id LIKE '%-restart-%'`).Scan(&restarts); err != nil {
					return err
				}
				if restarts != 1 {
					t.Errorf("%d restart runs, want exactly 1", restarts)
				}
				var runID, detail string
				if err := r.QueryRow(`SELECT object_id, json_extract(payload,'$.detail') FROM events WHERE kind=? AND json_extract(payload,'$.step')=?`, RefusalKind, RefusalReportMissing).Scan(&runID, &detail); err != nil {
					t.Fatalf("no report-missing refusal: %v", err)
				}
				if !strings.HasSuffix(runID, tc.suffix+"-restart") {
					t.Errorf("refusal names run %q, want the restarted reader", runID)
				}
				if !strings.Contains(detail, runID) || !strings.Contains(detail, "node ") {
					t.Errorf("refusal detail %q names neither node nor run", detail)
				}
				var outcome string
				if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, runID).Scan(&outcome); err != nil {
					return err
				}
				if outcome != "refused" {
					t.Errorf("node outcome = %q, want refused", outcome)
				}
				return nil
			})
		})
	}
}

// The flag marks the one restart; interruption restarts and infrastructure restarts leave
// it clear, and a run that is not itself the restart is restarted once.
func TestUnreadReportRepeatsOnlyForTheRestartOfAnUnreadNode(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	d := p.decision
	exited := func(id string, exit int) run.Record {
		return run.Record{RunID: id, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: code(exit)}
	}
	if got, err := l.unreadReportRepeats(ctx, d, exited(d.RunRequest.RunID, 0)); err != nil || got {
		t.Fatalf("first unreadable ending: repeats = %v, %v; want false", got, err)
	}
	d.UnreadReportRestart = true
	if got, err := l.unreadReportRepeats(ctx, d, exited(d.RunRequest.RunID+"-restart", 0)); err != nil || !got {
		t.Fatalf("restart's unreadable ending: repeats = %v, %v; want true", got, err)
	}
	if got, _ := l.unreadReportRepeats(ctx, d, exited(d.RunRequest.RunID+"-restart", 1)); got {
		t.Fatal("a non-zero exit is not a missing report")
	}
	d.Seat = "design"
	if got, err := l.unreadReportRepeats(ctx, d, exited(d.RunRequest.RunID+"-restart", 0)); err != nil || !got {
		t.Fatalf("design run restart unreadable ending: repeats = %v, %v; want true", got, err)
	}
	d.Seat = "review"
	d.BlockConflict = &item.Conflict{ConflictID: "conflict-1", WaitingOn: "design"}
	if got, err := l.unreadReportRepeats(ctx, d, exited(d.RunRequest.RunID+"-restart", 0)); err != nil || !got {
		t.Fatalf("conflict-answer run restart unreadable ending: repeats = %v, %v; want true", got, err)
	}
}

// A conflict-answer@v1 check node whose first run exits 0 with an empty reportFooter is
// restarted once; when the restart again exits 0 with an empty reportFooter, it stops
// with RefusalReportMissing instead of restarting indefinitely.
func TestConflictAnswerCheckUnreadReportRestartCap(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = &landingDesignSteps{root: f.root, storePath: f.storePath}
	ctx := context.Background()
	d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
	lane := l.lanePath(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified by design\n")
	runGit(t, lane, "add", "briefs/item-a.md")
	runGit(t, lane, "commit", "-qm", "docs: conflict-answer edit")
	head := runGit(t, lane, "rev-parse", "HEAD")

	answerRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	if handled, err := l.settleNode(ctx, d, answerRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v), want (true, nil)", handled, err)
	}
	checkDec := pendingForTest(t, f, d.ItemID).Decision
	if checkDec.Workflow == nil || checkDec.Workflow.Name != "conflict-answer" || checkDec.Workflow.Stages[checkDec.NodeIndex].ID != "check" {
		t.Fatalf("expected conflict-answer check node, got %+v", checkDec)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return startNode(tx, checkDec) })
	const unreadable = "no report footer\n"
	first := makeTerminalRunRecord(t, checkDec, unreadable, l.cfg.Now().UTC())
	if handled, err := l.settleNode(ctx, checkDec, first, unreadable, base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("first check settle = (%v, %v), want (true, nil)", handled, err)
	}
	restarted := pendingForTest(t, f, d.ItemID).Decision
	if !restarted.WorkflowRestart || !restarted.UnreadReportRestart || restarted.InfrastructureFrom != first.RunID {
		t.Fatalf("first unreadable check ending was not restarted as the one unread-report restart: %+v", restarted)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return startNode(tx, restarted) })
	second := makeTerminalRunRecord(t, restarted, unreadable, l.cfg.Now().UTC())
	result := &LoopResult{}
	if handled, err := l.settleNode(ctx, restarted, second, unreadable, base, result, false); err != nil || !handled {
		t.Fatalf("second check settle = (%v, %v), want (true, nil)", handled, err)
	}
	if result.RefusedSteps[RefusalReportMissing] != 1 {
		t.Fatalf("refused steps = %+v, want one %s", result.RefusedSteps, RefusalReportMissing)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var detail string
		if err := r.QueryRow(`SELECT json_extract(payload,'$.detail') FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.step')=?`, RefusalKind, second.RunID, RefusalReportMissing).Scan(&detail); err != nil {
			t.Fatalf("no report-missing refusal for %s: %v", second.RunID, err)
		}
		if !strings.Contains(detail, second.RunID) {
			t.Errorf("refusal detail %q does not name the run", detail)
		}
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, second.RunID).Scan(&outcome); err != nil {
			return err
		}
		if outcome != "refused" {
			t.Errorf("node outcome = %q, want refused", outcome)
		}
		return nil
	})
	if after := pendingForTest(t, f, d.ItemID).Decision; after.RunRequest.RunID != second.RunID {
		t.Fatalf("a third run was dispatched: %s (head=%s)", after.RunRequest.RunID, head)
	}
}

// A serial node whose first run exits 0 with Pi's placeholder report is restarted once,
// flagged as that restart; the restart leaving none again is refused as report-missing and
// no further restart is recorded.
func TestSerialNodeUnreadTwiceIsRestartedOnceThenRefused(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	d := p.decision
	runGit(t, l.laneTarget(d.LaneID), "reset", "--hard", base)
	const placeholder = "[Pi's last assistant turn had no text or tool call.]"
	exited := func(id string) run.Record {
		rec := run.Record{RunID: id, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: code(0),
			StartedAt: "2026-11-28T08:22:00Z", FinishedAt: "2026-11-28T08:22:05Z"}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		return rec
	}
	first := exited(d.RunRequest.RunID)
	if handled, err := l.settleNode(ctx, d, first, placeholder, base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("first settle = (%v, %v)", handled, err)
	}
	restarted := pendingForTest(t, f, d.ItemID).Decision
	if !restarted.WorkflowRestart || !restarted.UnreadReportRestart || restarted.InfrastructureFrom != first.RunID {
		t.Fatalf("first unreadable ending was not restarted as the one unread-report restart: %+v", restarted)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return startNode(tx, restarted) })
	second := exited(restarted.RunRequest.RunID)
	if handled, err := l.settleNode(ctx, restarted, second, placeholder, base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("second settle = (%v, %v)", handled, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var detail string
		if err := r.QueryRow(`SELECT json_extract(payload,'$.detail') FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.step')=?`, RefusalKind, second.RunID, RefusalReportMissing).Scan(&detail); err != nil {
			t.Fatalf("no report-missing refusal for %s: %v", second.RunID, err)
		}
		if !strings.Contains(detail, second.RunID) {
			t.Errorf("refusal detail %q does not name the run", detail)
		}
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, second.RunID).Scan(&outcome); err != nil {
			return err
		}
		if outcome != "refused" {
			t.Errorf("node outcome = %q, want refused", outcome)
		}
		return nil
	})
	if after := pendingForTest(t, f, d.ItemID).Decision; after.RunRequest.RunID != second.RunID {
		t.Fatalf("a third run was dispatched: %s", after.RunRequest.RunID)
	}
}

func classifyFixture(t *testing.T) (refusalLoopFixture, *Loop) {
	t.Helper()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["classify"] = "fixture"
	if err := os.Mkdir(filepath.Join(f.root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "bin/pi-forks.list"), "upstream/pi patch/pi\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='single-worker@v1',seat='build' WHERE item_id='item-a'`)
		return err
	})
	return f, l
}

func TestClassifyStepWithValidDeliveryAndNoResultLineAdvances(t *testing.T) {
	f, l := classifyFixture(t)
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlanItem(t, l, "item-a")
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{p.decision}, base, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stage: len=%d err=%v", len(staged), err)
	}
	d := staged[0]
	outDir := nodeOutputsDir(f.root, d.RunRequest.RunID)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(outDir, deliveryOutput), `{"kind":"repo","write_paths":["briefs/item-a.md"]}`)

	rec := run.Record{
		RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture",
		State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: code(0),
		StartedAt: "2026-12-01T00:00:00Z", FinishedAt: "2026-12-01T00:00:26Z",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

	if handled, err := l.settleNode(ctx, d, rec, "Classified as repo with one write path.\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
	}
	next := pendingForTest(t, f, d.ItemID).Decision
	if next.WorkflowRestart || next.UnreadReportRestart {
		t.Fatalf("unexpected restart after valid delivery output: %+v", next)
	}
	if next.NodeIndex != 1 || next.Workflow.Stages[next.NodeIndex].ID != "work" {
		t.Fatalf("next node = %d (%s), want index 1 (work)", next.NodeIndex, next.Workflow.Stages[next.NodeIndex].ID)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		deliveries, err := readDeliveries(r)
		if err != nil {
			return err
		}
		got := deliveries[d.ItemID]
		if got.Kind != "repo" || len(got.WritePaths) != 1 || got.WritePaths[0] != "briefs/item-a.md" {
			t.Errorf("recorded delivery = %+v, want kind=repo write_paths=[briefs/item-a.md]", got)
		}
		return nil
	})
}

func TestReadOnlyStepUnreadRestartStartsNewSessionWithStepBrief(t *testing.T) {
	f, l := classifyFixture(t)
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	writeForkFile(t, transcript, "{}\n")
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlanItem(t, l, "item-a")
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{p.decision}, base, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stage first run: len=%d err=%v", len(staged), err)
	}
	d := staged[0]
	firstSession, err := ReadSessionID(RunDir(f.root, d.RunRequest.RunID))
	if err != nil || firstSession == "" {
		t.Fatalf("first session = %q, err=%v", firstSession, err)
	}

	reportPath := filepath.Join(t.TempDir(), "report.md")
	writeForkFile(t, reportPath, "Incomplete answer without result line.\n")
	rec := run.Record{
		RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture",
		Route: d.RunRequest.Route(), State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: code(0),
		StartedAt: "2026-12-01T00:00:00Z", FinishedAt: "2026-12-01T00:00:26Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}, {Kind: "transcript", Ref: transcript}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

	if handled, err := l.settleNode(ctx, d, rec, "Incomplete answer without result line.\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
	}
	restarted := pendingForTest(t, f, d.ItemID).Decision
	if !restarted.WorkflowRestart || !restarted.UnreadReportRestart {
		t.Fatalf("expected unread-report restart, got %+v", restarted)
	}
	stagedRestart, err := l.stageDispatches(ctx, []Decision{restarted}, base, &LoopResult{})
	if err != nil || len(stagedRestart) != 1 {
		t.Fatalf("stage restarted run: len=%d err=%v", len(stagedRestart), err)
	}
	nextReq := stagedRestart[0].RunRequest
	if nextReq.SessionTurn || nextReq.Resume || nextReq.ResumePrompt != "" {
		t.Fatalf("restarted read-only step resumed earlier session: SessionTurn=%v Resume=%v ResumePrompt=%q", nextReq.SessionTurn, nextReq.Resume, nextReq.ResumePrompt)
	}
	nextSession, err := ReadSessionID(RunDir(f.root, nextReq.RunID))
	if err != nil || nextSession == "" {
		t.Fatalf("next session = %q, err=%v", nextSession, err)
	}
	if nextSession == firstSession {
		t.Fatalf("restarted read-only step reused session %q, want a new session", nextSession)
	}
	briefBytes, err := os.ReadFile(filepath.Join(RunDir(f.root, nextReq.RunID), BriefFile))
	if err != nil {
		t.Fatalf("read restarted brief: %v", err)
	}
	brief := string(briefBytes)
	if !strings.Contains(brief, "Classify delivery from the item's words and repository.") {
		t.Fatalf("restarted brief missing step task: %s", brief)
	}
}

func TestClassifyStepWithoutDeliveryOrResultLineIsUnreadReport(t *testing.T) {
	assertClassifyUnreadRestart(t, "")
}

func TestClassifyStepWithBareStringDeliveryAndNoResultLineIsUnreadReport(t *testing.T) {
	// Valid JSON alone must not substitute for a missing footer. A bare string
	// should restart classify as unread, not trigger a plan-output refusal.
	assertClassifyUnreadRestart(t, `"repo"`)
}

func assertClassifyUnreadRestart(t *testing.T, deliveryJSON string) {
	t.Helper()
	f, l := classifyFixture(t)
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlanItem(t, l, "item-a")
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{p.decision}, base, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stage: len=%d err=%v", len(staged), err)
	}
	d := staged[0]
	if deliveryJSON != "" {
		outDir := nodeOutputsDir(f.root, d.RunRequest.RunID)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(outDir, deliveryOutput), deliveryJSON)
	}
	rec := run.Record{
		RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture",
		State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: code(0),
		StartedAt: "2026-12-01T00:00:00Z", FinishedAt: "2026-12-01T00:00:26Z",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

	if handled, err := l.settleNode(ctx, d, rec, "Thinking out loud without a result line.\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
	}
	restarted := pendingForTest(t, f, d.ItemID).Decision
	if !restarted.WorkflowRestart || !restarted.UnreadReportRestart || restarted.NodeIndex != 0 {
		t.Fatalf("expected unread-report restart at classify node, got %+v", restarted)
	}
}

func mustPlanItem(t *testing.T, l *Loop, itemID string) plannedApplication {
	t.Helper()
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == itemID {
			if p.decision.Action != ActionDispatch || p.decision.Workflow == nil {
				t.Fatalf("plan for %s = action=%s reason=%s workflow=%v, want dispatch with workflow", itemID, p.decision.Action, p.decision.Reason, p.decision.Workflow != nil)
			}
			return p
		}
	}
	t.Fatalf("missing plan for %s", itemID)
	return plannedApplication{}
}

// A node restarted for an unreadable report starts a new session even when its recovered
// backend has a resumable one: a write node is staged with no session turn and no resume
// prompt, and its session ID is minted anew rather than the prior run's.
func TestUnreadReportRestartStagesFreshSessionForWriteNode(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	transcript := filepath.Join(adapterDir, "session.jsonl")
	writeForkFile(t, transcript, "{}\n")
	request := run.Request{RunID: "next", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
		Command: []string{filepath.Join(adapterDir, "run-fixture"), "--backend", "fixture", "--model", "test"}}
	prior := run.Record{RunID: "unread", ItemID: request.ItemID, LaneID: request.LaneID, Backend: request.Backend, Route: request.Route(),
		State: run.StateExited, ExitCode: code(0), StartedAt: "2026-11-18T00:00:00Z", FinishedAt: "2026-11-18T00:00:01Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "transcript", Ref: transcript}}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, prior) })
	dir := RunDir(l.cfg.Root, prior.RunID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const session = "503f6d2a-32b9-48b6-a09a-fa476150913e"
	writeForkFile(t, filepath.Join(dir, SessionIDFile), session+"\n")

	req := request
	req.SessionTurn = false
	d := Decision{RunRequest: &req, InfrastructureFrom: prior.RunID, UnreadReportRestart: true}
	var spec StageSpec
	if err := l.stageInfrastructureSession(context.Background(), &d, &spec); err != nil {
		t.Fatal(err)
	}
	if req.SessionTurn || req.ResumePrompt != "" {
		t.Fatalf("write node restart resumes: SessionTurn=%v ResumePrompt=%q", req.SessionTurn, req.ResumePrompt)
	}
	if spec.SessionID != "" {
		t.Fatalf("write node restart pins session %q, want none", spec.SessionID)
	}
	minted, err := sessionIDFor(spec.SessionID)
	if err != nil || minted == "" || minted == session {
		t.Fatalf("minted session = %q, %v; want a new session ID", minted, err)
	}
}
