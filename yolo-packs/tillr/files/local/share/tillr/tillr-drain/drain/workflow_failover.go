package drain

import (
	"context"
	"fmt"
	"os"
	"strings"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

// Queue only this node, on its original backend. Admission waits for recorded
// recovery; staging preserves earlier node commits and the graph's original base.
func (l *Loop) holdFailedWorkflowNode(ctx context.Context, d Decision, base string, rec run.Record, result *LoopResult) error {
	log := logTail(rec.ArtifactRefs)
	if classifyDecisionAttempt(d, rec, log) != AttemptInfrastructure {
		footer := reportFooter(log)
		if readableFooter(footer) {
			footer = ""
		}
		return l.restartUnreadWorkflowNode(ctx, d, base, rec, footer)
	}
	if d.RunRequest != nil && (d.RunRequest.Resume || d.RunRequest.SessionTurn) && internalplanner.IsMissingSessionFailure(rec, log) {
		return l.restartStaleSessionNode(ctx, d, base, rec)
	}
	if err := l.recordBackendWindow(ctx, rec); err != nil {
		return err
	}
	if rec.EndCause == run.EndProviderError || rec.EndCause == run.EndAdapterFault {
		if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
			if exKind, exObs, isEx := statedending.IsExceptionRun(rec); isEx {
				_ = l.recordNodeException(ctx, d, rec, exKind, exObs)
			} else {
				stage := d.Workflow.Stages[d.NodeIndex]
				kind := statedending.NodeKindForStage(stage.Kind, stage.Seat, stage.Access, stage.ID)
				ev := strings.TrimSpace(rec.ProviderError)
				if ev == "" {
					ev = strings.TrimSpace(rec.AdapterFault)
				}
				_ = l.recordNodeEnding(ctx, d, rec.RunID, kind, graphstore.Ending{Cause: "backend-closed", Evidence: ev}, "adapter:backend-closed")
			}
		}
	}
	l.countInfrastructureFailure(result, d.ItemID)
	if held, err := l.recordInfrastructureFailure(ctx, d, rec, log); err != nil {
		return err
	} else if held {
		// The item is held, so no restart will replace this run: settle the node rather
		// than leave it running beside a held item.
		if err := l.nodeOutcome(ctx, d, "fault"); err != nil {
			return err
		}
		if stop := l.abandon(ctx, d.LaneID, rec.RunID, l.headOf(ctx, d.LaneID), ReasonInfrastructureRepeat); stop != "" {
			return retainedAfter(d.LaneID, stop)
		}
		return l.markExamined(ctx, d)
	}
	d.InfrastructureFrom = rec.RunID
	d.UnreadFooter = ""
	d.UnreadReportRestart = false
	return l.restartWorkflowNode(ctx, d, base, rec, "restart", "workflow infrastructure failure")
}

// restartStaleSessionNode retries a node whose resumed harness session is gone. That is the
// node's stale session, not a broken backend: end the node's conversation, drop every resume
// field the retry would otherwise carry, and restart in a new session. No infrastructure
// failure is counted, and the backend window is not recorded.
func (l *Loop) restartStaleSessionNode(ctx context.Context, d Decision, base string, rec run.Record) error {
	if err := l.forgetNodeSession(ctx, d); err != nil {
		return err
	}
	req := *d.RunRequest
	req.Resume, req.SessionTurn, req.FreshSession, req.ResumePrompt = false, false, false, ""
	d.RunRequest = &req
	// The decision's copy of the binding names the missing session; staging prefers it over the store.
	// The decision's copy of the binding names the missing session; staging prefers it over the store.
	d.NodeSession = nil
	d.WorkerSessionReason = ""
	d.InfrastructureFrom = ""
	d.UnreadFooter = ""
	d.UnreadReportRestart = false
	return l.restartWorkflowNode(ctx, d, base, rec, "restart", "stale session")
}

// Restart a workflow node that exited normally without a readable RESULT footer,
// preserving its work and resumable session without counting an infrastructure failure.
func (l *Loop) restartUnreadWorkflowNode(ctx context.Context, d Decision, base string, rec run.Record, unreadFooter string) error {
	d.InfrastructureFrom = rec.RunID
	d.UnreadFooter = unreadFooter
	d.UnreadReportRestart = true
	preserveReason := "workflow node answer unread"
	if unreadFooter != "" {
		preserveReason = unreadFooterReason(unreadFooter)
	}
	return l.restartWorkflowNode(ctx, d, base, rec, "restart", preserveReason)
}

// A refused first message is not a paused session. Release only when the
// staged base proves that no checkout or node output needs to follow the retry.
func (l *Loop) emptyQuotaRefusal(d Decision, rec run.Record, base, head, dirty string) (bool, error) {
	if _, _, _, refused := refusedWindow(rec); !refused || l.nonLanding || d.NodeIndex != 0 || len(d.Parallel) != 0 ||
		len(d.ReusedNodes) != 0 || d.Returned != nil || d.RetryCandidate != nil || d.RepeatedCall != nil ||
		d.WorkflowRestart || rec.Resumed || d.RunRequest.Resume || d.RunRequest.SessionTurn || l.laneForkTarget(d.LaneID) != "" ||
		base == "" || head != base || d.NodeBaseSHA != base || strings.TrimSpace(dirty) != "" {
		return false, nil
	}
	entries, err := os.ReadDir(nodeOutputsDir(l.cfg.Root, rec.RunID))
	if os.IsNotExist(err) {
		return true, nil
	}
	return len(entries) == 0 && err == nil, err
}

func (l *Loop) restartInterruptedNode(ctx context.Context, d Decision, base string, rec run.Record) error {
	d.UnreadFooter = ""
	d.UnreadReportRestart = false
	return l.restartWorkflowNode(ctx, d, base, rec, "interrupted", "run interrupted by signal")
}

func (l *Loop) restartWorkflowNode(ctx context.Context, d Decision, base string, rec run.Record, reason, preserveReason string) error {
	return l.recordWorkflowRestart(ctx, d, base, rec, reason, preserveReason, false)
}

func (l *Loop) recordWorkflowRestart(ctx context.Context, d Decision, base string, rec run.Record, reason, preserveReason string, released bool) error {
	return l.recordWorkflowRestartWith(ctx, d, base, rec, reason, preserveReason, released, nil)
}

func (l *Loop) recordWorkflowRestartWith(ctx context.Context, d Decision, base string, rec run.Record, reason, preserveReason string, released bool, beforeRestart func(*store.Tx) error) error {
	if err := l.ensureRunReleased(ctx, releaseRunRequest{
		ItemID:   d.ItemID,
		RunID:    rec.RunID,
		NodeID:   d.Workflow.Stages[d.NodeIndex].ID,
		LaneID:   d.LaneID,
		EndCause: rec.EndCause,
	}); err != nil {
		if isRunReleaseFailed(err) {
			return nil
		}
		return err
	}
	if !l.nonLanding && !released {
		head, err := l.headOfErr(ctx, d.LaneID)
		if err != nil {
			return &runPinError{Ref: pinRef(rec.RunID), Err: fmt.Errorf("reading lane %s HEAD: %w", d.LaneID, err)}
		}
		if err := l.preserveWork(ctx, d.LaneID, rec.RunID, preserveReason); err != nil {
			if stop := l.retainUnpreserved(ctx, d.LaneID, rec.RunID, head, err); stop != "" {
				return retainedAfter(d.LaneID, stop)
			}
		}
		if err := l.pinLane(ctx, d.LaneID, d.ItemID, rec.RunID, head); err != nil {
			return err
		}
	}
	policy := l.currentPolicy()
	if policy == nil {
		return Usagef("workflow seat %s has no backend route", d.Seat)
	}
	runID := markRunID(d.RunRequest.RunID, reason)
	request := restartBackendRequest(policy, d, runID, rec.Backend)
	request.NodeID = d.Workflow.Stages[d.NodeIndex].ID
	request.WorkingDir = d.RunRequest.WorkingDir
	stampDecisionRequest(d, request)
	if d.UnreadReportRestart || d.RunRequest.FreshSession {
		// A fresh session keeps no earlier conversation or its resume prompt.
		request.SessionTurn, request.ResumePrompt = false, ""
		d.WorkerSessionReason = ""
	}
	d.RunRequest = request
	d.WorkflowRestart = true
	// This is still the same node. Keep an orphan replay stamped until the
	// workflow advances, so another orphan cannot evade the one-replay cap
	// through an interrupt, unread report, or infrastructure restart.
	d.OrphanedRepeat = false
	d.SelectSeat = false
	if d.InfrastructureFrom != rec.RunID {
		d.InfrastructureFrom = ""
	}
	if released {
		d.NodeStartRunID = ""
		d.NodeInfraFailures = 0 // The quota retry is pinned to the refusing backend.
	}
	d.Action, d.Reason = ActionDispatch, "workflow-node-"+reason
	if ms := resolveStageTimeoutMS(d.WithItemTimeout(d.Workflow.Stages[d.NodeIndex]), request.TimeoutMS, l.cfg.DefaultNodeTimeoutMS); ms > 0 {
		request.ApplyTimeoutMS(ms)
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		changed, err := tx.Exec(`UPDATE node_runs SET outcome='running' WHERE item_id=? AND attempt=? AND node_id=?`, d.ItemID, d.Attempt, d.Workflow.Stages[d.NodeIndex].ID)
		if err != nil {
			return err
		}
		n, err := changed.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("lost workflow node during %s restart", reason)
		}
		if exKind, exObs, ok := statedending.IsExceptionRun(rec); ok {
			if err := statedending.RecordExceptionTx(tx, d.ItemID, d.Attempt, d.Workflow.Stages[d.NodeIndex].ID, rec.RunID, exKind, exObs, l.cfg.Now()); err != nil {
				return err
			}
		} else if reason == "interrupted" {
			if err := statedending.RecordExceptionTx(tx, d.ItemID, d.Attempt, d.Workflow.Stages[d.NodeIndex].ID, rec.RunID, statedending.ExceptionStopped, preserveReason, l.cfg.Now()); err != nil {
				return err
			}
		}
		if beforeRestart != nil {
			if err := beforeRestart(tx); err != nil {
				return err
			}
		}
		return appendEffect(tx, nodeAdvancedKind, request.RunID, pendingWork{Decision: d, BaseSHA: base, Ready: true, ParentRunID: rec.RunID, LaneReleased: released}, l.cfg.Now().UTC())
	})
}

func restartBackendRequest(policy *Policy, d Decision, runID, backend string) *run.Request {
	if policyHasBackend(policy, backend) {
		return policy.Request(d.ItemID, d.LaneID, runID, backend)
	}
	retained := *d.RunRequest
	retained.RunID = runID
	retained.Backend = backend
	return &retained
}

// unreadReportRepeats answers whether rec, a workflow agent node's run that exited 0
// with no readable ending, is the second such ending of this node: the run is itself the
// restart the node got for an unreadable report. It is a structural stop on repeating
// that restart, not a count or a timer. Evaluator slots keep their own route, and an
// ending that is not an exit 0 is not a missing report.
func (l *Loop) unreadReportRepeats(ctx context.Context, d Decision, rec run.Record) (bool, error) {
	if d.Workflow == nil || evaluatorNode(d) ||
		rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0 {
		return false, nil
	}
	if d.UnreadReportRestart {
		return true, nil
	}
	// A restart recorded before the flag existed is a `-restart` run whose predecessor on
	// this node exited 0 outside the infrastructure class with no readable footer.
	_, turns, kind := splitRunID(rec.RunID)
	if turns == 0 || kind != "restart" || d.InfrastructureFrom == "" {
		return false, nil
	}
	var prior *run.Record
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		prior, err = terminalRecord(r, d.InfrastructureFrom)
		return err
	}); err != nil {
		return false, err
	}
	if prior == nil || prior.State != run.StateExited || prior.ExitCode == nil || *prior.ExitCode != 0 {
		return false, nil
	}
	log := logTail(prior.ArtifactRefs)
	return classifyDecisionAttempt(d, *prior, log) != AttemptInfrastructure && !readableFooter(reportFooter(log)), nil
}
