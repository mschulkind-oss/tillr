package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDesignConflictRoutesOntoItemBranchAndPreservesObjectorSession(t *testing.T) {
	runCase := func(t *testing.T, withConflictAnswerWorkflow bool, pauseKind string, nextActorBuild bool) {
		t.Helper()
		f := newRefusalLoopFixture(t, "item-a")
		docRel := "docs/design/item-a.md"
		docPath := filepath.Join(f.root, docRel)
		if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, docPath, "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** initial criterion\n")
		runGit(t, f.root, "add", docRel)
		runGit(t, f.root, "commit", "-qm", "docs: add item-a")
		base := runGit(t, f.root, "rev-parse", TrunkRef)

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET body_ref=? WHERE item_id='item-a'`, docRel+"#spec"); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE item_criteria SET text='initial criterion' WHERE item_id='item-a' AND criterion_id='c1'`)
			return err
		})

		adapterDir := t.TempDir()
		adapterPath := filepath.Join(adapterDir, "run-stub")
		writeForkFile(t, adapterPath, "#!/bin/sh\nexit 0\n")
		if err := os.Chmod(adapterPath, 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), pauseKind+"\n")
		writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")

		tplPath := filepath.Join(t.TempDir(), "brief-template.md")
		writeForkFile(t, tplPath, "item={{ITEM_ID}}\nbase={{BASE_SHA}}\ntarget={{TARGET}}\n{{SETTLED}}\n{{FACTS}}\n")
		stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: tplPath, Now: time.Now}
		policy := &Policy{
			Root:           f.root,
			DefaultBackend: "fixture",
			Backends: map[string]Backend{
				"fixture": {Adapter: adapterPath},
			},
			Seats: map[string]string{
				"build":  "fixture",
				"design": "fixture",
			},
		}
		if withConflictAnswerWorkflow {
			policy.Seats["review"] = "fixture"
			wfDir := filepath.Join(f.root, "config", "tillr", "workflows")
			if err := os.MkdirAll(wfDir, 0o755); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "workflows", "conflict-answer@v1.json"))
			if err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(wfDir, "conflict-answer@v1.json"), string(raw))
		}

		l := f.loop(t, &recordingSteps{}, stager)
		t.Cleanup(l.actors.WaitEarlyCuts)
		l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '{"index":{"documents":[{"path":"docs/design/item-a.md","questions":[]}]}}'`}
		l.questions = &VantageQuestions{Root: f.root, Command: l.cfg.QuestionsCmd}
		var reportBuf strings.Builder
		l.cfg.Report = &reportBuf
		l.cfg.ItemWorktrees = true
		l.cfg.Policy = policy
		l.cfg.WorkflowDefaults = map[string]string{"item": "single-worker@v1"}
		if !withConflictAnswerWorkflow {
			l.cfg.WorkflowDefaults["conflict-design"] = "single-worker@v1"
		}

		ctx := context.Background()
		// 1. Dispatch build worker, stage it, commit W_n on the item branch, and raise a design conflict.
		p1 := decisionFor(t, l, "item-a")
		if p1.decision.Action != ActionDispatch || p1.decision.LaneID != "item-a" {
			t.Fatalf("build dispatch = %+v", p1.decision)
		}
		ok, work1, err := l.applyPlan(ctx, p1, base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("applyPlan build: ok=%v err=%v", ok, err)
		}
		if staged, err := l.stageDispatches(ctx, []Decision{work1.Decision}, base, &LoopResult{}); err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches build: staged=%d err=%v report=%s", len(staged), err, reportBuf.String())
		}
		buildRunID := work1.Decision.RunRequest.RunID
		buildLaneDir := l.laneDirPath("item-a")
		objectorSession, err := ReadSessionID(buildLaneDir)
		if err != nil || objectorSession == "" {
			t.Fatalf("ReadSessionID(buildLaneDir) = %q, %v", objectorSession, err)
		}
		wt := l.laneTarget("item-a")
		if err := os.MkdirAll(filepath.Join(wt, "tools", "item-a"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(wt, "tools", "item-a", "code.go"), "package itema\n")
		runGit(t, wt, "add", "tools/item-a/code.go")
		runGit(t, wt, "commit", "-qm", "wip: partial worker work")
		wn := runGit(t, wt, "rev-parse", "HEAD")
		if wn == base {
			t.Fatal("worker commit did not advance HEAD")
		}

		report := "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: spec is ambiguous\nRESULT: blocked\n"
		if err := l.reportedBlock(ctx, work1.Decision, report); err != nil {
			t.Fatalf("reportedBlock: %v", err)
		}
		if stop := l.abandonFromBase(ctx, "item-a", buildRunID, wn, base, "reported RESULT: blocked"); stop != "" {
			t.Fatalf("abandonFromBase stop = %q", stop)
		}
		finishTestRun(t, f, l, work1.Decision, buildRunID, "item-a", "item-a", "fixture")

		// Criterion 1: ObjectorHeadSHA pinned, branch and session-id kept intact.
		c, ok := conflictOf(t, f, "item-a")
		if !ok || c.Status != "raised" || c.WaitingOn != "design" {
			t.Fatalf("conflict = %+v (ok=%v)", c, ok)
		}
		if c.ObjectorHeadSHA != wn || c.LastTakeInSHA != base || c.ObjectorSessionID != objectorSession || c.ObjectorBackend != "fixture" {
			t.Fatalf("lineage fields = %+v, want ObjectorHeadSHA=%s LastTakeInSHA=%s ObjectorSessionID=%s", c, wn, base, objectorSession)
		}
		if gotHead := runGit(t, wt, "rev-parse", "HEAD"); gotHead != wn {
			t.Fatalf("item branch HEAD after abandonFromBase = %s, want %s (kept intact)", gotHead, wn)
		}
		if gotSess, err := ReadSessionID(buildLaneDir); err != nil || gotSess != objectorSession {
			t.Fatalf("lane session-id after abandonFromBase = %q (%v), want %q", gotSess, err, objectorSession)
		}

		// 2. Stage conflict-design (single-turn or conflict-answer@v1).
		p2 := decisionFor(t, l, "item-a")
		if p2.decision.Action != ActionDispatch || p2.decision.Seat != "design" || p2.decision.BlockConflict == nil {
			t.Fatalf("design dispatch = %+v", p2.decision)
		}
		if withConflictAnswerWorkflow && (p2.decision.Workflow == nil || p2.decision.Workflow.Name != "conflict-answer") {
			t.Fatalf("expected conflict-answer workflow, got %+v", p2.decision.Workflow)
		}
		ok, work2, err := l.applyPlan(ctx, p2, base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("applyPlan design: ok=%v err=%v", ok, err)
		}
		if staged, err := l.stageDispatches(ctx, []Decision{work2.Decision}, base, &LoopResult{}); err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches design: staged=%d err=%v report=%s", len(staged), err, reportBuf.String())
		}
		designRunID := work2.Decision.RunRequest.RunID

		// Criterion 2: checked out W_n, separate designer session, early-landing instruction in brief.
		if gotHead := runGit(t, wt, "rev-parse", "HEAD"); gotHead != wn {
			t.Fatalf("conflict-design checkout HEAD = %s, want W_n %s", gotHead, wn)
		}
		designerSession, err := ReadSessionID(RunDir(f.root, designRunID))
		if err != nil || designerSession == "" || designerSession == objectorSession {
			t.Fatalf("designer session = %q (%v), want distinct from objector %q", designerSession, err, objectorSession)
		}
		briefBytes, err := os.ReadFile(filepath.Join(buildLaneDir, BriefFile))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(briefBytes), "land on the trunk ahead of the item's code") {
			t.Fatalf("design brief missing early-landing instruction:\n%s", string(briefBytes))
		}

		var expectedResumeHead string
		if nextActorBuild {
			// Answer via NEXT-ACTOR: build at W_n without committing.
			if err := l.reportedBlock(ctx, work2.Decision, "Proceed as written.\nNEXT-ACTOR: build\nRESULT: blocked\n"); err != nil {
				t.Fatalf("reportedBlock NEXT-ACTOR build: %v", err)
			}
			expectedResumeHead = wn
			finishTestRun(t, f, l, work2.Decision, designRunID, "item-a", "item-a", "fixture")
		} else {
			// Designer commits D_1 atop W_n.
			writeForkFile(t, filepath.Join(wt, docRel), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified criterion\n")
			runGit(t, wt, "add", docRel)
			runGit(t, wt, "commit", "-qm", "docs: clarify item-a")
			d1 := runGit(t, wt, "rev-parse", "HEAD")
			expectedResumeHead = d1

			cand := Candidate{
				ItemID:        "item-a",
				LaneID:        "item-a",
				RunID:         designRunID,
				Worktree:      wt,
				BaseSHA:       base,
				HeadSHA:       d1,
				BlockConflict: work2.Decision.BlockConflict,
			}
			var result LoopResult
			stop, landed, err := l.verify(ctx, &cand, &result, nil)
			if err != nil || stop != "" || !landed {
				t.Fatalf("verify branch design answer: stop=%q landed=%v err=%v", stop, landed, err)
			}
			l.actors.WaitEarlyCuts()
			finishTestRun(t, f, l, work2.Decision, designRunID, "item-a", "item-a", "fixture")
			if trunkTip := runGit(t, f.root, "rev-parse", TrunkRef); trunkTip != base {
				t.Fatalf("trunk moved to %s, want %s (D_1 stays on branch in el3)", trunkTip, base)
			}
			cAfter, ok := conflictOf(t, f, "item-a")
			if !ok || cAfter.Status != "answered" || cAfter.WaitingOn != "build" || cAfter.DesignBranchHeadSHA != d1 {
				t.Fatalf("conflict after D_1 = %+v", cAfter)
			}
		}

		// 3. Plan and stage resumed build run.
		p3 := decisionFor(t, l, "item-a")
		if p3.decision.Action != ActionDispatch || p3.decision.ConflictID == "" {
			t.Fatalf("build resume dispatch = %+v", p3.decision)
		}
		if pauseKind == run.PauseAtGap {
			if !p3.decision.RunRequest.SessionTurn {
				t.Fatalf("expected SessionTurn=true for resumable objector, got %+v", p3.decision.RunRequest)
			}
		} else {
			if p3.decision.RunRequest.SessionTurn {
				t.Fatalf("expected SessionTurn=false for cannot-resume, got %+v", p3.decision.RunRequest)
			}
		}

		ok, work3, err := l.applyPlan(ctx, p3, base, l.cfg.Now())
		if err != nil || !ok {
			var declined []string
			fixtureRead(t, f, func(r *store.Reader) error {
				rows, qerr := r.Query(`SELECT payload FROM events WHERE kind = 'drain.dispatch-declined' ORDER BY seq DESC LIMIT 3`)
				if qerr != nil {
					return qerr
				}
				defer rows.Close()
				for rows.Next() {
					var p string
					if err := rows.Scan(&p); err == nil {
						declined = append(declined, p)
					}
				}
				return nil
			})
			cFail, _ := conflictOf(t, f, "item-a")
			t.Fatalf("applyPlan resumed build: ok=%v err=%v conflict=%+v declined=%v report=%s", ok, err, cFail, declined, reportBuf.String())
		}
		if staged, err := l.stageDispatches(ctx, []Decision{work3.Decision}, base, &LoopResult{}); err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches resumed build: staged=%d err=%v report=%s", len(staged), err, reportBuf.String())
		}
		gotSess, err := ReadSessionID(buildLaneDir)
		if err != nil {
			t.Fatal(err)
		}
		if pauseKind == run.PauseAtGap && gotSess != objectorSession {
			t.Fatalf("restored lane session-id = %q, want %q", gotSess, objectorSession)
		}
		if pauseKind == run.PauseCannotResume && gotSess == objectorSession {
			t.Fatalf("cannot-resume reused old session-id %q", gotSess)
		}
		if gotHead := runGit(t, wt, "rev-parse", "HEAD"); gotHead != expectedResumeHead {
			t.Fatalf("resumed build HEAD = %s, want %s", gotHead, expectedResumeHead)
		}
		// W_n is preserved as an ancestor of HEAD.
		runGit(t, wt, "merge-base", "--is-ancestor", wn, "HEAD")
		// LastTakeInSHA is kept as the item's base.
		itemBaseRaw, err := os.ReadFile(filepath.Join(buildLaneDir, ItemBaseSHAFile))
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(itemBaseRaw)) != base {
			t.Fatalf("item_base_sha = %q, want %q", strings.TrimSpace(string(itemBaseRaw)), base)
		}
		_ = work3
	}

	t.Run("single-turn/resumable-D1", func(t *testing.T) {
		runCase(t, false, run.PauseAtGap, false)
	})
	t.Run("conflict-answer/resumable-D1", func(t *testing.T) {
		runCase(t, true, run.PauseAtGap, false)
	})
	t.Run("single-turn/cannot-resume-D1", func(t *testing.T) {
		runCase(t, false, run.PauseCannotResume, false)
	})
	t.Run("conflict-answer/next-actor-build-at-Wn", func(t *testing.T) {
		runCase(t, true, run.PauseAtGap, true)
	})
}

func finishTestRun(t *testing.T, f refusalLoopFixture, l *Loop, d Decision, runID, itemID, laneID, backend string) {
	t.Helper()
	at := time.Date(2026, 11, 15, 0, 1, 0, 0, time.UTC)
	rec := run.Record{
		RunID:      runID,
		ItemID:     itemID,
		LaneID:     laneID,
		Backend:    backend,
		State:      run.StateExited,
		ExitCode:   countPtr(0),
		StartedAt:  at.Format(time.RFC3339),
		FinishedAt: at.Format(time.RFC3339),
		EndCause:   run.EndNormalExit,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, laneID)
		return err
	})
	if err := l.markExamined(context.Background(), d); err != nil {
		t.Fatalf("markExamined: %v", err)
	}
}
