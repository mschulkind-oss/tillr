package drain

import (
	"context"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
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
	if inParallelGroupMember(ctx) {
		// The parallel writer group owns its single workflow exit (D-PWS1).
		return true, nil
	}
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

func (l *Loop) settleBreakerTriage(ctx context.Context, d Decision, rec run.Record, at time.Time) laneOutcome {
	var summary string
	if rec.StatedEnding != nil && rec.StatedEnding.Source == run.MechanicFinishSource && rec.StatedEnding.Cause == "pass" {
		summary = rec.StatedEnding.Evidence
	}
	v, err := run.DecodeMechanicVerdict(summary)
	// A trailing provider failure can exit 1 after finish_node has recorded the verdict.
	// Exit 2 is a check refusal even when a finish record is present.
	if err != nil || rec.State != run.StateExited || rec.ExitCode == nil || (*rec.ExitCode != 0 && *rec.ExitCode != 1) {
		return l.settleInfraInvalidTriage(ctx, d, rec, at)
	}
	route := func(verdict string, mayAmend, fileBug bool) (runrecovery.TransitionResult, error) {
		return runrecovery.Step(ctx, runrecovery.StateMechanicTriaging, runrecovery.EventSettleMechanic,
			runrecovery.SettleMechanicInput{Verdict: verdict, MayAmend: mayAmend, FileTillrBug: fileBug}, runrecovery.DefaultHandlers{})
	}
	obstacle := Obstacle{Kind: ObstacleTooling, Fields: map[string]string{"COMMAND": v.Command, "PATHS": strings.Join(v.Paths, ", "), "EVIDENCE": v.Diagnosis}}
	fileBug := l.postLandingSettings().BreakerTillrBugRoute == settings.BreakerTillrBugFileItem && v.Command != "" &&
		!IsGeneratedRepair(d.ItemID) && run.ToolingObstacleCommandProblem(v.Command) == "" && !triage.IsEphemeralToolingCommand(v.Command) &&
		l.toolingPathsExistInRepo(obstacle, d.LaneID) && !l.toolingUnreproducible(obstacle)
	policy := l.currentPolicy()
	mayAmend := d.BreakerMayAmend && !l.nonLanding && policy != nil && len(policy.SeatList("design")) > 0
	if v.Verdict == string(runrecovery.StateCloseObsolete) && !l.breakerCommitOnTrunk(ctx, v.CommitSHA) {
		v.Verdict = string(runrecovery.StateEscalateWhale)
		v.Diagnosis += "; close refused: no full commit SHA reachable from trunk"
	}
	disposition, err := route(v.Verdict, mayAmend, fileBug)
	if err != nil {
		return laneOutcome{err: err}
	}
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	defer db.Close()
	var recorded bool
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		recorded, err = internalplanner.ValidBreakerTriageRecorded(r, d.ItemID)
		return err
	}); err != nil {
		return laneOutcome{err: err}
	}
	var defect string
	var defectRefusal refusalPayload
	if !recorded && disposition.To == runrecovery.StateFileDefectAndWait {
		defect, err = l.fileDefectItem(ctx, d.ItemID, obstacle)
		if err != nil {
			return laneOutcome{err: err}
		}
		tip, _ := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		defectRefusal = refusalPayload{Step: RefusalToolingDefect, ItemID: d.ItemID, LaneID: d.LaneID,
			DefectItem: defect, Detail: "tooling defect: " + v.Command, BaseSHA: tip, TrunkBefore: tip}
		defectRefusal.RefusalCauses = computeRefusalCauses(defectRefusal)
		l.attachRepairedChecks(ctx, &defectRefusal)
	}
	if !recorded {
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			recorded, err := internalplanner.ValidBreakerTriageRecorded(tx.Reader(), d.ItemID)
			if err != nil || recorded {
				return err
			}
			var retry *internalplanner.BreakerRetry
			if disposition.To == runrecovery.StateRetryWithBrief {
				binding, refusals, err := internalplanner.ReadBreakerBinding(tx.Reader(), d.ItemID)
				if err != nil {
					return err
				}
				reason := "mechanic dispatch did not record a binding"
				if d.BreakerBinding != nil {
					reason = d.BreakerBinding.Mismatch(binding)
					if reason == "" {
						seq, err := internalplanner.MatchBreakerFinding(tx.Reader(), d.ItemID, v.Findings, refusals)
						if err != nil {
							return err
						}
						if seq != 0 {
							retry = &internalplanner.BreakerRetry{Binding: *d.BreakerBinding, Findings: v.Findings, RefusalSeq: seq}
						} else {
							reason = "no valid structured findings match a refusal in this breaker generation"
						}
					}
				}
				if retry == nil {
					v.Diagnosis += "; retry refused: " + reason
					disposition, err = route(string(runrecovery.StateEscalateWhale), false, false)
					if err != nil {
						return err
					}
				}
			}
			switch disposition.To {
			case runrecovery.StateFileDefectAndWait:
				if err := appendEffectOn(tx, RefusalKind, "run", rec.RunID, defectRefusal, at); err != nil {
					return err
				}
				if err := l.recordItemFaultTx(tx, ItemFault{ItemID: d.ItemID, RunID: d.SupersedesRunID, LaneID: d.LaneID,
					Reason: disposition.Output.(runrecovery.SettleMechanicOutput).Reason, Detail: v.Diagnosis, ClearItem: defect}); err != nil {
					return err
				}
			case runrecovery.StateCloseObsolete:
				_, err := item.Close(ctx, tx, d.ItemID, "obsolete at commit "+v.CommitSHA+": "+v.Diagnosis, item.SeatMechanic, at)
				if _, rejected := item.RejectionOf(err); rejected {
					v.Diagnosis += "; close refused: " + err.Error()
					disposition, err = route(string(runrecovery.StateEscalateWhale), false, false)
				}
				if err != nil {
					return err
				}
			case runrecovery.StateAmendOrSplit:
				if _, err := item.RecordSplitCall(ctx, tx, item.SplitCall{Caller: item.SeatMechanic, ItemID: d.ItemID, RunID: rec.RunID, Timestamp: at,
					Signals:         []item.SplitSignal{{Signal: internalplanner.BreakerTriageNode, Attempt: int64(d.Attempt)}},
					FailureEvidence: []string{v.Diagnosis},
				}); err != nil {
					return err
				}
			}
			return appendEffectOn(tx, internalplanner.BreakerTriageKind, "item", d.ItemID,
				internalplanner.BreakerTriage{RunID: rec.RunID, Attempt: d.Attempt, Disposition: disposition.To, Diagnosis: v.Diagnosis, Retry: retry}, at)
		}); err != nil {
			return laneOutcome{err: err}
		}
	}
	return laneOutcome{stop: l.abandon(ctx, d.LaneID, rec.RunID, l.headOf(ctx, d.LaneID), "breaker mechanic diagnosis recorded")}
}

// settleInfraInvalidTriage records a mechanic run that ended without a valid verdict, such as
// exit code 2 (refused-by-check). It is one infra-invalid ending: it records
// drain.breaker-triage-invalid once per run, spends none of the item's mechanic allowance, and
// the planner decides whether the mechanic may run again (D-MC12). The environment is the one
// captured at dispatch; an unrecorded environment is unknown.
func (l *Loop) settleInfraInvalidTriage(ctx context.Context, d Decision, rec run.Record, at time.Time) laneOutcome {
	var env internalplanner.MechanicEnvironment
	if d.BreakerEnvironment != nil {
		env = *d.BreakerEnvironment
	}
	reason := "mechanic ended without a valid verdict (" + rec.State
	if rec.ExitCode != nil {
		reason += ", exit " + strconv.Itoa(*rec.ExitCode)
	}
	reason += ")"
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	defer db.Close()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		recorded, err := internalplanner.InfraInvalidRecorded(tx.Reader(), rec.RunID)
		if err != nil || recorded {
			return err
		}
		return appendEffectOn(tx, internalplanner.BreakerTriageInvalidKind, "item", d.ItemID,
			internalplanner.BreakerTriageInvalid{RunID: rec.RunID, Attempt: d.Attempt, Reason: reason, Environment: env}, at)
	}); err != nil {
		return laneOutcome{err: err}
	}
	return laneOutcome{stop: l.abandon(ctx, d.LaneID, rec.RunID, l.headOf(ctx, d.LaneID), "breaker mechanic ended without a verdict")}
}

func (l *Loop) breakerCommitOnTrunk(ctx context.Context, sha string) bool {
	if len(sha) != 40 && len(sha) != 64 {
		return false
	}
	if strings.ContainsFunc(sha, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) }) {
		return false
	}
	resolved, err := l.revParse(ctx, l.cfg.Root, sha+"^{commit}")
	if err != nil || resolved != sha {
		return false
	}
	_, err = actionCommand(ctx, l.cfg.Root, "git", "merge-base", "--is-ancestor", sha, l.trunkRef())
	return err == nil
}
