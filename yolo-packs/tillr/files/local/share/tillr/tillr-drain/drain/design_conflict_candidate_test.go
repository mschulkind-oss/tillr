package drain

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

type landingDesignSteps struct {
	recordingSteps
	root      string
	storePath string
	gates     atomic.Int32
	lands     atomic.Int32
	verdicts  atomic.Int32
}

func (s *landingDesignSteps) Gate(_ context.Context, _ Candidate) (GateOutcome, error) {
	s.gates.Add(1)
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *landingDesignSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	s.lands.Add(1)
	if out, err := exec.CommandContext(ctx, "git", "-C", s.root, "update-ref", "refs/heads/"+TrunkRef, c.HeadSHA).CombinedOutput(); err != nil {
		return LandOutcome{}, fmt.Errorf("update-ref refs/heads/%s: %v: %s", TrunkRef, err, out)
	}
	// Like the real lander, leave a receipt so origin reconciliation recognizes
	// this as an internal landing. A block answer is not a final item landing.
	kind := c.LandingKind
	if c.BlockConflict != nil {
		kind = land.KindEarly
	}
	st, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return LandOutcome{}, err
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		return land.SeedLandings(tx, land.SeedLanding{
			LandingID: "landing-" + c.RunID, ItemID: c.ItemID, RunID: c.RunID,
			Kind: kind, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA,
			TrunkBefore: c.BaseSHA, TrunkAfter: c.HeadSHA,
		})
	}); err != nil {
		return LandOutcome{}, err
	}
	return LandOutcome{Result: LandLanded, TrunkAfter: c.HeadSHA}, nil
}

func (s *landingDesignSteps) Verdict(_ context.Context, _ Candidate, _ string) error {
	s.verdicts.Add(1)
	return nil
}

func (s *landingDesignSteps) ItemState(ctx context.Context, id, _, state string, _ ...item.WaitingOn) error {
	if s.storePath == "" {
		return nil
	}
	st, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, id)
		return err
	})
}

// Reproduces the 2026-11-27 stall where a finished design run answering a builder's
// conflict became a drain.candidate and released its lane (examination-ended), then
// sat unjudged forever because the standalone gate and land coordinators required
// itemState == Ready while the item stayed blocked waiting on design.
func TestDesignConflictCandidateGatedAndRecordedByCoordinators(t *testing.T) {
	f, l := designConflictFixture(t)
	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s' '{"index":{"documents":[{"path":"briefs/item-a.md","questions":[]}]}}'`}
	l.questions = &VantageQuestions{Root: f.root, Command: l.cfg.QuestionsCmd}

	// Dispatch the design seat for item-a's builder conflict.
	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch || p.decision.Seat != "design" || p.decision.BlockConflict == nil {
		t.Fatalf("expected design conflict dispatch, got %+v", p.decision)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan design dispatch: ok=%v err=%v", ok, err)
	}
	d := work.Decision
	designRunID := d.RunRequest.RunID

	// The design run amends item-a's block, commits it, and exits 0.
	lane := l.lanePath(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** the first criterion, clarified by the design seat\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer for item-a conflict")
	head := runGit(t, lane, "rev-parse", "HEAD")
	if head == base {
		t.Fatal("design run commit did not advance HEAD")
	}

	at := l.cfg.Now().UTC()
	rec := run.Record{
		RunID:        designRunID,
		ItemID:       "item-a",
		LaneID:       d.LaneID,
		Backend:      d.RunRequest.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    at.Format(time.RFC3339),
		FinishedAt:   at.Format(time.RFC3339),
		EndCause:     run.EndNormalExit,
		ArtifactRefs: []run.ArtifactRef{},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})

	// Activate both standalone coordinators (gate and land) so the scheduling pass
	// delegates candidate judging to them, matching a running loop.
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

	ctx := context.Background()
	var result LoopResult
	// Pass 1 settles the finished design run into drain.candidate and releases examination.
	seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), designRunID, "", base)
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("settle pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)

	if candCount := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, candidateReadyKind, designRunID); candCount != 1 {
		t.Fatalf("drain.candidate count for %s = %d, want 1", designRunID, candCount)
	}

	// While nothing is acting on the settled candidate, drain why must name what
	// the candidate is waiting for rather than naming the finished design run as mover.
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		ans, err := Why(r, Pass{Now: l.cfg.Now().Format(time.RFC3339), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		if len(ans.Rows) != 1 {
			t.Fatalf("why rows = %+v, want 1", ans.Rows)
		}
		row := ans.Rows[0]
		if row.Decision.From != "candidate" || row.Reason != ActionJudge {
			t.Fatalf("why row = %+v, want from=candidate reason=%s", row, ActionJudge)
		}
		if strings.Contains(row.Mover, designRunID) {
			t.Errorf("idle candidate mover names finished run %s: %q", designRunID, row.Mover)
		}
		if !strings.Contains(row.Mover, "waiting for gate") {
			t.Errorf("idle candidate mover = %q, want it to name what it is waiting for (gate)", row.Mover)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Step 4 (gate coordinator) must claim and gate the blocked item's design candidate.
	l.scanAndGate(ctx, &result)
	l.examinations.Wait()
	if steps.gates.Load() != 1 {
		t.Fatalf("gate coordinator ran %d gate(s) for design conflict candidate, want 1", steps.gates.Load())
	}
	if gatedCount := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, candidateGatedKind, designRunID); gatedCount != 1 {
		t.Fatalf("drain.candidate-gated count for %s = %d, want 1", designRunID, gatedCount)
	}

	// Step 5 (land coordinator) must claim, land, and record the block answer.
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
		t.Fatalf("land coordinator ran %d land(s) for design conflict candidate, want 1", steps.lands.Load())
	}

	// Item leaves the waiting-on-design state, its conflict is recorded as answered,
	// and the planner now dispatches the build seat with the answer.
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "answered" || c.WaitingOn != "build" || c.AnswerHead != head {
		t.Fatalf("item-a conflict after design answer = %+v (ok=%v), want answered/build head=%s", c, ok, head)
	}
	if next := decisionFor(t, l, "item-a").decision; next.Action != ActionDispatch || next.Reason != ReasonConflictAnswered || next.BlockConflict != nil {
		t.Fatalf("next plan for item-a after design answer = %+v, want dispatch %s without BlockConflict", next, ReasonConflictAnswered)
	}
}

func TestWhyIdleCandidateNamesWaitInsteadOfFinishedRun(t *testing.T) {
	cases := []struct {
		name      string
		gated     bool
		wantMover string
	}{
		{name: "ungated candidate", gated: false, wantMover: "waiting for gate"},
		{name: "gated candidate", gated: true, wantMover: "waiting for landing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			runID := "run-item-a-a1"
			now := l.cfg.Now().UTC()
			fixtureWrite(t, f, func(tx *store.Tx) error {
				c := Candidate{
					ItemID:  "item-a",
					RunID:   runID,
					LaneID:  "lane-1",
					BaseSHA: base,
					HeadSHA: base,
				}
				d := Decision{
					Action: ActionDispatch,
					ItemID: "item-a",
					LaneID: "lane-1",
					RunRequest: &run.Request{
						RunID:   runID,
						ItemID:  "item-a",
						LaneID:  "lane-1",
						Backend: "fixture",
					},
				}
				work := pendingWork{
					Decision: d,
					BaseSHA:  base,
				}
				if err := appendEffect(tx, dispatchStartedKind, runID, work, now); err != nil {
					return err
				}
				if err := appendEffect(tx, candidateReadyKind, runID, c, now); err != nil {
					return err
				}
				if tc.gated {
					if err := appendEffect(tx, candidateGatedKind, runID, c, now); err != nil {
						return err
					}
				}
				return nil
			})

			s := openFixture(t, f.storePath)
			defer s.Close()
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				ans, err := Why(r, Pass{Now: now.Format(time.RFC3339), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
				if err != nil {
					return err
				}
				if len(ans.Rows) != 1 {
					t.Fatalf("why rows = %+v, want 1", ans.Rows)
				}
				row := ans.Rows[0]
				if row.Decision.From != "candidate" {
					t.Fatalf("from = %q, want candidate (%+v)", row.Decision.From, row)
				}
				if strings.Contains(row.Mover, runID) {
					t.Fatalf("idle candidate mover names finished run %s: %q", runID, row.Mover)
				}
				if !strings.Contains(row.Mover, tc.wantMover) {
					t.Fatalf("idle candidate mover = %q, want %q", row.Mover, tc.wantMover)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConflictAnswerCandidateGatedAndLandedWhileBlocked(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`)
		return err
	})
	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s' '{"index":{"documents":[{"path":"briefs/item-a.md","questions":[]}]}}'`}
	l.questions = &VantageQuestions{Root: f.root, Command: l.cfg.QuestionsCmd}

	// Dispatch the answer stage of conflict-answer@v1 for item-a's blocked conflict.
	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch || p.decision.Seat != "design" || p.decision.BlockConflict == nil {
		t.Fatalf("expected design conflict dispatch, got %+v", p.decision)
	}
	if p.decision.Workflow == nil || p.decision.Workflow.Name != "conflict-answer" || p.decision.NodeIndex != 0 {
		t.Fatalf("expected conflict-answer@v1 node 0, got workflow=%+v nodeIndex=%d", p.decision.Workflow, p.decision.NodeIndex)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan answer dispatch: ok=%v err=%v", ok, err)
	}
	d := work.Decision
	answerRunID := d.RunRequest.RunID
	seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), answerRunID, "", base)

	// The design seat commits the answer and exits 0.
	if err := os.MkdirAll(l.laneDirPath(d.LaneID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.laneDirPath(d.LaneID), FenceFile), []byte("briefs/item-a.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lane := l.lanePath(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** the first criterion, clarified by the design seat\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer for item-a conflict")
	head := runGit(t, lane, "rev-parse", "HEAD")
	if head == base {
		t.Fatal("design run commit did not advance HEAD")
	}

	reportPath := filepath.Join(t.TempDir(), "answer-report.md")
	if err := os.WriteFile(reportPath, []byte("Updated item-a block.\nRESULT: done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := l.cfg.Now().UTC()
	answerRec := run.Record{
		RunID:        answerRunID,
		ItemID:       "item-a",
		LaneID:       d.LaneID,
		Backend:      d.RunRequest.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    at.Format(time.RFC3339),
		FinishedAt:   at.Format(time.RFC3339),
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

	ctx := context.Background()
	var result LoopResult
	// Pass 1 settles the answer stage and advances the workflow to check.
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("answer settle pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)

	// Pass 2 dispatches the check stage.
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)

	// Locate the dispatched check run.
	var checkRunID string
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		w := works["item-a"]
		if w == nil || w.Decision.RunRequest == nil || w.Decision.NodeIndex != 1 || w.Decision.RunRequest.NodeID != "check" {
			t.Fatalf("expected check stage pending work, got %+v", w)
		}
		checkRunID = w.Decision.RunRequest.RunID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Write a passing verdict artifact for the check stage and mark it exited 0.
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
		RunID:        checkRunID,
		ItemID:       "item-a",
		LaneID:       d.LaneID,
		Backend:      d.RunRequest.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    at.Add(time.Second).Format(time.RFC3339),
		FinishedAt:   at.Add(time.Second).Format(time.RFC3339),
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

	// Activate both standalone coordinators (gate and land).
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

	// Pass 3 settles the check stage into drain.candidate.
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("check settle pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)
	if candCount := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, candidateReadyKind, checkRunID); candCount != 1 {
		t.Fatalf("drain.candidate count for %s = %d, want 1", checkRunID, candCount)
	}

	// Answer's fast document checks ran 1 gate before advancing to check, and the gate
	// coordinator must run 1 gate on the conflict-answer@v1 candidate while item-a is blocked.
	l.scanAndGate(ctx, &result)
	l.examinations.Wait()
	if steps.gates.Load() != 2 {
		t.Fatalf("gate calls = %d for conflict-answer@v1 candidate, want 2 (answer fast check + gate coordinator)", steps.gates.Load())
	}
	if gatedCount := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, candidateGatedKind, checkRunID); gatedCount != 1 {
		t.Fatalf("drain.candidate-gated count for %s = %d, want 1", checkRunID, gatedCount)
	}

	// Land coordinator must land the candidate and record the block answer.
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
		t.Fatalf("land coordinator ran %d land(s) for conflict-answer@v1 candidate, want 1", steps.lands.Load())
	}

	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "answered" || c.WaitingOn != "build" || c.AnswerHead != head {
		t.Fatalf("item-a conflict after conflict-answer@v1 = %+v (ok=%v), want answered/build head=%s", c, ok, head)
	}
}

func TestRestartedLoopPicksUpStoredConflictAnswerCandidate(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified by stored candidate\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "stored design answer for item-a")
	head := runGit(t, lane, "rev-parse", "HEAD")

	c, ok := conflictOf(t, f, "item-a")
	if !ok {
		t.Fatal("missing initial conflict for item-a")
	}
	wf, err := loadWorkflow(f.root, "conflict-answer@v1", l.cfg.Policy)
	if err != nil {
		t.Fatal(err)
	}
	runID := "run-item-a-a1-n2"
	now := l.cfg.Now().UTC()
	verdictPath := filepath.Join(nodeOutputsDir(f.root, runID), "verdict")
	if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verdictPath, []byte(`{"verdict":"pass","read_paths":["briefs/item-a.md"],"contradictions":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), runID, "", base)

	// Record a pre-existing conflict-answer@v1 candidate in the store while item-a is blocked.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		d := Decision{
			Action:        ActionDispatch,
			ItemID:        "item-a",
			LaneID:        "lane-1",
			Seat:          "review",
			Workflow:      wf,
			NodeIndex:     1,
			NodeBaseSHA:   base,
			BlockConflict: &c,
			RunRequest: &run.Request{
				RunID:    runID,
				ItemID:   "item-a",
				LaneID:   "lane-1",
				Backend:  "fixture",
				NodeID:   "check",
				Workflow: "conflict-answer@v1",
			},
		}
		work := pendingWork{
			Decision: d,
			BaseSHA:  base,
		}
		if err := appendEffect(tx, dispatchStartedKind, runID, work, now); err != nil {
			return err
		}
		cand := Candidate{
			ItemID:        "item-a",
			RunID:         runID,
			LaneID:        "lane-1",
			Worktree:      lane,
			BaseSHA:       base,
			HeadSHA:       head,
			BlockConflict: &c,
		}
		return appendEffect(tx, candidateReadyKind, runID, cand, now)
	})

	// Start a fresh loop with active coordinators on the store that already holds the candidate.
	l2, err := NewLoop(l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l2.cfg.Steps = steps
	l2.cfg.Lanes = []string{"lane-1"}
	l2.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s' '{"index":{"documents":[{"path":"briefs/item-a.md","questions":[]}]}}'`}
	l2.questions = &VantageQuestions{Root: f.root, Command: l2.cfg.QuestionsCmd}
	l2.mu.Lock()
	l2.gateLand.Gate.Active = true
	l2.gateLand.Land.Active = true
	l2.mu.Unlock()
	defer func() {
		l2.mu.Lock()
		l2.gateLand.Gate.Active = false
		l2.gateLand.Land.Active = false
		l2.mu.Unlock()
	}()

	ctx := context.Background()
	var result LoopResult
	if stop, err := l2.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("fresh loop pass on stored candidate: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l2, &result)

	l2.scanAndGate(ctx, &result)
	l2.examinations.Wait()
	if steps.gates.Load() != 1 {
		t.Fatalf("fresh loop ran %d gate(s) on stored conflict-answer candidate, want 1", steps.gates.Load())
	}
	l2.scanAndLand(ctx, &result)
	l2.examinations.Wait()
	for {
		comp, ok := l2.tryRecvCompletion()
		if !ok {
			break
		}
		if comp.outcome.err != nil || comp.outcome.stop != "" {
			t.Fatalf("coordinator completion: step=%s stop=%q err=%v", comp.step, comp.outcome.stop, comp.outcome.err)
		}
	}
	if steps.lands.Load() != 1 {
		t.Fatalf("fresh loop ran %d land(s) on stored conflict-answer candidate, want 1", steps.lands.Load())
	}
	got, ok := conflictOf(t, f, "item-a")
	if !ok || got.Status != "answered" || got.WaitingOn != "build" || got.AnswerHead != head {
		t.Fatalf("item-a conflict after fresh loop pass = %+v (ok=%v), want answered/build head=%s", got, ok, head)
	}
}

func TestPendingWorkStateEligibleBlockConflictAndFinished(t *testing.T) {
	def := definition.Definition{
		Ready:    "ready",
		Blocked:  "blocked",
		Closed:   "closed",
		Finished: []string{"landed", "closed", "resolved-elsewhere"},
	}
	wf := &Workflow{Name: "conflict-answer", Version: 1}
	bc := &item.Conflict{ConflictID: "c1", ItemID: "item-a", WaitingOn: "design"}

	cases := []struct {
		name      string
		work      *pendingWork
		itemState string
		want      bool
	}{
		{name: "ready without conflict", work: &pendingWork{Decision: Decision{Workflow: wf}}, itemState: "ready", want: true},
		{name: "blocked with decision block conflict and workflow", work: &pendingWork{Decision: Decision{Workflow: wf, BlockConflict: bc}}, itemState: "blocked", want: true},
		{name: "blocked with decision block conflict without workflow", work: &pendingWork{Decision: Decision{BlockConflict: bc}}, itemState: "blocked", want: true},
		{name: "blocked with candidate block conflict and workflow", work: &pendingWork{Decision: Decision{Workflow: wf}, Candidate: &Candidate{BlockConflict: bc}}, itemState: "blocked", want: true},
		{name: "blocked without block conflict and without workflow", work: &pendingWork{Decision: Decision{}}, itemState: "blocked", want: false},
		{name: "blocked without block conflict and with workflow", work: &pendingWork{Decision: Decision{Workflow: wf}}, itemState: "blocked", want: false},
		{name: "blocked with nil work", work: nil, itemState: "blocked", want: false},
		{name: "finished landed with block conflict", work: &pendingWork{Decision: Decision{Workflow: wf, BlockConflict: bc}}, itemState: "landed", want: false},
		{name: "finished closed with block conflict", work: &pendingWork{Decision: Decision{Workflow: wf, BlockConflict: bc}}, itemState: "closed", want: false},
		{name: "finished resolved-elsewhere with block conflict", work: &pendingWork{Decision: Decision{Workflow: wf, BlockConflict: bc}}, itemState: "resolved-elsewhere", want: false},
		{name: "empty state with block conflict", work: &pendingWork{Decision: Decision{Workflow: wf, BlockConflict: bc}}, itemState: "", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pendingWorkStateEligible(def, tc.work, tc.itemState); got != tc.want {
				t.Fatalf("pendingWorkStateEligible(%q) = %v, want %v", tc.itemState, got, tc.want)
			}
		})
	}
}
