package drain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type settleRecoverySteps struct {
	recordingSteps
	t      *testing.T
	f      refusalLoopFixture
	runs   []run.Request
	gated  []string
	landed []string
}

func (s *settleRecoverySteps) Run(_ context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	return run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited}, "RESULT: done\n", nil
}

func (s *settleRecoverySteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gated = append(s.gated, c.HeadSHA)
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *settleRecoverySteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	s.landed = append(s.landed, c.HeadSHA)
	trunkBefore := runGit(s.t, s.f.root, "rev-parse", TrunkRef)
	runGit(s.t, s.f.root, "cherry-pick", "--no-commit", c.HeadSHA)
	runGit(s.t, s.f.root, "commit", "-qm", "land "+c.ItemID)
	trunkAfter := runGit(s.t, s.f.root, "rev-parse", TrunkRef)
	fixtureLanding(s.t, s.f.storePath, c)
	return LandOutcome{Result: LandLanded, TrunkBefore: trunkBefore, TrunkAfter: trunkAfter}, nil
}

func TestClearSettleFailedFaultOnPinnedVerifiedCandidateSettlesWithoutNewAttempt(t *testing.T) {
	f, l := passFixture(t, "item-a")
	steps := &settleRecoverySteps{t: t, f: f}
	l.cfg.Steps = steps
	l.cfg.Lanes = []string{"lane-1"}
	var report strings.Builder
	l.cfg.Report = &report

	wf := &Workflow{
		Name:    "planned-build",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
			{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only", JudgeClasses: []string{"verification-only"}},
		},
		Edges: []WorkflowEdge{
			{From: "plan", To: "build"},
			{From: "build", To: "verify"},
		},
		Exit: &WorkflowExit{
			EvaluatorSlot:     "verify",
			RequiresNodes:     []string{"plan", "build", "verify"},
			RequiresCandidate: "commit_required",
		},
	}

	itemBase := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")
	runGit(t, lane, "checkout", "-B", LaneBranch(f.laneRoot, "lane-1"), itemBase)
	if err := os.MkdirAll(filepath.Join(lane, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "tools/item-a/work.txt"), "verified work\n")
	runGit(t, lane, "add", "tools/item-a/work.txt")
	runGit(t, lane, "commit", "-qm", "feat: verified candidate")
	candHead := runGit(t, lane, "rev-parse", "HEAD")

	candTree := runGit(t, lane, "rev-parse", "HEAD^{tree}")
	verifyRunID := "run-item-a-a1-n3"
	runGit(t, f.root, "update-ref", pinRef(verifyRunID), candHead)
	if err := os.MkdirAll(RunDir(f.root, verifyRunID), 0o755); err != nil {
		t.Fatal(err)
	}
	wfJSON, err := json.Marshal(wf)
	if err != nil {
		t.Fatal(err)
	}
	rawVerdict, err := json.Marshal(item.JudgeOutput{
		EvaluatedHead: candHead,
		EvaluatedTree: candTree,
		Outcome:       "pass",
		Verdicts: []item.JudgeEntry{{
			CriterionID:   "c1",
			CriterionHash: item.CriterionHash("the first criterion of item-a"),
			Verdict:       "done",
			ClaimClass:    item.ClaimVerification,
			Reason:        "verified",
			Evidence:      []string{"commit:" + candHead},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wfSum := sha256.Sum256(wfJSON)
	receipt, err := json.Marshal(JudgeReceipt{
		Options: item.JudgeOptions{
			EvaluatorBinding: item.EvaluatorBinding{
				Workflow:      "planned-build@v1",
				EvaluatorNode: "verify",
				GraphSHA256:   hex.EncodeToString(wfSum[:]),
			},
			ItemID:      "item-a",
			Head:        candHead,
			Tree:        candTree,
			Actor:       "verify",
			JudgedActor: "fixture",
			At:          l.cfg.Now().UTC(),
		},
		Raw: rawVerdict,
		Request: run.Request{
			RunID:   verifyRunID,
			ItemID:  "item-a",
			LaneID:  "lane-1",
			Backend: "fixture",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, verifyRunID), judgeReceiptFile), receipt, 0o600); err != nil {
		t.Fatal(err)
	}
	// Reset lane to itemBase so staging must restore from the run pin.
	runGit(t, lane, "reset", "--hard", itemBase)

	// Advance trunk so the next pass must rebase the pinned candidate onto moved trunk.
	writeForkFile(t, filepath.Join(f.root, "other.txt"), "trunk moved\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "chore: move trunk")

	d := Decision{
		ItemID:           "item-a",
		LaneID:           "lane-1",
		Attempt:          1,
		Seat:             "verify",
		SelectedWorkflow: "planned-build@v1",
		WorkflowSource:   "repo",
		Workflow:         wf,
		NodeIndex:        2,
		NodeBaseSHA:      candHead,
		RunRequest: &run.Request{
			RunID:   verifyRunID,
			ItemID:  "item-a",
			LaneID:  "lane-1",
			Backend: "fixture",
		},
	}

	var faultSeq int64
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().UTC()
		if _, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, source, graph) VALUES(?,?,?,?) ON CONFLICT(item_id) DO UPDATE SET workflow=excluded.workflow, source=excluded.source, graph=excluded.graph`, "item-a", "planned-build@v1", "repo", string(wfJSON)); err != nil {
			return err
		}
		if err := recordPassDecision(tx, d, at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, verifyRunID, pendingWork{Decision: d, BaseSHA: itemBase}, at); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?,?,?,?,?,?,?)`, verifyRunID, "item-a", "lane-1", "fixture", run.StateExited, at.UnixMilli(), at.UnixMilli()); err != nil {
			return err
		}
		for i, id := range []string{"plan", "build", "verify"} {
			rid := attemptRunID("item-a", 1) + "-n" + string(rune('1'+i))
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES(?,?,?,?,'passed')`, "item-a", 1, id, rid); err != nil {
				return err
			}
		}
		if err := appendEffect(tx, examinationDoneKind, verifyRunID, struct{}{}, at); err != nil {
			return err
		}
		seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), verifyRunID, "", itemBase)
		fault := ItemFault{
			ItemID:  "item-a",
			RunID:   verifyRunID,
			LaneID:  "lane-1",
			HeadSHA: candHead,
			Reason:  ReasonSettleFailed,
			Detail:  "settle: simulated settle failure after verify",
		}
		var err error
		faultSeq, err = l.appendItemFaultTx(tx, fault)
		return err
	})

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return ClearItemFault(tx, "item-a", faultSeq, l.cfg.Now().UTC())
	})

	runCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := l.Run(runCtx)
	if err != nil {
		t.Logf("report:\n%s", report.String())
		t.Fatalf("l.Run after clear-fault: %v", err)
	}
	if res.Landed != 1 {
		t.Logf("report:\n%s", report.String())
		fixtureRead(t, f, func(r *store.Reader) error {
			rows, _ := r.Query(`SELECT seq, kind, object_id FROM events ORDER BY seq`)
			if rows != nil {
				defer rows.Close()
				for rows.Next() {
					var seq int64
					var kind string
					var oid *string
					_ = rows.Scan(&seq, &kind, &oid)
					id := ""
					if oid != nil {
						id = *oid
					}
					t.Logf("ev %d: %s %s", seq, kind, id)
				}
			}
			var payload string
			_ = r.QueryRow(`SELECT payload FROM events WHERE kind = 'drain.refusal' ORDER BY seq DESC LIMIT 1`).Scan(&payload)
			why, _ := Why(r, Pass{StorePath: f.storePath, Now: l.cfg.Now().Format(time.RFC3339), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
			t.Logf("gated=%v landed=%v last_refusal=%s why=%+v", steps.gated, steps.landed, payload, why.Rows)
			return nil
		})
		t.Fatalf("Landed = %d, want 1 (stop=%q, detail=%q)", res.Landed, res.Stop, res.Detail)
	}
	if len(steps.runs) != 0 {
		t.Fatalf("launched %d worker runs after clear-fault, want 0: %+v", len(steps.runs), steps.runs)
	}
	if len(steps.gated) != 1 {
		t.Fatalf("gated %d times, want 1", len(steps.gated))
	}
	if steps.gated[0] != candHead {
		t.Fatalf("gated = %s, want pinned candidate %s", steps.gated[0], candHead)
	}
	if len(steps.landed) != 1 || steps.landed[0] != candHead {
		t.Fatalf("landed = %v, want [%s]", steps.landed, candHead)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var maxAttempt int
		if err := r.QueryRow(`SELECT COALESCE(MAX(attempt), 0) FROM node_runs WHERE item_id = 'item-a'`).Scan(&maxAttempt); err != nil {
			return err
		}
		if maxAttempt != 1 {
			t.Fatalf("max attempt = %d, want 1 (no new attempt allocated)", maxAttempt)
		}
		return nil
	})
}

func TestReadOnlyStepStagedOnLaneAheadOfItemBaseEndsClean(t *testing.T) {
	f, l := passFixture(t, "item-a")
	steps := &settleRecoverySteps{t: t, f: f}
	l.cfg.Steps = steps
	l.cfg.Lanes = []string{"lane-1"}

	wf := &Workflow{
		Name:    "planned-build",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{
			{From: "plan", To: "build"},
		},
		Exit: &WorkflowExit{
			RequiresNodes:     []string{"plan", "build"},
			RequiresCandidate: "commit_required",
		},
	}

	itemBase := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")
	runGit(t, lane, "checkout", "-B", LaneBranch(f.laneRoot, "lane-1"), itemBase)
	if err := os.MkdirAll(filepath.Join(lane, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "tools/item-a/prior.txt"), "prior commit on lane\n")
	runGit(t, lane, "add", "tools/item-a/prior.txt")
	runGit(t, lane, "commit", "-qm", "feat: prior commit ahead of item base")
	aheadHead := runGit(t, lane, "rev-parse", "HEAD")

	runID := "run-item-a-a2-n1"
	runGit(t, f.root, "update-ref", pinRef(runID), aheadHead)

	// Stage a read-only plan step on the lane whose HEAD is ahead of itemBase
	// (via KeptHeadSHA, keeping the commit on the lane).
	d := Decision{
		ItemID:      "item-a",
		LaneID:      "lane-1",
		Attempt:     2,
		Seat:        "plan",
		Workflow:    wf,
		NodeIndex:   0,
		NodeBaseSHA: itemBase,
		RetryCandidate: &RetryCandidate{
			Available: true,
			RunID:     runID,
			HeadSHA:   aheadHead,
			BaseSHA:   itemBase,
			Origin:    internalplanner.RetryOriginAutomatic,
		},
		RunRequest: &run.Request{
			RunID:      runID,
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "pi",
			WorkingDir: WorktreeDir,
		},
	}

	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().UTC()
		if err := recordPassDecision(tx, d, at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: d, BaseSHA: itemBase}, at); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES(?,?,?,?, 'running')`, "item-a", 2, "plan", runID); err != nil {
			return err
		}
		return nil
	})

	result := &LoopResult{}
	staged, err := l.stageDispatches(ctx, []Decision{d}, itemBase, result)
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("staged = %d, want 1", len(staged))
	}
	if staged[0].NodeBaseSHA != aheadHead {
		t.Fatalf("staged NodeBaseSHA = %s, want lane HEAD %s (not item base %s)", staged[0].NodeBaseSHA, aheadHead, itemBase)
	}

	// Settle the read-only step with no new commit and clean tree.
	rec := run.Record{RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "pi", State: run.StateExited, ExitCode: intPtr(0)}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		ts := l.cfg.Now().UTC().UnixMilli()
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at) VALUES(?,?,?,?,?,0,?,?)`, runID, "item-a", "lane-1", "pi", run.StateExited, ts, ts)
		return err
	})
	// Write a report artifact so the agent step settles cleanly.
	reportDir := filepath.Join(l.laneDirPath("lane-1"), "scratch", runID)
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(reportDir, "report.md")
	if err := os.WriteFile(reportPath, []byte("Plan complete.\nRESULT: done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec.ArtifactRefs = []run.ArtifactRef{{Kind: "report", Ref: reportPath}}

	outcome := l.settle(ctx, staged[0], rec, "Plan complete.\nRESULT: done\n", itemBase, "1", l.cfg.Now().UTC(), result, &PassTiming{TickID: "1", AtMS: time.Now().UnixMilli()}, nil, true)
	if outcome.err != nil || outcome.stop != "" {
		t.Fatalf("settle outcome = %+v, want clean settlement without error or stop", outcome)
	}
	if result.RefusedSteps[RefusalFence] != 0 || result.Rejected != 0 {
		t.Fatalf("read-only step was refused: rejected=%d refused=%+v", result.Rejected, result.RefusedSteps)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var nodeOutcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id = ?`, runID).Scan(&nodeOutcome); err != nil {
			return err
		}
		if nodeOutcome != "passed" {
			t.Fatalf("node_runs.outcome = %q, want passed", nodeOutcome)
		}
		var refusals int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.refusal' AND object_id = ?`, runID).Scan(&refusals); err != nil {
			return err
		}
		if refusals != 0 {
			t.Fatalf("recorded %d refusals, want 0", refusals)
		}
		return nil
	})
	_ = json.Marshal
	_ = strings.TrimSpace
}
