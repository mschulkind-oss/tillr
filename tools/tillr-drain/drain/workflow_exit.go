package drain

import (
	"context"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/candland"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func workflowAttemptDone(r *store.Reader, w *Workflow, itemID string, attempt int, outcomes map[string]string) (bool, error) {
	if workflowDone(w, outcomes) {
		return true, nil
	}
	if outcomes["work"] != "skipped" {
		return false, nil
	}
	allowedSkip := false
	nc, err := attemptNoChangeFinding(r, itemID, attempt)
	if err != nil {
		return false, err
	}
	if nc != nil && nc.NodeID == "plan" {
		allowedSkip = true
	} else {
		allowedSkip, err = attemptPlanQuickRefused(r, itemID, attempt)
		if err != nil {
			return false, err
		}
	}
	if !allowedSkip {
		return false, nil
	}
	for _, id := range workflow.RequiredWorkflowNodes(w) {
		if id == "work" && outcomes[id] == "skipped" {
			continue
		}
		if outcomes[id] != "passed" {
			return false, nil
		}
	}
	return true, nil
}

func (l *Loop) finishWorkflow(ctx context.Context, d Decision, rec run.Record, base, head string, result *LoopResult) (bool, error) {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return true, err
	}
	defer s.Close()
	done := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		outcomes, err := workflowOutcomes(tx.Reader(), d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		done, err = workflowAttemptDone(tx.Reader(), d.Workflow, d.ItemID, d.Attempt, outcomes)
		if err != nil {
			return err
		}
		if !done && d.SplitDonor != nil && evaluatorNode(d) && outcomes[evaluatorSlot(d.Workflow)] == "passed" {
			done = true
		}
		if !done {
			return nil
		}
		for i, stage := range d.Workflow.Stages {
			if outcomes[stage.ID] == "" {
				_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?, 'skipped') ON CONFLICT(item_id,attempt,node_id) DO NOTHING`, d.ItemID, d.Attempt, stage.ID, attemptRunID(d.ItemID, d.Attempt)+"-n"+strconv.Itoa(i+1))
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return true, err
	}
	if !done {
		// Exhausted graph, but its required branch never passed: retain a durable
		// failed-node hold rather than admitting a partial candidate to the gate.
		if err := l.nodeOutcome(ctx, d, "failed"); err != nil {
			return true, err
		}
		if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, "workflow exit has unpassed required nodes"); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
	policy := workflowCandidatePolicy(d.Workflow)
	candidate := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: l.laneTarget(d.LaneID), BaseSHA: base, HeadSHA: head, BlockConflict: copyBlockConflict(d.BlockConflict, d.ConflictID)}
	if policy == "no_commit" && head != base {
		candidate.RefusalDetail = "workflow exit forbids a commit"
		if err := l.refuse(ctx, candidate, result, RefusalFence); err != nil {
			return true, err
		}
		if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, candidate.RefusalDetail); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
	if head != base || policy == "commit_required" {
		return false, nil
	}
	dirty, err := l.git(ctx, candidate.Worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return true, err
	}
	if strings.TrimSpace(dirty) != "" {
		candidate.RefusalDetail = "workflow exit without commit left uncommitted changes"
		if err := l.refuse(ctx, candidate, result, RefusalFence); err != nil {
			return true, err
		}
		if stop := l.abandon(ctx, d.LaneID, rec.RunID, head, candidate.RefusalDetail); stop != "" {
			return true, retainedAfter(d.LaneID, stop)
		}
		return true, l.markExamined(ctx, d)
	}
	return true, l.settleGraphExit(ctx, d, candidate)
}

func (l *Loop) settleGraphExit(ctx context.Context, d Decision, c Candidate) error {
	if err := l.completeGraphWithoutCommit(ctx, d, c); err != nil {
		return err
	}
	l.reportf("loop: %s completed its graph; no commit by design, nothing landed\n", d.ItemID)
	if stop := l.abandon(ctx, d.LaneID, "", ""); stop != "" {
		return Externalf("lane %s cleanup failed: %s", d.LaneID, stop)
	}
	return l.markExamined(ctx, d)
}

// completeItem settles a passed, landed candidate through the configured verdict program.
func (l *Loop) completeItem(ctx context.Context, c Candidate) error {
	var questionRef, conflictStatus string
	if c.BlockConflict != nil {
		questionRef = c.BlockConflict.QuestionRef
		conflictStatus = c.BlockConflict.Status
	}
	res, err := candland.Step(ctx, candland.StateCandidateGated, candland.EventCompleteLandedCandidate, candland.CompleteLandedCandidateInput{
		LandingKind:      c.LandingKind,
		HasBlockConflict: c.BlockConflict != nil,
		QuestionRef:      questionRef,
		ConflictStatus:   conflictStatus,
		HasJudge:         c.Judge != nil,
	}, candland.DefaultHandlers{})
	if err != nil {
		return err
	}
	out, _ := res.Output.(candland.CompleteLandedCandidateOutput)
	if out.AnswerBlock {
		return l.answerBlock(ctx, c)
	}
	if out.EarlyCut {
		return nil
	}
	if out.RecordJudge {
		return l.recordLandedJudge(ctx, c)
	}
	if err := l.cfg.Steps.Verdict(ctx, c, VerdictPassed); err != nil {
		return err
	}
	if err := l.cfg.Steps.ItemState(ctx, c.ItemID, c.RunID, StateLanded); err != nil {
		return err
	}
	l.signalTrunkProofWake()
	return l.endItemUnfinishedRuns(ctx, c.ItemID, c.RunID)
}
