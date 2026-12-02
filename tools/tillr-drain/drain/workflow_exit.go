package drain

import (
	"context"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func workflowCandidatePolicy(w *Workflow) string {
	return workflow.WorkflowCandidatePolicy(w)
}

func validateWorkflowExit(w *Workflow) error {
	return workflow.ValidateWorkflowExit(w)
}

func workflowOutcomes(r *store.Reader, id string, attempt int) (map[string]string, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='node_runs')`).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return map[string]string{}, nil
	}
	rows, err := effectiveNodeRuns(r, id, attempt)
	if err != nil {
		return nil, err
	}
	outcomes := map[string]string{}
	for _, n := range rows {
		outcomes[n.NodeID] = n.Outcome
	}
	return outcomes, nil
}
func workflowDone(w *Workflow, outcomes map[string]string) bool {
	return workflow.WorkflowDone(w, outcomes)
}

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

// Finish a graph only after its declared required nodes pass. A no-commit
// completion records its own evidence and mechanical verdicts, then uses the
// same item-state step as a landing without invoking gate, land, or verdict programs.
func copyBlockConflict(c *item.Conflict, conflictID string) *item.Conflict {
	if c == nil {
		return nil
	}
	cp := *c
	if cp.ConflictID == "" {
		cp.ConflictID = conflictID
	}
	return &cp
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
	if c.LandingKind == "early" {
		if c.BlockConflict != nil && c.BlockConflict.QuestionRef != "" {
			return l.answerBlock(ctx, c)
		}
		return nil
	}
	if c.BlockConflict != nil {
		return l.answerBlock(ctx, c)
	}
	if c.Judge != nil {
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
