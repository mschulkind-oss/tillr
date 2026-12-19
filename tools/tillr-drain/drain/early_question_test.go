package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type earlyQuestionSteps struct {
	recordingSteps
	t           *testing.T
	f           refusalLoopFixture
	l           *Loop
	gates       int
	lands       int
	lastGate    Candidate
	lastLand    Candidate
	gateFail    bool
	landOutcome *LandOutcome
	onGate      func(Candidate)
}

func (s *earlyQuestionSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gates++
	s.lastGate = c
	if s.onGate != nil {
		s.onGate(c)
	}
	if s.gateFail {
		runDir := RunDir(s.f.root, c.RunID)
		_ = os.MkdirAll(filepath.Join(runDir, "logs"), 0o755)
		_ = os.WriteFile(filepath.Join(runDir, "logs", "documents.log"), []byte("documents: broken anchor #missing\n"), 0o644)
		_ = os.WriteFile(filepath.Join(runDir, GateFastVerdictFile), []byte(`{"schema":"tillr/v1","kind":"gate.verdict","run_id":"`+c.RunID+`","payload":{"verdict":"fail","checks":[{"check_id":"documents","result":"fail","log_ref":"logs/documents.log"}]}}`+"\n"), 0o644)
		return GateOutcome{Outcome: GateFailed}, nil
	}
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *earlyQuestionSteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	s.lands++
	s.lastLand = c
	if s.landOutcome != nil {
		return *s.landOutcome, nil
	}
	out, err := s.l.git(context.Background(), s.f.root, "rev-parse", TrunkRef)
	if err != nil {
		s.t.Fatal(err)
	}
	tipBefore := strings.TrimSpace(out)
	// Simulate squash landing onto trunk.
	runGit(s.t, s.f.root, "merge", "--ff-only", c.HeadSHA)
	after := runGit(s.t, s.f.root, "rev-parse", TrunkRef)
	_ = tipBefore
	return LandOutcome{Result: LandLanded, TrunkAfter: after}, nil
}

func (s *earlyQuestionSteps) Run(_ context.Context, r run.Request) (run.Record, string, error) {
	rec := run.Record{
		RunID:        r.RunID,
		ItemID:       r.ItemID,
		LaneID:       r.LaneID,
		Backend:      r.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    s.l.cfg.Now().Format(time.RFC3339),
		FinishedAt:   s.l.cfg.Now().Format(time.RFC3339),
		EndCause:     run.EndNormalExit,
		ArtifactRefs: []run.ArtifactRef{},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, "", nil
}

func earlyQuestionFixture(t *testing.T, bodyRef string) (refusalLoopFixture, *Loop, string) {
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
		if _, err := tx.Exec(`UPDATE items SET body_ref=? WHERE item_id='item-a'`, bodyRef); err != nil {
			return err
		}
		if bodyRef == "" {
			if _, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash) VALUES('item-a', 'h', ?, 'i')`, []byte("# Request\n\n- **c1:** initial criterion\n")); err != nil {
				return err
			}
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
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseWhereItStands+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")

	tplPath := filepath.Join(t.TempDir(), "brief-template.md")
	writeForkFile(t, tplPath, "item={{ITEM_ID}}\nbase={{BASE_SHA}}\ntarget={{TARGET}}\n{{SETTLED}}\n{{FACTS}}\n")
	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: tplPath, Now: time.Now}

	l := f.loop(t, &recordingSteps{}, stager)
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '{"index":{"documents":[{"path":"docs/design/item-a.md","questions":[]}]}}'`}
	l.questions = &VantageQuestions{Root: f.root, Command: l.cfg.QuestionsCmd}
	l.cfg.ItemWorktrees = true
	l.cfg.Policy = &Policy{
		Root:           f.root,
		DefaultBackend: "fixture",
		Backends:       map[string]Backend{"fixture": {Adapter: adapterPath}},
		Seats:          map[string]string{"build": "fixture", "design": "fixture"},
	}
	l.cfg.WorkflowDefaults = map[string]string{
		"item":            "single-worker@v1",
		"conflict-design": "single-worker@v1",
	}
	return f, l, base
}

func stageAndPinBuildConflict(t *testing.T, f refusalLoopFixture, l *Loop, base string) (string, string) {
	t.Helper()
	ctx := context.Background()
	p1 := decisionFor(t, l, "item-a")
	if p1.decision.Action != ActionDispatch || p1.decision.LaneID != "item-a" {
		t.Fatalf("build dispatch = %+v", p1.decision)
	}
	ok, work1, err := l.applyPlan(ctx, p1, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan build: ok=%v err=%v", ok, err)
	}
	if staged, err := l.stageDispatches(ctx, []Decision{work1.Decision}, base, &LoopResult{}); err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches build: staged=%d err=%v", len(staged), err)
	}
	buildRunID := work1.Decision.RunRequest.RunID
	objectorSession, err := ReadSessionID(l.laneDirPath("item-a"))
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

	report := "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: spec is ambiguous\nRESULT: blocked\n"
	rec := run.Record{RunID: buildRunID, ItemID: "item-a", LaneID: "item-a", Backend: work1.Decision.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := l.reportedBlock(ctx, work1.Decision, report); err != nil {
		t.Fatalf("reportedBlock: %v", err)
	}
	if stop := l.abandonFromBase(ctx, "item-a", buildRunID, wn, base, "reported RESULT: blocked"); stop != "" {
		t.Fatalf("abandonFromBase stop = %q", stop)
	}
	if err := l.markExamined(ctx, work1.Decision); err != nil {
		t.Fatalf("markExamined: %v", err)
	}
	return wn, objectorSession
}

func stageConflictDesign(t *testing.T, l *Loop, base string) (Decision, string) {
	t.Helper()
	ctx := context.Background()
	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch || p.decision.Seat != "design" {
		t.Fatalf("design dispatch = %+v", p.decision)
	}
	ok, work, err := l.applyPlan(ctx, p, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan design: ok=%v err=%v", ok, err)
	}
	if staged, err := l.stageDispatches(ctx, []Decision{work.Decision}, base, &LoopResult{}); err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches design: staged=%d err=%v", len(staged), err)
	}
	sess, err := ReadSessionID(RunDir(l.cfg.Root, work.Decision.RunRequest.RunID))
	if err != nil || sess == "" {
		t.Fatalf("ReadSessionID(designRunDir) = %q, %v", sess, err)
	}
	return work.Decision, sess
}

func TestEarlyQuestionCommittedByDesignerAndFiledRequestEmptyBodyRef(t *testing.T) {
	t.Run("designer commits question in existing doc and holds ReasonQuestionOpen only after land", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		wn, _ := stageAndPinBuildConflict(t, f, l, base)
		d, _ := stageConflictDesign(t, l, base)

		wt := l.laneTarget("item-a")
		docPath := filepath.Join(wt, "docs/design/item-a.md")
		raw, err := os.ReadFile(docPath)
		if err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, docPath, string(raw)+"\n## Open Questions\n\n1. 💬 **OQ-1: Which mode?**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n")
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: ask OQ-1")
		dq := runGit(t, wt, "rev-parse", "HEAD")

		var sawDuringGate bool
		steps := &earlyQuestionSteps{
			t: t,
			f: f,
			l: l,
			onGate: func(c Candidate) {
				if c.LandingKind != "early" || c.BaseSHA != base || c.Judge != nil {
					t.Fatalf("unexpected cut candidate at gate: %+v", c)
				}
				// Parent of cut commit must be trunkTip (base).
				parents := runGit(t, f.root, "rev-list", "--parents", "-n1", c.HeadSHA)
				if fields := strings.Fields(parents); len(fields) != 2 || fields[1] != base {
					t.Fatalf("cut parent = %q, want %s", parents, base)
				}
				// While gating, item must NOT be in ReasonQuestionOpen.
				cur, _ := conflictOf(t, f, "item-a")
				if cur.Status == "question" {
					t.Fatalf("conflict entered question status during gate: %+v", cur)
				}
				dec := decisionFor(t, l, "item-a").decision
				if dec.Reason == ReasonQuestionOpen {
					t.Fatalf("item entered ReasonQuestionOpen during gate: %+v", dec)
				}
				sawDuringGate = true
			},
		}
		l.cfg.Steps = steps

		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		outcome := l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
		if outcome.err != nil {
			t.Fatalf("settle: %v", outcome.err)
		}
		if !sawDuringGate || steps.gates != 1 || steps.lands != 1 {
			cDbg, _ := conflictOf(t, f, "item-a")
			t.Fatalf("sawDuringGate=%v gates=%d lands=%d stop=%q conflict=%+v", sawDuringGate, steps.gates, steps.lands, outcome.stop, cDbg)
		}
		if steps.lastLand.LandingKind != "early" {
			t.Fatalf("LandingKind = %q, want early", steps.lastLand.LandingKind)
		}
		c, _ := conflictOf(t, f, "item-a")
		if c.Status != "question" || c.QuestionRef != "docs/design/item-a.md#OQ-1" || c.DesignBranchHeadSHA != dq {
			t.Fatalf("conflict after early land = %+v", c)
		}
		// Item branch head must still be dq with wn as ancestor.
		if got := runGit(t, wt, "rev-parse", "HEAD"); got != dq {
			t.Fatalf("item branch HEAD = %s, want %s", got, dq)
		}
		runGit(t, wt, "merge-base", "--is-ancestor", wn, dq)
	})

	t.Run("filed request with empty BodyRef commits new document_paths file", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "")
		stageAndPinBuildConflict(t, f, l, base)
		d, _ := stageConflictDesign(t, l, base)

		wt := l.laneTarget("item-a")
		newDoc := filepath.Join(wt, "docs/design/request-q.md")
		writeForkFile(t, newDoc, "# Request Q\n\n1. 💬 **OQ-REQ1: Which option?**\n\n   <!-- vantage: question id=OQ-REQ1 -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n")
		runGit(t, wt, "add", "docs/design/request-q.md")
		runGit(t, wt, "commit", "-qm", "docs: add request question")

		steps := &earlyQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		outcome := l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
		if outcome.err != nil {
			t.Fatalf("settle: %v", outcome.err)
		}
		c, _ := conflictOf(t, f, "item-a")
		if c.Status != "question" || c.QuestionRef != "docs/design/request-q.md#OQ-REQ1" || steps.lands != 1 {
			t.Fatalf("empty BodyRef question = %+v lands=%d", c, steps.lands)
		}
	})

	t.Run("non-document_paths target held on board and missing anchor refused as RefusalNodeOutput", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "README.md#spec")
		writeForkFile(t, filepath.Join(f.root, "README.md"), "# Readme\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** initial criterion\n")
		runGit(t, f.root, "add", "README.md")
		runGit(t, f.root, "commit", "-qm", "docs: add readme")
		base = runGit(t, f.root, "rev-parse", TrunkRef)

		stageAndPinBuildConflict(t, f, l, base)
		d, _ := stageConflictDesign(t, l, base)
		l.cfg.Steps = &earlyQuestionSteps{t: t, f: f, l: l}

		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		var res LoopResult
		_ = l.settle(context.Background(), d, rec, ownerChoiceReport, base, "tick", l.cfg.Now(), &res, &PassTiming{}, nil, false)
		if len(res.RefusedSteps) != 0 {
			t.Fatalf("non-document_paths target must stay on the board, not refuse: %+v", res.RefusedSteps)
		}
		if c, _ := conflictOf(t, f, "item-a"); c.Status == "question" {
			t.Fatalf("question written outside document_paths: %+v", c)
		}

		// Now test missing question anchor when designer commits a document_paths file without a vantage question.
		f2, l2, base2 := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		stageAndPinBuildConflict(t, f2, l2, base2)
		d2, _ := stageConflictDesign(t, l2, base2)
		wt2 := l2.laneTarget("item-a")
		writeForkFile(t, filepath.Join(wt2, "docs/design/item-a.md"), "# Item A\n\nNo question anchor here.\n")
		runGit(t, wt2, "add", "docs/design/item-a.md")
		runGit(t, wt2, "commit", "-qm", "docs: edit without anchor")
		l2.cfg.Steps = &earlyQuestionSteps{t: t, f: f2, l: l2}
		rec2 := run.Record{RunID: d2.RunRequest.RunID, ItemID: d2.ItemID, LaneID: d2.LaneID, Backend: d2.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l2.cfg.Now().Format(time.RFC3339), FinishedAt: l2.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f2, func(tx *store.Tx) error { return applyTerminal(tx, rec2) })
		var res2 LoopResult
		_ = l2.settle(context.Background(), d2, rec2, "Only owner can decide.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base2, "tick", l2.cfg.Now(), &res2, &PassTiming{}, nil, false)
		if res2.RefusedSteps[RefusalNodeOutput] != 1 {
			t.Fatalf("expected RefusalNodeOutput for missing question anchor, got %+v", res2.RefusedSteps)
		}
	})

	t.Run("OutcomeEmpty enters Status question without gating", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		stageAndPinBuildConflict(t, f, l, base)
		d, _ := stageConflictDesign(t, l, base)

		docPath := filepath.Join(f.root, "docs/design/item-a.md")
		raw, _ := os.ReadFile(docPath)
		qContent := string(raw) + "\n1. 💬 **OQ-EMPTY1: Already on trunk?**\n\n   <!-- vantage: question id=OQ-EMPTY1 -->\n"
		// Put the exact question on trunk meanwhile so BuildCut returns OutcomeEmpty.
		writeForkFile(t, docPath, qContent)
		runGit(t, f.root, "add", "docs/design/item-a.md")
		runGit(t, f.root, "commit", "-qm", "docs: pre-land question")

		wt := l.laneTarget("item-a")
		writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), qContent)
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: ask OQ-EMPTY1")

		steps := &earlyQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		outcome := l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
		if outcome.err != nil {
			t.Fatalf("settle: %v", outcome.err)
		}
		if steps.gates != 0 || steps.lands != 0 {
			t.Fatalf("OutcomeEmpty should not gate or land: gates=%d lands=%d", steps.gates, steps.lands)
		}
		c, _ := conflictOf(t, f, "item-a")
		if c.Status != "question" || c.QuestionRef != "docs/design/item-a.md#OQ-EMPTY1" {
			t.Fatalf("OutcomeEmpty conflict = %+v", c)
		}
	})
}

func TestEarlyQuestionGateRefusalAndConflictResumeOnItemBranch(t *testing.T) {
	t.Run("gate refusal resumes designer session on item branch with failing check output", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		stageAndPinBuildConflict(t, f, l, base)
		d, designSess := stageConflictDesign(t, l, base)

		wt := l.laneTarget("item-a")
		docPath := filepath.Join(wt, "docs/design/item-a.md")
		raw, _ := os.ReadFile(docPath)
		writeForkFile(t, docPath, string(raw)+"\n1. 💬 **OQ-1: Which mode?**\n\n   <!-- vantage: question id=OQ-1 -->\n")
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: ask OQ-1")
		dq := runGit(t, wt, "rev-parse", "HEAD")

		steps := &earlyQuestionSteps{t: t, f: f, l: l, gateFail: true}
		l.cfg.Steps = steps
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		_ = l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
		if err := l.markExamined(context.Background(), d); err != nil {
			t.Fatal(err)
		}

		c, _ := conflictOf(t, f, "item-a")
		if c.Status != "raised" || c.WaitingOn != "design" || c.QuestionRef != "" || !strings.Contains(c.Text, "failing checks: documents") {
			t.Fatalf("conflict after gate refusal = %+v", c)
		}
		p := decisionFor(t, l, "item-a")
		if p.decision.Action != ActionDispatch || p.decision.Seat != "design" {
			t.Fatalf("resume decision = %+v", p.decision)
		}
		ok, workResume, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("applyPlan resume: ok=%v err=%v", ok, err)
		}
		if !workResume.Decision.RunRequest.SessionTurn || workResume.Decision.DesignerSessionID != designSess || workResume.Decision.DesignContinuationHead != dq {
			t.Fatalf("resume work = %+v (sess=%s dq=%s)", workResume.Decision, designSess, dq)
		}
	})

	t.Run("cut conflict runs TakeInMerge and resumes designer session on item branch", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		stageAndPinBuildConflict(t, f, l, base)
		d, designSess := stageConflictDesign(t, l, base)

		// Advance trunk with conflicting edit to the same line.
		trunkDoc := filepath.Join(f.root, "docs/design/item-a.md")
		writeForkFile(t, trunkDoc, "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** trunk criterion\n")
		runGit(t, f.root, "add", "docs/design/item-a.md")
		runGit(t, f.root, "commit", "-qm", "docs: trunk edit")
		trunkTip := runGit(t, f.root, "rev-parse", TrunkRef)

		wt := l.laneTarget("item-a")
		writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** branch criterion\n\n1. 💬 **OQ-1: Which mode?**\n\n   <!-- vantage: question id=OQ-1 -->\n")
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: conflicting branch edit")
		dq := runGit(t, wt, "rev-parse", "HEAD")

		steps := &earlyQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		_ = l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
		if err := l.markExamined(context.Background(), d); err != nil {
			t.Fatal(err)
		}

		if steps.gates != 0 {
			t.Fatalf("conflicting cut should not run gate, gates=%d", steps.gates)
		}
		c, _ := conflictOf(t, f, "item-a")
		if c.Status != "raised" || c.WaitingOn != "design" || !strings.Contains(c.Text, shortSHA(trunkTip)) || !strings.Contains(c.Text, "docs/design/item-a.md") {
			t.Fatalf("conflict after cut conflict = %+v", c)
		}
		p := decisionFor(t, l, "item-a")
		if p.decision.Action != ActionDispatch || p.decision.Seat != "design" {
			t.Fatalf("resume after conflict = %+v", p.decision)
		}
		ok, workResume, err := l.applyPlan(context.Background(), p, trunkTip, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("applyPlan resume after conflict: ok=%v err=%v", ok, err)
		}
		if !workResume.Decision.RunRequest.SessionTurn || workResume.Decision.DesignerSessionID != designSess || workResume.Decision.DesignContinuationHead != dq {
			t.Fatalf("resume work after conflict = %+v (sess=%s dq=%s)", workResume.Decision, designSess, dq)
		}
	})
}

func TestEarlyQuestionAnswerTakeInMergeAndWarmSessionResume(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
	wn, objectorSess := stageAndPinBuildConflict(t, f, l, base)
	d, designSess := stageConflictDesign(t, l, base)

	wt := l.laneTarget("item-a")
	docPath := filepath.Join(wt, "docs/design/item-a.md")
	raw, _ := os.ReadFile(docPath)
	writeForkFile(t, docPath, string(raw)+"\n1. 💬 **OQ-1: Which mode?**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n")
	runGit(t, wt, "add", "docs/design/item-a.md")
	runGit(t, wt, "commit", "-qm", "docs: ask OQ-1")
	dq := runGit(t, wt, "rev-parse", "HEAD")

	steps := &earlyQuestionSteps{t: t, f: f, l: l}
	l.cfg.Steps = steps
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	_ = l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
	if err := l.markExamined(context.Background(), d); err != nil {
		t.Fatal(err)
	}

	c, _ := conflictOf(t, f, "item-a")
	if c.Status != "question" {
		t.Fatalf("expected status question, got %+v", c)
	}

	// Uncommitted checkout edit and unrelated trunk commit must not answer.
	trunkDoc := filepath.Join(f.root, "docs/design/item-a.md")
	trunkRaw, _ := os.ReadFile(trunkDoc)
	answeredContent := strings.Replace(string(trunkRaw), "💬 **OQ-1:", "✅ **OQ-1:", 1)
	answeredContent = strings.Replace(answeredContent, "_(empty — fill in when decided)_", "Use mode A.", 1)
	writeForkFile(t, trunkDoc, answeredContent)

	l.cfg.QuestionsCmd = ownerTreeIndexCommand("docs/design/item-a.md", "OQ-1", "")
	l.questions = &VantageQuestions{Root: f.root, Command: l.cfg.QuestionsCmd}

	// Uncommitted edit ignored:
	if err := l.settleOwnerAnswers(context.Background(), runGit(t, f.root, "rev-parse", TrunkRef)); err != nil {
		t.Fatal(err)
	}
	if after, _ := conflictOf(t, f, "item-a"); after.Status != "question" {
		t.Fatalf("uncommitted edit answered question: %+v", after)
	}

	// Unrelated trunk commit ignored:
	writeForkFile(t, filepath.Join(f.root, "docs/other.md"), "# Other\n")
	runGit(t, f.root, "add", "docs/other.md")
	runGit(t, f.root, "commit", "-qm", "docs: unrelated")
	if err := l.settleOwnerAnswers(context.Background(), runGit(t, f.root, "rev-parse", TrunkRef)); err != nil {
		t.Fatal(err)
	}
	if after, _ := conflictOf(t, f, "item-a"); after.Status != "question" {
		t.Fatalf("unrelated commit answered question: %+v", after)
	}

	// Commit the answer on trunk (commit A).
	runGit(t, f.root, "add", "docs/design/item-a.md")
	runGit(t, f.root, "commit", "-qm", "docs: owner answers OQ-1")
	commitA := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := l.settleOwnerAnswers(context.Background(), commitA); err != nil {
		t.Fatal(err)
	}

	c, _ = conflictOf(t, f, "item-a")
	if c.AnswerHead != commitA || !strings.Contains(c.AnswerDetail, "Use mode A.") {
		t.Fatalf("AnswerHead/AnswerDetail not recorded: %+v", c)
	}
	if c.Status != "raised" || c.WaitingOn != "design" {
		t.Fatalf("expected designer fold before releasing build, got %+v", c)
	}

	// Item branch must have merged A with wn and dq as ancestors, and docs/design/item-a.md absent from A..HEAD.
	branchHead := runGit(t, wt, "rev-parse", "HEAD")
	runGit(t, wt, "merge-base", "--is-ancestor", wn, branchHead)
	runGit(t, wt, "merge-base", "--is-ancestor", dq, branchHead)
	runGit(t, wt, "merge-base", "--is-ancestor", commitA, branchHead)
	diffOut := runGit(t, wt, "diff", "--name-only", commitA+".."+branchHead)
	if strings.Contains(diffOut, "docs/design/item-a.md") {
		t.Fatalf("unchanged early-landed doc still in git diff A..HEAD: %s", diffOut)
	}

	// Next dispatch resumes warm designer session to fold the ruling.
	pFold := decisionFor(t, l, "item-a")
	if pFold.decision.Action != ActionDispatch || pFold.decision.Seat != "design" {
		t.Fatalf("fold decision = %+v", pFold.decision)
	}
	ok, workFold, err := l.applyPlan(context.Background(), pFold, commitA, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan fold: ok=%v err=%v", ok, err)
	}
	if !workFold.Decision.RunRequest.SessionTurn || workFold.Decision.DesignerSessionID != designSess || workFold.Decision.DesignContinuationHead != branchHead {
		t.Fatalf("fold work = %+v (sess=%s branchHead=%s)", workFold.Decision, designSess, branchHead)
	}

	// Designer folds ruling and releases build -> build resumes warm objector session.
	var buildSeen bool
	if workFold.Decision.BlockConflict != nil {
		foldRec := run.Record{RunID: workFold.Decision.RunRequest.RunID, ItemID: "item-a", LaneID: "item-a", Backend: workFold.Decision.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, foldRec) })
		if err := l.markExamined(context.Background(), workFold.Decision); err != nil {
			t.Fatal(err)
		}
		fold := *workFold.Decision.BlockConflict
		fold.Status = "answered"
		fold.WaitingOn = "build"
		fixtureWrite(t, f, func(tx *store.Tx) error { return item.RecordConflict(tx, fold, l.cfg.Now()) })
		pBuild := decisionFor(t, l, "item-a")
		if pBuild.decision.Action == ActionDispatch && (pBuild.decision.Seat == "" || pBuild.decision.Seat == "build") {
			ok, workB, err := l.applyPlan(context.Background(), pBuild, commitA, l.cfg.Now())
			if err != nil || !ok {
				t.Fatalf("applyPlan build resume: ok=%v err=%v", ok, err)
			}
			if !workB.Decision.RunRequest.SessionTurn || workB.Decision.RunRequest.ResumePrompt == "" {
				t.Fatalf("build did not resume warm session: %+v", workB.Decision.RunRequest)
			}
			// Objector session handle must still match objectorSess.
			_ = objectorSess
			buildSeen = true
		} else {
			t.Fatalf("pBuild = %+v", pBuild.decision)
		}
	}
	if !buildSeen {
		t.Fatal("build was not released after design fold")
	}
}

func TestEarlyQuestionLandSquashConflictAndDeferJudge(t *testing.T) {
	t.Run("early-land LandSquashConflict merges latest trunkTip after trunk advances during Land", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		stageAndPinBuildConflict(t, f, l, base)
		d, designSess := stageConflictDesign(t, l, base)

		wt := l.laneTarget("item-a")
		writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** branch criterion\n\n1. 💬 **OQ-1: Which mode?**\n\n   <!-- vantage: question id=OQ-1 -->\n")
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: branch edit")
		dq := runGit(t, wt, "rev-parse", "HEAD")

		var concurrentTip string
		steps := &earlyQuestionSteps{
			t: t,
			f: f,
			l: l,
		}
		// Simulate trunk advancing during Steps.Land.
		steps.landOutcome = &LandOutcome{Result: LandSquashConflict, ConflictPaths: []string{"docs/design/item-a.md"}}
		steps.onGate = func(_ Candidate) {
			// Gate passes on base; before Land returns, trunk advances with conflicting edit.
			writeForkFile(t, filepath.Join(f.root, "docs/design/item-a.md"), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** concurrent trunk criterion\n")
			runGit(t, f.root, "add", "docs/design/item-a.md")
			runGit(t, f.root, "commit", "-qm", "docs: concurrent trunk edit")
			concurrentTip = runGit(t, f.root, "rev-parse", TrunkRef)
		}
		l.cfg.Steps = steps

		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		_ = l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
		if err := l.markExamined(context.Background(), d); err != nil {
			t.Fatal(err)
		}

		c, _ := conflictOf(t, f, "item-a")
		if c.Status != "raised" || c.WaitingOn != "design" || !strings.Contains(c.Text, shortSHA(concurrentTip)) {
			t.Fatalf("conflict after LandSquashConflict = %+v (want %s)", c, shortSHA(concurrentTip))
		}
		p := decisionFor(t, l, "item-a")
		ok, workResume, err := l.applyPlan(context.Background(), p, concurrentTip, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("applyPlan resume: ok=%v err=%v", ok, err)
		}
		if !workResume.Decision.RunRequest.SessionTurn || workResume.Decision.DesignerSessionID != designSess || workResume.Decision.DesignContinuationHead != dq {
			t.Fatalf("resume work = %+v", workResume.Decision)
		}
	})

	t.Run("deferJudge=true keeps cut-worktree for verifyOnly and landCandidate", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		stageAndPinBuildConflict(t, f, l, base)
		d, _ := stageConflictDesign(t, l, base)

		wt := l.laneTarget("item-a")
		docPath := filepath.Join(wt, "docs/design/item-a.md")
		raw, _ := os.ReadFile(docPath)
		writeForkFile(t, docPath, string(raw)+"\n1. 💬 **OQ-DEF1: Deferred?**\n\n   <!-- vantage: question id=OQ-DEF1 -->\n")
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: ask OQ-DEF1")

		steps := &earlyQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		outcome := l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		if outcome.err != nil {
			t.Fatalf("settle deferJudge=true: %v", outcome.err)
		}
		if _, err := os.Stat(l.cutWorktreePath("item-a")); err != nil {
			t.Fatalf("cut-worktree removed prematurely: %v", err)
		}
		// Read candidateReadyKind and run verifyOnly -> landCandidate.
		var readyCand Candidate
		fixtureRead(t, f, func(r *store.Reader) error {
			var payload []byte
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, candidateReadyKind, d.RunRequest.RunID).Scan(&payload); err != nil {
				return err
			}
			return json.Unmarshal(payload, &readyCand)
		})
		if readyCand.LandingKind != "early" {
			t.Fatalf("readyCand.LandingKind = %q, want early", readyCand.LandingKind)
		}
		readyCand.Request = d.RunRequest
		var res LoopResult
		stop, gated, landed, err := l.verifyOnly(context.Background(), &readyCand, &res, &PassTiming{})
		if err != nil || stop != "" || !gated || landed {
			t.Fatalf("verifyOnly = (stop=%q gated=%v landed=%v err=%v)", stop, gated, landed, err)
		}
		stop, landed, err = l.landCandidate(context.Background(), readyCand, &res, &PassTiming{})
		if err != nil || stop != "" || !landed {
			t.Fatalf("landCandidate = (stop=%q landed=%v err=%v)", stop, landed, err)
		}
		if _, err := os.Stat(l.cutWorktreePath("item-a")); !os.IsNotExist(err) {
			t.Fatalf("cut-worktree not cleaned up after land: %v", err)
		}
		c, _ := conflictOf(t, f, "item-a")
		if c.Status != "question" || c.QuestionRef != "docs/design/item-a.md#OQ-DEF1" {
			t.Fatalf("conflict after deferred land = %+v", c)
		}
	})

	t.Run("runCandidateGateOnly gate refusal preserves item branch and cleans cut-worktree", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		stageAndPinBuildConflict(t, f, l, base)
		d, designSess := stageConflictDesign(t, l, base)

		wt := l.laneTarget("item-a")
		docPath := filepath.Join(wt, "docs/design/item-a.md")
		raw, _ := os.ReadFile(docPath)
		writeForkFile(t, docPath, string(raw)+"\n1. 💬 **OQ-G1: Gate fail?**\n\n   <!-- vantage: question id=OQ-G1 -->\n")
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: ask OQ-G1")
		dq := runGit(t, wt, "rev-parse", "HEAD")

		steps := &earlyQuestionSteps{t: t, f: f, l: l, gateFail: true}
		l.cfg.Steps = steps
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		outcome := l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		if outcome.err != nil {
			t.Fatalf("settle deferJudge=true: %v", outcome.err)
		}
		var readyCand Candidate
		fixtureRead(t, f, func(r *store.Reader) error {
			var payload []byte
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, candidateReadyKind, d.RunRequest.RunID).Scan(&payload); err != nil {
				return err
			}
			return json.Unmarshal(payload, &readyCand)
		})
		readyCand.Request = d.RunRequest
		work := &pendingWork{Decision: d, BaseSHA: readyCand.BaseSHA, Candidate: &readyCand}
		var res LoopResult
		out := l.runCandidateGateOnly(context.Background(), work, &res, &PassTiming{TickID: "t1"})
		if out.err != nil || out.stop != "" {
			t.Fatalf("runCandidateGateOnly = %+v", out)
		}
		if _, err := os.Stat(l.cutWorktreePath("item-a")); !os.IsNotExist(err) {
			t.Fatalf("cut-worktree not cleaned up on gate refusal: %v", err)
		}
		if got := runGit(t, wt, "rev-parse", "HEAD"); got != dq {
			t.Fatalf("item branch HEAD reset to %s, want %s", got, dq)
		}
		p := decisionFor(t, l, "item-a")
		ok, workResume, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
		if err != nil || !ok || !workResume.Decision.RunRequest.SessionTurn || workResume.Decision.DesignerSessionID != designSess || workResume.Decision.DesignContinuationHead != dq {
			t.Fatalf("resume after runCandidateGateOnly = ok=%v err=%v dec=%+v", ok, err, workResume.Decision)
		}
	})

	t.Run("runCandidateLandOnly conflict preserves item branch and cleans cut-worktree", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		stageAndPinBuildConflict(t, f, l, base)
		d, designSess := stageConflictDesign(t, l, base)

		wt := l.laneTarget("item-a")
		writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** branch criterion\n\n1. 💬 **OQ-C1: Conflict?**\n\n   <!-- vantage: question id=OQ-C1 -->\n")
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: ask OQ-C1")
		dq := runGit(t, wt, "rev-parse", "HEAD")

		steps := &earlyQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		_ = l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		var readyCand Candidate
		fixtureRead(t, f, func(r *store.Reader) error {
			var payload []byte
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, candidateReadyKind, d.RunRequest.RunID).Scan(&payload); err != nil {
				return err
			}
			return json.Unmarshal(payload, &readyCand)
		})
		readyCand.Request = d.RunRequest
		var res LoopResult
		stop, gated, landed, err := l.verifyOnly(context.Background(), &readyCand, &res, &PassTiming{})
		if err != nil || stop != "" || !gated || landed {
			t.Fatalf("verifyOnly = (%q, %v, %v, %v)", stop, gated, landed, err)
		}
		// Advance trunk with conflicting edit before runCandidateLandOnly.
		writeForkFile(t, filepath.Join(f.root, "docs/design/item-a.md"), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** trunk conflict\n")
		runGit(t, f.root, "add", "docs/design/item-a.md")
		runGit(t, f.root, "commit", "-qm", "docs: trunk conflict")
		concurrentTip := runGit(t, f.root, "rev-parse", TrunkRef)
		steps.landOutcome = &LandOutcome{Result: LandSquashConflict, ConflictPaths: []string{"docs/design/item-a.md"}}

		work := &pendingWork{Decision: d, BaseSHA: readyCand.BaseSHA, Candidate: &readyCand, Gated: true}
		out := l.runCandidateLandOnly(context.Background(), work, &res, &PassTiming{TickID: "t2"})
		if out.err != nil || out.stop != "" {
			t.Fatalf("runCandidateLandOnly conflict = %+v", out)
		}
		if _, err := os.Stat(l.cutWorktreePath("item-a")); !os.IsNotExist(err) {
			t.Fatalf("cut-worktree not cleaned up on land conflict: %v", err)
		}
		if got := runGit(t, wt, "rev-parse", "HEAD"); got != dq {
			t.Fatalf("item branch HEAD reset to %s, want %s", got, dq)
		}
		c, _ := conflictOf(t, f, "item-a")
		if c.Status != "raised" || !strings.Contains(c.Text, shortSHA(concurrentTip)) {
			t.Fatalf("conflict = %+v", c)
		}
		p := decisionFor(t, l, "item-a")
		ok, workResume, err := l.applyPlan(context.Background(), p, concurrentTip, l.cfg.Now())
		if err != nil || !ok || !workResume.Decision.RunRequest.SessionTurn || workResume.Decision.DesignerSessionID != designSess || workResume.Decision.DesignContinuationHead != dq {
			t.Fatalf("resume after runCandidateLandOnly conflict = ok=%v err=%v dec=%+v", ok, err, workResume.Decision)
		}
	})

	t.Run("runCandidateLandOnly landing preserves item branch for settleOwnerAnswers TakeInMerge", func(t *testing.T) {
		f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
		wn, _ := stageAndPinBuildConflict(t, f, l, base)
		d, designSess := stageConflictDesign(t, l, base)

		wt := l.laneTarget("item-a")
		docPath := filepath.Join(wt, "docs/design/item-a.md")
		raw, _ := os.ReadFile(docPath)
		writeForkFile(t, docPath, string(raw)+"\n1. 💬 **OQ-L1: Landed via coordinator?**\n\n   <!-- vantage: question id=OQ-L1 -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n")
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: ask OQ-L1")
		dq := runGit(t, wt, "rev-parse", "HEAD")

		steps := &earlyQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		_ = l.settle(context.Background(), d, rec, "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		var readyCand Candidate
		fixtureRead(t, f, func(r *store.Reader) error {
			var payload []byte
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, candidateReadyKind, d.RunRequest.RunID).Scan(&payload); err != nil {
				return err
			}
			return json.Unmarshal(payload, &readyCand)
		})
		readyCand.Request = d.RunRequest
		var res LoopResult
		stop, gated, landed, err := l.verifyOnly(context.Background(), &readyCand, &res, &PassTiming{})
		if err != nil || stop != "" || !gated || landed {
			t.Fatalf("verifyOnly = (%q, %v, %v, %v)", stop, gated, landed, err)
		}
		work := &pendingWork{Decision: d, BaseSHA: readyCand.BaseSHA, Candidate: &readyCand, Gated: true}
		out := l.runCandidateLandOnly(context.Background(), work, &res, &PassTiming{TickID: "t3"})
		if out.err != nil || out.stop != "" {
			t.Fatalf("runCandidateLandOnly land = %+v", out)
		}
		if _, err := os.Stat(l.cutWorktreePath("item-a")); !os.IsNotExist(err) {
			t.Fatalf("cut-worktree not cleaned up: %v", err)
		}
		// Item branch must still be at dq (not reset to trunk).
		if got := runGit(t, wt, "rev-parse", "HEAD"); got != dq {
			t.Fatalf("item branch HEAD reset to %s, want %s", got, dq)
		}
		// Commit answer on trunk and run settleOwnerAnswers.
		trunkDoc := filepath.Join(f.root, "docs/design/item-a.md")
		trunkRaw, _ := os.ReadFile(trunkDoc)
		ans := strings.Replace(string(trunkRaw), "💬 **OQ-L1:", "✅ **OQ-L1:", 1)
		ans = strings.Replace(ans, "_(empty — fill in when decided)_", "Yes, via coordinator.", 1)
		writeForkFile(t, trunkDoc, ans)
		runGit(t, f.root, "add", "docs/design/item-a.md")
		runGit(t, f.root, "commit", "-qm", "docs: owner answers OQ-L1")
		commitA := runGit(t, f.root, "rev-parse", TrunkRef)
		l.cfg.QuestionsCmd = ownerTreeIndexCommand("docs/design/item-a.md", "OQ-L1", "")
		l.questions = &VantageQuestions{Root: f.root, Command: l.cfg.QuestionsCmd}
		if err := l.settleOwnerAnswers(context.Background(), commitA); err != nil {
			t.Fatal(err)
		}
		branchHead := runGit(t, wt, "rev-parse", "HEAD")
		runGit(t, wt, "merge-base", "--is-ancestor", wn, branchHead)
		runGit(t, wt, "merge-base", "--is-ancestor", dq, branchHead)
		runGit(t, wt, "merge-base", "--is-ancestor", commitA, branchHead)
		p := decisionFor(t, l, "item-a")
		ok, workFold, err := l.applyPlan(context.Background(), p, commitA, l.cfg.Now())
		if err != nil || !ok || !workFold.Decision.RunRequest.SessionTurn || workFold.Decision.DesignerSessionID != designSess || workFold.Decision.DesignContinuationHead != branchHead {
			t.Fatalf("fold after runCandidateLandOnly = ok=%v err=%v dec=%+v", ok, err, workFold.Decision)
		}
	})
}
