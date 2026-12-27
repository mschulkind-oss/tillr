package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

func seedAnswerNodeDispatch(t *testing.T, f refusalLoopFixture, l *Loop, bodyRef string) (Decision, string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked', body_ref = ? WHERE item_id = 'item-a'`, bodyRef); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:      "conflict-item-a",
			ItemID:          "item-a",
			RunID:           "run-item-a-a1",
			BodyRef:         bodyRef,
			Text:            "needs design clarification",
			Status:          "raised",
			WaitingOn:       "design",
			BlockedCriteria: []string{"c1"},
		}, l.cfg.Now().UTC())
	})
	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch || p.decision.Workflow == nil || p.decision.Workflow.Name != "conflict-answer" || p.decision.NodeIndex != 0 {
		t.Fatalf("expected conflict-answer answer dispatch, got %+v", p.decision)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan answer: ok=%v err=%v", ok, err)
	}
	if err := os.MkdirAll(l.laneDirPath(work.Decision.LaneID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.laneDirPath(work.Decision.LaneID), FenceFile), []byte(bodyRef+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return work.Decision, base
}

func makeTerminalRunRecord(t *testing.T, d Decision, report string, at time.Time) run.Record {
	t.Helper()
	reportPath := filepath.Join(t.TempDir(), d.RunRequest.RunID+"-report.md")
	if err := os.WriteFile(reportPath, []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
	return run.Record{
		RunID:        d.RunRequest.RunID,
		ItemID:       d.ItemID,
		LaneID:       d.LaneID,
		Backend:      d.RunRequest.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    at.Format(time.RFC3339),
		FinishedAt:   at.Format(time.RFC3339),
		EndCause:     run.EndNormalExit,
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
}

func TestConflictAnswerNonCommittingEndingsBypassCheck(t *testing.T) {
	cases := []struct {
		name      string
		report    string
		wantStat  string
		wantWait  string
		wantCause string
	}{
		{
			name:     "blocked naming owner",
			report:   "Only owner can decide.\nNEXT-ACTOR: owner\nRESULT: blocked\n",
			wantStat: "whale",
			wantWait: "whale",
		},
		{
			name:     "done with no commit naming build",
			report:   "The block stands as written.\nNEXT-ACTOR: build\nRESULT: done\n",
			wantStat: "answered",
			wantWait: "build",
		},
		{
			name:      "done with no commit omitting actor",
			report:    "Nothing to commit.\nRESULT: done\n",
			wantStat:  "raised",
			wantWait:  "design",
			wantCause: designCauseMissingActor,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := conflictAnswerFixture(t, true)
			l.cfg.Lanes = []string{"lane-1"}
			d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
			lane := l.lanePath(d.LaneID)
			runGit(t, lane, "checkout", "-q", "--detach", base)

			rec := makeTerminalRunRecord(t, d, tc.report, l.cfg.Now().UTC())
			var res LoopResult
			handled, err := l.settleNode(context.Background(), d, rec, tc.report, base, &res, false)
			if err != nil || !handled {
				t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
			}
			c, ok := conflictOf(t, f, "item-a")
			if !ok || c.Status != tc.wantStat || c.WaitingOn != tc.wantWait {
				t.Fatalf("conflict = %+v (ok=%v), want status=%s waiting_on=%s", c, ok, tc.wantStat, tc.wantWait)
			}
			s := openFixture(t, f.storePath)
			defer s.Close()
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				outcomes, err := workflowOutcomes(r, d.ItemID, d.Attempt)
				if err != nil {
					return err
				}
				if outcomes["check"] != "" {
					t.Fatalf("check node must not be dispatched or settled: outcomes=%v", outcomes)
				}
				if tc.wantCause != "" {
					marks, err := readDesignUnanswered(r)
					if err != nil {
						return err
					}
					if len(marks[c.ConflictID]) != 1 || marks[c.ConflictID][0].Cause != tc.wantCause {
						t.Fatalf("design marks = %+v, want cause %s", marks[c.ConflictID], tc.wantCause)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConflictAnswerMechanicalChecksGateBeforeCheck(t *testing.T) {
	t.Run("write-fence escape returns to answer without advancing to check", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
		l.cfg.Steps = steps
		d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
		if err := os.MkdirAll(l.laneDirPath(d.LaneID), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(l.laneDirPath(d.LaneID), FenceFile), []byte("briefs/item-a.md\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		if err := os.MkdirAll(filepath.Join(lane, "tools", "item-a"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(lane, "tools", "item-a", "main.go"), "package main\n")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "escaped fence")

		rec := makeTerminalRunRecord(t, d, "Edited Go code.\nRESULT: done\n", l.cfg.Now().UTC())
		var res LoopResult
		handled, err := l.settleNode(context.Background(), d, rec, "Edited Go code.\nRESULT: done\n", base, &res, false)
		if err != nil || !handled {
			t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
		}
		if res.RefusedSteps[RefusalFence] != 1 {
			t.Fatalf("RefusedSteps = %v, want 1 %s", res.RefusedSteps, RefusalFence)
		}
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			outcomes, err := workflowOutcomes(r, d.ItemID, d.Attempt)
			if err != nil {
				return err
			}
			if outcomes["answer"] != "refused" || outcomes["check"] != "" {
				t.Fatalf("outcomes = %v, want answer=refused check=''", outcomes)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("fast document gate failure returns to answer without advancing to check", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		steps := &gateFailSteps{outcome: GateOutcome{Outcome: GateFailed, FailingChecks: []string{"documents"}}}
		l.cfg.Steps = steps
		d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified\n")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "design answer with doc lint error")

		rec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
		var res LoopResult
		handled, err := l.settleNode(context.Background(), d, rec, "Updated.\nRESULT: done\n", base, &res, false)
		if err != nil || !handled {
			t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
		}
		if res.RefusedSteps[RefusalGate] != 1 {
			t.Fatalf("RefusedSteps = %v, want 1 %s", res.RefusedSteps, RefusalGate)
		}
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			outcomes, err := workflowOutcomes(r, d.ItemID, d.Attempt)
			if err != nil {
				return err
			}
			if outcomes["answer"] != "refused" || outcomes["check"] != "" {
				t.Fatalf("outcomes = %v, want answer=refused check=''", outcomes)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("green answer pins run ref and retains answer Decision in designHistory across nodeAdvancedKind", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
		l.cfg.Steps = steps
		d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified\n")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "design answer for item-a")
		head := runGit(t, lane, "rev-parse", "HEAD")

		rec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
		var res LoopResult
		handled, err := l.settleNode(context.Background(), d, rec, "Updated.\nRESULT: done\n", base, &res, false)
		if err != nil || !handled {
			t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
		}
		pin := runGit(t, f.root, "rev-parse", "--verify", "refs/tillr/runs/"+d.RunRequest.RunID+"^{commit}")
		if pin != head {
			t.Fatalf("pinned ref = %s, want %s", pin, head)
		}
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			works, byRun, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			if works["item-a"] == nil || works["item-a"].Decision.NodeIndex != 1 {
				t.Fatalf("works[item-a] = %+v, want NodeIndex=1", works["item-a"])
			}
			if byRun[d.RunRequest.RunID] == nil || byRun[d.RunRequest.RunID].Decision.NodeIndex != 0 {
				t.Fatalf("designHistory[%s] = %+v, want answer Decision retained", d.RunRequest.RunID, byRun[d.RunRequest.RunID])
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

type gateFailSteps struct {
	recordingSteps
	outcome GateOutcome
}

func (s *gateFailSteps) Gate(_ context.Context, _ Candidate) (GateOutcome, error) {
	return s.outcome, nil
}

func TestConflictCheckReadPathsUseCandidateForkPoint(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	staleBase := runGit(t, f.root, "rev-parse", TrunkRef)

	writeForkFile(t, filepath.Join(f.root, "unrelated-trunk.txt"), "trunk\n")
	runGit(t, f.root, "add", "unrelated-trunk.txt")
	runGit(t, f.root, "commit", "-qm", "advance trunk")

	candidate := filepath.Join(t.TempDir(), "candidate")
	runGit(t, f.root, "worktree", "add", "-q", "--detach", candidate, TrunkRef)
	writeForkFile(t, filepath.Join(candidate, "briefs", "candidate.md"), "candidate\n")
	runGit(t, candidate, "add", "briefs/candidate.md")
	runGit(t, candidate, "commit", "-qm", "candidate change")
	head := runGit(t, candidate, "rev-parse", "HEAD")

	for _, tc := range []struct {
		name      string
		readPaths string
		wantErr   bool
	}{
		{name: "unrelated trunk file is not required", readPaths: `["briefs/candidate.md"]`},
		{name: "candidate file is required", readPaths: `[]`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runID := "run-candidate-fork-point-" + strings.ReplaceAll(tc.name, " ", "-")
			verdictPath := filepath.Join(nodeOutputsDir(f.root, runID), "verdict")
			if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
				t.Fatal(err)
			}
			raw := `{"verdict":"pass","read_paths":` + tc.readPaths + `,"contradictions":[]}`
			if err := os.WriteFile(verdictPath, []byte(raw), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := l.validateConflictCheckVerdict(ctx, candidate, staleBase, head, runID, nil)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("unrelated trunk path caused verdict failure: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "read_paths omit changed files: briefs/candidate.md") {
				t.Fatalf("missing candidate path error = %v", err)
			}
			if strings.Contains(err.Error(), "unrelated-trunk.txt") {
				t.Fatalf("candidate validation still includes unrelated trunk path: %v", err)
			}
		})
	}
}

func TestConflictCheckReadOnlyViolationAndMalformedVerdict(t *testing.T) {
	t.Run("read-only violation resets worktree to answer head, restarts once, and holds on repeat", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
		l.cfg.Steps = steps
		d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified\n")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "design answer")
		head := runGit(t, lane, "rev-parse", "HEAD")

		// Settle answer -> advances to check.
		ansRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
		if handled, err := l.settleNode(context.Background(), d, ansRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
			t.Fatalf("answer settleNode = (%v, %v)", handled, err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
			return err
		})
		if stop, err := l.pass(context.Background(), &LoopResult{}); err != nil || stop != "" {
			t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
		}
		drainOwned(t, l, &LoopResult{})
		var checkDec Decision
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			works, _, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			checkDec = works["item-a"].Decision
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
			return err
		})

		// Dirty the worktree during check.
		writeForkFile(t, filepath.Join(lane, "dirty.txt"), "oops\n")
		checkRec := makeTerminalRunRecord(t, checkDec, "RESULT: done\n", l.cfg.Now().UTC())
		if handled, err := l.settleNode(context.Background(), checkDec, checkRec, "RESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
			t.Fatalf("first check dirty settleNode = (%v, %v)", handled, err)
		}
		if status := runGit(t, lane, "status", "--porcelain"); status != "" {
			t.Fatalf("worktree not reset after check dirty violation: %q", status)
		}
		if curHead := runGit(t, lane, "rev-parse", "HEAD"); curHead != head {
			t.Fatalf("worktree HEAD = %s, want %s", curHead, head)
		}

		var restartedDec Decision
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			works, _, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			restartedDec = works["item-a"].Decision
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(restartedDec.RunRequest.RunID, "-readonly-reset") {
			t.Fatalf("expected -readonly-reset run ID, got %s", restartedDec.RunRequest.RunID)
		}

		// Dirty again on the restarted check -> holds item fault.
		writeForkFile(t, filepath.Join(lane, "dirty-again.txt"), "oops2\n")
		restartedRec := makeTerminalRunRecord(t, restartedDec, "RESULT: done\n", l.cfg.Now().UTC())
		if handled, err := l.settleNode(context.Background(), restartedDec, restartedRec, "RESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
			t.Fatalf("repeat check dirty settleNode = (%v, %v)", handled, err)
		}
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if faults["item-a"].Reason != ReasonSettleFailed {
				t.Fatalf("fault = %+v, want %s", faults["item-a"], ReasonSettleFailed)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("malformed verdict resumes check once and holds on ReasonJudgeUnreadable on repeat", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
		l.cfg.Steps = steps
		d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified\n")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "design answer")

		ansRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
		if handled, err := l.settleNode(context.Background(), d, ansRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
			t.Fatalf("answer settleNode = (%v, %v)", handled, err)
		}
		var checkDec Decision
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			works, _, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			checkDec = works["item-a"].Decision
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// Write verdict missing changed path briefs/item-a.md.
		verdictPath := filepath.Join(nodeOutputsDir(f.root, checkDec.RunRequest.RunID), "verdict")
		if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(verdictPath, []byte(`{"verdict":"pass","read_paths":[],"contradictions":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		checkRec := makeTerminalRunRecord(t, checkDec, "RESULT: done\n", l.cfg.Now().UTC())
		var resumePrompt string
		if handled, err := l.settleNodeFormat(context.Background(), checkDec, checkRec, "RESULT: done\n", base, &LoopResult{}, false, &resumePrompt); err != nil || !handled {
			t.Fatalf("first malformed check settleNodeFormat = (%v, %v)", handled, err)
		}
		if !strings.Contains(resumePrompt, "read_paths omit changed files") {
			t.Fatalf("expected resumePrompt naming unread path, got %q", resumePrompt)
		}

		// Second malformed output (Resumed=true) holds on ReasonJudgeUnreadable.
		checkRec.Resumed = true
		var res LoopResult
		if handled, err := l.settleNodeFormat(context.Background(), checkDec, checkRec, "RESULT: done\n", base, &res, false, &resumePrompt); err != nil || !handled {
			t.Fatalf("second malformed check settleNodeFormat = (%v, %v)", handled, err)
		}
		if res.RefusedSteps[ReasonJudgeUnreadable] != 1 {
			t.Fatalf("RefusedSteps = %v, want 1 %s", res.RefusedSteps, ReasonJudgeUnreadable)
		}
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if faults["item-a"].Reason != ReasonJudgeUnreadable {
				t.Fatalf("fault = %+v, want %s", faults["item-a"], ReasonJudgeUnreadable)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestConflictCheckContradictionWarmReturnAndIdenticalRepeat(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
	answerRunID := d.RunRequest.RunID

	// Record a session ID for answer so prepareDesignContinuation can resume it.
	const answerSessionID = "11111111-1111-4111-8111-111111111111"
	if err := os.MkdirAll(RunDir(f.root, answerRunID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, answerRunID), SessionIDFile), []byte(answerSessionID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	lane := l.lanePath(d.LaneID)
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), FenceFile), "")
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** calls MissingFunc\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer v1")
	head1 := runGit(t, lane, "rev-parse", "HEAD")

	ansRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, ansRec) })
	if handled, err := l.settleNode(context.Background(), d, ansRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v)", handled, err)
	}

	var checkDec Decision
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		checkDec = works["item-a"].Decision
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// First contradiction from check.
	c1 := conflictcheck.Contradiction{
		Category:    conflictcheck.CategoryWrongSymbolOrType,
		Path:        "briefs/item-a.md",
		Claim:       "c1 says MissingFunc exists",
		Checked:     "tools/item-a/main.go#MissingFunc",
		SymbolOrKey: "MissingFunc",
		Actual:      "no such function exists",
	}
	v1, _ := json.Marshal(conflictcheck.Verdict{
		Verdict:        conflictcheck.OutcomeContradiction,
		ReadPaths:      []string{"briefs/item-a.md", "tools/item-a/main.go"},
		Contradictions: []conflictcheck.Contradiction{c1},
	})
	verdictPath := filepath.Join(nodeOutputsDir(f.root, checkDec.RunRequest.RunID), "verdict")
	if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verdictPath, v1, 0o644); err != nil {
		t.Fatal(err)
	}
	// Simulate pass.go:2690 overwriting BlockConflict.DesignRunID with check's RunID on claim.
	checkBC := *checkDec.BlockConflict
	checkBC.DesignRunID = checkDec.RunRequest.RunID
	checkDec.BlockConflict = &checkBC
	// A contradiction verdict is authoritative even when the reviewer uses RESULT: failed.
	checkRec := makeTerminalRunRecord(t, checkDec, "RESULT: failed\n", l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES(?,?,?,?,?,?,?)`, "dec-"+checkRec.RunID, checkRec.ItemID, checkRec.LaneID, checkRec.RunID, "dispatch", "ready", 2); err != nil {
			return err
		}
		return applyTerminal(tx, checkRec)
	})
	writeForkFile(t, filepath.Join(l.laneDirPath(checkDec.LaneID), FenceFile), "")
	if handled, err := l.settleNode(context.Background(), checkDec, checkRec, "RESULT: failed\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("check contradiction settleNode = (%v, %v)", handled, err)
	}

	// Verify main did not move, conflict stays raised on design with answerRunID, and mark recorded.
	if trunkNow := runGit(t, f.root, "rev-parse", TrunkRef); trunkNow != base {
		t.Fatalf("trunk moved on contradiction: got %s, want %s", trunkNow, base)
	}
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != answerRunID {
		t.Fatalf("conflict after contradiction = %+v (ok=%v), want raised/design DesignRunID=%s", c, ok, answerRunID)
	}
	if !strings.Contains(c.Text, "MissingFunc") || !strings.Contains(c.Text, "tools/item-a/main.go#MissingFunc") {
		t.Fatalf("conflict text missing formatted contradiction table:\n%s", c.Text)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var refusals int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ?`, RefusalKind, "item-a").Scan(&refusals); err != nil {
			return err
		}
		if refusals != 0 {
			t.Fatalf("valid contradiction settlement emitted %d drain.refusal events", refusals)
		}
		return nil
	})

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})

	// Next plan resumes answer's warm session at head1 with base preserved.
	p2 := decisionFor(t, l, "item-a")
	ok2, work2, err := l.applyPlan(context.Background(), p2, base, l.cfg.Now())
	if err != nil || !ok2 {
		t.Fatalf("applyPlan attempt 2: ok=%v err=%v decision=%+v", ok2, err, p2.decision)
	}
	d2 := work2.Decision
	if !d2.RunRequest.SessionTurn || d2.DesignerSessionID != answerSessionID || d2.DesignContinuationHead != head1 {
		t.Fatalf("expected warm continuation of %s at %s, got SessionTurn=%v Session=%q Head=%s", answerRunID, head1, d2.RunRequest.SessionTurn, d2.DesignerSessionID, d2.DesignContinuationHead)
	}

	// Answer commits head2; check emits the SAME tuple with reworded claim/actual prose, so the identical repeat returns to design as an owner question.
	runGit(t, lane, "checkout", "-q", "--detach", head1)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** still calls MissingFunc\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer v2")
	ans2Rec := makeTerminalRunRecord(t, d2, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, ans2Rec) })
	if handled, err := l.settleNode(context.Background(), d2, ans2Rec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer2 settleNode = (%v, %v)", handled, err)
	}
	var check2Dec Decision
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		check2Dec = works["item-a"].Decision
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	c2 := conflictcheck.Contradiction{
		Category:    conflictcheck.CategoryWrongSymbolOrType,
		Path:        "briefs/item-a.md",
		Claim:       "reworded claim prose",
		Checked:     "tools/item-a/main.go#MissingFunc",
		SymbolOrKey: "MissingFunc",
		Actual:      "reworded actual prose",
	}
	v2, _ := json.Marshal(conflictcheck.Verdict{
		Verdict:        conflictcheck.OutcomeContradiction,
		ReadPaths:      []string{"briefs/item-a.md", "tools/item-a/main.go"},
		Contradictions: []conflictcheck.Contradiction{c2},
	})
	verdict2Path := filepath.Join(nodeOutputsDir(f.root, check2Dec.RunRequest.RunID), "verdict")
	if err := os.MkdirAll(filepath.Dir(verdict2Path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verdict2Path, v2, 0o644); err != nil {
		t.Fatal(err)
	}
	check2Rec := makeTerminalRunRecord(t, check2Dec, "RESULT: done\n", l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES(?,?,?,?,?,?,?)`, "dec-"+check2Rec.RunID, check2Rec.ItemID, check2Rec.LaneID, check2Rec.RunID, "dispatch", "ready", 3); err != nil {
			return err
		}
		return applyTerminal(tx, check2Rec)
	})
	if handled, err := l.settleNode(context.Background(), check2Dec, check2Rec, "RESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("check2 contradiction settleNode = (%v, %v)", handled, err)
	}

	cFinal, ok := conflictOf(t, f, "item-a")
	if !ok || cFinal.Status != "raised" || cFinal.WaitingOn != "design" {
		t.Fatalf("identical repeat must remain a raised/design owner question, got %+v (ok=%v)", cFinal, ok)
	}
}

func TestConflictCheckPassCopiesConflictToCandidateAndSkipsJudgeAndRetire(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")

	// Set a workflow_selections row for item-a and verify it is never overwritten.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, graph, source) VALUES('item-a', 'planned-build@v1', '{}', 'item') ON CONFLICT(item_id) DO UPDATE SET workflow='planned-build@v1'`)
		return err
	})

	lane := l.lanePath(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified by design\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer pass")
	head := runGit(t, lane, "rev-parse", "HEAD")

	ansRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	if handled, err := l.settleNode(context.Background(), d, ansRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v)", handled, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})
	if stop, err := l.pass(context.Background(), &LoopResult{}); err != nil || stop != "" {
		t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &LoopResult{})
	var checkDec Decision
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		checkDec = works["item-a"].Decision
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	verdictPath := filepath.Join(nodeOutputsDir(f.root, checkDec.RunRequest.RunID), "verdict")
	if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, checkDec.RunRequest.RunID), SessionIDFile), []byte("22222222-2222-4222-8222-222222222222\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, checkDec.RunRequest.RunID), ItemBaseSHAFile), []byte(base+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verdictPath, []byte(`{"verdict":"pass","read_paths":["briefs/item-a.md"],"contradictions":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	checkRec := makeTerminalRunRecord(t, checkDec, "RESULT: done\n", l.cfg.Now().UTC())
	handled, err := l.settleNode(context.Background(), checkDec, checkRec, "RESULT: done\n", base, &LoopResult{}, false)
	if err != nil || handled {
		t.Fatalf("check settleNode = (%v, %v), want (false, nil)", handled, err)
	}

	// Verify verify() skips judgeCandidate/retireBlock, lands with answer's commit, and records recordBlockAnswer.
	cand := Candidate{
		ItemID:        checkDec.ItemID,
		LaneID:        checkDec.LaneID,
		RunID:         checkDec.RunRequest.RunID,
		Worktree:      lane,
		BaseSHA:       base,
		HeadSHA:       head,
		BlockConflict: copyBlockConflict(checkDec.BlockConflict, checkDec.ConflictID),
	}
	var res LoopResult
	if stop, landed, err := l.verify(context.Background(), &cand, &res, nil); err != nil || stop != "" || !landed {
		t.Fatalf("verify = (stop=%q, landed=%v, err=%v), want ('', true, nil)", stop, landed, err)
	}
	if steps.verdicts.Load() != 0 {
		t.Fatalf("judge/verdict ran %d times, want 0", steps.verdicts.Load())
	}
	if c, ok := conflictOf(t, f, "item-a"); !ok || c.Status != "answered" || c.WaitingOn != "build" || c.AnswerHead != head {
		t.Fatalf("conflict = %+v (ok=%v), want answered/build head=%s", c, ok, head)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var wf string
		if err := r.QueryRow(`SELECT workflow FROM workflow_selections WHERE item_id = 'item-a'`).Scan(&wf); err != nil {
			return err
		}
		if wf != "planned-build@v1" {
			t.Fatalf("workflow_selections[item-a] = %q, want planned-build@v1", wf)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConflictCheckMechanicalCorrectionAppliesFixupAndProceedsToGate(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools", "item-a", "live.go"), "package itema\n\nfunc LiveHelper() {}\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "add live symbol")
	d, base := seedAnswerNodeDispatch(t, f, l, "docs/design/item-a.md")

	lane := l.lanePath(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	if err := os.MkdirAll(filepath.Join(lane, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "docs", "design", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** call `WrongHelper` in tools/item-a/live.go\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer with typo")
	answerHead := runGit(t, lane, "rev-parse", "HEAD")

	ansRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	if handled, err := l.settleNode(context.Background(), d, ansRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v)", handled, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})
	if stop, err := l.pass(context.Background(), &LoopResult{}); err != nil || stop != "" {
		t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &LoopResult{})
	var checkDec Decision
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		checkDec = works["item-a"].Decision
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	verdictPath := filepath.Join(nodeOutputsDir(f.root, checkDec.RunRequest.RunID), "verdict")
	if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, checkDec.RunRequest.RunID), SessionIDFile), []byte("22222222-2222-4222-8222-222222222222\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, checkDec.RunRequest.RunID), ItemBaseSHAFile), []byte(base+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rawVerdict, _ := json.Marshal(conflictcheck.Verdict{
		Verdict:   conflictcheck.OutcomeContradiction,
		ReadPaths: []string{"docs/design/item-a.md", "tools/item-a/live.go"},
		Contradictions: []conflictcheck.Contradiction{{
			Category:    conflictcheck.CategoryWrongSymbolOrType,
			Path:        "docs/design/item-a.md",
			Claim:       "calls WrongHelper",
			Checked:     "tools/item-a/live.go",
			SymbolOrKey: "WrongHelper",
			Actual:      "symbol is LiveHelper",
		}},
		Corrections: []conflictcheck.Correction{{
			Path: "docs/design/item-a.md",
			Old:  "WrongHelper",
			New:  "LiveHelper",
		}},
	})
	if err := os.WriteFile(verdictPath, rawVerdict, 0o644); err != nil {
		t.Fatal(err)
	}
	checkRec := makeTerminalRunRecord(t, checkDec, "RESULT: done\n", l.cfg.Now().UTC())
	handled, err := l.settleNode(context.Background(), checkDec, checkRec, "RESULT: done\n", base, &LoopResult{}, false)
	if err != nil || handled {
		t.Fatalf("check settleNode = (%v, %v), want (false, nil)", handled, err)
	}

	fixupHead := runGit(t, lane, "rev-parse", "HEAD")
	if fixupHead == answerHead {
		t.Fatalf("expected fixup commit after corrections, still at %s", answerHead)
	}
	if parent := runGit(t, lane, "rev-parse", fixupHead+"^"); parent != answerHead {
		t.Fatalf("fixup parent = %s, want %s", parent, answerHead)
	}
	docBytes, err := os.ReadFile(filepath.Join(lane, "docs", "design", "item-a.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(docBytes), "LiveHelper") || strings.Contains(string(docBytes), "WrongHelper") {
		t.Fatalf("doc after fixup = %q", string(docBytes))
	}

	cand := Candidate{
		ItemID:        checkDec.ItemID,
		LaneID:        checkDec.LaneID,
		RunID:         checkDec.RunRequest.RunID,
		Worktree:      lane,
		BaseSHA:       base,
		HeadSHA:       fixupHead,
		BlockConflict: copyBlockConflict(checkDec.BlockConflict, checkDec.ConflictID),
	}
	arts, err := l.conflictAnswerArtifacts(context.Background(), cand)
	if err != nil || len(arts) != 1 || !arts[0].Passed || arts[0].HeadSHA != fixupHead {
		t.Fatalf("conflictAnswerArtifacts = %+v, err=%v (want Passed=true, HeadSHA=%s)", arts, err, fixupHead)
	}
	var res LoopResult
	if stop, landed, err := l.verify(context.Background(), &cand, &res, nil); err != nil || stop != "" || !landed {
		t.Fatalf("verify = (stop=%q, landed=%v, err=%v), want ('', true, nil)", stop, landed, err)
	}
	if c, ok := conflictOf(t, f, "item-a"); !ok || c.Status != "answered" || c.WaitingOn != "build" || c.AnswerHead != fixupHead {
		t.Fatalf("conflict = %+v (ok=%v), want answered/build head=%s", c, ok, fixupHead)
	}
}

func TestConflictCheckCorrectionsBounceOnAmbiguousOrStructural(t *testing.T) {
	cases := []struct {
		name           string
		docLine        string
		contradictions []conflictcheck.Contradiction
		corrections    []conflictcheck.Correction
	}{
		{
			name:    "ambiguous non-unique match",
			docLine: "- **c1:** call `WrongHelper` and `WrongHelper` in tools/item-a/live.go\n",
			contradictions: []conflictcheck.Contradiction{{
				Category: conflictcheck.CategoryWrongSymbolOrType, Path: "docs/design/item-a.md",
				Claim: "WrongHelper", Checked: "tools/item-a/live.go", SymbolOrKey: "WrongHelper", Actual: "LiveHelper",
			}},
			corrections: []conflictcheck.Correction{{Path: "docs/design/item-a.md", Old: "WrongHelper", New: "LiveHelper"}},
		},
		{
			name:    "structural contradiction alongside correction",
			docLine: "- **c1:** call `WrongHelper` in tools/item-a/missing.go\n",
			contradictions: []conflictcheck.Contradiction{
				{Category: conflictcheck.CategoryWrongSymbolOrType, Path: "docs/design/item-a.md", Claim: "WrongHelper", Checked: "tools/item-a/live.go", SymbolOrKey: "WrongHelper", Actual: "LiveHelper"},
				{Category: conflictcheck.CategoryMissingPath, Path: "docs/design/item-a.md", Claim: "missing.go", Checked: "tools/item-a/missing.go", SymbolOrKey: "tools/item-a/missing.go", Actual: "missing"},
			},
			corrections: []conflictcheck.Correction{{Path: "docs/design/item-a.md", Old: "WrongHelper", New: "LiveHelper"}},
		},
		{
			name:    "non-live target symbol",
			docLine: "- **c1:** call `WrongHelper` in tools/item-a/live.go\n",
			contradictions: []conflictcheck.Contradiction{{
				Category: conflictcheck.CategoryWrongSymbolOrType, Path: "docs/design/item-a.md",
				Claim: "WrongHelper", Checked: "tools/item-a/live.go", SymbolOrKey: "WrongHelper", Actual: "NoSuchLiveHelper",
			}},
			corrections: []conflictcheck.Correction{{Path: "docs/design/item-a.md", Old: "WrongHelper", New: "NoSuchLiveHelper"}},
		},
		{
			name:    "uncorrected second wrong-symbol-or-type finding",
			docLine: "- **c1:** call `WrongHelper` and `OtherWrong` in tools/item-a/live.go\n",
			contradictions: []conflictcheck.Contradiction{
				{Category: conflictcheck.CategoryWrongSymbolOrType, Path: "docs/design/item-a.md", Claim: "WrongHelper", Checked: "tools/item-a/live.go", SymbolOrKey: "WrongHelper", Actual: "LiveHelper"},
				{Category: conflictcheck.CategoryWrongSymbolOrType, Path: "docs/design/item-a.md", Claim: "OtherWrong", Checked: "tools/item-a/live.go", SymbolOrKey: "OtherWrong", Actual: "ambiguous"},
			},
			corrections: []conflictcheck.Correction{{Path: "docs/design/item-a.md", Old: "WrongHelper", New: "LiveHelper"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := conflictAnswerFixture(t, true)
			l.cfg.Lanes = []string{"lane-1"}
			if err := os.MkdirAll(filepath.Join(f.root, "tools", "item-a"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "tools", "item-a", "live.go"), "package itema\n\nfunc LiveHelper() {}\n")
			runGit(t, f.root, "add", ".")
			runGit(t, f.root, "commit", "-qm", "add live symbol")
			d, base := seedAnswerNodeDispatch(t, f, l, "docs/design/item-a.md")

			lane := l.lanePath(d.LaneID)
			runGit(t, lane, "checkout", "-q", "--detach", base)
			if err := os.MkdirAll(filepath.Join(lane, "docs", "design"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(lane, "docs", "design", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n"+tc.docLine)
			runGit(t, lane, "add", ".")
			runGit(t, lane, "commit", "-qm", "design answer")
			answerHead := runGit(t, lane, "rev-parse", "HEAD")

			ansRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
			if handled, err := l.settleNode(context.Background(), d, ansRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
				t.Fatalf("answer settleNode = (%v, %v)", handled, err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
				return err
			})
			if stop, err := l.pass(context.Background(), &LoopResult{}); err != nil || stop != "" {
				t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
			}
			drainOwned(t, l, &LoopResult{})
			var checkDec Decision
			s := openFixture(t, f.storePath)
			defer s.Close()
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				works, _, err := readPendingHistory(r)
				if err != nil {
					return err
				}
				checkDec = works["item-a"].Decision
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			verdictPath := filepath.Join(nodeOutputsDir(f.root, checkDec.RunRequest.RunID), "verdict")
			if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(RunDir(f.root, checkDec.RunRequest.RunID), SessionIDFile), []byte("22222222-2222-4222-8222-222222222222\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(RunDir(f.root, checkDec.RunRequest.RunID), ItemBaseSHAFile), []byte(base+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			rawVerdict, _ := json.Marshal(conflictcheck.Verdict{
				Verdict:        conflictcheck.OutcomeContradiction,
				ReadPaths:      []string{"docs/design/item-a.md", "tools/item-a/live.go"},
				Contradictions: tc.contradictions,
				Corrections:    tc.corrections,
			})
			if err := os.WriteFile(verdictPath, rawVerdict, 0o644); err != nil {
				t.Fatal(err)
			}
			checkRec := makeTerminalRunRecord(t, checkDec, "RESULT: done\n", l.cfg.Now().UTC())
			handled, err := l.settleNode(context.Background(), checkDec, checkRec, "RESULT: done\n", base, &LoopResult{}, false)
			if err != nil || !handled {
				t.Fatalf("check settleNode = (%v, %v), want (true, nil)", handled, err)
			}
			if head := runGit(t, lane, "rev-parse", "HEAD"); head != base {
				t.Fatalf("expected lane reset to base %s on refusal (not fixup), head=%s", base, head)
			}
			if pinned := runGit(t, lane, "show", answerHead+":docs/design/item-a.md"); !strings.Contains(pinned, "WrongHelper") {
				t.Fatalf("pinned answer commit %s unexpectedly modified: %q", answerHead, pinned)
			}
			if c, ok := conflictOf(t, f, "item-a"); !ok || c.Status != "raised" || c.WaitingOn != "design" {
				t.Fatalf("conflict = %+v (ok=%v), want raised/design", c, ok)
			}
		})
	}
}

func TestConflictAnswerObstacleOwnerSettlesToConflictOwner(t *testing.T) {
	t.Run("answer blocked with OBSTACLE owner and NEXT-ACTOR owner on objector head settles to conflict-owner", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** objector edit\n")
		runGit(t, lane, "add", "briefs/item-a.md")
		runGit(t, lane, "commit", "-qm", "objector work")
		objectorHead := runGit(t, lane, "rev-parse", "HEAD")

		d.BlockConflict.ObjectorHeadSHA = objectorHead
		d.NodeBaseSHA = base

		report := "OBSTACLE: owner\nNEXT-ACTOR: owner\nQUESTION: Should item-a use mode A or mode B?\nRESULT: blocked\n"
		rec := makeTerminalRunRecord(t, d, report, l.cfg.Now().UTC())
		var res LoopResult
		handled, err := l.settleNode(context.Background(), d, rec, report, base, &res, false)
		if err != nil || !handled {
			t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
		}
		if res.RefusedSteps[RefusalNodeOutput] != 0 {
			t.Fatalf("expected 0 RefusalNodeOutput refusals, got %+v", res.RefusedSteps)
		}
		c, ok := conflictOf(t, f, "item-a")
		if !ok || c.Status != "whale" || c.WaitingOn != "whale" {
			t.Fatalf("conflict = %+v (ok=%v), want status=whale waiting_on=whale", c, ok)
		}
		if p := decisionFor(t, l, "item-a").decision; p.Reason == ReasonConflictOwner || p.Seat == "owner" {
			t.Fatalf("decision emitted retired owner hold: %+v", p)
		}
	})

	t.Run("answer blocked with OBSTACLE owner and options when BodyRef document is missing settles to conflict-owner", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		d, base := seedAnswerNodeDispatch(t, f, l, "docs/design/missing-doc.md")
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)

		report := "OBSTACLE: owner\nNEXT-ACTOR: owner\nQUESTION: Which option should be used?\n\nOptions:\n- Option A\n- Option B\n\nRESULT: blocked\n"
		rec := makeTerminalRunRecord(t, d, report, l.cfg.Now().UTC())
		var res LoopResult
		handled, err := l.settleNode(context.Background(), d, rec, report, base, &res, false)
		if err != nil || !handled {
			t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
		}
		if res.RefusedSteps[RefusalNodeOutput] != 0 {
			t.Fatalf("expected 0 RefusalNodeOutput refusals, got %+v", res.RefusedSteps)
		}
		c, ok := conflictOf(t, f, "item-a")
		if !ok || c.Status != "whale" || c.WaitingOn != "whale" {
			t.Fatalf("conflict = %+v (ok=%v), want status=whale waiting_on=whale", c, ok)
		}
	})

	t.Run("genuine missing declared output file still refuses with node-output-missing", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		wf := &Workflow{
			Name:    "scouted",
			Version: 1,
			Stages: []WorkflowStage{{
				ID:      "scout",
				Kind:    "agent",
				Seat:    "scout",
				Access:  "read_only",
				Outputs: map[string]string{"findings": "json"},
			}},
			Exit: &WorkflowExit{RequiresNodes: []string{"scout"}},
		}
		d := Decision{
			Action:      ActionDispatch,
			ItemID:      "item-a",
			LaneID:      "lane-1",
			Workflow:    wf,
			NodeIndex:   0,
			NodeBaseSHA: base,
			Attempt:     1,
			RunRequest: &run.Request{
				RunID:      "run-item-a-a1-n1",
				ItemID:     "item-a",
				LaneID:     "lane-1",
				Backend:    "fixture",
				WorkingDir: l.lanePath("lane-1"),
			},
		}
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		rec := makeTerminalRunRecord(t, d, "RESULT: done\n", l.cfg.Now().UTC())
		var res LoopResult
		if handled, err := l.settleNode(context.Background(), d, rec, "RESULT: done\n", base, &res, false); err != nil || !handled {
			t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
		}
		if res.RefusedSteps[RefusalNodeOutput] != 1 {
			t.Fatalf("RefusedSteps = %+v, want 1 %s", res.RefusedSteps, RefusalNodeOutput)
		}
	})
}

func TestConflictAnswerCheckNodeFailedDesignRetryUnblocksDispatch(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
	lane := l.lanePath(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer")

	// Settle answer -> advances to check.
	ansRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	if handled, err := l.settleNode(context.Background(), d, ansRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v)", handled, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})
	if stop, err := l.pass(context.Background(), &LoopResult{}); err != nil || stop != "" {
		t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &LoopResult{})

	var checkDec Decision
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		checkDec = works["item-a"].Decision
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Record check as failed (node_runs.outcome='failed') and mark it examined, leaving
	// the conflict in status awaiting with no clearable item fault.
	checkRunID := checkDec.RunRequest.RunID
	if err := l.nodeOutcome(context.Background(), checkDec, "failed"); err != nil {
		t.Fatal(err)
	}
	if err := l.markExamined(context.Background(), checkDec); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE lanes SET state='idle', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID); err != nil {
			return err
		}
		for _, row := range []struct {
			id   string
			code int
		}{
			{d.RunRequest.RunID, 0},
			{checkRunID, 1},
		} {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, end_cause) VALUES(?, 'item-a', ?, 'pi', 'exited', ?, ?, ?, 'normal-exit')`, row.id, d.LaneID, row.code, l.cfg.Now().UTC().Unix(), l.cfg.Now().UTC().Unix()); err != nil {
				return err
			}
		}
		return nil
	})

	// Planner holds item-a on node-failed: check.
	held := decisionFor(t, l, "item-a")
	if held.decision.Action != ActionHold || held.decision.Reason != "node-failed: check" {
		t.Fatalf("pre-retry decision = %+v, want ActionHold/node-failed: check", held.decision)
	}

	// Retrying the earlier passed answer run is still refused.
	if _, err := retryDesignRun(t, f, l, d.RunRequest.RunID); err == nil || !strings.Contains(err.Error(), "No retry command is accepted: the loop moves.") {
		t.Fatalf("retry of passed answer run = %v, want NoRetryCommand(the loop moves)", err)
	}

	// Retrying the failed check run re-raises the conflict and unblocks dispatch.
	retry, err := retryDesignRun(t, f, l, checkRunID)
	if err != nil {
		t.Fatalf("retry of failed check run refused: %v", err)
	}
	if retry.SupersedesRunID != checkRunID {
		t.Fatalf("retry.SupersedesRunID = %q, want %q", retry.SupersedesRunID, checkRunID)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" {
		t.Fatalf("conflict after retry = %+v, want raised/design with empty DesignRunID", c)
	}
	next := decisionFor(t, l, "item-a")
	if next.decision.Action != ActionDispatch || next.decision.BlockConflict == nil || next.decision.Workflow == nil || next.decision.Workflow.Name != "conflict-answer" || next.decision.NodeIndex != 0 {
		t.Fatalf("post-retry decision = %+v, want conflict-answer node 0 dispatch", next.decision)
	}

	// A second retry of the same run is refused now that the hold is released.
	if _, err := retryDesignRun(t, f, l, checkRunID); err == nil || !strings.Contains(err.Error(), "No retry command is accepted: the loop moves.") {
		t.Fatalf("second retry after release = %v, want NoRetryCommand(the loop moves)", err)
	}
}

func TestConflictAnswerRunningDoesNotTriggerReconciliationFault(t *testing.T) {
	t.Parallel()
	f, l := conflictAnswerFixture(t, true)
	d, _ := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")

	// Confirm the item remains blocked while conflict-answer@v1 holds a live lease and running node_runs row.
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-a'`).Scan(&state); err != nil {
			return err
		}
		if state != StateBlocked {
			t.Fatalf("item-a state = %q, want %q", state, StateBlocked)
		}
		blast, err := statepartition.AssessSnapshot(r)
		if err != nil {
			return err
		}
		if blast.HasFaults() {
			t.Fatalf("AssessSnapshot during active conflict-answer = %+v, want zero faults", blast.Faults)
		}
		for _, pair := range []struct {
			name string
			fn   func() (statepartition.Partition, error)
		}{
			{"full", func() (statepartition.Partition, error) { return statepartition.PartitionSnapshot(r) }},
			{"scoped", func() (statepartition.Partition, error) {
				return statepartition.PartitionSnapshotForItems(r, []string{"item-a"})
			}},
		} {
			p, err := pair.fn()
			if err != nil {
				return err
			}
			if got := p.Of("item-a"); got != statepartition.BucketActive {
				t.Fatalf("%s PartitionOf(item-a) = %q, want %q (faults=%+v)", pair.name, got, statepartition.BucketActive, p.Faults)
			}
		}
		return nil
	})

	blast, err := l.reconcileBeforeAdmission(context.Background(), l.cfg.Now().UTC())
	if err != nil {
		t.Fatalf("reconcileBeforeAdmission: %v", err)
	}
	if blast.HasFaults() || !blast.AllowsItem("item-a") {
		t.Fatalf("reconcileBeforeAdmission during conflict-answer = %+v, want no faults and item-a allowed", blast)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var faultEvents int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, statepartition.ReconciliationFaultKind).Scan(&faultEvents); err != nil {
			return err
		}
		if faultEvents != 0 {
			t.Fatalf("drain.reconciliation-fault events = %d, want 0", faultEvents)
		}
		return nil
	})

	// An ordinary blocked item (no awaiting conflict) with a running attempt and live lease
	// must still trigger both blocked-with-running-attempt and blocked-with-leased-checkout,
	// while item-a (running conflict-answer) remains allowed.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		stmts := []string{
			`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-ordinary', 'ordinary', 'in-queue', 1)`,
			`UPDATE items SET state = 'blocked' WHERE item_id = 'item-ordinary'`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-ord-1', 'item-ordinary', 'lane-ord', 'claude', 'running', 1, 0)`,
			`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES ('item-ordinary', 1, 'build', 'run-ord-1', 'running')`,
			`INSERT INTO lanes (lane_id, state, retention_state, run_id, leased_until) VALUES ('lane-ord', 'leased', 'leased', 'run-ord-1', 9999999999999)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	})

	fixtureRead(t, f, func(r *store.Reader) error {
		blast, err := statepartition.AssessSnapshot(r)
		if err != nil {
			return err
		}
		if !blast.AllowsItem("item-a") {
			t.Fatalf("item-a (conflict-answer run %s) should remain allowed, faults=%+v", d.RunRequest.RunID, blast.Faults)
		}
		if blast.AllowsItem("item-ordinary") {
			t.Fatalf("item-ordinary should be quarantined, faults=%+v", blast.Faults)
		}
		wantKinds := map[string]bool{
			statepartition.FaultBlockedRunning: false,
			statepartition.FaultBlockedLeased:  false,
		}
		for _, fault := range blast.Faults {
			if fault.ItemID != "item-ordinary" {
				t.Errorf("unexpected fault on %q: %+v", fault.ItemID, fault)
				continue
			}
			if _, ok := wantKinds[fault.Kind]; ok {
				wantKinds[fault.Kind] = true
			}
		}
		for kind, seen := range wantKinds {
			if !seen {
				t.Errorf("missing expected fault %q on item-ordinary (faults=%+v)", kind, blast.Faults)
			}
		}
		return nil
	})
}

func TestConflictAnswerOrphanedRestartRepeats(t *testing.T) {
	wf := &Workflow{Name: "conflict-answer"}
	conflict := &item.Conflict{ConflictID: "conflict-a"}
	base := Decision{
		Workflow: wf, BlockConflict: conflict,
		RunRequest: &run.Request{RunID: "run-item-a-a1-n1"},
	}
	if conflictAnswerOrphanedRestartRepeats(base) {
		t.Fatal("a first orphaned run is not a repeat")
	}
	base.OrphanedRestart = true
	if !conflictAnswerOrphanedRestartRepeats(base) {
		t.Fatal("an orphaned restart orphaned again must repeat")
	}
	legacy := base
	legacy.OrphanedRestart = false
	legacy.WorkflowRestart = true
	legacy.RunRequest = &run.Request{RunID: "run-item-a-a1-n1-100-restart"}
	if !conflictAnswerOrphanedRestartRepeats(legacy) {
		t.Fatal("a legacy pure orphan chain must stop on rollout")
	}
	legacy.InfrastructureFrom = "run-infrastructure"
	if conflictAnswerOrphanedRestartRepeats(legacy) {
		t.Fatal("a mixed-provenance legacy chain gets one stamped orphan restart")
	}
}

func TestConflictAnswerOrphanedReplaySurvivesSameNodeRestart(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	d, base := seedAnswerNodeDispatch(t, f, l, "body-ref-answer")
	d.OrphanedRestart = true

	code := 143
	if err := l.restartInterruptedNode(context.Background(), d, base, run.Record{
		RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID,
		Backend: d.RunRequest.Backend, State: run.StateExited,
		EndCause: run.EndSignal, ExitCode: &code,
	}); err != nil {
		t.Fatalf("restartInterruptedNode: %v", err)
	}

	work := pendingForTest(t, f, d.ItemID)
	if !work.Decision.OrphanedRestart {
		t.Fatal("same-node restart forgot that this conflict-answer already used its orphan replay")
	}
	work.Orphaned = true
	fixtureRead(t, f, func(r *store.Reader) error {
		got, err := pendingDecisionInternal(r, work, l.cfg.Now().Add(24*time.Hour), &RunInputs{}, nil, l.currentPolicy(), nil, 0, "", "", false, nil, nil)
		if err != nil {
			return err
		}
		if got.Action != ActionSettle || !got.OrphanedRepeat {
			t.Fatalf("orphan after same-node restart = %+v, want one bounded fault settlement", got)
		}
		return nil
	})
}

func TestRefusalAttemptAnnotationResetsOnChangedEnding(t *testing.T) {
	f, l := passFixture(t, "item-a")
	previous := refusalPayload{
		ItemID: "item-a", Step: RefusalGate, Detail: "same failure", Evidence: "same-evidence",
		Attempt: 4, PostLandingAttempt: 4, ConsecutiveRefusalAttempts: 4,
		Seat: "build", DispatchReason: "build",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, RefusalKind, "run-item-a-a4-n1", previous, l.cfg.Now())
	})
	candidate := Candidate{
		ItemID: "item-a", RunID: "run-item-a-a5-n1", Seat: "build",
		Request: &run.Request{RunID: "run-item-a-a5-n1", Attempt: 5, PostLandingAttempt: 5},
	}
	current := refusalPayload{ItemID: "item-a", Step: RefusalGate, Detail: "same failure", Evidence: "same-evidence"}
	if err := l.annotateRefusalAttempts(context.Background(), candidate, &current); err != nil {
		t.Fatal(err)
	}
	if current.Attempt != 5 || current.PostLandingAttempt != 5 || current.ConsecutiveRefusalAttempts != 5 {
		t.Fatalf("repeated refusal annotation = %+v", current)
	}
	changed := refusalPayload{ItemID: "item-a", Step: RefusalGate, Detail: "different failure", Evidence: "new-evidence"}
	if err := l.annotateRefusalAttempts(context.Background(), candidate, &changed); err != nil {
		t.Fatal(err)
	}
	if changed.ConsecutiveRefusalAttempts != 1 {
		t.Fatalf("changed ending streak = %d, want 1", changed.ConsecutiveRefusalAttempts)
	}
	conflictAnswer := refusalPayload{ItemID: "item-a", Step: RefusalGate, Detail: "same failure", Evidence: "same-evidence"}
	candidate.BlockConflict = &item.Conflict{}
	candidate.Seat = "design"
	candidate.RunID = "run-item-a-a6-n1"
	candidate.Request = &run.Request{RunID: candidate.RunID, Attempt: 6, PostLandingAttempt: 6}
	if err := l.annotateRefusalAttempts(context.Background(), candidate, &conflictAnswer); err != nil {
		t.Fatal(err)
	}
	if conflictAnswer.ConsecutiveRefusalAttempts != 1 || conflictAnswer.DispatchReason != "conflict answer" {
		t.Fatalf("conflict-answer continuation inherited build streak: %+v", conflictAnswer)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, "drain.obstacle-hold", "item-a", map[string]string{
			"item_id": "item-a", "run_id": "run-item-a-a5-n2", "kind": "tooling",
		}, l.cfg.Now())
	})
	candidate.BlockConflict = nil
	candidate.Seat = "build"
	afterObstacle := refusalPayload{ItemID: "item-a", Step: RefusalGate, Detail: "same failure", Evidence: "same-evidence"}
	if err := l.annotateRefusalAttempts(context.Background(), candidate, &afterObstacle); err != nil {
		t.Fatal(err)
	}
	if afterObstacle.ConsecutiveRefusalAttempts != 1 {
		t.Fatalf("tooling obstacle did not reset refusal streak: %+v", afterObstacle)
	}

	split := refusalPayload{ItemID: "item-a", Step: RefusalGate, Detail: "same failure", Evidence: "same-evidence"}
	candidate.SplitCall = &item.SplitCall{}
	candidate.Request = &run.Request{RunID: candidate.RunID, Attempt: 6}
	if err := l.annotateRefusalAttempts(context.Background(), candidate, &split); err != nil {
		t.Fatal(err)
	}
	if split.PostLandingAttempt != 0 || split.ConsecutiveRefusalAttempts != 1 {
		t.Fatalf("split-call refusal annotation counted as build attempt: %+v", split)
	}
}

func TestConflictAnswerConditionWaitAddedDuringCheckHoldsRedispatch(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = &landingDesignSteps{root: f.root, storePath: f.storePath}
	answer, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
	answerRunID := answer.RunRequest.RunID

	lane := l.lanePath(answer.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** calls MissingFunc\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer")

	answerRec := makeTerminalRunRecord(t, answer, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	if handled, err := l.settleNode(context.Background(), answer, answerRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v)", handled, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, answer.LaneID)
		return err
	})

	checkPlan := decisionFor(t, l, "item-a")
	if checkPlan.decision.Action != ActionDispatch || checkPlan.decision.Workflow == nil || checkPlan.decision.Workflow.Name != "conflict-answer" || checkPlan.decision.NodeIndex != 1 {
		t.Fatalf("expected active conflict-answer check dispatch, got %+v", checkPlan.decision)
	}
	ok, checkWork, err := l.applyPlan(context.Background(), checkPlan, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan check: ok=%v err=%v", ok, err)
	}
	check := checkWork.Decision
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.WaitCondition(context.Background(), tx, item.WaitConditionRequest{
			ItemID: "item-a", Condition: "proxy-design-convergence-review", Reason: "hold after active review", Source: item.ConditionSourceHand, HeldRunID: check.RunRequest.RunID, By: "owner",
		})
		return err
	})

	live := decisionFor(t, l, "item-a").decision
	if live.Action == ActionDispatch || live.Action == ActionRetry || (live.RunRequest != nil && live.RunRequest.RunID != check.RunRequest.RunID) {
		t.Fatalf("planning pass while check is live = %+v, want the live check %s left alone", live, check.RunRequest.RunID)
	}
	leased := ""
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(run_id,'') FROM lanes WHERE lane_id=?`, answer.LaneID).Scan(&leased)
	})
	if leased != check.RunRequest.RunID {
		t.Fatalf("live check lease after planning pass: lane %s holds %q, want %s", answer.LaneID, leased, check.RunRequest.RunID)
	}

	contradiction := conflictcheck.Contradiction{
		Category: conflictcheck.CategoryWrongSymbolOrType, Path: "briefs/item-a.md",
		Claim: "c1 says MissingFunc exists", Checked: "tools/item-a/main.go#MissingFunc",
		SymbolOrKey: "MissingFunc", Actual: "no such function exists",
	}
	verdict, err := json.Marshal(conflictcheck.Verdict{
		Verdict: conflictcheck.OutcomeContradiction, ReadPaths: []string{"briefs/item-a.md", "tools/item-a/main.go"}, Contradictions: []conflictcheck.Contradiction{contradiction},
	})
	if err != nil {
		t.Fatal(err)
	}
	verdictPath := filepath.Join(nodeOutputsDir(f.root, check.RunRequest.RunID), "verdict")
	if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verdictPath, verdict, 0o644); err != nil {
		t.Fatal(err)
	}
	checkConflict := *check.BlockConflict
	checkConflict.DesignRunID = check.RunRequest.RunID
	check.BlockConflict = &checkConflict
	checkRec := makeTerminalRunRecord(t, check, "RESULT: done\n", l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, checkRec) })
	if handled, err := l.settleNode(context.Background(), check, checkRec, "RESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("check contradiction settleNode = (%v, %v)", handled, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, answer.LaneID)
		return err
	})

	held := decisionFor(t, l, "item-a").decision
	if held.Action != ActionHold || held.Reason != ReasonConditionWait || !reflect.DeepEqual(held.ConditionKeys, []string{"proxy-design-convergence-review"}) {
		t.Fatalf("redispatch while condition active = %+v, want condition-wait hold", held)
	}
	if c, ok := conflictOf(t, f, "item-a"); !ok || c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != answerRunID {
		t.Fatalf("conflict after rejected check = %+v (ok=%v)", c, ok)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.AnswerCondition(context.Background(), tx, item.AnswerConditionRequest{Condition: "proxy-design-convergence-review", By: "owner", Why: "review complete"})
		return err
	})
	released := decisionFor(t, l, "item-a").decision
	if released.Action != ActionDispatch || released.Workflow == nil || released.Workflow.Name != "conflict-answer" {
		t.Fatalf("redispatch after condition answer = %+v, want conflict-answer dispatch", released)
	}
}

// A condition wait recorded while the check runs must hold the next conflict-answer launch
// even when the check's terminal record lands before the planner settles it.
func TestConflictAnswerConditionWaitAddedDuringCheckHoldsUnsettledFinish(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = &landingDesignSteps{root: f.root, storePath: f.storePath}
	answer, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")

	lane := l.lanePath(answer.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** calls MissingFunc\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer")

	answerRec := makeTerminalRunRecord(t, answer, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	if handled, err := l.settleNode(context.Background(), answer, answerRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v)", handled, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, answer.LaneID)
		return err
	})

	checkPlan := decisionFor(t, l, "item-a")
	if checkPlan.decision.Action != ActionDispatch || checkPlan.decision.Workflow == nil || checkPlan.decision.Workflow.Name != "conflict-answer" || checkPlan.decision.NodeIndex != 1 {
		t.Fatalf("expected active conflict-answer check dispatch, got %+v", checkPlan.decision)
	}
	ok, checkWork, err := l.applyPlan(context.Background(), checkPlan, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan check: ok=%v err=%v", ok, err)
	}
	check := checkWork.Decision
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.WaitCondition(context.Background(), tx, item.WaitConditionRequest{
			ItemID: "item-a", Condition: "proxy-design-convergence-review", Reason: "hold after active review", Source: item.ConditionSourceHand, HeldRunID: check.RunRequest.RunID, By: "owner",
		})
		return err
	})

	contradiction := conflictcheck.Contradiction{
		Category: conflictcheck.CategoryWrongSymbolOrType, Path: "briefs/item-a.md",
		Claim: "c1 says MissingFunc exists", Checked: "tools/item-a/main.go#MissingFunc",
		SymbolOrKey: "MissingFunc", Actual: "no such function exists",
	}
	verdict, err := json.Marshal(conflictcheck.Verdict{
		Verdict: conflictcheck.OutcomeContradiction, ReadPaths: []string{"briefs/item-a.md", "tools/item-a/main.go"}, Contradictions: []conflictcheck.Contradiction{contradiction},
	})
	if err != nil {
		t.Fatal(err)
	}
	verdictPath := filepath.Join(nodeOutputsDir(f.root, check.RunRequest.RunID), "verdict")
	if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verdictPath, verdict, 0o644); err != nil {
		t.Fatal(err)
	}
	checkRec := makeTerminalRunRecord(t, check, "RESULT: done\n", l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, checkRec) })
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, answer.LaneID)
		return err
	})

	after := decisionFor(t, l, "item-a").decision
	if after.Action == ActionDispatch || after.Action == ActionRetry || (after.RunRequest != nil && after.RunRequest.RunID != check.RunRequest.RunID) {
		t.Fatalf("planning after unsettled check finish = %+v, want no conflict-answer launch while condition wait is active", after)
	}
}

// A pending rewrite call is a design launch the planner offers before any build. An active
// condition wait must hold that launch: the planner emits no run request for the item.
func TestConditionWaitHoldsRewriteCallDesignDispatch(t *testing.T) {
	f, l, itemID := splitFixture(t)
	recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F2"}, "c5 asks for unrecorded cause")
	l.cfg.Policy = splitTestDesignPolicy(t, "designer")
	if d := decisionFor(t, l, itemID).decision; d.Action != ActionDispatch || d.RunRequest == nil {
		t.Fatalf("before the wait, pending design call planned as (%s, %q), want a dispatch", d.Action, d.Reason)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.WaitCondition(context.Background(), tx, item.WaitConditionRequest{
			ItemID: itemID, Condition: "proxy-design-convergence-review", Reason: "hold before design", Source: item.ConditionSourceHand, By: "owner",
		})
		return err
	})
	d := decisionFor(t, l, itemID).decision
	if d.Action != ActionHold || d.Reason != ReasonConditionWait || d.RunRequest != nil {
		t.Fatalf("after the wait, design call planned as (%s, %q, run=%v), want condition-wait hold without a run request", d.Action, d.Reason, d.RunRequest != nil)
	}
}

// settleCommittedAnswerThenDispatchCheck commits a conflict answer, settles answer so it advances
// to check, and dispatches check from answer's candidate. It returns the check decision, the
// base, and answer's committed head and run ID.
func settleCommittedAnswerThenDispatchCheck(t *testing.T) (refusalLoopFixture, *Loop, Decision, string, string, string) {
	t.Helper()
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
	lane := l.lanePath(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	// Append to the brief rather than rewrite it: an answer must keep the block's directive.
	briefPath := filepath.Join(lane, "briefs", "item-a.md")
	brief, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, briefPath, string(brief)+"\nClarified c1.\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer")

	ansRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	if handled, err := l.settleNode(context.Background(), d, ansRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v)", handled, err)
	}
	answerHead := runGit(t, lane, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})
	if stop, err := l.pass(context.Background(), &LoopResult{}); err != nil || stop != "" {
		t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &LoopResult{})

	var checkDec Decision
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		checkDec = works["item-a"].Decision
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if checkDec.NodeIndex != 1 || checkDec.RunRequest == nil {
		t.Fatalf("check dispatch = %+v, want node 1", checkDec)
	}
	return f, l, checkDec, base, answerHead, d.RunRequest.RunID
}

// A conflict-answer check that exits without a verdict must not discard answer's committed
// candidate. The first such exit restarts check once against that candidate in a fresh session;
// a repeat holds the item on a judge-unreadable fault. Answer is never restarted from clean trunk.
func TestConflictAnswerCheckNoVerdictPreservesCommittedCandidate(t *testing.T) {
	obstacle := "The check cannot run.\n" +
		"OBSTACLE: tooling\n" +
		"COMMAND: go test ./drain -run '^TestSlow$'\n" +
		"EVIDENCE: the test hangs\n" +
		"PATHS: tools/tillr-drain/drain/workflow.go\n" +
		"RESULT: blocked\n"
	cases := []struct {
		name       string
		report     string
		missingRef bool
	}{
		{name: "blocked with tooling obstacle", report: obstacle},
		{name: "failed without verdict", report: "The check failed before writing a verdict.\nRESULT: failed\n"},
		{name: "empty report", report: ""},
		{name: "report file absent", report: "", missingRef: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l, checkDec, base, answerHead, answerRunID := settleCommittedAnswerThenDispatchCheck(t)
			lane := l.lanePath(checkDec.LaneID)
			ctx := context.Background()

			// First exit: check exits without a verdict.
			rec := makeTerminalRunRecord(t, checkDec, tc.report, l.cfg.Now().UTC())
			if tc.missingRef {
				rec.ArtifactRefs = []run.ArtifactRef{{Kind: "report", Ref: filepath.Join(t.TempDir(), "absent.md")}}
			}
			var res LoopResult
			if handled, err := l.settleNode(ctx, checkDec, rec, tc.report, base, &res, false); err != nil || !handled {
				t.Fatalf("check settleNode = (%v, %v), want (true, nil)", handled, err)
			}
			c, ok := conflictOf(t, f, "item-a")
			if !ok || c.Status != "awaiting" || c.WaitingOn != "design" {
				t.Fatalf("conflict = %+v (ok=%v), want awaiting/design", c, ok)
			}
			if strings.Contains(c.Text, "named no next actor") {
				t.Fatalf("check exit was misread as an empty design run:\n%s", c.Text)
			}
			if got := runGit(t, lane, "rev-parse", "HEAD"); got != answerHead {
				t.Fatalf("lane HEAD = %s, want answer's committed candidate %s", got, answerHead)
			}
			if got := runGit(t, lane, "rev-parse", pinRef(answerRunID)); got != answerHead {
				t.Fatalf("answer pin = %s, want %s", got, answerHead)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE lanes SET state='idle', run_id=NULL, leased_until=NULL WHERE lane_id=?`, checkDec.LaneID)
				return err
			})
			restarted := decisionFor(t, l, "item-a")
			pending := pendingForTest(t, f, "item-a").Decision
			if restarted.decision.Action != ActionDispatch || restarted.decision.Workflow == nil || restarted.decision.Workflow.Name != "conflict-answer" || restarted.decision.NodeIndex != 1 {
				t.Fatalf("after first check exit = %+v, want conflict-answer check (node 1) redispatch, never answer from trunk", restarted.decision)
			}
			if restarted.decision.NodeBaseSHA != answerHead {
				t.Fatalf("restarted check NodeBaseSHA = %s, want answer's committed candidate %s", restarted.decision.NodeBaseSHA, answerHead)
			}
			if !strings.Contains(restarted.decision.RunRequest.RunID, "check-blocked") {
				t.Fatalf("restarted check run = %s, want a check-blocked restart", restarted.decision.RunRequest.RunID)
			}
			if pending.RunRequest.SessionTurn {
				t.Fatalf("restarted check kept a warm session; want a fresh session")
			}

			// Repeat exit: the restarted check also exits without a verdict.
			repeatRec := makeTerminalRunRecord(t, restarted.decision, tc.report, l.cfg.Now().UTC())
			if tc.missingRef {
				repeatRec.ArtifactRefs = []run.ArtifactRef{{Kind: "report", Ref: filepath.Join(t.TempDir(), "absent.md")}}
			}
			if handled, err := l.settleNode(ctx, restarted.decision, repeatRec, tc.report, base, &res, false); err != nil || !handled {
				t.Fatalf("repeat check settleNode = (%v, %v), want (true, nil)", handled, err)
			}
			c, _ = conflictOf(t, f, "item-a")
			if c.Status != "awaiting" || c.WaitingOn != "design" {
				t.Fatalf("conflict after repeat = %+v, want awaiting/design", c)
			}
			// The hold resets the lane, so answer's candidate is kept by its pin ref, not by HEAD.
			if got := runGit(t, lane, "rev-parse", pinRef(answerRunID)); got != answerHead {
				t.Fatalf("answer pin after repeat = %s, want %s", got, answerHead)
			}
			held := decisionFor(t, l, "item-a")
			if held.decision.Action == ActionDispatch && held.decision.NodeIndex == 0 {
				t.Fatalf("repeat check exit restarted answer from trunk: %+v", held.decision)
			}
			if held.decision.Action != ActionHold || held.decision.Reason != ReasonJudgeUnreadable {
				t.Fatalf("decision after repeat = %+v, want ActionHold/%s", held.decision, ReasonJudgeUnreadable)
			}
		})
	}
}

func TestConflictAnswerPreCheckFailsFastBeforeCheck(t *testing.T) {
	t.Run("missing path settles answer-contradiction and never dispatches check", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
		l.cfg.Steps = steps
		d, base := seedAnswerNodeDispatch(t, f, l, "docs/answer-item-a.md")
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		if err := os.MkdirAll(filepath.Join(lane, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(lane, "docs", "answer-item-a.md"), "# Clarify item-a\n\n- **c1:** the loader is in `docs/nothere/loader.md`.\n")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "design answer citing a missing path")

		rec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
		var res LoopResult
		handled, err := l.settleNode(context.Background(), d, rec, "Updated.\nRESULT: done\n", base, &res, false)
		if err != nil || !handled {
			t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
		}
		c, ok := conflictOf(t, f, "item-a")
		if !ok || c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != rec.RunID {
			t.Fatalf("conflict = %+v (ok=%v), want raised/design DesignRunID=%s", c, ok, rec.RunID)
		}
		if !strings.Contains(c.Text, "Deterministic path/symbol pre-check") || !strings.Contains(c.Text, "docs/nothere/loader.md") {
			t.Fatalf("conflict text lacks the pre-check finding:\n%s", c.Text)
		}
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			outcomes, err := workflowOutcomes(r, d.ItemID, d.Attempt)
			if err != nil {
				return err
			}
			if outcomes["answer"] != "failed" || outcomes["check"] != "" {
				t.Fatalf("outcomes = %v, want answer=failed check=''", outcomes)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestConflictAnswerPreCheckCarvedOutAdvancesAndIdenticalRepeatRoutesWhale(t *testing.T) {
	t.Run("carved-out new file advances answer to check without raising", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
		l.cfg.Steps = steps
		d, base := seedAnswerNodeDispatch(t, f, l, "docs/answer-item-a.md")
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		if err := os.MkdirAll(filepath.Join(lane, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(lane, "docs", "answer-item-a.md"), "# Clarify item-a\n\n- **c1:** `docs/nothere/loader.md` is a new file to create.\n")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "design answer carving out a new file")

		rec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
		var res LoopResult
		if _, err := l.settleNode(context.Background(), d, rec, "Updated.\nRESULT: done\n", base, &res, false); err != nil {
			t.Fatalf("settleNode err = %v", err)
		}
		if c, ok := conflictOf(t, f, "item-a"); ok && c.Status == "raised" {
			t.Fatalf("carved-out answer raised a contradiction: %+v", c)
		}
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			works, _, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			if works["item-a"] == nil || works["item-a"].Decision.NodeIndex != 1 {
				t.Fatalf("works[item-a] = %+v, want check node (NodeIndex=1)", works["item-a"])
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("identical deterministic finding on repeat returns to design", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
		l.cfg.Steps = steps
		d, base := seedAnswerNodeDispatch(t, f, l, "docs/answer-item-a.md")
		lane := l.lanePath(d.LaneID)
		runGit(t, lane, "checkout", "-q", "--detach", base)
		if err := os.MkdirAll(filepath.Join(lane, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(lane, "docs", "answer-item-a.md"), "# Clarify item-a\n\n- **c1:** the loader is in `docs/nothere/loader.md`.\n")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "design answer v1 citing a missing path")
		rec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		if handled, err := l.settleNode(context.Background(), d, rec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
			t.Fatalf("answer v1 settleNode = (%v, %v)", handled, err)
		}
		c1, ok := conflictOf(t, f, "item-a")
		if !ok || c1.Status != "raised" || c1.WaitingOn != "design" {
			t.Fatalf("after v1 conflict = %+v (ok=%v), want raised/design", c1, ok)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
			return err
		})
		p2 := decisionFor(t, l, "item-a")
		ok2, work2, err := l.applyPlan(context.Background(), p2, base, l.cfg.Now())
		if err != nil || !ok2 {
			t.Fatalf("applyPlan attempt 2: ok=%v err=%v", ok2, err)
		}
		d2 := work2.Decision
		runGit(t, lane, "checkout", "-q", "--detach", base)
		if err := os.MkdirAll(filepath.Join(lane, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(lane, "docs", "answer-item-a.md"), "# Clarify item-a\n\n- **c1:** still in `docs/nothere/loader.md`.\n")
		runGit(t, lane, "add", ".")
		runGit(t, lane, "commit", "-qm", "design answer v2 with the same missing path")
		rec2 := makeTerminalRunRecord(t, d2, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec2) })
		if handled, err := l.settleNode(context.Background(), d2, rec2, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
			t.Fatalf("answer v2 settleNode = (%v, %v)", handled, err)
		}
		cFinal, ok := conflictOf(t, f, "item-a")
		if !ok || cFinal.Status != "raised" || cFinal.WaitingOn != "design" {
			t.Fatalf("identical deterministic repeat must remain raised on design, got %+v (ok=%v)", cFinal, ok)
		}
	})
}
