// Architecture and invariants: docs/reference/tillr-drain-successor.md
package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pilotfaults "github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/capacity"
	"github.com/mschulkind-oss/tillr-drain/internal/cutoffsplit"
	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/holdrelease"
	"github.com/mschulkind-oss/tillr-drain/internal/lanelock"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/loopmem"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/readystephold"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-drain/internal/scalepause"
	"github.com/mschulkind-oss/tillr-drain/internal/selfheal"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

func init() {
	for _, kind := range []string{commentReplyStateKind, designerCompactedKind, nodeAdvancedKind, graphChangedKind, candidateGatedKind, planQuickWayKind, planQuickRefusedKind, noChangeKind, "drain.no-change-closed"} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
}

// liveContinuation requires both a newer segment and that segment's own active
// lease. An examination can also lease a lane under the run's ID, but only its
// finished segment is on record. A reaped continuation has no lease, so the
// previous finish can again authorize settlement and recovery.
func liveContinuation(r *store.Reader, segment resumedSegment, d Decision, at time.Time) (bool, error) {
	if d.RunRequest == nil || segment.Seq == 0 || segment.ItemID != d.ItemID || segment.RunID != d.RunRequest.RunID || segment.Lane != d.LaneID {
		return false, nil
	}
	leased, err := activeWorkerLease(r, d.RunRequest, d.LaneID, at)
	if err != nil || !leased {
		return false, err
	}
	var live bool
	err = r.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? AND seq > ?)`,
		run.FinishKind, segment.RunID, segment.Seq).Scan(&live)
	return live, err
}

// A claim can lease the lane before the evaluator starts. A live first segment
// needs its own lease, a run face for the same store, and no recorded finish.
func liveFirstSegmentWorker(r *store.Reader, work *pendingWork, at time.Time, faces map[string]bool) (bool, error) {
	if !mayHaveFirstSegmentWorker(work) {
		return false, nil
	}
	for _, node := range parallelNodes(work.Decision) {
		if node.RunRequest == nil || !faces[node.RunRequest.RunID] {
			continue
		}
		leased, err := activeWorkerLease(r, node.RunRequest, node.LaneID, at)
		if err != nil {
			return false, err
		}
		if !leased {
			continue
		}
		rec, err := terminalRecord(r, node.RunRequest.RunID)
		if err != nil {
			return false, err
		}
		if rec == nil {
			return true, nil
		}
	}
	return false, nil
}

func mayHaveFirstSegmentWorker(work *pendingWork) bool {
	return !work.Done && !work.Ready && !work.Examining && work.Candidate == nil && !work.BoundaryFailed && !work.LaneReleased
}

// Only waits and evaluator handoffs can mask a live first segment. The loop
// and Why collect this evidence before planning, once per observation.
func observeFirstSegmentFaces(r *store.Reader, path string, tick Pass, works map[string]*pendingWork) (live, faces map[string]bool, err error) {
	if path == "" {
		return nil, nil, nil
	}
	for id, work := range works {
		if !tick.PlansItem(id, work) || !mayHaveFirstSegmentWorker(work) {
			continue
		}
		if !evaluatorNode(work.Decision) {
			wait, _, err := item.ReadWaitingOn(r, id)
			if err != nil {
				return nil, nil, readFailure(err)
			}
			if wait == nil || wait.Waiter == "" {
				continue
			}
		}
		live, faces, err := liveRunProcessIDs(path)
		if err != nil {
			return nil, nil, readFailure(err)
		}
		return live, faces, nil
	}
	return nil, nil, nil
}

// refreshRestartRequest rebuilds a restarted run's request from the policy in
// force for its recorded backend so a policy model/provider change takes effect
// instead of replaying a retired model and closing the backend. Session-resume
// flags are kept only while the route is unchanged.
func refreshRestartRequest(policy *Policy, d Decision, prev *run.Request) (*run.Request, bool) {
	if prev == nil {
		return nil, false
	}
	return refreshRestartRequestForBackend(policy, d, prev, prev.Backend)
}

func nonQuotaPausedRun(r *store.Reader, runID string) (bool, error) {
	if runID == "" {
		return false, nil
	}
	rec, err := terminalRecord(r, runID)
	if err != nil || rec == nil {
		return false, err
	}
	if rec.State != run.StatePaused || rec.EndCause != run.EndRestart {
		return false, nil
	}
	backend, err := quotaPauseBackend(r, runID)
	if err != nil {
		return false, err
	}
	return backend == "", nil
}

func pausedPendingWork(r *store.Reader, work *pendingWork) (bool, error) {
	if work == nil || work.Done {
		return false, nil
	}
	if work.ReopenedPausedJudge {
		return true, nil
	}
	if work.Candidate != nil {
		if work.Candidate.Judge != nil && work.Candidate.Judge.Request.RunID != "" {
			if ok, err := nonQuotaPausedRun(r, work.Candidate.Judge.Request.RunID); err != nil || ok {
				return ok, err
			}
		}
		if ok, err := nonQuotaPausedRun(r, judgeRunID(work.Candidate.RunID)); err != nil || ok {
			return ok, err
		}
	}
	for _, node := range parallelNodes(work.Decision) {
		if node.RunRequest == nil {
			continue
		}
		if ok, err := nonQuotaPausedRun(r, node.RunRequest.RunID); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func liveDrainingWorker(r *store.Reader, work *pendingWork, at time.Time) (bool, error) {
	if work == nil || work.Done || work.LaneReleased || work.Decision.LaneID == "" {
		return false, nil
	}
	if work.Candidate != nil {
		leases, err := activeLeases(r, at, []string{work.Decision.LaneID})
		return len(leases) > 0, err
	}
	for _, node := range parallelNodes(work.Decision) {
		if node.RunRequest == nil {
			continue
		}
		req := *node.RunRequest
		if req.ItemID == "" {
			req.ItemID = node.ItemID
		}
		leased, err := activeWorkerLease(r, &req, node.LaneID, at)
		if err != nil || !leased {
			continue
		}
		rec, err := terminalRecord(r, req.RunID)
		if err != nil {
			return false, err
		}
		if rec == nil || work.Examining {
			return true, nil
		}
		nodeCopy := node
		nodeCopy.RunRequest = &req
		live, err := liveContinuation(r, work.Resumes[req.RunID], nodeCopy, at)
		if err != nil || live {
			return live, err
		}
	}
	return false, nil
}

func pendingDecision(r *store.Reader, work *pendingWork, at time.Time, inputs *RunInputs, template *string, policy *Policy, shut map[string]bool, gates int) (Decision, error) {
	return pendingDecisionExcept(r, work, at, inputs, template, policy, shut, gates, "", "", false)
}

type pendingStoreDecision struct {
	decision         Decision
	sentinelInputs   *RunInputs
	reachedRepair    bool
	reachedCandidate bool
}

func pendingDecisionStoreOnly(r *store.Reader, work *pendingWork, at time.Time, policy *Policy, shut map[string]bool, gates int, exceptLane, exceptRunID string, waiting bool) (pendingStoreDecision, error) {
	var out pendingStoreDecision
	out.sentinelInputs = &RunInputs{}
	copyWork := *work
	copyWork.RepairHold, copyWork.DirtyHold = nil, nil
	var err error
	out.decision, err = pendingDecisionInternal(r, &copyWork, at, out.sentinelInputs, nil, policy, shut, gates, exceptLane, exceptRunID, waiting, &out.reachedRepair, &out.reachedCandidate)
	return out, err
}

func finishPendingDecision(pre pendingStoreDecision, work *pendingWork, at time.Time, inputs *RunInputs, template *string) (Decision, error) {
	d := pre.decision
	if d.Inputs == pre.sentinelInputs {
		d.Inputs = inputs
	}
	if pre.reachedRepair && work.RepairHold != nil {
		unchanged, err := work.RepairHold.Unchanged(inputs, template)
		if err != nil {
			return Decision{}, err
		}
		if unchanged {
			hold := work.Decision
			hold.From, hold.To, hold.Action, hold.Reason = "held", "", ActionHold, ReasonRepairStagingFailed
			identifyDecision(&hold)
			return hold, nil
		}
	}
	if pre.reachedCandidate {
		if work.DirtyHold != nil {
			paths, err := work.DirtyHold.Paths(context.Background())
			if err != nil {
				return Decision{}, err
			}
			if len(paths) > 0 {
				hold := work.Decision
				hold.From, hold.To, hold.Action, hold.Reason = "candidate", "", ActionHold, dirtyReason(paths)
				identifyDecision(&hold)
				return hold, nil
			}
		}
	}
	return d, nil
}

// conflictAnswerOrphanedRestartRepeats reports the structural repeat of an orphan
// replay without charging the item's attempt budget or scanning run history.
func conflictAnswerOrphanedRestartRepeats(d Decision) bool {
	if !isConflictAnswerWorkflow(d) || d.RunRequest == nil {
		return false
	}
	if d.OrphanedRestart {
		return true
	}
	_, turns, kind := splitRunID(d.RunRequest.RunID)
	return turns >= 1 && kind == "restart" && d.WorkflowRestart && d.InfrastructureFrom == "" && !d.UnreadReportRestart && d.RepeatedCall == nil
}

// pendingMilestoneCutoffHold is the cutoff hold for a pending continuation. A planning pass
// precomputes it from the cutoff it loaded; a caller without one (the restart path) reads the
// stored cutoff for this item.
func pendingMilestoneCutoffHold(r *store.Reader, work *pendingWork, itemID string) (string, error) {
	if work.CutoffHold != nil {
		return *work.CutoffHold, nil
	}
	return heldBehindMilestoneCutoffByID(r, itemID)
}

func pendingDecisionExcept(r *store.Reader, work *pendingWork, at time.Time, inputs *RunInputs, template *string, policy *Policy, shut map[string]bool, gates int, exceptLane, exceptRunID string, waiting bool) (Decision, error) {
	return pendingDecisionInternal(r, work, at, inputs, template, policy, shut, gates, exceptLane, exceptRunID, waiting, nil, nil)
}

func pendingDecisionInternal(r *store.Reader, work *pendingWork, at time.Time, inputs *RunInputs, template *string, policy *Policy, shut map[string]bool, gates int, exceptLane, exceptRunID string, waiting bool, reachedRepair, reachedCandidate *bool) (Decision, error) {
	d := work.Decision
	if work.Ready {
		if hold, err := spikeDispatchHold(r, d); err != nil {
			return Decision{}, err
		} else if hold != "" {
			d.Action, d.Reason = ActionHold, hold
			identifyDecision(&d)
			return d, nil
		}
	}

	d.From, d.To = "running", ""
	d.Action, d.Reason = ActionHold, ReasonRunLive
	if work.Orphaned && work.RunLost != "" && !work.BoundaryFailed && !work.Ready && (d.Workflow != nil || len(d.Parallel) > 0) {
		// The process vanished across a loop restart and no resumable session was
		// confirmed. Starting it again from the beginning is not this loop's choice.
		d.Action, d.Reason = ActionHold, ReasonRunLost+": "+work.RunLost
		identifyDecision(&d)
		return d, nil
	}
	if len(d.Parallel) > 0 && work.Orphaned && !work.BoundaryFailed {
		leases, err := activeLeasesExcept(r, at, []string{d.LaneID}, exceptLane, exceptRunID)
		if err != nil {
			return Decision{}, err
		}
		if len(leases) == 0 {
			restarted, changed, err := restartParallel(r, d)
			if err != nil {
				return Decision{}, err
			}
			if changed {
				copy := *work
				copy.Decision, copy.Ready, copy.Orphaned = restarted, true, false
				return pendingDecisionInternal(r, &copy, at, inputs, template, policy, shut, gates, exceptLane, exceptRunID, waiting, reachedRepair, reachedCandidate)
			}
		}
	}
	if d.Workflow != nil && len(d.Parallel) == 0 && work.Orphaned && !work.ResumeAfterRestart && !work.BoundaryFailed {
		rec, err := terminalRecord(r, d.RunRequest.RunID)
		if err != nil {
			return Decision{}, err
		}
		leases, err := activeLeasesExcept(r, at, []string{d.LaneID}, exceptLane, exceptRunID)
		if err != nil {
			return Decision{}, err
		}
		// A completed node, a saved pause, or a quota-held single-worker run wins over an
		// operator-stop marker. Otherwise replay only this node of the pinned attempt.
		quotaHeld := false
		if quotaSingleRun(d) && rec != nil {
			if _, _, _, refused := refusedWindow(*rec); refused {
				quotaHeld = true
			} else if qb, qerr := quotaPauseBackend(r, rec.RunID); qerr == nil && qb != "" {
				quotaHeld = true
			}
		}
		if len(leases) == 0 && !quotaHeld && (rec == nil || (rec.State != run.StatePaused && (rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0))) {
			if isConflictAnswerWorkflow(d) && conflictAnswerOrphanedRestartRepeats(d) {
				d.From, d.To, d.Action, d.Reason = "running", "held", ActionSettle, ReasonSettleFailed
				d.OrphanedRepeat = true
				d.WorkflowRestart = false
				identifyDecision(&d)
				return d, nil
			}
			workCopy := *work
			request := *d.RunRequest
			// An evaluator with no record keeps its id, so a live judge's verdict is
			// adopted. One that has ended cannot run again under that id: the start
			// coordinator never launches a claim whose run already has a record
			// (decisionRunRecordsExist), so reusing it leaves the claim leased forever.
			if !evaluatorNode(d) || rec != nil {
				request.RunID = markRunID(request.RunID, "restart")
			}
			d.RunRequest = &request
			d.WorkflowRestart = true
			if isConflictAnswerWorkflow(d) {
				d.OrphanedRestart = true
			}
			d.UnreadFooter = ""
			workCopy.Decision, workCopy.Ready, workCopy.Orphaned = d, true, false
			return pendingDecisionInternal(r, &workCopy, at, inputs, template, policy, shut, gates, exceptLane, exceptRunID, waiting, reachedRepair, reachedCandidate)
		}
	}
	if work.Ready {
		if holdReason, err := heldByDispatchScope(r, d.ItemID); err != nil {
			return Decision{}, err
		} else if holdReason != "" {
			d.Action, d.Reason, d.From, d.To = ActionHold, holdReason, "held", ""
			d.RunRequest = nil
			d.Inputs = inputs
			identifyDecision(&d)
			return d, nil
		}
		if isConflictAnswerWorkflow(d) {
			if holdReason, keys, err := conditionWaitHold(r, d.ItemID); err != nil {
				return Decision{}, err
			} else if holdReason != "" {
				d.Action, d.Reason, d.From, d.To = ActionHold, holdReason, "held", ""
				d.RunRequest = nil
				d.ConditionKeys = keys
				d.Inputs = inputs
				identifyDecision(&d)
				return d, nil
			}
		}
		// A milestone cutoff holds continuations too: a loop restart resumes Ready work without
		// fresh planning, so the same predicate `tillr-drain why` uses must gate it here.
		if holdReason, err := pendingMilestoneCutoffHold(r, work, d.ItemID); err != nil {
			return Decision{}, err
		} else if holdReason != "" {
			d.Action, d.Reason, d.From, d.To = ActionHold, holdReason, "held", ""
			d.RunRequest = nil
			d.Inputs = inputs
			identifyDecision(&d)
			return d, nil
		}
		// The original dispatch already consumed the design answer. Ready
		// continuations replay the node, not that one-time conflict transition.
		d.ConflictID = ""
		if len(d.Parallel) > 0 && d.WorkflowRestart {
			nodes := parallelNodes(d)
			for i, node := range nodes {
				rec, err := terminalRecord(r, node.RunRequest.RunID)
				if err != nil {
					return Decision{}, err
				}
				if rec != nil {
					node.SelectSeat = false
					nodes[i] = node
					continue
				}
				if commandStage(node) {
					continue
				}
				if policy == nil {
					d.Seat = node.Seat
					d.DeferredBy = node.RunRequest.Backend
					d.Action, d.Reason, d.From, d.To = ActionHold, ReasonNoPolicy, "running", ""
					d.RunRequest = nil
					identifyDecision(&d)
					return d, nil
				}
				var target string
				var move *BackendMove
				var ok bool
				if node.InfrastructureFrom == "" && node.RepeatedCall == nil {
					target, move, ok = resolveInterruptedBackend(policy, node.ItemID, node.Seat, node.RunRequest.Backend, shut)
				} else {
					target, move, ok = resolveStepBackend(policy, node.ItemID, node.Seat, node.RunRequest.Backend, shut)
				}
				if !ok {
					d.Seat = node.Seat
					d.DeferredBy = node.RunRequest.Backend
					d.Action, d.Reason, d.From, d.To = ActionHold, backendMissingReason(node.Seat, node.RunRequest.Backend), "running", ""
					d.RunRequest = nil
					identifyDecision(&d)
					return d, nil
				}
				ok = !shut[target]
				node.SelectSeat = move != nil
				if move != nil {
					ok = policy.SeatMayStart(node.ItemID, node.Seat, target, shut)
					if usesSeatShares(policy, node) {
						saved, err := waitingSeatBackend(r, node.RunRequest.RunID, node.Seat, policy.SeatList(node.Seat))
						if err != nil {
							return Decision{}, err
						}
						if saved != "" {
							target, ok = saved, !shut[saved]
							if target == node.RunRequest.Backend {
								move = nil
							}
						}
					}
				}
				if !ok {
					d.Seat = node.Seat
					d.DeferredBy = target
					d.Action, d.Reason, d.To = ActionHold, ReasonBackendWindow, ""
					identifyDecision(&d)
					return d, nil
				}
				if fresh, ok := refreshRestartRequestForBackend(policy, node, node.RunRequest, target); ok {
					node.RunRequest = fresh
					node.SelectSeat = move != nil
					if move != nil {
						move.NodeID = fresh.NodeID
						move.RunID = fresh.RunID
						node.BackendMove = move
					}
					nodes[i] = node
				}
			}
			d = nodes[0]
			d.Parallel = nodes[1:]
		}
		if len(d.Parallel) > 0 {
			if policy != nil {
				nodes := parallelNodes(d)
				changed := false
				for i, node := range nodes {
					if node.RunRequest == nil || commandStage(node) {
						continue
					}
					rec, err := terminalRecord(r, node.RunRequest.RunID)
					if err != nil {
						return Decision{}, err
					}
					if rec != nil {
						continue
					}
					target, move, ok := resolveStepBackend(policy, node.ItemID, node.Seat, node.RunRequest.Backend, shut)
					if !ok {
						d.Seat = node.Seat
						d.DeferredBy = node.RunRequest.Backend
						d.Action, d.Reason, d.From, d.To = ActionHold, backendMissingReason(node.Seat, node.RunRequest.Backend), "running", ""
						d.RunRequest = nil
						identifyDecision(&d)
						return d, nil
					}
					if move != nil {
						if fresh, ok := refreshRestartRequestForBackend(policy, node, node.RunRequest, target); ok {
							node.RunRequest = fresh
							move.NodeID = fresh.NodeID
							move.RunID = fresh.RunID
							node.BackendMove = move
							nodes[i] = node
							changed = true
						}
					}
				}
				if changed {
					d = nodes[0]
					d.Parallel = nodes[1:]
				}
			}
			open, err := dispatchQuotaOpen(r, d, shut, policy)
			if err != nil {
				return Decision{}, err
			}
			d.Action, d.Reason, d.From, d.To = ActionDispatch, "workflow-next-node", "running", "running"
			if !open {
				d.Action, d.Reason, d.To = ActionHold, ReasonBackendWindow, ""
			}
			d.Inputs = inputs
			identifyDecision(&d)
			return d, nil
		}
		if commandStage(d) {
			d.Action, d.Reason, d.From, d.To = ActionDispatch, "workflow-next-node", "running", "running"
			previous := d.RunRequest
			d.RunRequest = commandRequest(d.Workflow.Stages[d.NodeIndex], d.ItemID, d.LaneID, previous.RunID)
			d.RunRequest.ReadOnlyGroup = previous.ReadOnlyGroup
			d.RunRequest.WorkingDir = previous.WorkingDir
			stampDecisionRequest(d, d.RunRequest)
			d.Inputs = inputs
			identifyDecision(&d)
			return d, nil
		}
		if policy == nil {
			d.Action, d.Reason, d.From, d.To = ActionHold, ReasonNoPolicy, "running", ""
			d.RunRequest = nil
			identifyDecision(&d)
			return d, nil
		}
		reason := "workflow-next-node"
		if d.RepeatedCall != nil {
			reason = ReasonRepeatingCallFresh
		}
		d.Action, d.Reason, d.From, d.To = ActionDispatch, reason, "running", "running"
		d.SelectSeat = !d.WorkflowRestart
		prevBackend := ""
		if d.RunRequest != nil {
			prevBackend = d.RunRequest.Backend
		}
		var backend string
		var move *BackendMove
		var hasBackend bool
		if d.WorkflowRestart {
			if d.InfrastructureFrom == "" && d.RepeatedCall == nil {
				backend, move, hasBackend = resolveInterruptedBackend(policy, d.ItemID, d.Seat, prevBackend, shut)
			} else {
				backend, move, hasBackend = resolveStepBackend(policy, d.ItemID, d.Seat, prevBackend, shut)
			}
		} else {
			backend, hasBackend = seatCurrentBackend(policy, d.ItemID, d.Seat)
			if hasBackend && prevBackend != "" && prevBackend != backend {
				reason := "profile-changed"
				if !policyHasBackend(policy, prevBackend) {
					reason = ReasonBackendMissing
				} else if shut[prevBackend] {
					reason = ReasonBackendWindow
				}
				move = &BackendMove{
					ItemID:      d.ItemID,
					Seat:        d.Seat,
					FromBackend: prevBackend,
					ToBackend:   backend,
					Reason:      reason,
				}
			}
		}
		if !hasBackend {
			missing := backend
			if missing == "" {
				missing = prevBackend
			}
			d.DeferredBy = missing
			d.Action, d.Reason, d.From, d.To = ActionHold, backendMissingReason(d.Seat, missing), "running", ""
			d.RunRequest = nil
			d.Inputs = inputs
			identifyDecision(&d)
			return d, nil
		}
		if move != nil {
			d.SelectSeat = true
		}
		ok := !shut[backend]
		if !d.WorkflowRestart || move != nil {
			ok = policy.SeatMayStart(d.ItemID, d.Seat, backend, shut)
			if usesSeatShares(policy, d) {
				saved, err := waitingSeatBackend(r, d.RunRequest.RunID, d.Seat, policy.SeatList(d.Seat))
				if err != nil {
					return Decision{}, err
				}
				if saved != "" {
					backend, ok = saved, !shut[saved]
					if move != nil && backend == prevBackend {
						move = nil
					}
				}
			}
		}
		if !ok {
			d.DeferredBy = backend
			d.Action, d.Reason, d.To = ActionHold, ReasonBackendWindow, ""
		} else {
			var request *run.Request
			if d.WorkflowRestart {
				request, _ = refreshRestartRequestForBackend(policy, d, d.RunRequest, backend)
			} else {
				request = policy.Request(d.ItemID, d.LaneID, d.RunRequest.RunID, backend)
				if request != nil {
					ms := resolveStageTimeoutMS(d.WithItemTimeout(d.Workflow.Stages[d.NodeIndex]), request.TimeoutMS, d.RunRequest.TimeoutMS)
					if ms > 0 {
						request.ApplyTimeoutMS(ms)
					}
					if len(d.Parallel) > 0 {
						request.ReadOnlyGroup = d.RunRequest.ReadOnlyGroup
						request.NodeID = d.RunRequest.NodeID
					}
					request.NodeID = d.Workflow.Stages[d.NodeIndex].ID
					request.WorkingDir = d.RunRequest.WorkingDir
					stampDecisionRequest(d, request)
				}
			}
			if request == nil {
				return Decision{}, Usagef("workflow seat %s cannot build a request", d.Seat)
			}
			if move != nil {
				move.NodeID = request.NodeID
				move.RunID = request.RunID
				d.BackendMove = move
			}
			d.RunRequest = request
		}
		d.Inputs = inputs
		identifyDecision(&d)
		return d, nil
	}
	if work.BoundaryFailed {
		d.From, d.To, d.Action, d.Reason = "held", "", ActionHold, StopHostBoundaryViolation
		identifyDecision(&d)
		return d, nil
	}
	if reachedRepair != nil {
		*reachedRepair = true
	}
	if work.RepairHold != nil {
		unchanged, err := work.RepairHold.Unchanged(inputs, template)
		if err != nil {
			return Decision{}, err
		}
		if unchanged {
			d.From, d.To, d.Action, d.Reason = "held", "", ActionHold, ReasonRepairStagingFailed
			identifyDecision(&d)
			return d, nil
		}
	}
	if work.Candidate != nil && work.Candidate.Evaluator == nil && policy != nil {
		row, found, err := readItemByID(r, d.ItemID)
		if err != nil {
			return Decision{}, err
		}
		var judgeMode string
		if found {
			judgeMode = row.JudgeMode
		}
		reason, deferredBy, held, err := candidateReviewBackendHold(r, work, judgeMode, policy, shut)
		if err != nil {
			return Decision{}, err
		}
		if held {
			d.From, d.To, d.Action, d.Reason = "candidate", "", ActionHold, reason
			d.Seat, d.DeferredBy = "review", deferredBy
			if strings.HasPrefix(reason, ReasonBackendMissing) {
				d.RunRequest = nil
			}
			identifyDecision(&d)
			return d, nil
		}
	}
	if work.Candidate != nil && work.Gated && !work.JudgeLanded {
		h, err := readTrunkHistory(r)
		if err != nil {
			return Decision{}, err
		}
		if h.Lost != "" {
			d.From, d.To, d.Action, d.Reason = "candidate", "", ActionHold, rewriteReason(r, h)
			identifyDecision(&d)
			return d, nil
		}
	}
	if work.GateStall != nil && !work.GateStall.CanRetry(gates) {
		d.From, d.To, d.Action, d.Reason = "candidate", "", ActionHold, ReasonGateStallRerun
		identifyDecision(&d)
		return d, nil
	}
	if reachedCandidate != nil {
		*reachedCandidate = true
	}
	if work.DirtyHold != nil {
		paths, err := work.DirtyHold.Paths(context.Background())
		if err != nil {
			return Decision{}, err
		}
		if len(paths) > 0 {
			d.From, d.To, d.Action, d.Reason = "candidate", "", ActionHold, dirtyReason(paths)
			identifyDecision(&d)
			return d, nil
		}
	}
	if work.Candidate != nil {
		if work.LaneReleased && (work.Examining || work.Examiner != nil) {
			d.From, d.To, d.Action, d.Reason = "candidate", "", ActionHold, ReasonGateReplay
			identifyDecision(&d)
			return d, nil
		}
		d.From, d.To, d.Action, d.Reason = "candidate", "landed", ActionJudge, ActionJudge
	} else {
		rec, err := terminalRecord(r, d.RunRequest.RunID)
		if err != nil {
			return Decision{}, err
		}
		if !work.Examining && len(work.Resumes) != 0 {
			for _, node := range parallelNodes(d) {
				if node.RunRequest == nil {
					continue
				}
				d.LiveContinuation, err = liveContinuation(r, work.Resumes[node.RunRequest.RunID], node, at)
				if err != nil {
					return Decision{}, err
				}
				if d.LiveContinuation {
					identifyDecision(&d)
					return d, nil
				}
			}
		}
		finished := rec != nil
		if len(d.Parallel) > 0 {
			finished, err = parallelTerminal(r, d)
			if err != nil {
				return Decision{}, err
			}
		}
		if finished {
			if evaluatorNode(d) && rec != nil {
				if rec.State == run.StateFailedToStart || judgeQuotaRefusal(*rec) {
					if policy != nil {
						target, _, hasBackend := resolveStepBackend(policy, d.ItemID, d.Seat, d.RunRequest.Backend, shut)
						if !hasBackend {
							d.Action, d.Reason, d.From, d.To = ActionHold, backendMissingReason(d.Seat, d.RunRequest.Backend), "running", ""
							d.DeferredBy = d.RunRequest.Backend
							d.RunRequest = nil
							identifyDecision(&d)
							return d, nil
						}
						if shut[target] {
							d.Action, d.Reason, d.To = ActionHold, ReasonBackendWindow, ""
							d.DeferredBy = target
							identifyDecision(&d)
							return d, nil
						}
					} else if shut[d.RunRequest.Backend] {
						d.Action, d.Reason, d.To = ActionHold, ReasonBackendWindow, ""
						d.DeferredBy = d.RunRequest.Backend
						identifyDecision(&d)
						return d, nil
					}
				}
			}
			if rec != nil && quotaSingleRun(d) {
				backend, err := quotaPauseBackend(r, rec.RunID)
				if err != nil {
					return Decision{}, err
				}
				_, _, _, refused := refusedWindow(*rec)
				if backend != "" && (rec.State == run.StatePaused || refused) {
					if held, err := scalepause.Binding(r, rec.RunID, at); err != nil {
						return Decision{}, err
					} else if held {
						// A scale pause keeps the run dormant until its pool has room.
						d.Action, d.Reason, d.To = ActionHold, ReasonAgentLimit, ""
						identifyDecision(&d)
						return d, nil
					}
					if policy == nil {
						d.Action, d.Reason, d.To = ActionHold, ReasonBackendWindow, ""
						identifyDecision(&d)
						return d, nil
					}
					target, _, hasBackend := resolveStepBackend(policy, d.ItemID, d.Seat, backend, shut)
					if !hasBackend {
						d.DeferredBy = backend
						d.Action, d.Reason, d.From, d.To = ActionHold, backendMissingReason(d.Seat, backend), "running", ""
						d.RunRequest = nil
						identifyDecision(&d)
						return d, nil
					}
					if shut[target] {
						d.DeferredBy = target
						d.Action, d.Reason, d.To = ActionHold, ReasonBackendWindow, ""
						identifyDecision(&d)
						return d, nil
					}
				}
			}
			if rec != nil {
				failed, err := failedDesignerResume(d, *rec)
				if err != nil {
					return Decision{}, err
				}
				if failed && waiting {
					// Keep the old run pending until the independent wait clears.
					return d, nil
				}
			}
			d.To, d.Action, d.Reason = "candidate", ActionSettle, ActionSettle
		} else if evaluatorNode(d) && rec == nil {
			if holdReason, err := heldByDispatchScope(r, d.ItemID); err != nil {
				return Decision{}, err
			} else if holdReason != "" {
				d.Action, d.Reason, d.From, d.To = ActionHold, holdReason, "held", ""
				d.RunRequest = nil
				identifyDecision(&d)
				return d, nil
			}
			// Retry the judge's retained handoff, never allocate another evaluator id.
			if policy != nil && d.RunRequest != nil && !commandStage(d) {
				target, move, hasBackend := resolveStepBackend(policy, d.ItemID, d.Seat, d.RunRequest.Backend, shut)
				if !hasBackend {
					d.DeferredBy = d.RunRequest.Backend
					d.Action, d.Reason, d.From, d.To = ActionHold, backendMissingReason(d.Seat, d.RunRequest.Backend), "running", ""
					d.RunRequest = nil
					identifyDecision(&d)
					return d, nil
				}
				if shut[target] {
					d.DeferredBy = target
					d.Action, d.Reason, d.To = ActionHold, ReasonBackendWindow, ""
					identifyDecision(&d)
					return d, nil
				}
				if fresh, ok := refreshRestartRequestForBackend(policy, d, d.RunRequest, target); ok {
					d.RunRequest = fresh
					if move != nil {
						move.NodeID = fresh.NodeID
						move.RunID = fresh.RunID
						d.BackendMove = move
					}
				}
			}
			reason := "workflow-next-node"
			if d.RepeatedCall != nil {
				reason = ReasonRepeatingCallFresh
			}
			d.To, d.Action, d.Reason, d.WorkflowRestart = "running", ActionDispatch, reason, true
			d.SelectSeat = false
		}
	}
	if d.Action != ActionHold {
		if work.LaneBusyByOther {
			d.Action, d.Reason, d.To = ActionHold, ReasonNoLane, ""
		} else if d.Action == ActionSettle && (work.Examining || work.Examiner != nil) && (d.RunRequest == nil || exceptRunID != d.RunRequest.RunID) {
			d.Action, d.Reason, d.To = ActionHold, ReasonNoLane, ""
		} else if !work.LaneReleased {
			leases, err := activeLeasesExcept(r, at, []string{d.LaneID}, exceptLane, exceptRunID)
			if err != nil {
				return Decision{}, err
			}
			if len(leases) != 0 && !isRetainedPreservationLease(work, d, leases) {
				d.Action, d.Reason, d.To = ActionHold, ReasonNoLane, ""
			}
		}
	}
	identifyDecision(&d)
	return d, nil
}

// inputVersion binds an application to the item's state, latest terminal run and
// assigned lane's lease. JSON retains SQL NULL and all values; equality is an exact
// comparison, not an assertion that the precomputed decision is still appropriate.
// The pending facts and item fields are included so an intervening editor or pass also
// invalidates a plan. No event or decision is written on a failed comparison.
// versionFolds are the two event-log folds every decision's input version reads: the pending
// runs and the item faults. They describe the whole store, not one item, so a transaction
// that versions many decisions folds them once (readVersionFolds) and versions each decision
// against that one answer. On 2026-11-19 a pass folded them afresh for each of 342 decisions,
// 217 ms each against the live store's 1.3 million events: 74 seconds a plan.
type versionFolds struct {
	works           map[string]*pendingWork
	faults          map[string]ItemFault
	contentVersions map[string]string // optional bulk snapshot for starts
	inputs          *inputVersionSnapshot
}

type inputVersionItem struct {
	values []any
	facts  itemRow
}

type inputVersionRun struct {
	id  sql.NullString
	seq sql.NullInt64
}

type inputVersionLane struct {
	state sql.NullString
	run   sql.NullString
	until sql.NullInt64
}

// inputVersionSnapshot holds the small relational facts used to bind planned decisions.
// Loading these once avoids hundreds of item, run and lane queries while a read transaction
// is open; sparse facts use the same sql.Null* values as the original per-item reads.
type inputVersionSnapshot struct {
	items     map[string]inputVersionItem
	runs      map[string]inputVersionRun
	lanes     map[string]inputVersionLane
	ownerOwed map[string]bool
}

func readVersionFolds(r *store.Reader) (versionFolds, error) {
	works, err := readPending(r)
	if err != nil {
		return versionFolds{}, err
	}
	faults, err := ReadItemFaults(r)
	if err != nil {
		return versionFolds{}, err
	}
	return versionFolds{works: works, faults: faults}, nil
}

func readVersionFoldsForItems(r *store.Reader, itemIDs []string) (versionFolds, error) {
	works, err := readPending(r)
	if err != nil {
		return versionFolds{}, err
	}
	faults, err := ReadItemFaultsForItems(r, itemIDs, pendingRunIDsForItems(works, itemIDs))
	if err != nil {
		return versionFolds{}, err
	}
	inputs, err := readInputVersionSnapshot(r, itemIDs)
	if err != nil {
		return versionFolds{}, err
	}
	return versionFolds{works: works, faults: faults, inputs: inputs}, nil
}

func readInputVersionSnapshot(r *store.Reader, itemIDs []string) (*inputVersionSnapshot, error) {
	inputs := &inputVersionSnapshot{
		items:     make(map[string]inputVersionItem, len(itemIDs)),
		runs:      make(map[string]inputVersionRun, len(itemIDs)),
		lanes:     make(map[string]inputVersionLane),
		ownerOwed: make(map[string]bool, len(itemIDs)),
	}
	if len(itemIDs) == 0 {
		return inputs, nil
	}
	var hasExpress, hasExclusive, hasMilestone, hasClaimClass bool
	if err := r.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name='express'),
		EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name='exclusive'),
		EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name='roadmap_milestone'),
		EXISTS(SELECT 1 FROM pragma_table_info('item_criteria') WHERE name='claim_class')`).Scan(&hasExpress, &hasExclusive, &hasMilestone, &hasClaimClass); err != nil {
		return nil, err
	}
	expressColumn, exclusiveColumn, milestoneColumn, ownerOwedColumn := "0", "0", "''", "0"
	if hasExpress {
		expressColumn = "i.express"
	}
	if hasExclusive {
		exclusiveColumn = "i.exclusive"
	}
	if hasMilestone {
		milestoneColumn = "COALESCE(i.roadmap_milestone, '')"
	}
	if hasClaimClass {
		ownerOwedColumn = `EXISTS(SELECT 1 FROM item_criteria c WHERE c.item_id=i.item_id AND c.claim_class='owner-only' AND c.state <> 'done')`
	}
	idsJSON, err := json.Marshal(itemIDs)
	if err != nil {
		return nil, err
	}
	// Drive the snapshot from decision IDs. The indexed latest-run lookup must
	// not rank every run in the store just to validate this pass's decisions.
	rows, err := r.Query(`SELECT i.item_id, i.state, i.rank, i.allowed_paths, i.design_doc, i.seat,
		`+expressColumn+`, `+exclusiveColumn+`, i.updated_at, i.event_seq, `+milestoneColumn+`,
		latest.run_id, latest.event_seq, `+ownerOwedColumn+`
		FROM json_each(?) ids CROSS JOIN items i ON i.item_id=ids.value
		LEFT JOIN runs latest ON latest.rowid=(SELECT rr.rowid FROM runs rr WHERE rr.item_id=i.item_id
			ORDER BY rr.started_at DESC, rr.event_seq DESC, rr.rowid DESC LIMIT 1)`, string(idsJSON))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, milestone string
		var state, rank, allowed, design, seat sql.NullString
		var express, exclusive, ownerOwed bool
		var updated, seq int64
		var run inputVersionRun
		if err := rows.Scan(&id, &state, &rank, &allowed, &design, &seat, &express, &exclusive, &updated, &seq, &milestone, &run.id, &run.seq, &ownerOwed); err != nil {
			rows.Close()
			return nil, err
		}
		inputs.items[id] = inputVersionItem{
			values: []any{state, rank, allowed, design, seat, express, exclusive, updated, seq},
			facts:  itemRow{ItemID: id, State: state.String, Rank: rank.String, Express: express, RoadmapMilestone: milestone},
		}
		inputs.runs[id] = run
		inputs.ownerOwed[id] = ownerOwed
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = r.Query(`SELECT lane_id, state, run_id, leased_until FROM lanes`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var lane inputVersionLane
		if err := rows.Scan(&id, &lane.state, &lane.run, &lane.until); err != nil {
			rows.Close()
			return nil, err
		}
		inputs.lanes[id] = lane
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return inputs, nil
}

func pendingRunIDsForItems(works map[string]*pendingWork, itemIDs []string) []string {
	var runIDs []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			runIDs = append(runIDs, id)
		}
	}
	for _, itemID := range itemIDs {
		w := works[itemID]
		if w == nil {
			continue
		}
		if w.Decision.RunRequest != nil {
			add(w.Decision.RunRequest.RunID)
		}
		if w.Candidate != nil {
			add(w.Candidate.RunID)
		}
		for _, seg := range w.Resumes {
			add(seg.RunID)
		}
	}
	return runIDs
}

// inputVersion answers d's input version in r, folding the log for it alone. A transaction
// that versions more than one decision reads the folds once and calls inputVersionFrom.
func inputVersion(r *store.Reader, d Decision) (string, error) {
	folds, err := readVersionFolds(r)
	if err != nil {
		return "", err
	}
	return inputVersionFrom(r, d, folds)
}

// inputVersionFrom answers d's input version in r, reading the pending runs and the item
// faults from folds, which must have been read in the same transaction as r.
func inputVersionFrom(r *store.Reader, d Decision, folds versionFolds) (string, error) {
	var itemInputs []any
	if d.Action == ActionDispatch || d.Action == ActionRetry {
		var version string
		if folds.contentVersions != nil {
			var ok bool
			if version, ok = folds.contentVersions[d.ItemID]; !ok {
				return "", sql.ErrNoRows
			}
		} else {
			schema, err := readVersionSchema(r)
			if err != nil {
				return "", err
			}
			version, err = readItemContentVersion(r, schema, d.ItemID)
			if err != nil {
				return "", err
			}
		}
		itemInputs = []any{version}
	} else if folds.inputs != nil {
		row, ok := folds.inputs.items[d.ItemID]
		if !ok {
			return "", sql.ErrNoRows
		}
		itemInputs = row.values
	} else {
		// Settlement, judging and recorded holds keep their existing validation.
		var itemState, rank, allowed, design, seat sql.NullString
		var updated, itemSeq int64
		var express, hasExpress bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name='express')`).Scan(&hasExpress); err != nil {
			return "", err
		}
		if hasExpress {
			if err := r.QueryRow(`SELECT express FROM items WHERE item_id=?`, d.ItemID).Scan(&express); err != nil {
				return "", err
			}
		}
		var exclusive, hasExclusive bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name='exclusive')`).Scan(&hasExclusive); err != nil {
			return "", err
		}
		if hasExclusive {
			if err := r.QueryRow(`SELECT exclusive FROM items WHERE item_id=?`, d.ItemID).Scan(&exclusive); err != nil {
				return "", err
			}
		}
		if err := r.QueryRow(`SELECT state, rank, allowed_paths, design_doc, seat, updated_at, event_seq FROM items WHERE item_id = ?`, d.ItemID).
			Scan(&itemState, &rank, &allowed, &design, &seat, &updated, &itemSeq); err != nil {
			return "", err
		}
		itemInputs = []any{itemState, rank, allowed, design, seat, express, exclusive, updated, itemSeq}
	}
	var latest, laneState, laneRun sql.NullString
	var seq, until sql.NullInt64
	var err error
	if folds.inputs != nil {
		latestRun := folds.inputs.runs[d.ItemID]
		latest, seq = latestRun.id, latestRun.seq
		lane := folds.inputs.lanes[d.LaneID]
		laneState, laneRun, until = lane.state, lane.run, lane.until
	} else {
		err = r.QueryRow(`SELECT run_id, event_seq FROM runs WHERE item_id = ? ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`, d.ItemID).Scan(&latest, &seq)
		if err != nil && err != sql.ErrNoRows {
			return "", err
		}
		if d.LaneID != "" {
			err = r.QueryRow(`SELECT state, run_id, leased_until FROM lanes WHERE lane_id = ?`, d.LaneID).Scan(&laneState, &laneRun, &until)
			if err != nil && err != sql.ErrNoRows {
				return "", err
			}
		}
	}
	work, faults := folds.works[d.ItemID], folds.faults
	// Bind the claim to the same owner-only readiness fact as the planner. A
	// criterion may be added or ruled on between planning and the write lock.
	ownerOwed := false
	if folds.inputs != nil {
		ownerOwed = folds.inputs.ownerOwed[d.ItemID]
	} else {
		var hasClaimClass bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('item_criteria') WHERE name='claim_class')`).Scan(&hasClaimClass); err != nil {
			return "", err
		}
		if hasClaimClass {
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM item_criteria WHERE item_id=? AND claim_class='owner-only' AND state <> 'done')`, d.ItemID).Scan(&ownerOwed); err != nil {
				return "", err
			}
		}
	}
	triageVersion := ""
	if d.BlockConflict != nil && d.BlockConflict.TriageVersion != "" {
		triageVersion, _, err = requestVersion(r, d.ItemID)
		if err != nil {
			return "", err
		}
	}
	var resumeSeqs map[string]int64
	if work != nil && len(work.Resumes) != 0 {
		resumeSeqs = make(map[string]int64, len(work.Resumes))
		for id, segment := range work.Resumes {
			resumeSeqs[id] = segment.Seq
		}
	}
	raw, err := json.Marshal(append(itemInputs, latest, seq, laneState, laneRun, until, work, work != nil && work.Done, resumeSeqs, faults[d.ItemID], faults[d.ItemID].Seq, triageVersion, ownerOwed))
	return string(raw), err
}

type heldExpressItem struct {
	decision Decision
	version  string
}

type plannedCutoffSnapshot struct {
	target string
	active bool
	below  map[string]bool
}

type plannedApplication struct {
	plannedWaits        map[string]item.WaitingOn
	decision            Decision
	work                *pendingWork
	version             string
	parentRunID         string
	definitionSHA       string
	definition          *definition.Definition
	finished            bool
	hasItemFault        bool
	dispatchDeclined    bool
	cutoffSnapshot      *plannedCutoffSnapshot
	expressAheadChecked bool
	expressAheadHeld    map[string]heldExpressItem
	start               *plannedStart

	outsideDispatchScope bool
}

// A fresh lane's base belongs to the decision, not the transaction that claims it.
type plannedStart struct {
	tip, green, base string
	purePass         bool
	unprovedSet      map[string]bool
	holdReason       string
	holdDetail       string
}

// currentDefinition refuses a stale application before it claims a run or records
// a hold. The pass reads the declaration once; applications revalidate it in their
// write transaction alongside the item's other input versions.
func currentDefinition(r *store.Reader, p plannedApplication) (bool, error) {
	if p.definitionSHA == "" {
		return true, nil
	} // Direct application unit fixtures.
	declared, err := definition.ForReader(r)
	if err != nil {
		return false, err
	}
	return declared.SHA256 == p.definitionSHA, nil
}

type runCompletion struct {
	id          string
	itemID      string
	laneID      string
	backend     string
	cleanExit   bool
	step        string
	commandStep bool
	outcome     laneOutcome
	detail      string
	result      *LoopResult
	timing      *PassTiming
	// A worker-end examination has its own generation, separate from dispatch.
	dispatchTiming *PassTiming
	// laneRefusal is a pinned candidate's staging refused by its assigned lane's own
	// state; the pass takes that lane out of rotation (lane_rotation.go).
	laneRefusal *LaneRefusalError
	// fromExamineCoordinator, fromGateCoordinator, and fromLandCoordinator mark
	// completions produced by the standalone outside-pass coordinators so
	// takeCompletion does not clear launchRun's active worker maps.
	fromExamineCoordinator bool
	fromGateCoordinator    bool
	fromLandCoordinator    bool
}

func (c runCompletion) fromCoordinator() bool {
	return c.fromExamineCoordinator || c.fromGateCoordinator || c.fromLandCoordinator
}

// passPlans takes one read of the world. Application takes one write transaction per
// item, in this same rank order. The clock is only an observation for lease checks.
func (l *Loop) passPlans(ctx context.Context, at time.Time) ([]plannedApplication, []LaneLease, error) {
	return l.passPlansMode(ctx, at, nil)
}

func (l *Loop) passPlansGeneration(ctx context.Context, at time.Time, generation *string) ([]plannedApplication, []LaneLease, error) {
	return l.passPlansMode(ctx, at, generation)
}

func (l *Loop) passPlansMode(ctx context.Context, at time.Time, generation *string) ([]plannedApplication, []LaneLease, error) {
	return l.passPlansModeWithHousekeeping(ctx, at, generation, true, nil, false)
}

// reportActorPlanningPass writes the planning-pass end marker that the restart test
// counts. The actor branch reads the store without a write transaction, so no
// tillr-sqlite span names it; with TILLR_SQLITE_TRACE=1 this line stands in for one.
func reportActorPlanningPass() {
	if os.Getenv("TILLR_SQLITE_TRACE") != "1" {
		return
	}
	fmt.Fprintf(os.Stderr, "tillr-sqlite at=%s pid=%d operation=%q phase=end\n",
		time.Now().UTC().Format(time.RFC3339Nano), os.Getpid(), "(*Loop).passPlansModeWithHousekeeping.func1")
}

func (l *Loop) passPlansModeWithHousekeeping(ctx context.Context, at time.Time, generation *string, runHousekeeping bool, disposition *readiness.QueueDisposition, dispositionOnly bool) ([]plannedApplication, []LaneLease, error) {
	if hook := planningPassStarted.Load(); hook != nil {
		(*hook)()
	}
	if len(l.cfg.ChildEnv) > 0 {
		ctx = heavy.WithGitEnv(ctx, l.cfg.ChildEnv)
	}
	if l.actorsActive() {
		// Pure scheduling pass (D-SN1): read one consistent SQLite snapshot
		// using cached trunk/green/worktree state — zero subprocesses, zero
		// git/Vantage calls, and no write lock.
		at = l.cfg.Now()
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return nil, nil, err
		}
		defer s.Close()
		refs := l.cachedTrunkRefs()
		var wtSnap *worktreebudget.Snapshot
		if l.cfg.ItemWorktrees && !l.nonLanding {
			wtSnap = l.cachedWorktreeSnapshot()
		}
		var plans []plannedApplication
		var leases []LaneLease
		planOut, leaseOut := &plans, &leases
		if dispositionOnly {
			planOut, leaseOut = nil, nil
		}
		if err := l.readPassPlansStore(ctx, s, at, "", refs, planOut, leaseOut, wtSnap, disposition); err != nil {
			return nil, nil, err
		}
		reportActorPlanningPass()
		return plans, leases, nil
	}

	if runHousekeeping {
		if !l.nonLanding {
			l.migrateDisabledMarkers(ctx)
			l.disableContradictedTests(ctx)
		}
		if err := l.refreshQuotas(ctx); err != nil {
			return nil, nil, err
		}
	}
	at = l.cfg.Now()
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return nil, nil, err
	}
	defer s.Close()
	if runHousekeeping {
		var localGen string
		reapGen := generation
		if reapGen == nil {
			reapGen = &localGen
		}
		beforeGen := *reapGen
		if _, err := l.reapDeadAndExpired(ctx, at, reapGen); err != nil {
			return nil, nil, err
		}
		if generation == nil && *reapGen != "" && *reapGen != beforeGen {
			if err := l.recordReapPassTiming(ctx, *reapGen, at); err != nil {
				return nil, nil, err
			}
		}
		if err := l.releaseIdleHeldCandidates(ctx); err != nil {
			return nil, nil, err
		}
		// Reaping above may have just ended a run and freed its lane. Discover
		// surviving children after those writes and before offering any lane, for
		// hook definitions too; only the Git fingerprint checks are landing-specific.
		if l.nonLanding {
			err = l.recheckLaneChildren(ctx)
		} else {
			err = l.recheckLanes(ctx)
		}
		if err != nil {
			return nil, nil, err
		}
		if err := l.releaseCountedVerifyHolds(ctx, s); err != nil {
			return nil, nil, err
		}
		if err := l.releasePreUpgradeSettleFaults(ctx); err != nil {
			return nil, nil, err
		}
		if _, err := l.selfHealInterruptedRuns(ctx, s, at); err != nil {
			return nil, nil, err
		}
		if consumed, err := l.consumeUnreadNodeAnswers(ctx, s); err != nil {
			return nil, nil, err
		} else if consumed > 0 {
			l.reportf("loop: consumed %d recorded node answer(s) without an operator retry\n", consumed)
		}
	}
	if !dispositionOnly && !l.isRestartReplaced() {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := migrateLegacyHolds(tx, l.cfg.Root, at)
			return err
		}); err != nil {
			return nil, nil, err
		}
	}
	var plans []plannedApplication
	var leases []LaneLease
	for {
		var refs *startRefs
		if !l.nonLanding {
			endProbe := startPassSubphase(ctx, tlog.DrainPass, internalplanner.PassGitWorktreeProbes)
			tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
			if err != nil {
				endProbe()
				return nil, nil, err
			}
			refs = &startRefs{Tip: tip, GitEnv: l.cfg.ChildEnv, LandRevision: l.trunkLandRevision(ctx, tip)}
			endProbe()
		}
		var wtSnap *worktreebudget.Snapshot
		if l.cfg.ItemWorktrees && !l.nonLanding {
			wtSnap = l.cachedWorktreeSnapshot()
		}
		planOut, leaseOut := &plans, &leases
		if dispositionOnly {
			planOut, leaseOut = nil, nil
		}
		if err := l.readPassPlansStore(ctx, s, at, "", refs, planOut, leaseOut, wtSnap, disposition); err != nil {
			return nil, nil, err
		}
		if !slices.ContainsFunc(plans, func(p plannedApplication) bool { return p.start != nil }) {
			return plans, leases, nil
		}
		// Planning also reads working-tree inputs. A landing during that read
		// can mix versions before a start has been decided; retry the snapshot.
		endProbe := startPassSubphase(ctx, tlog.DrainPass, internalplanner.PassGitWorktreeProbes)
		current, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		endProbe()
		if err != nil || current == refs.Tip {
			return plans, leases, err
		}
		plans = nil
	}
}

// readPassPlans binds the planner's decisions to a read snapshot. A completion
// only plans an existing reservation, never a fresh attempt or another lane.
func (l *Loop) readPassPlans(ctx context.Context, r *store.Reader, at time.Time, onlyItem string, refs *startRefs, plans *[]plannedApplication, leases *[]LaneLease, wtSnap *worktreebudget.Snapshot) error {
	return l.readPassPlansWith(ctx, func(fn func(*store.Reader) error) error { return fn(r) }, r, at, onlyItem, refs, plans, leases, wtSnap, nil)
}

var (
	readPassPlansReadStarted  atomic.Pointer[func()]
	readPassPlansReadFinished atomic.Pointer[func(time.Duration)]
	// planningPassStarted fires once per planning pass, before it reads the store.
	planningPassStarted atomic.Pointer[func()]
)

func (l *Loop) readPassPlansStore(ctx context.Context, s *store.Store, at time.Time, onlyItem string, refs *startRefs, plans *[]plannedApplication, leases *[]LaneLease, wtSnap *worktreebudget.Snapshot, disposition *readiness.QueueDisposition) error {
	return l.readPassPlansWith(ctx, func(fn func(*store.Reader) error) error {
		return storelog.ReadWALFenced(ctx, l.cfg.Store, func() error {
			return s.ReadTx(ctx, func(r *store.Reader) error {
				if hook := readPassPlansReadStarted.Load(); hook != nil {
					(*hook)()
				}
				started := time.Now()
				err := fn(r)
				if hook := readPassPlansReadFinished.Load(); hook != nil {
					(*hook)(time.Since(started))
				}
				return err
			})
		})
	}, nil, at, onlyItem, refs, plans, leases, wtSnap, disposition)
}

// passPlanSubphases partitions a planner read without overlapping its read transactions
// or charging trace emission to any bucket. A replan gets its own partition.
type passPlanSubphases struct {
	started, boundary time.Time
	phase             string
	elapsed           map[string]time.Duration
}

func (p *passPlanSubphases) enter(phase string) {
	p.switchAt(phase, time.Now())
}

func (p *passPlanSubphases) switchAt(phase string, at time.Time) {
	p.elapsed[p.phase] += at.Sub(p.boundary)
	p.phase, p.boundary = phase, at
}

func emitDrainPassSubphase(ctx context.Context, phase string, elapsed time.Duration) {
	passID, _ := ctx.Value(passIDContextKey{}).(string)
	tlog.Event(ctx, tlog.DrainPass, tlog.Debug, "pass.subphase",
		tlog.Str("pass_id", passID), tlog.Str("phase", phase), tlog.DurMS("dur_ms", elapsed))
}

func emitDrainPlanSubphase(ctx context.Context, phase string, elapsed time.Duration) {
	passID, _ := ctx.Value(passIDContextKey{}).(string)
	tlog.Event(ctx, tlog.DrainPlan, tlog.Debug, "pass.subphase",
		tlog.Str("pass_id", passID), tlog.Str("phase", phase), tlog.DurMS("dur_ms", elapsed))
}

func startPassSubphase(ctx context.Context, mod tlog.Module, phase string) func() {
	if mod == tlog.DrainPlan {
		if !tlog.Enabled(tlog.DrainPlan, tlog.Debug) {
			return func() {}
		}
		started := time.Now()
		return func() { emitDrainPlanSubphase(ctx, phase, time.Since(started)) }
	}
	if !tlog.Enabled(tlog.DrainPass, tlog.Debug) {
		return func() {}
	}
	started := time.Now()
	return func() { emitDrainPassSubphase(ctx, phase, time.Since(started)) }
}

func (l *Loop) readPassPlansWith(ctx context.Context, readTx func(func(*store.Reader) error) error, singleReader *store.Reader, at time.Time, onlyItem string, refs *startRefs, plans *[]plannedApplication, leases *[]LaneLease, wtSnap *worktreebudget.Snapshot, disposition *readiness.QueueDisposition) (err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainPlan, tlog.Debug, "read_pass_plans")
	var subphases *passPlanSubphases
	if tlog.Enabled(tlog.DrainPlan, tlog.Debug) {
		started := time.Now()
		subphases = &passPlanSubphases{started: started, boundary: started, phase: internalplanner.PassSnapshotLoad, elapsed: make(map[string]time.Duration)}
	}
	defer func() {
		outcome := "ok"
		if err != nil {
			outcome = "error"
		}
		planCount := 0
		if plans != nil {
			planCount = len(*plans)
		}
		leaseCount := 0
		if leases != nil {
			leaseCount = len(*leases)
		}
		if subphases != nil {
			ended := time.Now()
			subphases.switchAt("", ended)
			for phase, elapsed := range subphases.elapsed {
				emitDrainPlanSubphase(ctx, phase, elapsed)
			}
			if passID, ok := ctx.Value(passIDContextKey{}).(string); ok {
				tlog.Event(ctx, tlog.DrainPlan, tlog.Debug, "pass.phase",
					tlog.Str("pass_id", passID), tlog.Str("phase", "planning"),
					tlog.DurMS("dur_ms", ended.Sub(subphases.started)), tlog.Str("outcome", outcome))
			}
		}
		span.End(outcome, tlog.Int("admitted_count", planCount), tlog.Int("lease_count", leaseCount))
	}()
	// Sample before reading either cached document prerequisites or questions.
	// A refresh during planning must invalidate even a newly captured idle state.
	docsGen := l.actors.DocsGen.Load()
	if singleReader == nil {
		l.evaluateAIMDWith(readTx, at)
	}
	var works map[string]*pendingWork
	var earlyReturn bool
	var tick Pass
	var declaredSHA string
	var declaredDef definition.Definition
	var needLiveProcs bool
	var hasQueueNodes bool
	var holds *localHoldSnapshot
	var queueInputSeq int64
	if err := readTx(func(r *store.Reader) error {
		var err error
		observed := append([]string(nil), l.lanes()...)
		held, err := readLanes(r, at)
		if err != nil {
			return err
		}
		for lane, busy := range held {
			if busy && (documentDesk(lane) || l.cfg.ItemWorktrees) && !slices.Contains(observed, lane) {
				observed = append(observed, lane)
			}
		}
		// A lane above the lane count that still holds work is observed too, so the loop
		// neither calls itself drained nor stops waiting while that work is unfinished.
		var byRun map[string]*pendingWork
		works, byRun, err = readPendingHistory(r)
		if err != nil {
			return err
		}
		if onlyItem != "" {
			work := works[onlyItem]
			if work == nil || work.Done || work.LaneReleased || l.hasLaneCondition(work.Decision.LaneID, "") {
				earlyReturn = true
				return nil
			}
		}
		for _, d := range drainingLanes(works, l.lanes()) {
			observed = append(observed, d.LaneID)
		}
		if leases != nil {
			*leases, err = activeLeases(r, at, observed)
			if err != nil {
				return err
			}
		}
		// A lane a lane-owned staging refusal took out of rotation is offered to no item
		// until a re-check puts it back (lane_rotation.go).
		if singleReader != nil {
			l.evaluateAIMD(r, at)
		}
		available := l.effectiveRotationLanes()
		// The loop's own holds go to the planner, so it holds those items before it offers
		// lanes rather than having a lane it gave one overridden below and left unused.
		loopHolds := map[string]string{}
		holds, err = l.readLocalHoldSnapshot(r)
		if err != nil {
			return err
		}
		for id := range holds.holds {
			reason, held, err := holds.heldFor(id)
			if err != nil {
				return err
			}
			if held {
				loopHolds[id] = reason
			}
		}
		syncRoadmaps := l.syncRoadmapsSettings()
		proseRewrite := l.proseRewriteSettings()
		expressLimit, expressLimitSet := l.expressAgentLimit()
		replaysInFlight, proofInFlight := l.exclusiveInFlightState()
		_, isLaneStager := l.cfg.Stage.(*LaneStager)
		_, isProcessSteps := l.cfg.Steps.(*ProcessSteps)
		shut, err := readQuotaShutBackendsFrom(r, at, l.cfg.Policy, byRun)
		if err != nil {
			return err
		}
		l.scale.reopenRamp.ObserveShut(shut, at)
		l.reconcileReopenProbes(r, byRun)
		tick = Pass{ExamineItem: onlyItem, SessionID: l.currentSessionID(), OwnerMigration: l.ownerMigrationItem != "", LoopHolds: loopHolds, StartRefs: refs, Comments: l.commentsSettings(), Mechanic: l.mechanicSettings(), WorkflowDefaults: l.workflowDefaultsSettings(), DerivedPaths: l.derivedPathInputs(refs), SyncRoadmaps: &syncRoadmaps, ProseRewrite: &proseRewrite, GatesInFlight: l.gateCount(), BaseReplaysInFlight: replaysInFlight, TrunkProofInFlight: proofInFlight, Build: l.plannerBuild(), Now: at.Format(time.RFC3339Nano), AvailableLanes: &available, ItemWorktrees: l.cfg.ItemWorktrees, ExpressLimit: expressLimit, ExpressLimitSet: expressLimitSet, ExtraActiveRuns: l.extraActiveRuns(), ClassifyUnanchored: l.cfg.ClassifyUnanchored, DisableFilingRead: l.cfg.DisableFilingRead, WorktreeSnapshot: wtSnap, OutLanes: l.outLanes(), DiagnosisProbe: l.cfg.DiagnosisProbe, DiagnosisProbeCache: diagnosisProbeCacheFor(l.cfg.Store, l.currentSessionID()), EnableTier1Probes: (isLaneStager && isProcessSteps) || l.cfg.DiagnosisProbe != nil, GetEnv: l.cfg.GetEnv, ReopenGate: l.scale.reopenRamp.Snapshot(), DefaultNodeTimeoutMS: l.cfg.DefaultNodeTimeoutMS}
		if refs != nil && refs.PurePass {
			tick.DocPrereqs = l.cachedDocPrereqs()
		}
		if l.settingsUnreadable() && (tick.DocPrereqs == nil || !tick.DocPrereqs.Valid) {
			if cached := l.cachedDocPrereqs(); cached != nil && cached.Valid {
				tick.DocPrereqs = cached
			} else {
				tick.DocPrereqs = &bgactors.DocPrereqsCache{Valid: true}
			}
		}
		if l.ownerMigrationItem != "" {
			tick.ExamineItem = l.ownerMigrationItem
		}
		if l.cfg.Store != "" {
			for id, work := range works {
				if !tick.PlansItem(id, work) || !mayHaveFirstSegmentWorker(work) {
					continue
				}
				if !evaluatorNode(work.Decision) {
					wait, _, wErr := item.ReadWaitingOn(r, id)
					if wErr != nil {
						return readFailure(wErr)
					}
					if wait == nil || wait.Waiter == "" {
						continue
					}
				}
				needLiveProcs = true
				break
			}
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return readFailure(err)
		}
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='gs_queue_nodes')`).Scan(&hasQueueNodes); err != nil {
			return readFailure(err)
		}
		if disposition != nil {
			queueInputSeq, err = r.EventHeadSeq()
			if err != nil {
				return err
			}
		}
		declaredSHA = declared.SHA256
		declaredDef = declared.Parsed
		return nil
	}); err != nil {
		return err
	}
	if earlyReturn {
		return nil
	}
	l.applyLocalHoldSnapshot(holds)
	if hasQueueNodes && l.cfg.Store != "" {
		tip := ""
		if refs != nil {
			tip = refs.Tip
		}
		if pending, pErr := hasActiveQueueFullProof(ctx, l.cfg.Store, l.trunkRef(), tip); pErr == nil {
			tick.FullProofPending = pending
		}
	}
	if l.cfg.Store != "" {
		// The live run-ID set frees berths held by dead or condition-parked runs; the
		// planner takes it as an input and does not read the process table itself.
		live, faces, err := liveRunProcessIDs(l.cfg.Store)
		if err != nil {
			return readFailure(err)
		}
		tick.LiveRunIDs = live
		if needLiveProcs {
			tick.RunFaces = faces
		}
	}
	if stager, ok := l.cfg.Stage.(*LaneStager); ok {
		tick.BriefTemplate = &stager.Template
	}
	l.mu.Lock()
	questions := l.questions
	l.mu.Unlock()
	if refs != nil && refs.PurePass {
		if cachedQ := l.cachedVantageQuestions(); cachedQ != nil {
			questions = cachedQ
		}
	}
	if questions == nil {
		if !l.actorsActive() {
			questions = l.designerQuestions(ctx)
		} else {
			// Standalone planner callers do not own a document refresh lifecycle.
			questions = l.lastGoodSource()
		}
	}
	var admittedByDispatchScope map[string]bool
	tick.ObserveDispatchScope = func(admitted map[string]bool) {
		admittedByDispatchScope = admitted
	}
	// Record idleWait.planRows inside the planner's first read snapshot (which reads
	// the items table), rather than in a separate transaction afterward; otherwise a
	// concurrent item.add committed between the planner's read and recordPlanStoreRows
	// would be absorbed into planRows and cause captureIdleState to sleep forever.
	var plannedWaits map[string]item.WaitingOn
	tick.ObserveQueue = func(r *store.Reader, waits map[string]item.WaitingOn) error {
		plannedWaits = waits
		if onlyItem == "" && plans != nil {
			return l.recordPlanStoreRows(r, docsGen)
		}
		return nil
	}
	if passID, ok := ctx.Value(passIDContextKey{}).(string); ok {
		tlog.Event(ctx, tlog.DrainPlan, tlog.Debug, "plan.input",
			tlog.Str("pass_id", passID), tlog.Str("only_item", onlyItem))
	}
	if subphases != nil {
		tick.PassSubphase = subphases.enter
	}
	var refusedRetryVersions map[string]int64
	if plans != nil {
		tick.ObserveRefusedRetryVersion = func(decisionID string, requestedAt int64) {
			if refusedRetryVersions == nil {
				refusedRetryVersions = make(map[string]int64)
			}
			refusedRetryVersions[decisionID] = requestedAt
		}
	}
	envs, err := planDefinitionWith(ctx, readTx, singleReader, tick, l.cfg.Policy, questions, declaredDef)
	if err != nil {
		return err
	}
	decisions := make([]Decision, len(envs))
	needContentVersions := false
	for i, env := range envs {
		if err := json.Unmarshal(env.Payload, &decisions[i]); err != nil {
			return err
		}
		decisions[i].RetryRequestedAt = refusedRetryVersions[env.ID]
		if onlyItem == "" && (decisions[i].Action == ActionDispatch || decisions[i].Action == ActionRetry) {
			needContentVersions = true
		}
	}
	overlayLocalHolds := func() error {
		if subphases != nil {
			subphases.enter(internalplanner.PassConflictHoldProjection)
		}
		for i := range decisions {
			reason, held, err := holds.heldFor(decisions[i].ItemID)
			if err != nil {
				return err
			}
			if held && holdEnabled(declaredDef, reason) {
				decisions[i].Action, decisions[i].Reason, decisions[i].From, decisions[i].To = ActionHold, reason, "held", ""
				decisions[i].LaneID, decisions[i].RunRequest = "", nil
				decisions[i].BreakerGeneration = nil
				identifyDecision(&decisions[i])
			}
		}
		return nil
	}
	// A projection has no application fences to build. Use the holds from
	// the planner input, and leave validation against concurrent writes to readers.
	if plans == nil {
		if err := overlayLocalHolds(); err != nil {
			return err
		}
		*disposition = queueDispositionFromDecisions(decisions, queueInputSeq, at)
		return nil
	}
	var folds versionFolds
	var expressByID, finishedByID, declinedByID map[string]bool
	versions := make([]string, len(decisions))
	heldVersions := make([]string, len(decisions))
	cutoffSnapshot := &plannedCutoffSnapshot{}
	if subphases != nil {
		subphases.enter(internalplanner.PassSnapshotLoad)
	}
	postPlanRead := func(r *store.Reader) error {
		var err error
		if l.localHoldsChangedSince(holds) {
			refreshed, refreshErr := l.readLocalHoldSnapshot(r)
			if refreshErr != nil {
				return refreshErr
			}
			holds = refreshed
		}
		decisionItemIDs := make([]string, 0, len(decisions))
		for i := range decisions {
			if decisions[i].ItemID != "" {
				decisionItemIDs = append(decisionItemIDs, decisions[i].ItemID)
			}
		}
		folds, err = readVersionFoldsForItems(r, decisionItemIDs)
		if err != nil {
			return err
		}
		var cutoffState heavy.CutoffState
		if err := heavy.ReadCutoffFromReader(r, &cutoffState); err != nil {
			return err
		}
		cutoffSnapshot.active = cutoffState.Cutoff != nil && cutoffState.Cutoff.Rank != ""
		cutoffSnapshot.below = make(map[string]bool, len(folds.inputs.items))
		belowCutoffIDs := map[string]bool{}
		if cutoffSnapshot.active {
			var active bool
			belowCutoffIDs, active, err = BelowMilestoneCutoffIDs(r)
			if err != nil {
				return err
			}
			cutoffSnapshot.active = active
		}
		if cutoffSnapshot.active {
			cutoffSnapshot.target = cutoffState.Cutoff.Target
		}
		expressByID = make(map[string]bool, len(folds.inputs.items))
		finishedByID = make(map[string]bool, len(folds.inputs.items))
		for _, input := range folds.inputs.items {
			row := input.facts
			expressByID[row.ItemID] = row.Express
			finishedByID[row.ItemID] = finishedState(declaredDef, row.State)
			if cutoffSnapshot.active && belowCutoffIDs[row.ItemID] {
				cutoffSnapshot.below[row.ItemID] = true
			}
		}
		declines, err := readDispatchDeclinesForItems(r, decisionItemIDs)
		if err != nil {
			return err
		}
		declinedByID = make(map[string]bool, len(decisions))
		for _, d := range decisions {
			runID := ""
			if d.RunRequest != nil {
				runID = d.RunRequest.RunID
			}
			declined, err := declines[d.ItemID].AppliesTo(r, d.Action, d.DecisionID, d.LaneID, runID)
			if err != nil {
				return err
			}
			declinedByID[d.ItemID] = declined
		}
		if needContentVersions {
			schema, err := readVersionSchema(r)
			if err != nil {
				return err
			}
			folds.contentVersions, err = readAllItemContentVersions(r, schema)
			if err != nil {
				return err
			}
		}
		if err := overlayLocalHolds(); err != nil {
			return err
		}
		if subphases != nil {
			subphases.enter(internalplanner.PassDecisionPlanning)
		}
		for i := range decisions {
			versions[i], err = inputVersionFrom(r, decisions[i], folds)
			if err != nil {
				return err
			}
			if expressByID[decisions[i].ItemID] && decisions[i].Action == ActionHold && decisions[i].LaneID != "" {
				heldDec := Decision{ItemID: decisions[i].ItemID, BlockConflict: decisions[i].BlockConflict}
				heldVersions[i], err = inputVersionFrom(r, heldDec, folds)
				if err != nil {
					return err
				}
			}
		}
		l.applyLocalHoldSnapshot(holds)
		return nil
	}
	if singleReader != nil {
		if err := postPlanRead(singleReader); err != nil {
			return err
		}
	} else {
		if err := readTx(postPlanRead); err != nil {
			return err
		}
	}
	if disposition != nil {
		*disposition = queueDispositionFromDecisions(decisions, queueInputSeq, at)
	}
	heldExpressSoFar := map[string]heldExpressItem{}
	for i, d := range decisions {
		version := versions[i]
		parent := ""
		if work := folds.works[d.ItemID]; work != nil {
			parent = work.ParentRunID
		}
		var aheadHeld map[string]heldExpressItem
		aheadChecked := false
		if (d.Action == ActionDispatch || d.Action == ActionRetry) && isExpressLane(d.LaneID) {
			aheadChecked = true
			aheadHeld = make(map[string]heldExpressItem, len(heldExpressSoFar))
			for k, v := range heldExpressSoFar {
				aheadHeld[k] = v
			}
		}
		// The planner offered lanes in queue order. If an earlier item was held
		// for no-lane despite this later offer, it could not take that lane.
		// Like other holds, trust that answer only while its inputs match.
		if expressByID[d.ItemID] && d.Action == ActionHold {
			heldDec := Decision{ItemID: d.ItemID, BlockConflict: d.BlockConflict}
			heldVer := version
			if d.LaneID != "" {
				heldVer = heldVersions[i]
			}
			heldExpressSoFar[d.ItemID] = heldExpressItem{decision: heldDec, version: heldVer}
		}
		if onlyItem != "" && (d.ItemID != onlyItem || d.LaneID != works[onlyItem].Decision.LaneID || d.RunRequest == nil) {
			continue
		}
		var start *plannedStart
		work := folds.works[d.ItemID]
		// A retired successor can still carry Ready in its historical record.
		// A conflict return is a new start, not a continuation of that record.
		conflictReturn := freshConflictReturn(d)
		if refs != nil && isDispatch(d) && !d.WorkflowRestart && (conflictReturn || work == nil || !work.Ready) {
			start = &plannedStart{tip: refs.Tip, base: refs.Tip, purePass: refs.PurePass, unprovedSet: refs.UnprovedSet}
			if !IsTrunkFixer(d.ItemID) && !IsRemoteSyncItem(d.ItemID) && !conflictReturn {
				var err error
				if subphases != nil {
					subphases.enter(internalplanner.PassGitWorktreeProbes)
				}
				start.green, err = refs.Proved(ctx, l.cfg.Root, l.gatePolicy.LaneBase)
				if err == nil && start.green != "" {
					if refs.PurePass {
						if cachedBase := refs.BlockBases[d.ItemID]; cachedBase != "" {
							start.base = cachedBase
						} else {
							start.base = start.green
						}
					} else {
						err = readTx(func(r *store.Reader) error {
							var bErr error
							start.base, bErr = blockBaseAt(ctx, r, l.cfg.Root, start.green, refs.Tip, d.ItemID)
							var ph *lanepool.PreserveHoldError
							if errors.As(bErr, &ph) && ph.Reason != "" {
								start.holdReason = ph.Reason
								start.holdDetail = ph.Error()
								return nil
							}
							return bErr
						})
					}
				}
				if err != nil {
					return err
				}
				if subphases != nil {
					subphases.enter(internalplanner.PassDecisionPlanning)
				}
			}
		}
		_, hasFault := folds.faults[d.ItemID]
		*plans = append(*plans, plannedApplication{
			decision: d, work: work, hasItemFault: hasFault, version: version, parentRunID: parent, start: start,
			plannedWaits:         plannedWaits,
			outsideDispatchScope: admittedByDispatchScope != nil && !admittedByDispatchScope[d.ItemID],
			definitionSHA:        declaredSHA, definition: &declaredDef, finished: finishedByID[d.ItemID],
			dispatchDeclined: declinedByID[d.ItemID], cutoffSnapshot: cutoffSnapshot,
			expressAheadChecked: aheadChecked, expressAheadHeld: aheadHeld,
		})
	}
	return nil
}

// applyPlan records the transition and claims its resource atomically, after re-reading
// all three inputs. Subprocesses run after commit, never while the store is locked.
// buildFromTrunkIfSpent moves a conflict-answered dispatch whose base is a spent stored head
// onto current trunk (D-SCH2 in docs/design/spent-conflict-head.md). The plan may predate the
// refusal that spent the head, so the claim decides from the stored events, not the plan.
func buildFromTrunkIfSpent(r *store.Reader, d *Decision, c item.Conflict) error {
	if d.NodeBaseSHA == "" {
		return nil
	}
	spent, err := internalplanner.SpentConflictHead(r, d.ItemID, c, d.NodeBaseSHA)
	if err != nil {
		return err
	}
	if spent {
		d.NodeBaseSHA, d.ConflictAnswerOnTrunk = "", true
	}
	return nil
}

func (l *Loop) applyPlan(ctx context.Context, p plannedApplication, mainSHA string, at time.Time) (bool, *pendingWork, error) {
	generation := ""
	return l.applyPlanGeneration(ctx, p, mainSHA, at, &generation)
}

// applyPlanGeneration applies one planned decision. A decision whose id the store already
// holds with other columns is that one item's condition, not the loop's: the write is
// rolled back, the item is held with ReasonDecisionCollision naming both decisions, and the
// pass goes on (the owner's ruling: the loop never stops on one item's condition).
func (l *Loop) applyPlanGeneration(ctx context.Context, p plannedApplication, mainSHA string, at time.Time, generation *string) (bool, *pendingWork, error) {
	return l.applyPlanTrunk(ctx, p, &mainSHA, at, generation)
}

func (l *Loop) applyPlanTrunk(ctx context.Context, p plannedApplication, mainSHA *string, at time.Time, generation *string) (bool, *pendingWork, error) {
	applied, work, err := l.applyPlanRecorded(ctx, p, mainSHA, at, generation)
	if err == nil {
		return applied, work, nil
	}
	var collision *decisionCollisionError
	if errors.As(err, &collision) {
		if holdErr := l.holdItemFault(ctx, Candidate{ItemID: p.decision.ItemID}, ReasonDecisionCollision, decisionCollisionDetail(collision, p.decision.Action)); holdErr != nil {
			return false, nil, err
		}
		return false, nil, nil
	}
	var seatConflict *seatDispatchConflictError
	if errors.As(err, &seatConflict) {
		detail := seatConflict.Error() + "; the planned " + p.decision.Action + " was not applied"
		if holdErr := l.holdItemFault(ctx, Candidate{ItemID: p.decision.ItemID}, ReasonDecisionCollision, detail); holdErr != nil {
			return false, nil, err
		}
		return false, nil, nil
	}
	if !stoppedByOperator(ctx, err) && ctx.Err() == nil && !errors.Is(err, errRestartPending) && !isStoreReadFailure(err) && !isStoreBusyError(err) && !isStoreSchemaNewerError(err) && p.decision.ItemID != "" && l.cfg.Store != "" {
		reason := ReasonSettleFailed
		if isDispatch(p.decision) {
			reason = ReasonStageFailed
		}
		if holdErr := l.holdItemFault(ctx, Candidate{ItemID: p.decision.ItemID, LaneID: p.decision.LaneID}, reason, "record: "+err.Error()); holdErr == nil {
			return false, nil, nil
		}
	}
	return applied, work, err
}

// trunkAdvancedUntouched reports whether trunk advanced fast-forward from base to head
// without changing paths that feed row's planning or fall inside its derived fence.
func (l *Loop) trunkAdvancedUntouched(ctx context.Context, r *store.Reader, d Decision, row itemRow, base, head string) (bool, error) {
	if base == "" || d.Inputs == nil {
		return false, nil
	}
	advanced, err := containsCommit(ctx, l.cfg.Root, base, head)
	if err != nil || !advanced {
		return false, err
	}
	diff, err := l.git(ctx, l.cfg.Root, "diff", "--no-renames", "--name-only", "-z", base+".."+head)
	if err != nil {
		return false, err
	}
	changed := false
	for _, entry := range strings.Split(diff, "\x00") {
		if entry != "" {
			changed = true
			break
		}
	}
	if !changed {
		return false, nil
	}
	var bodyRef string
	if err := r.QueryRow(`SELECT COALESCE(body_ref, '') FROM items WHERE item_id = ?`, row.ItemID).Scan(&bodyRef); err != nil {
		return false, err
	}
	bodyFile, _, _ := strings.Cut(bodyRef, "#")
	if bodyFile != "" {
		bodyFile = filepath.ToSlash(filepath.Clean(bodyFile))
	}
	designDoc := ""
	if row.DesignDoc != "" {
		designDoc = filepath.ToSlash(filepath.Clean(row.DesignDoc))
	}
	workflowDir := ""
	if row.Workflow != "" || d.Workflow != nil {
		workflowDir = "config/tillr/workflows"
	}
	commandsFile := ""
	if d.Workflow != nil {
		commandsFile = "config/tillr/commands.json"
	}
	fence := itemFence(row.Allowed)
	for _, entry := range strings.Split(diff, "\x00") {
		if entry == "" {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(entry))
		if insideFence(clean, fence) {
			return false, nil
		}
		if bodyFile != "" && clean == bodyFile {
			return false, nil
		}
		if designDoc != "" && clean == designDoc {
			return false, nil
		}
		if workflowDir != "" && insideFence(clean, []string{workflowDir}) {
			return false, nil
		}
		if commandsFile != "" && clean == commandsFile {
			return false, nil
		}
	}
	return true, nil
}

func writesOwnerConflict(d Decision) bool {
	c := d.BlockConflict
	return c != nil && c.TriageVersion != "" && (c.WaitingOn == "owner" || c.WaitingOn == "whale")
}

func persistentHold(d Decision) bool {
	return writesOwnerConflict(d) || strings.HasPrefix(d.Reason, ReasonTrunkPathDirty+": ") ||
		strings.HasPrefix(d.Reason, ReasonTrunkRewritten+": ") ||
		d.Reason == ReasonBackendWindow || d.Reason == ReasonBackendClosed
}

type holdWrite struct {
	itemID   string
	reason   string
	checkDup bool
	notify   bool
	write    func(*store.Tx) error
}

// holdWriter returns nil for report-only holds. Persistent holds recheck their
// definition and input version at the write, just as a single hold would.
func (l *Loop) holdWriter(p plannedApplication, at time.Time) *holdWrite {
	d := p.decision
	recovery := runrecovery.InvestigationFault(d.Reason)
	if recovery == runrecovery.StateEscalateWhale && !d.RunRecoveryEscalated {
		recovery = ""
	}
	if l.nonLanding || p.finished || p.hasItemFault {
		recovery = ""
	}
	if !persistentHold(d) && recovery == "" {
		return nil
	}
	return &holdWrite{
		itemID:   d.ItemID,
		reason:   d.Reason,
		checkDup: !writesOwnerConflict(d) && recovery == "",
		notify:   recovery != "",
		write: func(tx *store.Tx) error {
			current, err := currentDefinition(tx.Reader(), p)
			if err != nil || !current {
				return err
			}
			if d.Reason == ReasonBackendWindow || d.Reason == ReasonBackendClosed {
				declared, err := definition.ForReader(tx.Reader())
				if err != nil || !holdEnabled(declared.Parsed, d.Reason) {
					return err
				}
			}
			version, err := inputVersion(tx.Reader(), d)
			if err != nil || version != p.version {
				return err
			}
			if recovery != "" {
				skipFault := false
				if d.SupersedesRunID != "" {
					retries, err := readRetries(tx.Reader())
					if err != nil {
						return err
					}
					if r, ok := retries[d.ItemID]; ok && r.SupersedesRunID == d.SupersedesRunID {
						skipFault = true
					}
				}
				if !skipFault {
					faults, err := ReadItemFaults(tx.Reader())
					if err != nil {
						return err
					}
					if _, held := faults[d.ItemID]; !held {
						reason, _, _ := strings.Cut(d.Reason, ":")
						laneID := d.LaneID
						if laneID == "" && d.SupersedesRunID != "" {
							if err := tx.Reader().QueryRow(`SELECT COALESCE(lane_id, '') FROM runs WHERE run_id = ?`, d.SupersedesRunID).Scan(&laneID); err != nil && !errors.Is(err, sql.ErrNoRows) {
								return storeReadErr(err)
							}
						}
						_, err = l.appendItemFaultTx(tx, ItemFault{ItemID: d.ItemID, RunID: d.SupersedesRunID, LaneID: laneID, Reason: reason, Detail: d.Reason})
						if err != nil {
							return err
						}
					}
				}
			}
			if writesOwnerConflict(d) {
				return item.RecordConflict(tx, *d.BlockConflict, at)
			}
			if !persistentHold(d) {
				return nil
			}
			return recordDirtyDecision(tx, d, at)
		},
	}
}

// preStageTrunkRewriteHoldWrite persists a pre-stage trunk-rewritten hold
// without comparing against the original dispatch inputVersion (which hashes
// different columns for ActionDispatch vs ActionHold).
func preStageTrunkRewriteHoldWrite(p plannedApplication, at time.Time) *holdWrite {
	d := p.decision
	return &holdWrite{
		itemID:   d.ItemID,
		reason:   d.Reason,
		checkDup: true,
		write: func(tx *store.Tx) error {
			current, err := currentDefinition(tx.Reader(), p)
			if err != nil || !current {
				return err
			}
			if err := refuseTerminalItem(tx.Reader(), d.ItemID, ReasonTrunkRewritten); err != nil {
				if asItemTerminal(err) != nil {
					return nil
				}
				return err
			}
			return recordDirtyDecision(tx, d, at)
		},
	}
}

// writeHolds commits a pass's persistent holds together, or none on error.
// Identical holds already recorded as the latest dispatch for their item are
// filtered out in a read transaction first so held passes do not open a SQLite
// writer or flood WAL events.
func (l *Loop) writeHolds(ctx context.Context, writes []*holdWrite) error {
	if len(writes) == 0 {
		return nil
	}
	pending := writes
	hasDupCheck := false
	for _, w := range writes {
		if w != nil && w.checkDup {
			hasDupCheck = true
			break
		}
	}
	if hasDupCheck && l.cfg.Store != "" {
		sr, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return err
		}
		filtered := make([]*holdWrite, 0, len(writes))
		err = sr.ReadTx(ctx, func(r *store.Reader) error {
			for _, w := range writes {
				if w == nil {
					continue
				}
				if w.checkDup {
					same, _, err := latestHoldMatches(r, w.itemID, w.reason)
					if err != nil {
						return err
					}
					if same {
						continue
					}
				}
				filtered = append(filtered, w)
			}
			return nil
		})
		sr.Close()
		if err != nil {
			return err
		}
		pending = filtered
	}
	if len(pending) == 0 {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	notify := slices.ContainsFunc(pending, func(w *holdWrite) bool { return w != nil && w.notify })
	err = l.writeTx(ctx, s, func(tx *store.Tx) error {
		// Only an actual recovery admission changes the queue; the other hold
		// writes are bookkeeping and need not wake the next pass.
		if !notify {
			tx.SuppressNotify()
		}
		for _, w := range pending {
			if w == nil {
				continue
			}
			if err := w.write(tx); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && notify {
		l.signalPassWake()
	}
	return err
}

func (l *Loop) checkReleasedHolds(ctx context.Context, plans []plannedApplication, at time.Time) error {
	if l.cfg.Store == "" || len(plans) == 0 {
		return nil
	}
	open := make([]holdrelease.PlannedDecision, 0, len(plans))
	for _, p := range plans {
		if p.finished {
			continue
		}
		open = append(open, holdrelease.PlannedDecision{
			ItemID: p.decision.ItemID,
			Action: p.decision.Action,
			Reason: p.decision.Reason,
			Seat:   p.decision.Seat,
		})
	}
	if len(open) == 0 {
		return nil
	}
	sr, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	defer sr.Close()
	var releases []holdrelease.Release
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		releases, err = holdrelease.Detect(r, open)
		return err
	}); err != nil {
		return err
	}
	if len(releases) == 0 {
		return nil
	}
	sw, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer sw.Close()
	if err := l.writeTx(ctx, sw, func(tx *store.Tx) error {
		return holdrelease.Record(tx, releases, at)
	}); err != nil {
		return err
	}
	for _, rel := range releases {
		l.reportf("%s\n", rel.FormatLine())
	}
	return nil
}

func readyStepHoldObservation(p plannedApplication, passID string) readystephold.Observation {
	d := p.decision
	ready := p.work != nil && p.work.Ready
	runID, node, seat, backend := "", "", d.Seat, ""
	if d.RunRequest != nil {
		runID = d.RunRequest.RunID
		node = d.RunRequest.Node
		if node == "" {
			node = d.RunRequest.NodeID
		}
		if seat == "" {
			seat = d.RunRequest.Seat
		}
		backend = d.RunRequest.Backend
	}
	if p.work != nil && p.work.Decision.RunRequest != nil {
		orig := p.work.Decision.RunRequest
		if runID == "" {
			runID = orig.RunID
		}
		if node == "" {
			node = orig.Node
			if node == "" {
				node = orig.NodeID
			}
		}
		if seat == "" {
			seat = orig.Seat
		}
		if backend == "" {
			backend = orig.Backend
		}
	}
	if seat == "" && p.work != nil {
		seat = p.work.Decision.Seat
	}
	if node == "" {
		wf := d.Workflow
		idx := d.NodeIndex
		if wf == nil && p.work != nil {
			wf = p.work.Decision.Workflow
			idx = p.work.Decision.NodeIndex
		}
		if wf != nil && idx >= 0 && idx < len(wf.Stages) {
			node = wf.Stages[idx].ID
		}
	}
	if backend == "" && d.Reason == ReasonBackendWindow {
		backend = d.DeferredBy
	}
	if passID == "" {
		passID = d.PassID
	}
	return readystephold.Observation{
		ItemID:         d.ItemID,
		RunID:          runID,
		Node:           node,
		Seat:           seat,
		Backend:        backend,
		PassID:         passID,
		Ready:          ready,
		Action:         d.Action,
		Reason:         d.Reason,
		DeferredBy:     d.DeferredBy,
		ContendedPaths: d.ContendedPaths,
	}
}

func reconcileReadyStepHoldInTx(tx *store.Tx, p plannedApplication, at time.Time, passID string) error {
	if p.decision.ItemID == "" {
		return nil
	}
	obs := readyStepHoldObservation(p, passID)
	delta, err := readystephold.PlanItemDelta(tx.Reader(), obs)
	if err != nil || delta.Empty() {
		return err
	}
	return readystephold.ApplyDelta(tx, delta, at, obs.PassID)
}

func (l *Loop) reconcileReadyStepHoldItem(ctx context.Context, p plannedApplication, at time.Time, passID string) error {
	if l.cfg.Store == "" || p.decision.ItemID == "" {
		return nil
	}
	obs := readyStepHoldObservation(p, passID)
	sr, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var delta readystephold.Delta
	err = sr.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		delta, err = readystephold.PlanItemDelta(r, obs)
		return err
	})
	sr.Close()
	if err != nil || delta.Empty() {
		return err
	}
	sw, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer sw.Close()
	return l.writeTx(ctx, sw, func(tx *store.Tx) error {
		tx.SuppressNotify()
		return reconcileReadyStepHoldInTx(tx, p, at, passID)
	})
}

func (l *Loop) reconcileReadyStepHolds(ctx context.Context, plans []plannedApplication, at time.Time, passID string) error {
	if l.cfg.Store == "" {
		return nil
	}
	observations := make([]readystephold.Observation, 0, len(plans))
	for _, p := range plans {
		if p.decision.ItemID == "" {
			continue
		}
		if l.planStillActive(p) {
			continue
		}
		observations = append(observations, readyStepHoldObservation(p, passID))
	}
	sr, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var delta readystephold.Delta
	err = sr.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		delta, err = readystephold.PlanPassDelta(r, observations)
		return err
	})
	sr.Close()
	if err != nil || delta.Empty() {
		return err
	}
	sw, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer sw.Close()
	return l.writeTx(ctx, sw, func(tx *store.Tx) error {
		tx.SuppressNotify()
		d, err := readystephold.PlanPassDelta(tx.Reader(), observations)
		if err != nil || d.Empty() {
			return err
		}
		return readystephold.ApplyDelta(tx, d, at, passID)
	})
}

func (l *Loop) applyPlanRecorded(ctx context.Context, p plannedApplication, mainSHA *string, at time.Time, generation *string) (ok bool, result *pendingWork, applyErr error) {
	if err := ctx.Err(); err != nil {
		return false, nil, err
	}
	start := time.Now()
	var reason, waitingOn string
	if isDispatch(p.decision) {
		defer func() {
			if ok || (applyErr == nil && reason == "") || ctx.Err() != nil {
				return
			}
			if applyErr != nil {
				reason, waitingOn = applyErr.Error(), ""
			}
			if err := l.recordDispatchDecline(ctx, p.decision, at, reason, waitingOn); err != nil {
				if applyErr == nil {
					applyErr = err
				} else {
					applyErr = errors.Join(applyErr, fmt.Errorf("recording dispatch decline: %w", err))
				}
				return
			}
			// A busy dispatch made no claim. Its decline was recorded or the
			// loss was reported, so continue without failing the pass.
			if store.IsBusy(applyErr) && ctx.Err() == nil {
				l.recordBusyWrite("dispatch-claim", time.Since(start), l.cfg.Now())
				applyErr = nil
			}
		}()
	}
	decline := func(detail, mover string) error {
		reason, waitingOn = detail, mover
		return nil
	}
	if p.decision.Action == ActionHold {
		if write := l.holdWriter(p, at); write != nil {
			if err := l.writeHolds(ctx, []*holdWrite{write}); err != nil {
				return false, nil, err
			}
		}
		if err := l.reconcileReadyStepHoldItem(ctx, p, at, *generation); err != nil {
			return false, nil, err
		}
		return false, nil, nil
	}
	purePass := l.actorsActive() || (p.start != nil && p.start.purePass)
	if purePass && !l.nonLanding && p.start != nil && p.start.holdReason == "" && isDispatch(p.decision) && strings.HasPrefix(p.decision.ItemID, "item-part-") {
		// A split can be filed before the trunk actor refreshes its cached per-item bases.
		// Recheck the parent floor before the claim, without Git under the write lock.
		start := *p.start
		tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return false, nil, err
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var err error
			start.base, err = lanepool.AdvanceSplitParentLandingBase(ctx, r, l.cfg.Root, start.base, tip, p.decision.ItemID)
			return err
		}); err != nil {
			return false, nil, err
		}
		p.start = &start
	}
	// Refresh before claiming; a claimed dispatch is never checked after staging.
	if !purePass && (p.decision.Action == ActionDispatch || p.decision.Action == ActionRetry) && p.decision.RunRequest != nil {
		if err := l.refreshQuotas(ctx); err != nil {
			return false, nil, err
		}
	}
	// Publish the durable owner before allowing dirgc to check this lane.
	if isDispatch(p.decision) && l.cfg.ItemWorktrees && !l.nonLanding && l.cfg.LaneRoot != "" {
		for _, node := range parallelNodes(p.decision) {
			if node.LaneID == "" || isPoolLaneName(node.LaneID) {
				continue
			}
			unlock, acquired, err := lanelock.TryClaim(l.cfg.LaneRoot, node.LaneID)
			if err != nil {
				return false, nil, fmt.Errorf("locking lane %s for dispatch: %w", node.LaneID, err)
			}
			if !acquired {
				return false, nil, decline("lane collection in progress", "GC to release "+node.LaneID)
			}
			defer unlock()
		}
	}
	l.actors.PassMu.Lock()
	defer l.actors.PassMu.Unlock()
	nextGeneration := *generation
	correlate := func(tx *store.Tx, d *Decision) error {
		if nextGeneration == "" {
			var err error
			nextGeneration, err = allocateGeneration(tx)
			if err != nil {
				return err
			}
		}
		d.PassID = nextGeneration
		if d.RunRequest != nil {
			request := *d.RunRequest
			request.CorrelationID = nextGeneration
			d.RunRequest = &request
		}
		return nil
	}
	// Hook definitions also work in plain directories. Read file-backed inputs
	// before acquiring the write lock; inputVersion below still guards row changes.
	var plainInputs *RunInputs
	if l.nonLanding && p.decision.Inputs != nil && (p.decision.Action == ActionDispatch || p.decision.Action == ActionRetry) {
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return false, nil, err
		}
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			row, found, err := readItemByID(r, p.decision.ItemID)
			if err != nil || !found {
				return err
			}
			plainInputs, err = currentRunInputs(ctx, r, row, l.cfg.Policy, l.cfg.Root, l.build)
			return err
		})
		s.Close()
		if err != nil {
			return false, nil, err
		}
	}
	// Fold once in a read snapshot, never while another writer is excluded.
	// Subsequent reads extend this application's private fold by the delta only.
	reader, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, nil, err
	}
	defer reader.Close()
	var pending *pendingHistoryState
	var historyHead int64
	refreshHistory := func(ctx context.Context) error {
		return reader.ReadTx(ctx, func(r *store.Reader) error {
			head, err := pendingHistoryHead(r)
			if err != nil {
				return err
			}
			if pending == nil {
				pending, err = readPendingHistoryStateWithHook(r, l.cfg.PendingHistoryFoldHook)
			} else {
				pending, err = readPendingHistoryStateCached(r)
			}
			if err == nil {
				historyHead = head
			}
			return err
		})
	}
	if err := refreshHistory(ctx); err != nil {
		return false, nil, err
	}
	// Read phase: the git and file answers the dispatch decision asks are gathered here in a
	// read transaction, so the write below commits in one attempt with no fetch under it.
	// Best effort: an answer that is wrong or missing here is a miss the write fetches.
	gctx, facts := gatheringFor(ctx)
	facts.Hooks = l.cfg.GatheredHooks
	if !purePass && isDispatch(p.decision) {
		_ = reader.ReadTx(gctx, func(r *store.Reader) error {
			l.pregatherDispatch(gctx, r, p)
			return nil
		})
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, nil, err
	}
	defer s.Close()
	applied := false
	var work *pendingWork
	trunkSHA := *mainSHA
	// A staging refusal can hold laneMu while recording an event. Take the
	// lane-rotation snapshots before opening the write transaction: nothing below may
	// ask for laneMu while the write is open.
	rotation, outLanes := l.rotationLanes(), l.outLanes()
	// The decision asks git (the trunk tip, the green pointer, ancestry, a block's body
	// at a commit) and files (the item's definition body, its workflow) about rows it
	// reads here, so the write is gathered: each of those is fetched with no write open,
	// and the write runs again from its first statement with the answer (gathered.go).
	err = writeGatheredFrom(ctx, s, facts, seatClaim(l.currentPolicy(), func(ctx context.Context, tx *store.Tx) error {
		applied, work, nextGeneration, trunkSHA = false, nil, *generation, *mainSHA
		reason, waitingOn = "", ""
		current, err := currentDefinition(tx.Reader(), p)
		if err != nil {
			return err
		}
		if !current {
			return decline("the store definition changed", "replan under the current store definition")
		}
		historyChanged, err := pendingHistoryChanged(tx.Reader(), historyHead)
		if err != nil {
			return err
		}
		if historyChanged {
			if !isDispatch(p.decision) {
				return decline("pending work changed during the claim", "replan with the current pending work")
			}
			// A sibling can append while this claim gathers Git/file facts. Refresh
			// outside the writer, then let the normal version and capacity checks
			// decide whether the new history actually invalidates this dispatch.
			_, err := gather(ctx, fmt.Sprintf("pending history after %d", historyHead), func(ctx context.Context) (string, error) {
				return "", refreshHistory(ctx)
			})
			return err
		}
		works, designHistory := pending.Works, pending.ByRun
		faultItemIDs := make([]string, 0, 1+len(p.expressAheadHeld))
		if p.decision.ItemID != "" {
			faultItemIDs = append(faultItemIDs, p.decision.ItemID)
		}
		for id := range p.expressAheadHeld {
			if id != "" {
				faultItemIDs = append(faultItemIDs, id)
			}
		}
		faults, err := ReadItemFaultsForItems(tx.Reader(), faultItemIDs, pendingRunIDsForItems(works, faultItemIDs))
		if err != nil {
			return err
		}
		version, err := inputVersionFrom(tx.Reader(), p.decision, versionFolds{works: works, faults: faults})
		if err != nil {
			return err
		}
		if version != p.version {
			return decline(declineStateChanged, "replan with the current item and lane state")
		}
		d := p.decision
		if isDispatch(d) {
			row, _, err := readItemByID(tx.Reader(), d.ItemID)
			if err != nil {
				return err
			}
			if err := internalplanner.CheckDecisionSeatFit(l.currentPolicy(), d, row.Allowed); err != nil {
				return decline("seat-contract: "+err.Error(), "change the declared work to fit the seat contract")
			}
			if hold, err := spikeDispatchHold(tx.Reader(), d); err != nil {
				return err
			} else if hold != "" {
				return decline(hold, "wait for the bounded spike outcome")
			}

			holdReason, scopeErr := heldByDispatchScope(tx.Reader(), d.ItemID)
			if scopeErr != nil {
				return scopeErr
			}
			if holdReason != "" {
				return decline(holdReason, "inspect the current admission settings with tillr-drain dispatch-scope --status")
			}
			inFlight := works[d.ItemID] != nil && !works[d.ItemID].Done
			if !inFlight {
				admitted, err := internalplanner.ReadPilotAdmission(tx.Reader())
				if err != nil {
					return err
				}
				if admitted != nil {
					pressure, err := pilotfaults.ReadPilotPressure(tx.Reader())
					if err != nil {
						return err
					}
					blocked, err := internalplanner.PilotCordBlocks(tx.Reader(), pressure, row)
					if err != nil {
						return err
					}
					if len(blocked) != 0 {
						return decline(pilotfaults.PilotCordHold, pressure.String())
					}
				}
			}
			if isConflictAnswerWorkflow(d) {
				conditionHold, _, conditionErr := conditionWaitHold(tx.Reader(), d.ItemID)
				if conditionErr != nil {
					return conditionErr
				}
				if conditionHold != "" {
					return decline(conditionHold, "clear or satisfy the item's active condition wait with tillr-item condition")
				}
			}
			// The milestone cutoff is re-read in this claim transaction too: a cutoff set after
			// planning must hold the dispatch, as `tillr-drain why` would report it now.
			cutoffHold, cutoffErr := heldBehindMilestoneCutoffByID(tx.Reader(), d.ItemID)
			if cutoffErr != nil {
				return cutoffErr
			}
			if cutoffHold != "" {
				return decline(cutoffHold, "clear the milestone cutoff with tillr-drain cutoff --clear, or move --stop-after past this item")
			}
		}
		if (d.Action == ActionDispatch || d.Action == ActionRetry) && d.RunRequest != nil {
			shut, err := readDispatchShutFrom(tx.Reader(), l.cfg.Now(), l.currentPolicy(), d, designHistory)
			if err != nil {
				return err
			}
			open, err := dispatchQuotaOpen(tx.Reader(), d, shut, l.currentPolicy())
			if err != nil {
				return err
			}
			if !open {
				return decline("the dispatch backend window closed", "an eligible backend window to open for the "+d.Seat+" seat")
			}
		}
		var targetRow itemRow
		hasTargetRow := false
		var items []itemRow
		if d.Action == ActionDispatch || d.Action == ActionRetry {
			targetRow, hasTargetRow, err = readItemByID(tx.Reader(), d.ItemID)
			if err != nil {
				return err
			}
			// These capacity and express-order checks need only scalar board-wide item facts.
			items, err = internalplanner.ReadItemFacts(tx.Reader())
			if err != nil {
				return err
			}
		}
		// A hold can arrive after the planner reads the queue but before
		// postPlanRead versions the decision. That version already includes
		// the hold. Only a block the planner saw can authorize a design or retry.
		if hasTargetRow && p.plannedWaits != nil && targetRow.State == lifecycleFor(*p.definition, targetRow.Kind).Blocked {
			wait, _, err := item.ReadWaitingOn(tx.Reader(), d.ItemID)
			if err != nil {
				return err
			}
			if wait != nil && *wait != p.plannedWaits[d.ItemID] {
				return decline(declineStateChanged, "replan with the current item and lane state")
			}
		}
		if !purePass && !l.nonLanding && isDispatch(d) && p.start == nil {
			// Work already in flight retains the existing trunk and input checks.
			head, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
			if err != nil {
				return err
			}
			if head != trunkSHA {
				if !hasTargetRow {
					return decline("the item is no longer in the queue", "the item to return to the queue")
				}
				untouched, err := l.trunkAdvancedUntouched(ctx, tx.Reader(), d, targetRow, trunkSHA, head)
				if err != nil {
					return err
				}
				if !untouched {
					return decline("trunk moved and the planned inputs or fence are not known to be unchanged", "replan against the current trunk")
				}
				trunkSHA = head
			}
		}
		if d.Inputs != nil && (d.Action == ActionDispatch || d.Action == ActionRetry) && l.nonLanding {
			if plainInputs == nil || *plainInputs != *d.Inputs {
				return decline("run inputs changed since planning", "replan with the current run inputs")
			}
		}
		if d.Inputs != nil && isDispatch(d) && !l.nonLanding && hasTargetRow {
			now, err := currentRunInputs(ctx, tx.Reader(), targetRow, l.cfg.Policy, l.cfg.Root, l.build)
			if err != nil {
				return err
			}
			if *now != *d.Inputs {
				if p.start == nil || purePass {
					return decline("run inputs changed since planning", "replan with the current run inputs")
				}
				// Check the ref after reading the files. An edit at the same tip
				// is stale input; a later landing belongs to a later decision.
				head, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
				if err != nil {
					return err
				}
				if head == p.start.tip {
					return decline("run inputs changed since planning", "replan with the current run inputs")
				}
			}
		}
		work = works[d.ItemID]
		switch d.Action {
		case ActionDispatch, ActionRetry:
			def := defaultDefinition()
			if p.definition != nil {
				def = *p.definition
			}
			var clearRetryFault *ItemFault
			supersedeWork := false
			if f, faulted := faults[d.ItemID]; faulted && holdEnabled(def, f.Reason) {
				isSupersededRecovery := false
				if d.Action == ActionRetry && d.SupersedesRunID != "" && (f.RunID == "" || f.RunID == d.SupersedesRunID) {
					switch runrecovery.InvestigationFault(f.Reason) {
					case runrecovery.StateRunLinkMissingHeld, runrecovery.StateRunUnjudgedHeld, runrecovery.StateRepeatingCallHeld:
						isSupersededRecovery = true
					}
				}
				if isSupersededRecovery {
					fc := f
					clearRetryFault = &fc
				} else {
					dispatchIn := holdlifecycle.DispatchRetryInput{
						ItemID:          d.ItemID,
						Action:          d.Action,
						RetryID:         d.RetryID,
						SupersedesRunID: d.SupersedesRunID,
						FaultReason:     f.Reason,
						FaultRunID:      f.RunID,
					}
					if work != nil {
						dispatchIn.HasWork = true
						dispatchIn.WorkDone = work.Done
						dispatchIn.WorkHasCandidate = work.Candidate != nil
						dispatchIn.WorkBoundaryFailed = work.BoundaryFailed
						if work.Decision.RunRequest != nil {
							dispatchIn.WorkRunID = work.Decision.RunRequest.RunID
						}
					}
					if !holdlifecycle.IsTransientRetryFault(f.Reason) {
						return decline("item has an active fault hold ("+f.Reason+")", "clear the item fault hold")
					}
					res, stepErr := holdlifecycle.Step(ctx, holdlifecycle.StateTransientFaultHeld, holdlifecycle.EventDispatchRetry, dispatchIn, holdlifecycle.DefaultHandlers{})
					if stepErr != nil {
						return decline("item has an active fault hold ("+f.Reason+")", "clear the item fault hold")
					}
					if out, ok := res.Output.(holdlifecycle.DispatchRetryOutput); ok && out.ClearFault {
						fc := f
						clearRetryFault = &fc
						supersedeWork = out.SupersedeWork
					} else {
						return decline("item has an active fault hold ("+f.Reason+")", "clear the item fault hold")
					}
				}
			} else if d.Action == ActionRetry {
				if _, err := holdlifecycle.Step(ctx, holdlifecycle.StateRetryAuthorized, holdlifecycle.EventDispatchRetry,
					holdlifecycle.DispatchRetryInput{ItemID: d.ItemID, Action: d.Action, RetryID: d.RetryID, SupersedesRunID: d.SupersedesRunID}, holdlifecycle.DefaultHandlers{}); err != nil {
					return err
				}
			}
			if err := clearItemFaultHolds(tx, d.ItemID, at); err != nil {
				return err
			}
			var heldLanes map[string]lanestate.HeldLane
			for _, owner := range works {
				if supersedeWork && owner == work {
					continue
				}
				if !owner.Done && !owner.LaneReleased && owner.Decision.LaneID == d.LaneID && !(owner.Decision.ItemID == d.ItemID && (owner.Ready || d.WorkflowRestart)) {
					// The planner frees a lane whose pending work is abandoned; decline only for the holder it still sees.
					if heldLanes == nil {
						heldLanes, err = lanestate.HeldByLane(tx.Reader())
						if err != nil {
							return err
						}
					}
					if holder, ok := heldLanes[d.LaneID]; !ok || holder.ItemID != owner.Decision.ItemID {
						continue
					}
					return decline("lane is held by "+owner.Decision.ItemID, owner.Decision.ItemID+" to release "+d.LaneID)
				}
			}
			leases, err := activeLeases(tx.Reader(), at, []string{d.LaneID})
			if err != nil {
				return err
			}
			if len(leases) != 0 {
				return decline("lane has an active lease", d.LaneID+"'s lease to end")
			}
			// Capacity is a dispatch invariant, not just a snapshot prediction.
			// The writer transaction excludes a competing claim until this one
			// records its lease and pending work.
			if d.DeskDocument != "" {
				comments := l.commentsSettings()
				held, err := readLanes(tx.Reader(), at)
				if err != nil {
					return err
				}
				for _, owner := range works {
					if !owner.Done && !owner.LaneReleased {
						held[owner.Decision.LaneID] = true
					}
				}
				// A continuing workflow already owns this desk. Reusing that
				// reservation does not spend another slot; competing owners and
				// live leases on this desk were rejected above.
				delete(held, d.LaneID)
				if countDocumentDesks(held, nil) >= commentsMaxRunning(comments, ordinaryLaneCount(rotation)) {
					return decline("document desks are at capacity", "a document desk to become free")
				}
			}
			heldForks, err := liveForks(tx.Reader(), at, works)
			if err != nil {
				return err
			}
			if p.expressAheadChecked && isExpressLane(d.LaneID) && (work == nil || work.Done || work.LaneReleased) {
				def := defaultDefinition()
				if p.definition != nil {
					def = *p.definition
				}
				folds := versionFolds{works: works, faults: faults}
				for _, row := range items {
					if row.ItemID == d.ItemID {
						break
					}
					if !row.Express || finishedState(def, row.State) {
						continue
					}
					if rowWork := works[row.ItemID]; rowWork != nil && !rowWork.Done && !rowWork.LaneReleased {
						continue
					}
					held, wasHeld := p.expressAheadHeld[row.ItemID]
					if !wasHeld {
						return decline("earlier express item "+row.ItemID+" has not been dispatched or held", row.ItemID+" to dispatch or be held")
					}
					curVer, err := inputVersionFrom(tx.Reader(), held.decision, folds)
					if err != nil {
						return err
					}
					if curVer != held.version {
						return decline("the hold for earlier express item "+row.ItemID+" changed", "replan the hold for "+row.ItemID)
					}
				}
			}
			if !l.nonLanding {
				blockedIDs := internalplanner.DesignContinuationReservationCandidates(items, d.ItemID)
				conflicts, err := item.ReadConflictsForItems(tx.Reader(), blockedIDs)
				if err != nil {
					return err
				}
				for _, id := range blockedIDs {
					c := conflicts[id]
					if internalplanner.ReservesDesignContinuationLane(c, designHistory[c.DesignRunID], d.LaneID) {
						waiting, _, err := item.ReadWaitingOn(tx.Reader(), id)
						if err != nil {
							return err
						}
						if !c.HasIndependentWait(waiting) {
							return decline("lane is reserved for the design continuation of "+id, id+" to release its design lane")
						}
					}
				}
			}
			if hasTargetRow {
				fork := targetRow.Delivery.ActiveFork()
				for _, held := range heldForks {
					if fork != "" && held.Fork == fork && !(work != nil && (work.Ready || d.WorkflowRestart) && held.ItemID == d.ItemID) && !(d.CycleResolution != "" && !held.Live) {
						return decline("fork "+fork+" is held by "+held.ItemID, held.ItemID+" to release fork "+fork)
					}
				}
			}
			if work != nil && !work.Done && !work.Ready && !d.WorkflowRestart && !supersedeWork {
				return decline("the item still has unfinished work", "the previous work for "+d.ItemID+" to settle")
			}
			exclByID := exclusiveByIDFromRows(items)
			if len(exclByID) > 0 {
				replaysInFlight, proofInFlight := l.exclusiveInFlightState()
				exclTick := Pass{GatesInFlight: l.gateCount(), BaseReplaysInFlight: replaysInFlight, TrunkProofInFlight: proofInFlight}
				activeExcl, busyExcl, err := collectExclusiveState(tx.Reader(), at, works, designHistory, exclByID, exclTick)
				if err != nil {
					return err
				}
				if otherExcl := filterExclusiveBlockers(activeExcl, d.ItemID); len(otherExcl) > 0 {
					return decline(ReasonExclusiveActive, strings.Join(otherExcl, ", "))
				}
				if hasTargetRow && targetRow.Exclusive {
					if busy := filterExclusiveBlockers(busyExcl, d.ItemID); len(busy) > 0 {
						return decline(ReasonExclusiveBusy, strings.Join(busy, ", "))
					}
				}
			}
			isMechanic := isMechanicDecision(d, targetRow)
			if !isCommandDecision(d) && d.DeskDocument == "" && !strings.HasPrefix(d.LaneID, "desk-") {
				retainedContinuation := work != nil && (work.Ready || d.WorkflowRestart) && !work.LaneReleased && !outLanes[d.LaneID]
				if !retainedContinuation {
					nodes := parallelNodes(d)
					neededAgents := func(active map[string]string) (int, error) {
						needed := 0
						for _, node := range nodes {
							if isCommandDecision(node) {
								continue
							}
							if len(nodes) > 1 && node.RunRequest != nil {
								rec, err := terminalRecord(tx.Reader(), node.RunRequest.RunID)
								if err != nil {
									return 0, err
								}
								if rec != nil {
									continue
								}
							}
							if node.RunRequest == nil || active[node.RunRequest.RunID] == "" {
								needed++
							}
						}
						if needed == 0 && d.RunRequest == nil {
							needed = 1
						}
						return needed, nil
					}
					if (isMechanic || !hasTargetRow || !targetRow.Express) && !isExpressLane(d.LaneID) {
						ordinary, mechanicActive, err := collectActiveAgentPools(tx.Reader(), at, works, designHistory, expressByIDFromRows(items))
						if err != nil {
							return err
						}
						if isMechanic {
							limit := int(l.postLandingSettings().Mechanic.MaxConcurrent)
							if limit <= 0 {
								limit = 1
							}
							needed, err := neededAgents(mechanicActive)
							if err != nil {
								return err
							}
							if needed > 0 && len(mechanicActive)+needed > limit {
								waitingOn := activeOrdinaryAgentSummary(mechanicActive)
								if waitingOn == "" {
									waitingOn = "a running mechanic agent to finish"
								}
								return decline(ReasonAgentLimit, waitingOn)
							}
						} else {
							needed, err := neededAgents(ordinary)
							if err != nil {
								return err
							}
							if needed > 0 && len(ordinary)+needed > l.effectiveOrdinaryLaneLimit(rotation) {
								waitingOn := activeOrdinaryAgentSummary(ordinary)
								if waitingOn == "" {
									waitingOn = "a running ordinary agent to finish"
								}
								return decline(ReasonAgentLimit, waitingOn)
							}
						}
					} else if hasTargetRow && targetRow.Express && l.cfg.ItemWorktrees {
						expressLimit, expressLimitSet := l.expressAgentLimit()
						if expressLimit > 0 || expressLimitSet {
							expressByID := expressByIDFromRows(items)
							expressActive, err := collectActiveExpressAgents(tx.Reader(), at, works, designHistory, expressByID)
							if err != nil {
								return err
							}
							needed, err := neededAgents(expressActive)
							if err != nil {
								return err
							}
							if needed > 0 && len(expressActive)+needed > expressLimit {
								exceeded := true
								// Express capacity is bonus capacity on top of ordinary_lanes (OQ-QB3):
								// when expressLimit > 0 and ordinary lanes have idle slots, allow express
								// work to use them up to ordinaryLimit + expressLimit combined. An explicit
								// expressLimit == 0 (expressLimitSet == true) still stops new express starts.
								if expressLimit > 0 {
									ordinary, _, err := collectActiveAgentPools(tx.Reader(), at, works, designHistory, expressByID)
									if err != nil {
										return err
									}
									ordinaryLimit := l.effectiveOrdinaryLaneLimit(rotation)
									if len(ordinary)+len(expressActive)+needed <= ordinaryLimit+expressLimit {
										exceeded = false
									}
								}
								if exceeded {
									waitingOn := activeOrdinaryAgentSummary(expressActive)
									if waitingOn == "" {
										waitingOn = "a running express agent to finish"
									}
									return decline(ReasonAgentLimit, waitingOn)
								}
							}
						}
					}
				}
			}
			if !isCommandDecision(d) {
				if capReason, capHold, capWaiting, err := l.checkAtomicBackendSeatCaps(tx.Reader(), at, works, designHistory, expressByIDFromRows(items), d); err != nil {
					return err
				} else if capHold != "" {
					waitingOn := capHold
					if capWaiting != "" {
						waitingOn += ": " + capWaiting
					}
					return decline(capReason, waitingOn)
				}
			}
			if p.start != nil && p.start.holdReason != "" {
				if err := l.holdItemFaultTx(tx, Candidate{ItemID: d.ItemID, LaneID: d.LaneID}, p.start.holdReason, p.start.holdDetail); err != nil {
					return err
				}
				return decline(p.start.holdReason, holdrules.For(p.start.holdReason).Mover)
			}
			base := trunkSHA
			if p.start != nil {
				base = p.start.base
			}
			if IsRemoteSyncItem(d.ItemID) {
				syncBase, err := remoteSyncDispatchBase(tx.Reader(), d.ItemID)
				if err != nil {
					return err
				}
				base = syncBase
			} else if !l.nonLanding && !IsTrunkFixer(d.ItemID) && !(d.Returned != nil && d.Returned.Cause == RefusalConflict) {
				var green string
				var unprovedSet map[string]bool
				if p.start != nil {
					green = p.start.green
					unprovedSet = p.start.unprovedSet
				} else if purePass {
					if refs := l.cachedTrunkRefs(); refs != nil {
						green = refs.Green
						unprovedSet = refs.UnprovedSet
					}
				} else {
					green, err = provedLaneBase(ctx, l.cfg.Root, l.gatePolicy.LaneBase)
					if err != nil {
						return err
					}
				}
				if routed, err := l.readRepeatedLiveEnding(tx.Reader(), d); err != nil {
					return err
				} else if routed != nil {
					if err := recordSecondFailure(tx, routed, at); err != nil {
						return err
					}
					return decline("an identical live-run failure repeated", "the design seat")
				}
				if liveEdges, err := readItemEdges(tx.Reader(), d.ItemID); err != nil {
					return err
				} else if len(liveEdges) > 0 {
					states := map[string]string{}
					for _, row := range items {
						states[row.ItemID] = row.State
					}
					holds, _, err := liveProofBlockers(tx.Reader(), states, map[string][]itemEdge{d.ItemID: liveEdges})
					if err != nil {
						return err
					}
					if holds[d.ItemID] != "" {
						return decline("a dependency still owes its live-run proof", "the live runner or owner to record the owed proof")
					}
					if failed, err := liveFailedItems(tx.Reader(), states); err != nil {
						return err
					} else if edgesNameAny(liveEdges, failed) {
						return decline("a dependency's live-run failed and is being repaired", "the reopened blocker to land its fix and pass live proof")
					}
				}
				if green != "" {
					itemEdges, err := readItemEdges(tx.Reader(), d.ItemID)
					if err != nil {
						return err
					}
					if len(itemEdges) > 0 {
						states := map[string]string{}
						for _, row := range items {
							states[row.ItemID] = row.State
						}
						var waits map[string]string
						if purePass {
							waits, err = unprovedBlockersPure(tx.Reader(), green, unprovedSet, states, map[string][]itemEdge{d.ItemID: itemEdges})
						} else {
							waits, err = unprovedBlockers(ctx, tx.Reader(), l.cfg.Root, green, "", states, map[string][]itemEdge{d.ItemID: itemEdges})
						}
						if err != nil {
							return err
						}
						if waits[d.ItemID] != "" {
							return decline("the proved lane base does not contain a dependency", "a trunk proof containing the item's dependencies")
						}
					}
					if p.start == nil {
						base = green
						if !purePass && (work == nil || !(work.Ready || d.WorkflowRestart)) {
							base, err = blockBase(ctx, tx.Reader(), l.cfg.Root, green, d.ItemID)
							var ph *lanepool.PreserveHoldError
							if errors.As(err, &ph) && ph.Reason != "" {
								if holdErr := l.holdItemFaultTx(tx, Candidate{ItemID: d.ItemID, LaneID: d.LaneID}, ph.Reason, ph.Error()); holdErr != nil {
									return holdErr
								}
								return decline(ph.Reason, holdrules.For(ph.Reason).Mover)
							}
							if err != nil {
								return err
							}
						} else if purePass && (work == nil || !(work.Ready || d.WorkflowRestart)) {
							if refs := l.cachedTrunkRefs(); refs != nil && refs.BlockBases[d.ItemID] != "" {
								base = refs.BlockBases[d.ItemID]
							}
						}
					}
					if base != green {
						l.reportf("loop: %s's block is newer than green %s; cutting its lane from %s\n", d.ItemID, shortSHA(green), shortSHA(base))
					}
				} else if l.gatePolicy.LaneBase != "tip" && !l.laneBootstrapReported {
					l.reportf("loop: no green pointer yet; cutting lanes from trunk tip\n")
					l.laneBootstrapReported = true
				}
				if base != "" && (work == nil || !(work.Ready || d.WorkflowRestart)) {
					stale, found, err := latestStaleBase(tx.Reader(), d.ItemID)
					if err != nil {
						return err
					}
					if found && stale.BaseSHA != "" && base == stale.BaseSHA {
						target := stale.RequiredBaseSHA
						if target != "" {
							resolved, rErr := heavy.RewriteResolve(tx.Reader(), target)
							if rErr != nil {
								return rErr
							}
							target = resolved
						}
						if target != "" && target != stale.BaseSHA {
							base = target
							l.reportf("loop: %s restage advancing base from stale %s to %s\n", d.ItemID, shortSHA(stale.BaseSHA), shortSHA(base))
						} else {
							detail := fmt.Sprintf("restage base %s did not advance past stale base %s (%s)", shortSHA(base), shortSHA(stale.BaseSHA), stale.Lacks)
							if _, routeErr := routeStaleBaseSettlement(ctx, holdlifecycle.SettleStaleBaseInput{
								ItemID: d.ItemID,
								RunID:  stale.RunID,
							}); routeErr != nil {
								return routeErr
							}
							if holdErr := l.holdItemFaultTx(tx, Candidate{ItemID: d.ItemID, LaneID: d.LaneID}, ReasonStaleBase, detail); holdErr != nil {
								return holdErr
							}
							return decline(ReasonStaleBase, holdrules.For(ReasonStaleBase).Mover)
						}
					}
				}
			}
			if !freshConflictReturn(d) && work != nil && !work.Done && (work.Ready || d.WorkflowRestart) && work.BaseSHA != "" {
				base = work.BaseSHA
			}
			if d.BlockConflict != nil {
				origin := designHistory[d.BlockConflict.DesignRunID]
				if err := l.prepareDesignContinuation(ctx, tx.Reader(), &d, origin, &base); err != nil {
					return err
				}
			}
			if err := correlate(tx, &d); err != nil {
				return err
			}
			owner, err := l.currentLoopOwner()
			if err != nil {
				return err
			}
			if d.BlockConflict != nil {
				c := *d.BlockConflict
				c.Status, c.DesignRunID = "awaiting", d.RunRequest.RunID
				d.BlockConflict = &c
				if err := item.RecordConflict(tx, c, at); err != nil {
					return err
				}
			} else if d.SplitCall != nil && d.RunRequest != nil {
				sc := *d.SplitCall
				sc.DesignRunID = d.RunRequest.RunID
				d.SplitCall = &sc
			} else if d.RewriteCall != nil && d.RunRequest != nil {
				rc := *d.RewriteCall
				rc.DesignRunID = d.RunRequest.RunID
				d.RewriteCall = &rc
			} else if d.ConflictID != "" {
				conflicts, err := item.ReadConflicts(tx.Reader())
				if err != nil {
					return err
				}
				c := conflicts[d.ItemID]
				if c.ConflictID != d.ConflictID || c.Status != "answered" {
					return decline("conflict "+d.ConflictID+" is no longer answered", "replan with the current conflict answer")
				}
				// A planned dispatch whose base is a spent head builds from trunk instead (D-SCH2):
				// the plan may predate the refusal that spent it.
				if err := buildFromTrunkIfSpent(tx.Reader(), &d, c); err != nil {
					return err
				}
				c.Status = "closed"
				if err := item.RecordConflict(tx, c, at); err != nil {
					return err
				}
			} else if d.Action == ActionRetry && d.SupersedesRunID != "" {
				if clearRetryFault != nil {
					if err := clearItemFaultWith(tx, *clearRetryFault, at, "drain", map[string]any{"why": "superseded by retry " + d.RetryID}); err != nil {
						return err
					}
				}
				if supersedeWork {
					if err := appendEffect(tx, examinationDoneKind, work.Decision.RunRequest.RunID, struct{}{}, at); err != nil {
						return err
					}
				}
				// The operator's retry answers the operator hold that the superseded run's
				// conflict raised (a conflict after a restart, D-JL12): a later conflict is
				// then read against the new retry cycle, not against that parked one.
				conflicts, err := item.ReadConflicts(tx.Reader())
				if err != nil {
					return err
				}
				if c := conflicts[d.ItemID]; c.ConflictID != "" && c.Status == "owner" && c.RunID == d.SupersedesRunID && strings.HasPrefix(c.Text, conflictAfterRestartPrefix) {
					c.Status = "closed"
					if err := item.RecordConflict(tx, c, at); err != nil {
						return err
					}
				}
			}
			if hold, err := claimPilotRung(tx, targetRow, d, work != nil && !work.Done); err != nil {
				return err
			} else if hold != "" {
				return decline(hold, "replan using the recorded pilot rung")
			}
			// A fork's base comes from staging its checkout, not from the trunk observation.
			if d.Workflow != nil && (d.NodeBaseSHA == "" || freshConflictReturn(d)) && !evaluatorNode(d) && targetRow.Delivery.ActiveFork() == "" {
				d.NodeBaseSHA = base
			}
			if d.Workflow != nil {
				if err := clearSupersededNodeClaims(tx, d.ItemID); err != nil {
					return err
				}
			}
			// A retry's kept readers are recorded first, so the set claimed below is
			// chosen from the nodes this attempt still has to run.
			if err := carryRetainedReaders(tx, d); err != nil {
				return err
			}
			shut, err := readDispatchShutFrom(tx.Reader(), at, l.currentPolicy(), d, designHistory)
			if err != nil {
				return err
			}
			seatShut := shut
			if blocked := l.scale.reopenRamp.BlockedBackends(at); len(blocked) > 0 {
				seatShut = maps.Clone(shut)
				if seatShut == nil {
					seatShut = map[string]bool{}
				}
				for b := range blocked {
					seatShut[b] = true
				}
			}
			if err := l.claimParallelWithWorks(tx, &d, rotation, works, designHistory, seatShut); err != nil {
				return err
			}
			if d.DesignContinuationFrom != "" && d.RunRequest.SessionTurn && seatShut[d.RunRequest.Backend] {
				return errSeatWindowClosed
			}
			nodes := parallelNodes(d)
			for i := range nodes {
				ok, err := selectSeatDispatch(tx, &nodes[i], l.cfg.Policy, seatShut, at)
				if err != nil {
					return err
				}
				if !ok {
					return errSeatWindowClosed
				}
			}
			d = nodes[0]
			d.Parallel = nodes[1:]
			var probeBackends []string
			for _, node := range nodes {
				if commandStage(node) || node.RunRequest == nil || node.RunRequest.Backend == "" || node.RunRequest.Backend == "command" {
					continue
				}
				if len(d.Parallel) > 0 {
					rec, err := terminalRecord(tx.Reader(), node.RunRequest.RunID)
					if err != nil {
						return err
					}
					if rec != nil {
						continue
					}
				}
				probeBackends = append(probeBackends, node.RunRequest.Backend)
			}
			if _, ok := l.scale.reopenRamp.AllowParallelDispatch(probeBackends, at); !ok {
				return errSeatWindowClosed
			}
			if err := recordWorkflowSelection(tx, d); err != nil {
				return err
			}
			if err := carryReturnedNodeInputs(tx, d); err != nil {
				return err
			}
			if d.BreakerTriage {
				binding, _, err := internalplanner.ReadBreakerBinding(tx.Reader(), d.ItemID)
				if err != nil {
					return err
				}
				d.BreakerBinding = &binding
			}
			work = &pendingWork{Decision: d, BaseSHA: base, Owner: owner, LoopID: l.currentSessionID()}
			nodes = parallelNodes(d)
			keep := make(map[string]bool, len(nodes))
			for _, node := range nodes {
				if node.RunRequest != nil {
					keep[node.RunRequest.RunID] = true
				}
			}
			if err := supersedeItemUnfinishedRunsInTx(ctx, tx, d.ItemID, d.Attempt, keep, "superseded by "+d.RunRequest.RunID, at); err != nil {
				return err
			}
			claimAt := l.cfg.Now().UTC()
			for i, node := range nodes {
				if len(d.Parallel) > 0 {
					rec, err := terminalRecord(tx.Reader(), node.RunRequest.RunID)
					if err != nil {
						return err
					}
					if rec != nil {
						continue
					}
				}
				stampDecisionRequest(node, node.RunRequest)
				if _, err := run.ClaimLease(ctx, tx, *node.RunRequest, node.LaneID, claimAt); err != nil {
					return err
				}
				if node.BackendMove != nil {
					move := *node.BackendMove
					if move.RunID == "" && node.RunRequest != nil {
						move.RunID = node.RunRequest.RunID
					}
					if move.NodeID == "" && node.RunRequest != nil {
						move.NodeID = node.RunRequest.NodeID
					}
					if err := recordBackendMoveTx(tx, move, claimAt); err != nil {
						return err
					}
					nodes[i].BackendMove = nil
				}
				if err := startNode(tx, node); err != nil {
					return err
				}
			}
			persisted := nodes[0]
			persisted.Parallel = nodes[1:]
			work.Decision = persisted
			if err := appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, work, claimAt); err != nil {
				return err
			}
		case ActionSettle, ActionJudge:
			if work == nil || work.Done || work.Examining || work.Examiner != nil {
				return nil
			}
			if d.Action == ActionSettle && work.Candidate != nil && d.Reason != ReasonItemAlreadyTerminal && !d.WorkflowRelease && !d.OrphanedRepeat {
				return nil
			}
			if d.Action == ActionSettle && d.RunRequest != nil && (work.Decision.RunRequest == nil || work.Decision.RunRequest.RunID != d.RunRequest.RunID) {
				return nil
			}
			releasedUnstaged := work.LaneReleased && work.Candidate == nil
			if !releasedUnstaged {
				leases, err := activeLeases(tx.Reader(), at, []string{d.LaneID})
				if err != nil {
					return err
				}
				if len(leases) > 0 && !isRetainedPreservationLease(work, d, leases) {
					return nil
				}
				if work.LaneReleased || work.ReopenedPausedJudge {
					for _, other := range works {
						if other != work && !other.Done && !other.LaneReleased && !other.LaneBusyByOther && other.Decision.LaneID == d.LaneID {
							return nil
						}
					}
				}
			}
			if err := correlate(tx, &d); err != nil {
				return err
			}
			// Only this target is mutated; keep the read snapshot pristine for
			// another gathered attempt after a rollback.
			reopened := work.ReopenedPausedJudge
			copy := *work
			work = &copy
			if !releasedUnstaged {
				if err := l.assignPinnedCandidate(tx, work, &d, at); err != nil {
					return err
				}
			}
			if reopened {
				reopenKind := dispatchStartedKind
				if d.Workflow != nil && d.NodeIndex > 0 {
					reopenKind = nodeAdvancedKind
				}
				if err := appendEffect(tx, reopenKind, d.RunRequest.RunID, *work, at); err != nil {
					return err
				}
			}
			owner, err := l.currentLoopOwner()
			if err != nil {
				return err
			}
			if d.Workflow != nil {
				work.Owner, work.Examining = owner, true
				if err := appendEffect(tx, examinationClaimedKind, d.RunRequest.RunID, owner, at); err != nil {
					return err
				}
			} else if err := appendEffect(tx, examinationOwnerKind, d.RunRequest.RunID, owner, at); err != nil {
				return err
			}
			// Settlement must retain the candidate's worktree too. A terminal record
			// released the run's lease, so reclaim it before inspecting or gating it.
			if !releasedUnstaged {
				if _, err := run.LeaseLane(tx, d.LaneID, d.RunRequest.RunID, nil, at); err != nil {
					return err
				}
			}
		}
		if err := recordPassDecision(tx, d, at); err != nil {
			return err
		}
		applied = d.Action != ActionHold
		if applied {
			// A successful claim and the ready-step hold transition describe one
			// state change. Commit them together instead of opening and syncing a
			// second writer for every applied plan.
			if err := reconcileReadyStepHoldInTx(tx, p, at, nextGeneration); err != nil {
				return err
			}
		}
		return nil
	}))
	if err == errSeatWindowClosed {
		return false, nil, decline("a workflow seat's backend window closed during the claim", "an eligible backend window to open for the workflow seat")
	}
	if err == nil && applied {
		*generation = nextGeneration
		*mainSHA = trunkSHA
	}
	return applied, work, err
}

// pregatherDispatch asks, with no write open, the git and file questions a dispatch's
// claim asks inside its write, in the order it asks them, so each is answered from the set.
func (l *Loop) pregatherDispatch(ctx context.Context, r *store.Reader, p plannedApplication) {
	d := p.decision
	rows, err := readItems(r)
	if err != nil {
		return
	}
	var row itemRow
	found := false
	for _, it := range rows {
		if it.ItemID == d.ItemID {
			row, found = it, true
			break
		}
	}
	if !found {
		return
	}
	if !l.nonLanding && p.start == nil {
		if _, err := l.revParse(ctx, l.cfg.Root, l.trunkRef()); err != nil {
			return
		}
	}
	if d.Inputs != nil && !l.nonLanding {
		if _, err := currentRunInputs(ctx, r, row, l.cfg.Policy, l.cfg.Root, l.build); err != nil {
			return
		}
	}
	if l.nonLanding || IsRemoteSyncItem(d.ItemID) || IsTrunkFixer(d.ItemID) || (d.Returned != nil && d.Returned.Cause == RefusalConflict) || p.start != nil {
		return
	}
	green, err := provedLaneBase(ctx, l.cfg.Root, l.gatePolicy.LaneBase)
	if err != nil || green == "" {
		return
	}
	edges, err := readItemEdges(r, d.ItemID)
	if err != nil {
		return
	}
	if len(edges) > 0 {
		states := map[string]string{}
		for _, it := range rows {
			states[it.ItemID] = it.State
		}
		_, _ = unprovedBlockers(ctx, r, l.cfg.Root, green, "", states, map[string][]itemEdge{d.ItemID: edges})
	}
	_, _ = blockBase(ctx, r, l.cfg.Root, green, d.ItemID)
}

func (l *Loop) selfHealInterruptedRuns(ctx context.Context, s *store.Store, at time.Time) (int, error) {
	return selfheal.SelfHealInterruptedRuns(ctx, s, at, selfheal.InterruptedHealHost{
		Now: l.cfg.Now,
		ReadActivePending: func(r *store.Reader) (map[string]bool, error) {
			works, err := readPending(r)
			if err != nil {
				return nil, err
			}
			active := make(map[string]bool, len(works))
			for id, w := range works {
				if w != nil && !w.Done && (!w.Orphaned || w.Decision.Workflow != nil) {
					active[id] = true
				}
			}
			return active, nil
		},
		AuthorizeRetry: authorizeInterruptedRunRecovery,
		Reportf:        l.reportf,
	})
}

func authorizeInterruptedRunRecovery(ctx context.Context, tx *store.Tx, itemID, runID, by, why, ack string, at time.Time) error {
	_, err := AuthorizeRetry(ctx, tx, RetryRequest{
		ItemID: itemID, RunID: runID, By: by, Why: why, Acknowledge: ack, At: at,
	})
	if err != nil {
		return err
	}
	state := runrecovery.StateRunLinkMissingHeld
	if ack == RetryAckUnjudged {
		state = runrecovery.StateRunUnjudgedHeld
	}
	_, err = runrecovery.Step(ctx, state, runrecovery.EventSelfHeal, runrecovery.SelfHealInput{Committed: true}, runrecovery.DefaultHandlers{})
	return err
}

// laneReleased is drain.lane-released's payload: the lane and why it was released.
type laneReleased struct {
	LaneID string `json:"lane_id"`
	Cause  string `json:"cause"`
}

// The causes a drain.lane-released names.
const (
	laneReleaseExamined = "examined"          // in the write that recorded the examination
	laneReleaseEnded    = "examination-ended" // by the examination's end, examined or not
	laneReleaseReap     = "reap"              // by a pass's reap: a stranded lease (stuckExaminationLease) or a dead examiner's
)

// releaseExamination releases the examination's lane once it has ended, on every path,
// unless the run's own face is alive: a canceled examination may have handed off a live
// continuation, and that face releases the lease when it actually finishes.
//
// Only the face keeps the lease. A process that merely carries the run's markers — an MCP
// server or other child the adapter left behind — is not the run, and on 2026-11-17 one
// kept a finished run's lane leased with no expiry indefinitely. Such strays are not
// signaled: EndRuns is the drain's only run-signaling function. A stray inside the lane
// instead holds it out of rotation, without keeping the store lease.
//
// The process table is read once, before the write transaction opens.
func (l *Loop) releaseExamination(ctx context.Context, d Decision) error {
	here, err := l.currentLoopOwner()
	if err != nil {
		return err
	}
	var marked []*runFaceOwner
	for _, node := range parallelNodes(d) {
		workers, err := l.liveRunWorkers(l.cfg.Store, node.RunRequest.RunID, here)
		if err != nil {
			return err
		}
		marked = append(marked, workers...)
	}
	var strays []string
	for _, p := range marked {
		face, err := processIsRunFace(p.PID)
		if err != nil {
			return err
		}
		if face {
			return nil
		}
		strays = append(strays, strconv.Itoa(p.PID))
	}
	if d.RunRequest != nil && d.RunRequest.RunID != "" {
		if releaseErr := l.ensureRunReleased(ctx, releaseRunRequest{
			ItemID: d.ItemID,
			RunID:  d.RunRequest.RunID,
			NodeID: d.RunRequest.NodeID,
			LaneID: d.LaneID,
		}); isRunReleaseFailed(releaseErr) {
			return nil
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	releasedLane := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, byRun, err := readPendingHistory(tx.Reader())
		if err != nil {
			return err
		}
		if w := byRun[d.RunRequest.RunID]; w != nil && (w.Examiner != nil || w.Examining) && !ownsExamination(w, here) {
			// A released candidate may already have been claimed by an operator.
			// The old examiner must not clear that same-run successor's lease.
			return nil
		}
		var rowsErr error
		releasedLane, rowsErr = run.ReleaseLaneByRun(tx, d.LaneID, d.RunRequest.RunID, false, l.cfg.Now().UTC())
		if rowsErr != nil {
			return rowsErr
		}
		if d.Workflow != nil {
			if err := appendEffect(tx, examinationReleasedKind, d.RunRequest.RunID, struct{}{}, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		if w := byRun[d.RunRequest.RunID]; w != nil && !w.Done && w.Examiner != nil {
			if err := appendEffect(tx, examinationOwnerKind, d.RunRequest.RunID, (*LoopOwner)(nil), l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		if !releasedLane {
			return nil
		}
		return appendEffect(tx, laneReleasedKind, d.RunRequest.RunID, laneReleased{LaneID: d.LaneID, Cause: laneReleaseEnded}, l.cfg.Now().UTC())
	})
	if err == nil && releasedLane {
		l.signalPassWake()
	}
	if err == nil && len(strays) > 0 {
		l.reportf("loop: run %s ended, but process(es) %s still carry its markers; lane %s's lease was released. Before offering it again, the next pass holds it out of rotation if any of these processes are still inside it\n", d.RunRequest.RunID, strings.Join(strays, ", "), d.LaneID)
	}
	return err
}

// processIsRunFace answers whether pid's cmdline is a run face's (isRunFaceArgv). A
// process that is already gone is not one.
func processIsRunFace(pid int) (bool, error) {
	argv, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if processGone(err) {
		return false, nil
	}
	return err == nil && isRunFaceArgv(argv), err
}

func (l *Loop) recordWorkflowReleased(ctx context.Context, runID, reason string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, workflowReleasedKind, runID, struct {
			Reason string `json:"reason,omitempty"`
		}{Reason: reason}, l.cfg.Now().UTC())
	})
}

func (l *Loop) markExamined(ctx context.Context, d Decision) error {
	if inParallelGroupMember(ctx) {
		// The parallel writer group owns its single examination (D-PWS1).
		return nil
	}
	releaseFailed := false
	if d.RunRequest != nil && d.RunRequest.RunID != "" {
		if releaseErr := l.ensureRunReleased(ctx, releaseRunRequest{
			ItemID: d.ItemID,
			RunID:  d.RunRequest.RunID,
			NodeID: d.RunRequest.NodeID,
			LaneID: d.LaneID,
		}); releaseErr != nil {
			if isRunReleaseFailed(releaseErr) {
				releaseFailed = true
			} else {
				return releaseErr
			}
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	// The routing reads the whole history, so it reads before the write and not under the
	// store's write lock (readRepeatedEnding); the write records what it read.
	var routed *secondFailure
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		routed, err = l.readRepeatedEnding(r, d)
		return err
	}); err != nil {
		return err
	}
	if policy := l.currentPolicy(); routed != nil && (policy == nil || len(policy.SeatList("design")) == 0) {
		routed.noDesignSeat = true
	}
	if !releaseFailed && routed != nil && routed.WorkerSession != nil {
		// Release only this still-pending worker, before releasing its
		// examination claim. Replayed examinations never reset a new owner.
		session, err := ReadSessionID(l.laneDirPath(d.LaneID))
		if err != nil {
			return err
		}
		// A verify return's build stage may have no session of its own; the lane then holds
		// only the candidate, and the head names it.
		if (session == routed.WorkerSession.SessionID || routed.WorkerSession.SessionID == "") && l.headOf(ctx, d.LaneID) == routed.WorkerSession.HeadSHA {
			if err := l.resetLane(ctx, d.LaneID); err != nil {
				return err
			}
		}
	}
	var at time.Time
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		at = l.cfg.Now().UTC()
		if err := appendEffect(tx, examinationDoneKind, d.RunRequest.RunID, struct{}{}, at); err != nil {
			return err
		}
		// The examination's own lease — the claim's, with no expiry — is released in the
		// write that records the examination, so no path can record it examined and leave
		// its lane leased. A run's own lease (with an expiry) is the run face's to release,
		// unless the run never entered the run face (no runs row exists — e.g. an evaluator
		// node short-circuited before launching verify).
		if !releaseFailed {
			var hasRunRow bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE run_id = ?)`, d.RunRequest.RunID).Scan(&hasRunRow); err != nil {
				return err
			}
			if released, err := run.ReleaseLaneByRun(tx, d.LaneID, d.RunRequest.RunID, hasRunRow, at); err != nil {
				return err
			} else if released {
				if err := appendEffect(tx, laneReleasedKind, d.RunRequest.RunID, laneReleased{LaneID: d.LaneID, Cause: laneReleaseExamined}, at); err != nil {
					return err
				}
			}
		}
		return recordSecondFailure(tx, routed, at)
	})
	if err == nil {
		l.actors.PassSignals.Add(1)
		l.signalPassWake()
	}
	if err == nil && routed != nil && IsRemoteSyncItem(routed.itemID) {
		l.escalateRemoteSyncPushState(ctx, routed.itemID, "operator", "repeated ending")
	}
	return err
}

func (l *Loop) launchRun(ctx context.Context, d Decision, at time.Time, watch *laneWatch, result *LoopResult) {
	var watched []string
	var epochs map[string]int
	if watch != nil {
		watched, epochs = watch.lanes, watch.epochs
	}
	// The run outlives this supervisor. A canceled ctx ends only this goroutine's
	// wait: ProcessSteps.Run never signals the run face on cancellation, and the
	// next loop settles the run from its terminal record.
	id := d.RunRequest.RunID
	if len(d.Parallel) == 0 && d.RunRequest != nil && d.RunRequest.Backend != "" && d.RunRequest.Backend != "command" {
		l.scale.reopenRamp.MarkProbeRunning(d.RunRequest.Backend, id, at)
	}
	runCtx, cancel := context.WithCancel(ctx)
	l.mu.Lock()
	l.markStepActive(d.ItemID, id)
	l.ensureExamineStateLocked()
	l.activeBrackets[id] = true
	if l.activeCancels == nil {
		l.activeCancels = map[string]context.CancelFunc{}
	}
	l.activeCancels[id] = cancel
	l.bumpLaneEpoch(d.LaneID)
	result.Dispatched++
	ticks := result.Ticks
	l.mu.Unlock()
	l.trackRunEditRevision(id, d.ItemID, d.EditRevision)

	l.reportf("loop: tick %d dispatch %s -> %s on %s\n", ticks, d.ItemID, d.RunRequest.Backend, d.LaneID)
	handoff := !l.nonLanding && !l.pollOnly && l.ownerMigrationItem == ""
	l.workers.Add(1)
	go func() {
		defer l.workers.Done()
		defer cancel()
		bracketCleared := false
		// bracketed is the group's run and every replacement of its primary reader: the
		// pending dispatch names the replacement, so it stays inside the bracket too.
		bracketed := []string{id}
		bracketAlias := func(runID string) {
			l.markBracketActive(runID)
			bracketed = append(bracketed, runID)
		}
		clearBracket := func() {
			if !bracketCleared {
				bracketCleared = true
				l.clearBracketActive(bracketed...)
			}
		}
		defer clearBracket()
		start := time.Now()
		completion := runCompletion{
			id:          id,
			itemID:      d.ItemID,
			laneID:      d.LaneID,
			step:        "run",
			commandStep: commandStage(d) || joinStage(d) || (d.RunRequest != nil && d.RunRequest.Backend == "command"),
			timing:      &PassTiming{TickID: d.RunRequest.CorrelationID, AtMS: at.UnixMilli(), GateBudgetMS: l.gateBudget.Milliseconds()},
		}
		local := LoopResult{}
		var evaluatorHold *Candidate
		var record run.Record
		var log string
		endSnap := timeHandoffPhase(runCtx, "snapshot_idle_siblings")
		before, err := l.snapshotIdleSiblings(runCtx, l.lanePath(d.LaneID), watched, epochs)
		endSnap()
		if err != nil {
			finishStartHandoff(runCtx)
			err = fmt.Errorf("run boundary before: %w", err)
		}
		if err == nil && l.nonLanding && before != nil && before.Plain != nil && d.RunRequest != nil {
			if wErr := writePlainBoundaryFile(l.cfg.Root, d.RunRequest.RunID, "boundary.before.json", before.Plain); wErr != nil {
				finishStartHandoff(runCtx)
				err = fmt.Errorf("run boundary before: %w", wErr)
			}
		}
		if err == nil {
			if evaluatorNode(d) {
				finishStartHandoff(runCtx)
				c, candidateErr := l.evaluatorCandidate(runCtx, d)
				err = candidateErr
				if errors.Is(err, errItemFaultHeld) {
					// The fault is held; the examination's lane must still be released, and
					// err stays errItemFaultHeld so closeAsyncBracket is skipped and the
					// settle failure keeps ReasonCandidateRecordIncomplete.
					if relErr := l.releaseExamination(context.WithoutCancel(runCtx), d); relErr != nil {
						err = relErr
					}
				}
				if err == nil {
					var conflictHandled bool
					conflictHandled, err = l.preVerifyEvaluatorConflictCheck(runCtx, d, c, &local)
					if err == nil && conflictHandled {
						completion.result = &local
					} else if err == nil {
						var accepted bool
						_, accepted, err = l.judgeCandidate(runCtx, c, &local)
						if errors.Is(err, errJudgeBackendHeld) || errors.Is(err, errJudgePaused) {
							err = l.releaseExamination(runCtx, d)
							completion.result = &local
						} else if err == nil && !accepted {
							evaluatorHold = &c
							completion.result = &local
						}
					}
				}
			} else if joinStage(d) {
				finishStartHandoff(runCtx)
				record, log, err = l.runJoinStage(runCtx, d, at, &local)
				completion.result = &local
			} else if len(d.Parallel) > 0 {
				finishStartHandoff(runCtx)
				err = l.runParallel(runCtx, d, &local, completion.timing, watched, bracketAlias)
				completion.result = &local
			} else {
				req := *d.RunRequest
				stampDecisionRequest(d, &req)
				runMain := true
				if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
					if pre := d.Workflow.Stages[d.NodeIndex].Precondition; pre != nil {
						preReq := run.Request{
							RunID:      req.RunID + "-pre",
							ItemID:     d.ItemID,
							NodeID:     req.NodeID,
							Node:       req.Node,
							LaneID:     d.LaneID,
							Backend:    "command",
							Command:    append([]string(nil), pre.Command...),
							WorkingDir: req.WorkingDir,
							TimeoutMS:  d.WithItemTimeout(d.Workflow.Stages[d.NodeIndex]).TimeoutMS,
							EnvRefs:    []string{},
						}
						preRec, preLog, preErr := l.cfg.Steps.Run(runCtx, preReq)
						if preErr != nil || preRec.State != run.StateExited || preRec.ExitCode == nil || *preRec.ExitCode != 0 {
							record, log, err = preRec, preLog, preErr
							runMain = false
						}
					}
				}
				if runMain {
					if deskErr := resumeDeskRequest(&req, d, l.laneDirPath(d.LaneID)); deskErr != nil {
						err = deskErr
					} else {
						record, log, err = l.runRestartable(runCtx, req)
					}
				}
			}
			if err == nil {
				boundaryCtx, recordTiming := l.timeHandoff(context.WithoutCancel(ctx), d, "boundary")
				completion.outcome.stop, err = l.closeAsyncBracket(boundaryCtx, d, at, before, &local, watched, epochs)
				recordTiming()
				if err != nil {
					err = fmt.Errorf("run boundary after: %w", err)
				}
			}
		}
		if err == nil && evaluatorHold != nil {
			err = l.finishEvaluatorHold(runCtx, d, *evaluatorHold)
		}
		completion.outcome.err = err
		completion.detail = local.Detail
		workerCleanExit := err == nil && completion.outcome.stop == "" && record.State == run.StateExited && record.ExitCode != nil && *record.ExitCode == 0
		if local.StopStep != "" {
			completion.step = local.StopStep
		}
		completion.timing.DispatchMS = time.Since(start).Milliseconds()
		clearBracket()
		answered := record.State == run.StateExited && classifyDecisionAttempt(d, record, log) == AttemptAnswered
		parallelReady := len(d.Parallel) > 0
		if parallelReady && err == nil {
			_ = l.readStore(runCtx, func(r *store.Reader) error {
				paused, pErr := pausedPendingWork(r, &pendingWork{Decision: d})
				if pErr == nil && paused {
					parallelReady = false
				}
				return nil
			})
		}
		if !l.isExamineCoordinatorActive() && handoff && err == nil && completion.outcome.stop == "" && (parallelReady || answered) && l.shouldExamineInline(runCtx, d) {
			l.examineWorkerEnd(runCtx, d, watched, &completion)
		}
		if d.RunRequest != nil {
			completion.backend = d.RunRequest.Backend
		}
		completion.cleanExit = workerCleanExit
		l.sendCompletion(ctx, completion)
	}()
}

func (l *Loop) takeCompletion(c runCompletion, result *LoopResult) (string, error) {
	l.mu.Lock()
	stopped := false
	if !c.fromCoordinator() {
		delete(l.activeCancels, c.id)
		stopped = l.stoppedRuns != nil && l.stoppedRuns[c.id]
		if stopped {
			delete(l.stoppedRuns, c.id)
		}
		delete(l.active, c.id)
		if l.activeItems[c.itemID] == c.id {
			delete(l.activeItems, c.itemID)
		}
	}
	l.mu.Unlock()
	if c.id != "" && !c.fromCoordinator() {
		l.scale.reopenRamp.ObserveProbeFinished(c.backend, c.id, c.cleanExit)
	}
	l.untrackRunEditRevision(c.id)
	if c.dispatchTiming != nil {
		l.countGeneration(result, c.timing.TickID)
		if err := l.recordPass(c.timing); err != nil {
			result.StopItemID, result.StopStep = c.itemID, "record pass"
			return "", err
		}
		c.timing = c.dispatchTiming
	} else if c.fromCoordinator() && c.timing != nil && c.timing.TickID != "" {
		l.countGeneration(result, c.timing.TickID)
	}
	if stopped || errors.Is(c.outcome.err, errRestartPending) {
		return "", nil
	}
	if c.result != nil {
		l.mu.Lock()
		mergeExamination(result, c.result)
		l.mu.Unlock()
		if c.result.Rejected > 0 {
			l.finalizeRepeatedRefusal(result)
			l.mu.Lock()
			line := RepeatedRefusalLine(*result)
			l.mu.Unlock()
			if line != "" {
				l.reportf("loop: repeated-refusal: %s\n", line)
			}
		}
	}
	if c.timing != nil {
		if err := l.recordPass(c.timing); err != nil {
			result.StopItemID, result.StopStep = c.itemID, "record pass"
			return "", err
		}
	}
	if c.detail != "" {
		result.Detail = c.detail
	}
	if c.laneRefusal != nil && c.outcome.err == nil {
		if err := l.takeLaneOutOfRotation(context.Background(), c.laneRefusal); err != nil {
			result.StopItemID, result.StopStep = c.itemID, "lane rotation"
			return "", err
		}
	}
	if c.outcome.stop == stopLaneRetained && c.outcome.err == nil {
		// One lane's retained work is that lane's condition; its item is held.
		return "", nil
	}
	if c.outcome.err != nil && l.holdSettleFailure(c) {
		return c.outcome.stop, nil
	}
	if c.outcome.stop != "" || c.outcome.err != nil {
		result.StopItemID, result.StopStep = c.itemID, c.step
		if c.result != nil && c.result.StopStep != "" {
			result.StopStep = c.result.StopStep
		}
	}
	return c.outcome.stop, c.outcome.err
}

// holdSettleFailure handles specific run-completion errors outside the per-item
// examination boundary in examineClaimed. The operator can repair and clear the fault.
func (l *Loop) holdSettleFailure(c runCompletion) bool {
	if boundary.IsRegistryLockWaitError(c.outcome.err) {
		// Registry contention is transient infrastructure contention. The failed
		// assignment was already retracted; consume the completion without holding
		// the item so a later pass can stage it again.
		return true
	}
	var collision *decisionCollisionError
	var seatConflict *seatDispatchConflictError
	var started *runStartError
	var pinErr *runPinError
	var missingWT *targetWorktreeMissingError
	var packSyncErr *packSyncError
	var undeclared *answerDefinitionError
	if c.itemID == "" || isStoreSchemaNewerError(c.outcome.err) || (isStoreBusyError(c.outcome.err) && !(c.step == "run" && errors.As(c.outcome.err, &started))) {
		return false
	}
	reason := ReasonSettleFailed
	switch {
	case errors.Is(c.outcome.err, errItemFaultHeld):
		// holdItemFault was already recorded by the failing step (e.g. missing
		// producer session-id in evaluatorCandidate); keep that fault intact.
		return true
	case errors.As(c.outcome.err, &undeclared):
		// A landed answer whose document does not declare the item is that item's
		// definition condition, whichever settle step met it.
		reason = ReasonDefinitionSyncFailed
	case errors.As(c.outcome.err, &collision), errors.As(c.outcome.err, &seatConflict):
		reason = ReasonDecisionCollision
	case errors.As(c.outcome.err, &packSyncErr):
		reason = ReasonPackSyncFailed
	case errors.As(c.outcome.err, &pinErr), errors.As(c.outcome.err, &missingWT), c.step == "run" && errors.As(c.outcome.err, &started):
	case c.step == "start" && !stoppedByOperator(context.Background(), c.outcome.err) && !isStoreReadFailure(c.outcome.err):
		reason = ReasonStageFailed
	case c.commandStep && !errors.Is(c.outcome.err, context.Canceled):
	default:
		return false
	}
	detail := c.step + ": " + c.outcome.err.Error()
	ctx := context.Background()
	err := l.holdItemFault(ctx, Candidate{ItemID: c.itemID, RunID: c.id, LaneID: c.laneID}, reason, detail)
	if err == nil {
		return true
	}
	// A finished item settles as terminal: it takes no settle-failed hold, runless or not.
	if asItemTerminal(err) != nil {
		return true
	}
	// A terminal item's run is not judged, so its fault is recorded without the run.
	return l.holdItemFault(ctx, Candidate{ItemID: c.itemID}, reason, detail) == nil
}

// pass advances each item's one planned transition without waiting for a sibling.
// A fixed point waits on completion, expiry, polling, or operator cancellation.
type passIDContextKey struct{}

const (
	passDispatchSettle = "dispatch_settle"
	passPlanTotal      = "plan_total"
)

var passSequence atomic.Uint64

func (l *Loop) pass(ctx context.Context, result *LoopResult) (stop string, err error) {
	passID := fmt.Sprintf("%d-%d", time.Now().UTC().UnixNano(), passSequence.Add(1))
	ctx = context.WithValue(ctx, passIDContextKey{}, passID)
	passStarted := time.Now()
	tlog.Event(ctx, tlog.DrainPass, tlog.Debug, "pass.begin",
		tlog.Str("pass_id", passID), tlog.Str("mode", "loop"), tlog.Str("trigger", "pass"))
	ctx, span := tlog.Start(ctx, tlog.DrainPass, tlog.Info, "pass", tlog.Str("pass_id", passID))
	defer func() {
		outcome := "ok"
		if err != nil {
			outcome = "error"
		}
		elapsed := time.Since(passStarted)
		tlog.Event(ctx, tlog.DrainPass, tlog.Debug, "pass.phase",
			tlog.Str("pass_id", passID), tlog.Str("phase", "pass"), tlog.DurMS("dur_ms", elapsed), tlog.Str("outcome", outcome))
		tlog.Event(ctx, tlog.DrainPass, tlog.Debug, "pass.result",
			tlog.Str("pass_id", passID), tlog.Str("outcome", outcome), tlog.Str("stop_reason", stop), tlog.DurMS("dur_ms", elapsed))
		span.End(outcome, tlog.Str("stop_reason", stop))
	}()
	if err := l.probeConditions(ctx); err != nil {
		l.reportf("loop: probing conditions: %v\n", err)
	}
	stop, err = l.passMode(ctx, result)
	l.pruneLoopState()
	l.mu.Lock()
	l.invariantTracker.AdvancePass()
	l.mu.Unlock()
	return stop, err
}

func (l *Loop) reconcileBeforeAdmission(ctx context.Context, at time.Time) (statepartition.BlastRadius, error) {
	if l.cfg.Store == "" {
		return statepartition.BlastRadius{Quarantined: map[string]bool{}}, nil
	}
	if err := l.reconcileRecoveryEpisodes(ctx, at); err != nil {
		return statepartition.BlastRadius{}, err
	}
	if err := l.reconcileLandedItems(ctx, at); err != nil {
		return statepartition.BlastRadius{}, err
	}
	if err := l.reconcileOrphanedConflictChecks(ctx, at); err != nil {
		return statepartition.BlastRadius{}, err
	}
	if err := l.reconcileParkedObstacles(ctx, at); err != nil {
		return statepartition.BlastRadius{}, err
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return statepartition.BlastRadius{}, err
	}
	defer s.Close()
	return statepartition.EvaluateAndRecord(ctx, s, "drain-pass", at)
}

// judgeItemFaulted reports whether itemID carries an item fault. Faulted items are
// outside findGateableCandidates, so a gate or land coordinator never takes them.
func (l *Loop) judgeItemFaulted(ctx context.Context, itemID string) (bool, error) {
	var faulted bool
	err := l.readStore(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		_, faulted = faults[itemID]
		return nil
	})
	return faulted, err
}

// signalJudgeCoordinator wakes the gate or land coordinator for a judge plan. It
// reports inert for a faulted item: findGateableCandidates skips faulted items, so no
// coordinator takes one. Waking for it only re-plans the queue on our own store
// writes, and it must not count as work that could take a lane.
func (l *Loop) signalJudgeCoordinator(ctx context.Context, d Decision, work *pendingWork) (bool, error) {
	faulted, err := l.judgeItemFaulted(ctx, d.ItemID)
	if err != nil {
		return false, err
	}
	if faulted {
		return true, nil
	}
	if l.isGateCoordinatorActive() && isCandidateGateEligible(work, "") {
		l.signalGateWake()
	}
	if l.isLandCoordinatorActive() && isCandidateLandEligible(work, "") {
		l.signalLandWake()
	}
	return false, nil
}

// laneSaturated reports whether ready work holds on a busy berth (no-lane, or the
// ordinary pool cap) and the pass offers nothing that could take one: no plan dispatches,
// retries, or hands work to a coordinator.
func laneSaturated(plans []plannedApplication) bool {
	return laneSaturatedExcept(plans, nil)
}

// planInertAfterApply reports whether a plan that went through applyReadyPlan is set aside
// for a trigger: a claim-time decline, or a plan that neither applied, cancelled, nor went
// stale.
func planInertAfterApply(declined, cancelled, changed bool, beforeApplied, afterApplied int) bool {
	return declined || (!cancelled && !changed && afterApplied == beforeApplied)
}

// hasDispatchablePlan reports whether a plan other than a hold or a set-aside inert judge
// exists. Only such a plan can change on a re-plan; a pass of holds re-plans to the same holds.
func hasDispatchablePlan(plans []plannedApplication, inert map[int]bool) bool {
	for i, p := range plans {
		if !inert[i] && p.decision.Action != ActionHold {
			return true
		}
	}
	return false
}

// passNeedsImmediateReplan reports whether this pass made progress or still has work that
// can run now. A live worker owns the next trigger; re-planning beside it can only repeat
// alarm holds and pass bookkeeping while the worker continues on another backend.
func passNeedsImmediateReplan(applied int, tickID string, saturated, liveWorker bool, plans []plannedApplication, inert map[int]bool) bool {
	return applied > 0 || (tickID != "" && !saturated && !liveWorker && hasDispatchablePlan(plans, inert))
}

// allowZeroProgressReplan permits one speculative re-plan for each unchanged
// semantic store frontier. Telemetry and projection-only events do not move that
// frontier; durable planner transitions do.
func (l *Loop) allowZeroProgressReplan(ctx context.Context, applied int) (bool, error) {
	if applied > 0 {
		l.idleWait.zeroProgressReplans = 0
		l.idleWait.zeroProgressKnown = false
		return true, nil
	}
	frontier, eventSeq, err := l.semanticPlannerFrontier(ctx)
	if err != nil {
		return false, err
	}
	if !l.idleWait.zeroProgressKnown || frontier != l.idleWait.zeroProgressFrontier {
		l.idleWait.zeroProgressFrontier = frontier
		l.idleWait.zeroProgressReplans = 0
		l.idleWait.zeroProgressKnown = true
	}
	l.idleWait.zeroProgressEventSeq = eventSeq
	if l.idleWait.zeroProgressReplans >= 1 {
		return false, nil
	}
	l.idleWait.zeroProgressReplans++
	return true, nil
}

// isZeroProgressBookkeepingEvent identifies events a zero-progress pass may emit
// while examining and releasing work. They are durable records, but do not represent
// external planner input and must not replenish that pass's speculative replan.
func isZeroProgressBookkeepingEvent(kind string) bool {
	switch kind {
	case "drain.examination-claimed", "drain.examination-released", "drain.lane-released", "statemachine.transition":
		return true
	default:
		return false
	}
}

func (l *Loop) semanticPlannerFrontier(ctx context.Context) (int64, int64, error) {
	if l.cfg.Store == "" {
		return 0, 0, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return 0, 0, err
	}
	defer s.Close()
	frontier := l.idleWait.zeroProgressFrontier
	var eventSeq int64
	afterSeq := l.idleWait.zeroProgressEventSeq
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		eventSeq, err = r.EventHeadSeq()
		if err != nil {
			return err
		}
		rows, err := r.Query(`SELECT seq, kind, COALESCE(object_type, '') FROM events WHERE seq > ? ORDER BY seq`, afterSeq)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var seq int64
			var kind, objectType string
			if err := rows.Scan(&seq, &kind, &objectType); err != nil {
				return err
			}
			if !isIdleTelemetryEvent(kind, objectType) && !isZeroProgressBookkeepingEvent(kind) {
				frontier = seq
			}
		}
		return rows.Err()
	})
	return frontier, eventSeq, err
}

// laneSaturatedExcept is laneSaturated with the plans at the inert indexes set aside:
// they offer nothing for a lane, so they neither count as work nor as a berth wait.
func laneSaturatedExcept(plans []plannedApplication, inert map[int]bool) bool {
	waitingOnBerth := false
	for i, p := range plans {
		if inert[i] {
			continue
		}
		if p.decision.Action != ActionHold {
			return false
		}
		if p.decision.Reason == ReasonNoLane || IsAgentCapacityReason(p.decision.Reason) {
			waitingOnBerth = true
		}
	}
	return waitingOnBerth
}

func (l *Loop) passMode(ctx context.Context, result *LoopResult) (stop string, err error) {
	ctx, span := tlog.Start(ctx, tlog.DrainPass, tlog.Info, "pass_mode")
	defer func() {
		outcome := "ok"
		if err != nil {
			outcome = "error"
		}
		span.End(outcome, tlog.Str("stop_reason", stop))
	}()
	if l.cfg.Store != "" && len(l.sessionOptions) == 0 {
		if ws, werr := store.Open(ctx, l.cfg.Store, false); werr == nil {
			defer ws.Close()
		}
		if rs, rerr := store.OpenRead(ctx, l.cfg.Store); rerr == nil {
			defer rs.Close()
		}
	}
	defer func() {
		if errors.Is(err, errRestartPending) {
			end := l.startPassPhase("gate_restart")
			_, stop, err = l.gateRestart(ctx, result)
			end()
		}
	}()
	// The actor-free pass used by standalone consumers has no trunk-proof actor to
	// observe the shared config. Record the hazard before later Git safety checks fail.
	if !l.actorsActive() {
		endProbe := startPassSubphase(ctx, tlog.DrainPass, internalplanner.PassGitWorktreeProbes)
		probeErr := l.observeTrunkCoreWorktree(ctx)
		endProbe()
		if err := probeErr; err != nil {
			l.reportf("loop: could not record trunk core.worktree observation: %v\n", err)
		}
	}
	if !l.nonLanding {
		if err := l.timePassPhase("resolve_proved_fixers", func() error { return l.resolveProvedFixers(ctx) }); err != nil {
			return "", err
		}
	}
	endGateRestart := l.startPassPhase("gate_restart")
	handled, stop, err := l.gateRestart(ctx, result)
	endGateRestart()
	if handled || err != nil {
		return stop, err
	}
	// The snapshot published by this pass's planning step stands until the next
	// planning step; only an idle loop refreshes it before it waits (see waitForTrigger).
	if err := l.timePassPhase("check_stop_requested", func() error { return l.checkStopRequested(ctx) }); err != nil {
		return "", err
	}
	if err := l.timePassPhase("origin_sync", func() error { return l.runOriginSync(ctx, result) }); err != nil {
		return "", err
	}
	if l.idleState != nil {
		if err := l.timePassPhase("refresh_lane_count", func() error { return l.refreshLaneCount(ctx, false) }); err != nil {
			return "", err
		}
		endDrain := l.startPassPhase("drain_completions")
		endDispatch := startPassSubphase(ctx, tlog.DrainPass, passDispatchSettle)
		drained, stop, err := l.drainCompletionsCount(ctx, result)
		endDispatch()
		endDrain()
		if stop != "" || err != nil {
			return stop, err
		}
		if err := l.timePassPhase("refresh_policy", func() error { return l.refreshPolicy() }); err != nil {
			return "", err
		}
		if drained == 0 && l.idleUnchangedIn(ctx, l.cfg.Now().UTC(), "pass") {
			return l.waitForTrigger(ctx, nil, l.cfg.Now().UTC(), result)
		}
		l.setIdleState(nil)
		l.idleWait.nextExpiry = time.Time{}
	}
	if err := l.timePassPhase("reconcile_landed_items", func() error { return l.reconcileLandedItems(ctx, l.cfg.Now().UTC()) }); err != nil {
		return "", err
	}
	if err := l.timePassPhase("release_recovered_infrastructure_repeat", func() error { return l.releaseRecoveredInfrastructureRepeatFaults(ctx) }); err != nil {
		return "", err
	}
	if err := l.timePassPhase("retry_item_fault_admissions", func() error { return l.retryItemFaultAdmissionsAfterRecovery(ctx) }); err != nil {
		return "", err
	}
	if err := l.timePassPhase("clear_item_faults", func() error { return l.clearLandedItemFaults(ctx) }); err != nil {
		return "", err
	}
	if err := l.timePassPhase("unrelated_failure_stop", func() error { return l.fileUnrelatedFailureStop(ctx) }); err != nil {
		l.reportf("loop: unrelated-failure stop check failed: %v\n", err)
	}
	if err := l.timePassPhase("whale_bound_promote", func() error {
		_, err := escalation.PromoteWhaleBound(ctx, l.cfg.Store, l.cfg.Now().UTC(), 0)
		return err
	}); err != nil {
		return "", err
	}
	if err := l.timePassPhase("cancel_stale_edited_runs", func() error { return l.cancelStaleEditedRuns(ctx) }); err != nil {
		return "", err
	}
	if err := l.forwardOpenCommentsToRunningPieces(ctx); err != nil {
		l.reportf("loop: forward open comments to running pieces: %v\n", err)
	}
	if err := l.timePassPhase("recover_cleared_settle_faults", func() error { return l.recoverClearedSettleFaultCandidates(ctx) }); err != nil {
		return "", err
	}
	l.flushPendingEarlyCutRepairs(ctx)
	// An alert observer never stops the pass: its failure is reported and the pass goes on.
	if err := l.timePassPhase("observe_running_without_run", func() error { return l.observeRunningWithoutRun(ctx) }); err != nil {
		l.reportf("loop: running-without-run check failed: %v\n", err)
	}
	purePass := l.actorsActive()
	var mainSHA string
	var splitClosingWorked bool
	var maintenanceDrained int
	var inlineReapGeneration string
	if purePass {
		// Pure scheduling pass (D-SN1): housekeeping, document sync, trunk proof,
		// and GC run in their own background actors without holding the pass lock.
		if err := l.timePassPhase("refresh_lane_count", func() error { return l.refreshLaneCount(ctx, false) }); err != nil {
			return "", err
		}
		if err := l.timePassPhase("refresh_policy", func() error { return l.refreshPolicy() }); err != nil {
			return "", err
		}
		endDrain := l.startPassPhase("drain_completions")
		endDispatch := startPassSubphase(ctx, tlog.DrainPass, passDispatchSettle)
		stop, err = l.drainCompletions(ctx, result)
		endDispatch()
		endDrain()
		if stop != "" || err != nil {
			return stop, err
		}
		mainSHA = l.cachedTrunkTip()
	} else {
		if err := l.timePassPhase("refresh_lane_count", func() error { return l.refreshLaneCount(ctx, false) }); err != nil {
			return "", err
		}
		endDrain := l.startPassPhase("drain_completions")
		endDispatch := startPassSubphase(ctx, tlog.DrainPass, passDispatchSettle)
		stop, err = l.drainCompletions(ctx, result)
		endDispatch()
		endDrain()
		if stop != "" || err != nil {
			return stop, err
		}
		if err := l.runInlineHousekeeping(ctx, result, &inlineReapGeneration); err != nil {
			if inlineReapGeneration != "" {
				_ = l.recordReapPassTiming(ctx, inlineReapGeneration, l.cfg.Now().UTC())
				l.countGeneration(result, inlineReapGeneration)
			}
			return "", err
		}
		mainSHA = l.cachedTrunkTip()
		if err := l.timePassPhase("check_stop_requested", func() error { return l.checkStopRequested(ctx) }); err != nil {
			if inlineReapGeneration != "" {
				_ = l.recordReapPassTiming(ctx, inlineReapGeneration, l.cfg.Now().UTC())
				l.countGeneration(result, inlineReapGeneration)
			}
			return "", err
		}
	}
	at := l.cfg.Now().UTC()
	if !l.nonLanding && mainSHA != "" {
		if err := l.timePassPhase("refresh_lanes_trunk_green", func() error {
			endProbe := startPassSubphase(ctx, tlog.DrainPass, internalplanner.PassGitWorktreeProbes)
			defer endProbe()
			return l.refreshLanesTrunkGreen(ctx, mainSHA)
		}); err != nil {
			return "", err
		}
	}
	timing := &PassTiming{TickID: inlineReapGeneration, AtMS: at.UnixMilli(), GateBudgetMS: l.gateBudget.Milliseconds()}
	defer func() {
		endAlarms := l.startPassPhase("report_alarms")
		l.reportAlarms(ctx, at)
		endAlarms()
		l.countGeneration(result, timing.TickID)
	}()
	var epochs map[string]int
	if !purePass {
		epochs = l.idleLaneEpochs()
		// Maintenance may have overlapped a worker or examination finishing.
		// Any completion drained here missed this pass's top-of-pass ref sweep and
		// trunk/document sync, so the pass cannot stop as queue-drained without
		// another pass to run that maintenance.
		endDrainMaint := l.startPassPhase("drain_completions")
		endDispatch := startPassSubphase(ctx, tlog.DrainPass, passDispatchSettle)
		maintenanceDrained, stop, err = l.drainCompletionsCount(ctx, result)
		endDispatch()
		endDrainMaint()
		if stop != "" || err != nil {
			return stop, err
		}
		if maintenanceDrained > 0 && !l.nonLanding {
			// A landing can finish while maintenance is running, after the pass's
			// initial ref sweep. Sweep its marker before this pass can report drained.
			l.reportRefSweepFailure(l.pruneRunRefs(ctx))
		}
		if !l.nonLanding {
			if err := l.timePassPhase("advance_split_closing_checks", func() error {
				worked, err := l.advanceSplitClosingChecks(ctx, mainSHA, result)
				splitClosingWorked = worked
				return err
			}); err != nil {
				return "", err
			}
		}
	}
	// A staging fault still retracting when the pass began, or one the stage coordinator
	// records for a run this pass did not claim, was recorded by an earlier pass's claim:
	// once its retraction finishes, this pass stops dispatching so runPasses backs off
	// first. A fault this pass's own batch records does not stop the rest of the batch; it
	// counts, and the backoff follows the pass.
	l.mu.Lock()
	retractingFaults := l.retractingStageFaultsLocked()
	l.mu.Unlock()
	passClaims := map[string]bool{}
	hostPressureClaims := map[string]bool{}
	var coordEpoch uint64
	var passSignals int64
	var planGCGen int64
	var disposition readiness.QueueDisposition
	protectedWorktrees := map[string]bool{}
	defer l.releasePlannedWorktrees(protectedWorktrees)
	plan := func(ctx context.Context, at time.Time, generation *string) ([]plannedApplication, []LaneLease, error) {
		l.mu.Lock()
		coordEpoch = l.coordinatorCompletionEpochLocked()
		l.mu.Unlock()
		passSignals = l.actors.PassSignals.Load()
		endPlan := l.startPassPhase("plan")
		endPlanTotal := startPassSubphase(ctx, tlog.DrainPlan, passPlanTotal)
		l.endedLanes.planCollectionMu.Lock()
		defer l.endedLanes.planCollectionMu.Unlock()
		defer endPlan()
		defer endPlanTotal()
		disposition = readiness.QueueDisposition{}
		// Sample before the planner reads the cached worktree snapshot. A GC
		// refresh during planning must invalidate even a newly captured wait.
		planGCGen = l.actors.GCGen.Load()
		plans, leases, err := l.passPlansModeWithHousekeeping(ctx, at, generation, purePass, &disposition, false)
		if err != nil {
			return nil, nil, err
		}
		l.protectPlannedWorktrees(protectedWorktrees, plans)
		return plans, leases, l.publishQueueDisposition(ctx, disposition)
	}
	plans, leases, err := plan(ctx, at, &timing.TickID)
	if err != nil {
		return "", err
	}
	plannerChanged, err := l.withdrawRefusedRetries(ctx, plans)
	if err != nil {
		return "", err
	}
	if !l.nonLanding {
		needSupersede := false
		for _, p := range plans {
			if p.decision.Action == ActionHold && p.decision.Reason == ReasonRetry && p.work != nil && p.work.Candidate != nil {
				needSupersede = true
				break
			}
		}
		if needSupersede {
			changed, err := l.supersedeRetriedCandidates(ctx)
			if err != nil {
				return "", err
			}
			plannerChanged = plannerChanged || changed
		}
	}
	if plannerChanged {
		plans, leases, err = plan(ctx, at, &timing.TickID)
		if err != nil {
			return "", err
		}
	}
	if err := l.reconcileWhaleEscalations(ctx, plans, at); err != nil {
		return "", err
	}
	// A close or explicit finish can arrive while a run face still owns its lease.
	// End only those runs, using normal interruption and recovery before settlement.
	var finished map[string]bool
	for _, p := range plans {
		if p.decision.Action == ActionHold && p.decision.Reason == ReasonItemAlreadyTerminal {
			if finished == nil {
				finished = map[string]bool{}
			}
			finished[p.decision.ItemID] = true
		}
	}
	if len(finished) != 0 {
		endEndRuns := l.startPassPhase("end_terminal_runs")
		endDispatch := startPassSubphase(ctx, tlog.DrainPass, passDispatchSettle)
		locator, _ := l.cfg.Steps.(runStreamLocator)
		locate := locatorFunc(locator)
		if locate == nil {
			locate = defaultRunOutputFiles(l.cfg.Store)
		}
		if locate == nil && l.cfg.Root != "" {
			root := l.cfg.Root
			locate = func(runID string) []string {
				dir := RunDir(root, runID)
				return []string{filepath.Join(dir, RunRecordFile), filepath.Join(dir, RunStderrFile)}
			}
		}
		skipped, err := endRunsWithLocator(ctx, l.cfg.Store, finished, locate)
		endDispatch()
		endEndRuns()
		if err != nil {
			return "", err
		}
		seenSkips := make(map[string]bool, len(skipped))
		for _, line := range skipped {
			seenSkips[line] = true
			if !l.passReports.terminalEndSkips[line] {
				l.reportf("loop: end terminal item run: %s\n", line)
			}
		}
		l.passReports.terminalEndSkips = seenSkips
	} else {
		l.passReports.terminalEndSkips = nil
	}
	answers, counts, err := passAnswers(plans)
	if err != nil {
		return "", err
	}
	for action, count := range timing.DecisionCounts {
		counts[action] += count
	}
	timing.DecisionCounts = counts
	defer func() {
		if timing.TickID == "" {
			return
		}
		endObserve := l.startPassPhase("observe_pass")
		recordErr := l.observePass(timing, answers)
		endObserve()
		if recordErr != nil && err == nil {
			err = recordErr
		}
	}()
	var holds []Decision
	var holdWrites []*holdWrite
	// Watch currently idle offered lanes when staging/launching inline.
	watched := []string{}
	if !purePass {
		busy := map[string]bool{}
		for _, p := range plans {
			if p.decision.RunRequest != nil {
				busy[p.decision.LaneID] = true
			}
		}
		for _, lane := range l.lanes() {
			// A refused lane may have no worktree here to snapshot, even after a
			// re-check offers it again or changes the reason before recreating it.
			// A holding worktree elsewhere is not a sibling this bracket watches.
			if l.hasLaneCondition(lane, "") {
				if _, err := os.Stat(l.lanePath(lane)); os.IsNotExist(err) {
					continue
				}
			}
			if !busy[lane] {
				watched = append(watched, lane)
			}
		}
	}
	// A reap that expired or dead-ran a lease changed the store: the pass applied it, so it
	// must not stop as queue-drained before a later pass re-plans against the freed lane.
	stale := maintenanceDrained > 0 || splitClosingWorked || inlineReapGeneration != ""
	// A staging refusal that took its lane out of rotation re-plans the item in this same
	// pass, so it is offered the next free lane; each re-plan removes a lane, so this is
	// bounded by the lane count.
	replans := 0
	endDrainPlans := l.startPassPhase("drain_completions")
	endDispatch := startPassSubphase(ctx, tlog.DrainPass, passDispatchSettle)
	drained, stop, err := l.drainCompletionsCount(ctx, result)
	endDispatch()
	endDrainPlans()
	if stop != "" || err != nil {
		return stop, err
	}
	if drained > 0 {
		stale = true
	}
	var restartWaiting []Decision
	var restartConflictWaiting []Decision
	coordinatorPending := false
	if !l.releasedHoldsChecked {
		if err := l.timePassPhase("check_released_holds", func() error {
			return l.checkReleasedHolds(ctx, plans, at)
		}); err != nil {
			return "", err
		}
		l.releasedHoldsChecked = true
	}
	blast, err := l.reconcileBeforeAdmission(ctx, at)
	if err != nil {
		return "", err
	}
	// Pre-stage trunk-rewritten check (a-00250): detect genuine trunk-rewritten
	// faults before staging worktrees or spawning workers so zero tokens are
	// burned on unwinnable landings.
	var trunkRewriteHoldReason string
	if !l.nonLanding && l.cfg.Root != "" && l.cfg.Store != "" {
		hasDispatch := false
		for _, p := range plans {
			if p.decision.Action == ActionDispatch || p.decision.Action == ActionRetry {
				hasDispatch = true
				break
			}
		}
		if hasDispatch {
			endProbe := startPassSubphase(ctx, tlog.DrainPass, internalplanner.PassGitWorktreeProbes)
			h, err := l.observeTrunk(ctx, "")
			endProbe()
			if err != nil {
				return "", err
			}
			if h.Lost != "" {
				sr, err := store.OpenRead(ctx, l.cfg.Store)
				if err != nil {
					return "", err
				}
				var enabled bool
				err = sr.ReadTx(ctx, func(r *store.Reader) error {
					declared, derr := definition.ForReader(r)
					if derr != nil {
						return derr
					}
					enabled = holdEnabled(declared.Parsed, ReasonTrunkRewritten)
					if enabled {
						trunkRewriteHoldReason = rewriteReason(r, h)
					}
					return nil
				})
				sr.Close()
				if err != nil {
					return "", err
				}
				if !enabled {
					trunkRewriteHoldReason = ""
				}
			}
		}
	}
	var busySkipped int
	var lastBusyErr error
	// Inline pass tests and poll-only callers do not run the stage coordinator. If this
	// pass has work for more than one item, stage those claims as independent bounded
	// pass-owned jobs so one blocked stage cannot keep the pass owner from offering the
	// rest of the queue. Production actor mode retains the dedicated stage coordinator.
	inlineStageItems := map[string]bool{}
	for _, p := range plans {
		if isDispatch(p.decision) {
			inlineStageItems[p.decision.ItemID] = true
		}
	}
	asyncInlineStages := !l.isStageCoordinatorActive() && len(inlineStageItems) > 1
	reentriesByItem := map[string]int{}
	// inertJudge marks plans that offer nothing for a lane: faulted judges no coordinator takes.
	inertJudge := map[int]bool{}
plans:
	for i := 0; i < len(plans); i++ {
		if err := l.timePassPhase("check_stop_requested", func() error { return l.checkStopRequested(ctx) }); err != nil {
			return "", err
		}
		p := plans[i]
		d := p.decision
		d.PassID = timing.TickID
		p.decision = d
		if d.Action == ActionHold && !(p.finished && d.Reason == ReasonNotReady) {
			holds = append(holds, d)
		}
		if l.planStillActive(p) {
			// The completion owns the next decision for this item. This snapshot
			// has nothing to decline: even a sent completion may still be queued.
			// Set the plan aside like an inert judge: it offers nothing for a lane, so a
			// pass with only such plans waits for a trigger rather than re-planning at once.
			if d.Action != ActionHold {
				inertJudge[i] = true
			}
			continue
		}
		if d.Action == ActionHold {
			if err := l.releasePathHeldCandidate(ctx, p); err != nil {
				if !stoppedByOperator(ctx, err) && ctx.Err() == nil && !errors.Is(err, errRestartPending) && !isStoreReadFailure(err) && !isStoreBusyError(err) && !isStoreSchemaNewerError(err) && d.ItemID != "" && l.cfg.Store != "" {
					if holdErr := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, LaneID: d.LaneID}, ReasonSettleFailed, "clean up: "+err.Error()); holdErr == nil {
						continue
					}
				}
				return "", err
			}
			if write := l.holdWriter(p, at); write != nil {
				holdWrites = append(holdWrites, write)
			}
			continue
		}
		if (d.Action == ActionDispatch || d.Action == ActionRetry) && trunkRewriteHoldReason != "" && (d.LaneID == "" || l.lanePatchRef(d.LaneID) == "") {
			d.Action = ActionHold
			d.Reason = trunkRewriteHoldReason
			d.From = "held"
			d.To = ""
			d.LaneID = ""
			d.RunRequest = nil
			d.Parallel = nil
			identifyDecision(&d)
			plans[i].decision = d
			holds = append(holds, d)
			holdWrites = append(holdWrites, preStageTrunkRewriteHoldWrite(plans[i], at))
			continue
		}
		if (d.Action == ActionDispatch || d.Action == ActionRetry) && blast.HasFaults() && !blast.AllowsItem(d.ItemID) {
			reason := blast.RefusalReason(d.ItemID)
			l.reportf("loop: refusing admission for %s: %s\n", d.ItemID, reason)
			d.Action = ActionHold
			d.Reason = ReasonBlocked
			d.RunRequest = nil
			plans[i].decision = d
			holds = append(holds, d)
			continue
		}
		if d.Action == ActionJudge && l.coordinatorOwnsJudge(p.work) {
			inert, err := l.signalJudgeCoordinator(ctx, d, p.work)
			if err != nil {
				return "", err
			}
			inertJudge[i] = true
			if !inert {
				coordinatorPending = true
			}
			continue
		}
		if l.judgeWaitsForGateStart(d, p.work) {
			held, err := l.restartGateStartHeld(ctx)
			if err != nil {
				return "", err
			}
			if held {
				restartWaiting = append(restartWaiting, d)
				inertJudge[i] = true
				continue
			}
		}
		if l.judgeWaitsForConflictRepair(d, p.work, mainSHA) {
			held, err := l.conflictRepairHeld(ctx)
			if err != nil {
				return "", err
			}
			if held {
				restartConflictWaiting = append(restartConflictWaiting, d)
				inertJudge[i] = true
				continue
			}
		}
		if (d.Action == ActionDispatch || d.Action == ActionRetry) && l.retractedStageFaultBackoffReady(retractingFaults, passClaims) {
			// A retracted staging fault is waiting for idle backoff in runPasses;
			// return so the loop backs off before re-dispatching.
			return "", nil
		}
		if d.Action == ActionDispatch || d.Action == ActionRetry {
			if blockedBackend, ok := l.scale.reopenRamp.AllowParallelDispatch(l.unfinishedDecisionProbeBackends(ctx, d), at); !ok {
				d.Action = ActionHold
				d.Reason = ReasonAgentLimit
				d.DeferredBy = "reopen-probe:" + blockedBackend
				d.RunRequest = nil
				d.Parallel = nil
				plans[i].decision = d
				holds = append(holds, d)
				continue
			}
			if allow, _ := l.allowDispatchUnderHostPressure(d, hostPressureClaims, at); !allow {
				d.Action = ActionHold
				d.Reason = ReasonAgentLimit
				d.DeferredBy = hostPressureDeferredBy
				d.RunRequest = nil
				d.Parallel = nil
				plans[i].decision = d
				holds = append(holds, d)
				continue
			}
		}
		if (d.Action == ActionDispatch || d.Action == ActionRetry) && d.RunRequest != nil {
			passClaims[d.RunRequest.RunID] = true
		}
		endApply := l.startPassPhase("apply_plans")
		endDispatch := startPassSubphase(ctx, tlog.DrainPass, passDispatchSettle)
		before := l.dispatchDeclines.Load()
		beforeStateChanged := l.stateChangedDeclines.Load()
		beforeApplied := timing.Applied
		cancelled, changed, err := l.applyReadyPlanBounded(ctx, p, &mainSHA, at, timing, &laneWatch{watched, epochs}, result, asyncInlineStages)
		endDispatch()
		endApply()
		if err != nil {
			if isStoreBusyError(err) && ctx.Err() == nil {
				busySkipped++
				lastBusyErr = err
				stale = true
				continue
			}
			return "", err
		}
		if (d.Action == ActionDispatch || d.Action == ActionRetry) && d.RunRequest != nil && !isCommandOnlyDispatch(d) && !cancelled && timing.Applied > beforeApplied && l.dispatchDeclines.Load() == before && l.stateChangedDeclines.Load() == beforeStateChanged {
			hostPressureClaims[d.RunRequest.RunID] = true
		}
		if l.stateChangedDeclines.Load() > beforeStateChanged {
			// The store moved between planning and the claim (a lease expired or was
			// reclaimed, a sibling wrote). That is not a standing refusal: the fresh
			// plan answers differently, so re-plan rather than set the plan aside and
			// let an idle pass stop the queue as drained with the item still ready.
			stale = true
		} else if planInertAfterApply(l.dispatchDeclines.Load() > before, cancelled, changed, beforeApplied, timing.Applied) {
			// A claim-time decline records its reason and leaves the plan as it was: the same
			// decline comes back on every re-plan. A plan that applied nothing and was not
			// cancelled or staled (a held claim) comes back the same way. Set the plan aside
			// like an inert judge so the pass waits for a trigger rather than spinning. A
			// stale plan still re-plans.
			inertJudge[i] = true
		} else {
			stale = stale || changed
		}
		if cancelled {
			// A claim that could not launch is offered again in this pass, not the next:
			// the item on whatever lane the fresh plan chooses, and any item that
			// waited for the lane the cancellation freed. A refusal the lane's own
			// state caused, or a cancellation with no infrastructure fault behind
			// it, replans; an infrastructure fault would only repeat and count again.
			l.mu.Lock()
			canReplan := l.laneRefusedNow || !l.stageLaunch.HasFaults()
			l.mu.Unlock()
			if canReplan && replans < len(l.lanes())+1 && canReenterSameItemPass(reentriesByItem[d.ItemID]) {
				reentriesByItem[d.ItemID]++
				replans++
				// A lane this pass just refused stays out until the next pass: a
				// re-check now would see its pinned HEAD as retained and offer it again.
				l.replanning = true
				fresh, freshLeases, err := plan(ctx, at, &timing.TickID)
				l.replanning = false
				if err != nil {
					return "", err
				}
				leases = freshLeases
				queued := map[string]bool{}
				for _, rest := range plans[i+1:] {
					if rest.decision.Action == ActionDispatch || rest.decision.Action == ActionRetry {
						queued[rest.decision.ItemID] = true
					}
				}
				again := fairReentryPlans(fresh, queued, d.ItemID)
				if len(again) > 0 {
					plans = append(plans[:i+1], append(again, plans[i+1:]...)...)
					continue plans
				}
			}
		}
	}
	if busySkipped > 0 {
		if timing.Applied == 0 {
			return "", lastBusyErr
		}
		l.reportf("loop: store busy during pass; will retry on a later pass: %v\n", lastBusyErr)
		l.recordBusyWrite("pass", 0, l.cfg.Now())
	}
	if err := l.timePassPhase("write_holds", func() error { return l.writeHolds(ctx, holdWrites) }); err != nil {
		return "", err
	}
	if err := l.timePassPhase("reconcile_ready_step_holds", func() error {
		return l.reconcileReadyStepHolds(ctx, plans, at, timing.TickID)
	}); err != nil {
		return "", err
	}
	l.recordPassCapacity(ctx, plans, at)
	if err := l.timePassPhase("observe_slot_idle", func() error { return l.observeSlotIdle(ctx, plans, at) }); err != nil {
		l.reportf("loop: slot-idle check failed: %v\n", err)
	}
	if err := l.observeCutoffStalled(ctx, plans, at); err != nil {
		l.reportf("loop: cutoff-stalled check failed: %v\n", err)
	}
	if !purePass {
		endCollect := l.startPassPhase("collect_worktrees")
		endProbe := startPassSubphase(ctx, tlog.DrainPass, internalplanner.PassGitWorktreeProbes)
		l.runWorktreeCollection(ctx)
		if !l.nonLanding {
			l.reportRefSweepFailure(l.pruneRunRefs(ctx))
		}
		endProbe()
		endCollect()
	}
	// A saturated pass (every ready item waits on a busy berth, nothing can take one)
	// re-plans to the same answer, so it waits for a trigger instead of re-planning at once.
	saturated := laneSaturatedExcept(plans, inertJudge)
	if passNeedsImmediateReplan(timing.Applied, timing.TickID, saturated, l.activeCount() > 0, plans, inertJudge) {
		allowed, err := l.allowZeroProgressReplan(ctx, timing.Applied)
		if err != nil {
			return "", err
		}
		if allowed {
			l.idleWait.detail = ""
			l.idleWait.nextExpiry = time.Time{}
			return "", nil
		}
		return l.waitForTrigger(ctx, leases, at, result)
	}
	l.idleWait.nextExpiry = earliestNotDueExpiry(holds, at)
	if len(restartWaiting) > 0 || len(restartConflictWaiting) > 0 {
		l.reportRestartWaiting(restartWaiting, restartConflictWaiting, result)
		return l.waitForTrigger(ctx, leases, at, result)
	}
	if l.consumeTriageWake() {
		l.dispatchAlertTriage(ctx)
		l.dispatchOutsideWorkTriage(ctx)
		allowed, err := l.allowZeroProgressReplan(ctx, timing.Applied)
		if err != nil {
			return "", err
		}
		if !allowed {
			return l.waitForTrigger(ctx, leases, at, result)
		}
		l.idleWait.detail = ""
		return "", nil
	}
	l.mu.Lock()
	stageLaunchBusy := len(l.stageLaunch.Stage.Runs) > 0 || len(l.stageLaunch.Launch.Runs) > 0
	coordCompleted := l.coordinatorCompletionEpochLocked() != coordEpoch
	l.mu.Unlock()
	if !purePass && l.hasSplitClosingResults() || coordCompleted {
		allowed, err := l.allowZeroProgressReplan(ctx, timing.Applied)
		if err != nil {
			return "", err
		}
		if !allowed {
			return l.waitForTrigger(ctx, leases, at, result)
		}
		l.idleWait.detail = ""
		return "", nil
	}
	if l.activeCount() > 0 || l.activeTriageCount() > 0 || l.hasSplitClosingWork() || coordinatorPending || stageLaunchBusy {
		l.idleWait.detail = ""
		return l.waitForTrigger(ctx, leases, at, result)
	}
	if l.consumeTriageWake() {
		l.dispatchAlertTriage(ctx)
		l.dispatchOutsideWorkTriage(ctx)
		allowed, err := l.allowZeroProgressReplan(ctx, timing.Applied)
		if err != nil {
			return "", err
		}
		if !allowed {
			return l.waitForTrigger(ctx, leases, at, result)
		}
		l.idleWait.detail = ""
		return "", nil
	}
	for _, hold := range holds {
		if hold.RunRequest != nil && hold.From == "running" && hold.Reason == ReasonBackendWindow {
			paused, err := l.quotaInterrupted(ctx, hold.RunRequest.RunID)
			if err != nil {
				return "", err
			}
			if paused {
				return l.waitForTrigger(ctx, leases, at, result)
			}
		}
		if hold.RunRequest != nil && (hold.Reason == ReasonRunLive || hold.Reason == ReasonGateReplay || hold.Reason == ReasonNoLane || IsAgentCapacityReason(hold.Reason)) {
			// A replacement has no local completion channel for surviving runs.
			// Their durable claims are still work, not foreign leased lanes.
			return l.waitForTrigger(ctx, leases, at, result)
		}
	}
	if stale || l.completions.Len() > 0 {
		allowed, err := l.allowZeroProgressReplan(ctx, timing.Applied)
		if err != nil {
			return "", err
		}
		if !allowed {
			return l.waitForTrigger(ctx, leases, at, result)
		}
		return "", nil
	}
	if err := l.timePassPhase("check_stop_requested", func() error { return l.checkStopRequested(ctx) }); err != nil {
		return "", err
	}
	if !purePass {
		before := l.rollingRuns(result)
		if err := l.timePassPhase("maybe_rolling", func() error { return l.maybeRolling(ctx, mainSHA, true, result) }); err != nil {
			return "", err
		}
		if l.rollingRuns(result) != before {
			allowed, err := l.allowZeroProgressReplan(ctx, timing.Applied)
			if err != nil {
				return "", err
			}
			if !allowed {
				return l.waitForTrigger(ctx, leases, at, result)
			}
			return "", nil
		}
	}
	heavyInFlight := l.heavyInFlight()
	l.mu.Lock()
	coordChanged := l.coordinatorCompletionEpochLocked() != coordEpoch ||
		len(l.stageLaunch.Stage.Runs) > 0 || len(l.stageLaunch.Launch.Runs) > 0
	l.mu.Unlock()
	if coordChanged || l.actors.PassSignals.Load() != passSignals {
		allowed, err := l.allowZeroProgressReplan(ctx, timing.Applied)
		if err != nil {
			return "", err
		}
		if !allowed {
			return l.waitForTrigger(ctx, leases, at, result)
		}
		l.idleWait.detail = ""
		return "", nil
	}
	if heavyInFlight {
		// A quiet pass can wait on the same fingerprint as an idle pass, but
		// must run reconciliation again when the proof ends or a trigger is due.
		state := l.captureWaitState(ctx, holds, at, true)
		if l.actors.GCGen.Load() != planGCGen {
			return "", nil
		}
		if state != nil {
			state.gcGen = planGCGen
			l.setIdleState(state)
			l.rememberIdleDisposition(disposition)
			defer l.setIdleState(nil)
		}
		return l.waitForTrigger(ctx, leases, at, result)
	}
	return l.planNothing(ctx, holds, leases, at, result)
}

// prepareClaimedStage stages a fresh lane or checks an already staged parallel
// restart. A boundary refusal owns its own settlement, not cancelStaging.
func (l *Loop) recordPassCapacity(ctx context.Context, plans []plannedApplication, at time.Time) {
	if l.cfg.Store == "" {
		return
	}
	rs, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		l.reportf("loop: reading pass capacity: %v\n", err)
		return
	}
	var summary capacity.Summary
	rerr := rs.ReadTx(ctx, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		items, err := readItems(r)
		if err != nil {
			return err
		}
		expressByID := expressByIDFromRows(items)
		ordinary, _, err := collectActiveAgentPools(r, at, works, byRun, expressByID)
		if err != nil {
			return err
		}
		express, err := collectActiveExpressAgents(r, at, works, byRun, expressByID)
		if err != nil {
			return err
		}
		rawLanes, err := readRawLanes(r)
		if err != nil {
			return err
		}
		nowMS := at.UnixMilli()
		for _, row := range rawLanes {
			if row.State != LaneStateLeased || !isExpressLane(row.LaneID) {
				continue
			}
			if row.LeasedUntil.Valid && row.LeasedUntil.Int64 <= nowMS {
				continue
			}
			key := row.RunID.String
			if key == "" {
				key = "lane:" + row.LaneID
			}
			if _, ok := express[key]; !ok {
				express[key] = row.LaneID
			}
		}
		var heldReasons []string
		for _, p := range plans {
			if p.decision.Action != ActionHold {
				continue
			}
			if p.finished && p.decision.Reason == ReasonNotReady {
				continue
			}
			if expressByID[p.decision.ItemID] {
				continue
			}
			heldReasons = append(heldReasons, p.decision.Reason)
		}
		aimdState := ""
		if l.scale.aimd != nil {
			aimdState = string(l.scale.aimd.State())
		}
		summary = capacity.Compute(capacity.PassInput{
			LaneCap:        l.effectiveOrdinaryLaneLimit(l.lanes()),
			ActiveOrdinary: len(ordinary),
			ActiveExpress:  len(express),
			HeldReasons:    heldReasons,
			AIMDState:      aimdState,
		})
		return nil
	})
	rs.Close()
	if rerr != nil {
		l.reportf("loop: computing pass capacity: %v\n", rerr)
		return
	}
	if _, err := capacity.RecordIfChanged(ctx, l.cfg.Store, summary, at); err != nil {
		l.reportf("loop: recording pass capacity: %v\n", err)
	}
}

func (l *Loop) prepareClaimedStage(ctx context.Context, d *Decision, base *string, result *LoopResult) ([]Decision, bool, error) {
	if len(d.Parallel) > 0 && d.WorkflowRestart {
		owned, err := l.stagedNodeRun(*d)
		if err != nil {
			return nil, false, l.holdStageFailed(ctx, *d, "read staged node run", err)
		}
		if owned != "" {
			if d.NodeIndex == 0 && d.NodeStartRunID == "" {
				raw, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, owned), BaseSHAFile))
				if err != nil {
					return nil, false, l.holdStageFailed(ctx, *d, "read staged base", err)
				}
				d.NodeBaseSHA = strings.TrimSpace(string(raw))
				d.NodeStartRunID = owned
			}
			if stagedBase := l.laneBase(d.LaneID); stagedBase != "" {
				*base = stagedBase
			}
			head, err := l.revParse(ctx, l.laneTarget(d.LaneID), "HEAD")
			if err != nil {
				return nil, false, l.holdStageFailed(ctx, *d, "inspect parallel lane", err)
			}
			dirty, err := l.git(ctx, l.laneTarget(d.LaneID), "status", "--porcelain", "--untracked-files=all")
			if err != nil {
				return nil, false, l.holdStageFailed(ctx, *d, "inspect parallel lane", err)
			}
			if head != d.NodeBaseSHA || strings.TrimSpace(dirty) != "" {
				return nil, true, l.refuseParallelBoundary(ctx, *d, *base, head, result, true)
			}
			return []Decision{*d}, false, nil
		}
	}
	staged, err := l.stageDispatches(ctx, []Decision{*d}, *base, result)
	return staged, false, err
}

// judgeWaitsForGateStart reports whether an ActionJudge decision needs to start
// a new gate (as opposed to landing an already-gated candidate, settling a
// detached gate that already finished on disk, or closing a terminal/released
// item).
func (l *Loop) judgeWaitsForGateStart(d Decision, work *pendingWork) bool {
	if d.Action != ActionJudge || d.WorkflowRelease || d.Reason == ReasonItemAlreadyTerminal {
		return false
	}
	if work == nil || work.Candidate == nil {
		return false
	}
	if work.Gated || work.DirtyHold != nil {
		return false
	}
	if procSteps, isProc := l.cfg.Steps.(*ProcessSteps); isProc && procSteps.hasSettledDetachedGate(*work.Candidate) {
		return false
	}
	return true
}

// judgeWaitsForConflictRepair reports whether an ActionJudge decision has
// already conflicted against mainSHA (or holds a retained conflict repair) and
// therefore only needs to stage conflict repair, which a pending restart holds.
func (l *Loop) judgeWaitsForConflictRepair(d Decision, work *pendingWork, mainSHA string) bool {
	if d.Action != ActionJudge || d.WorkflowRelease || d.Reason == ReasonItemAlreadyTerminal {
		return false
	}
	if work == nil || work.Candidate == nil {
		return false
	}
	if work.RepairHold != nil {
		return true
	}
	if mainSHA == "" || work.Candidate.BaseRef != "" || mainSHA == work.Candidate.BaseSHA {
		return false
	}
	if work.ConflictTrunkSHA == mainSHA && (work.ConflictHeadSHA == "" || work.Candidate.HeadSHA == "" || work.ConflictHeadSHA == work.Candidate.HeadSHA) {
		return true
	}
	return false
}

// fairReentryPlans puts newly available unrelated work before the failed item's
// one bounded re-entry. Already queued items remain in their original slice.
func fairReentryPlans(fresh []plannedApplication, queued map[string]bool, retryItem string) []plannedApplication {
	var unrelated, retry []plannedApplication
	for _, next := range fresh {
		if next.decision.Action != ActionDispatch && next.decision.Action != ActionRetry {
			continue
		}
		if next.decision.ItemID == retryItem {
			retry = append(retry, next)
		} else if !queued[next.decision.ItemID] {
			unrelated = append(unrelated, next)
		}
	}
	return append(unrelated, retry...)
}

// maxSameItemPassReentries bounds automatic same-item re-offers after a staging
// cancellation. A yielded item remains eligible and is planned again on the next pass;
// the bound is fairness, not a retry or item-attempt limit.
const maxSameItemPassReentries = 1

func canReenterSameItemPass(reentries int) bool {
	return reentries < maxSameItemPassReentries
}

// applyReadyPlan is shared by the queue pass and an item-local completion handoff.
// It leaves cancellation replanning to the queue pass, which owns lane offers.
func (l *Loop) applyReadyPlan(ctx context.Context, p plannedApplication, mainSHA *string, at time.Time, timing *PassTiming, watch *laneWatch, result *LoopResult) (cancelled, stale bool, err error) {
	return l.applyReadyPlanBounded(ctx, p, mainSHA, at, timing, watch, result, false)
}

func (l *Loop) applyReadyPlanBounded(ctx context.Context, p plannedApplication, mainSHA *string, at time.Time, timing *PassTiming, watch *laneWatch, result *LoopResult, asyncInlineStage bool) (cancelled, stale bool, err error) {
	d := p.decision
	if d.Action == ActionDispatch || d.Action == ActionRetry {
		if pending, err := l.runDispatchHeld(ctx); err != nil {
			return false, false, err
		} else if pending {
			if l.restartDispatchHeldObs != nil {
				l.restartDispatchHeldObs(d.ItemID)
			}
			return false, false, nil
		}
	}
	if l.judgeWaitsForGateStart(d, p.work) {
		if held, err := l.restartGateStartHeld(ctx); err != nil {
			return false, false, err
		} else if held {
			return false, false, nil
		}
	}
	if l.judgeWaitsForConflictRepair(d, p.work, *mainSHA) {
		if held, err := l.conflictRepairHeld(ctx); err != nil {
			return false, false, err
		} else if held {
			return false, false, nil
		}
	}
	ok, work, err := l.applyPlanTrunk(ctx, p, mainSHA, at, &timing.TickID)
	if err != nil {
		result.StopItemID, result.StopStep = d.ItemID, "apply plan"
		return false, false, err
	}
	if !ok {
		return false, d.Action != ActionHold, nil
	}
	timing.Applied++
	if d.RunRequest != nil {
		request := *d.RunRequest
		request.CorrelationID = timing.TickID
		d.RunRequest = &request
	}
	switch d.Action {
	case ActionDispatch, ActionRetry:
		base := *mainSHA
		if work != nil {
			base = work.BaseSHA
			d = work.Decision
		}
		coordinated := l.queueStageHandoff(d.RunRequest.RunID)
		l.reserveDecisionProbes(d)
		if coordinated {
			l.signalStageWake()
			return false, false, nil
		}
		if asyncInlineStage {
			l.stageInlineWithoutOwningPass(ctx, d, base, at, watch)
			return false, false, nil
		}
		cancelled, stageErr := l.stageAndLaunchInline(ctx, d, base, at, watch, result)
		if stageErr != nil {
			l.cancelDecisionProbes(d)
			if stoppedByOperator(ctx, stageErr) || ctx.Err() != nil || errors.Is(stageErr, errRestartPending) || isStoreReadFailure(stageErr) || isStoreBusyError(stageErr) || isStoreSchemaNewerError(stageErr) {
				result.StopItemID, result.StopStep = d.ItemID, "stage"
				return false, false, stageErr
			}
			if holdErr := l.holdStageFailed(ctx, d, "stage", stageErr); holdErr != nil {
				result.StopItemID, result.StopStep = d.ItemID, "stage"
				return false, false, holdErr
			}
			_ = l.cancelStagingIfNotReplaced(ctx, d)
			return true, false, nil
		}
		if cancelled {
			l.cancelDecisionProbes(d)
		}
		return cancelled, false, nil
	case ActionSettle, ActionJudge:
		if err := l.checkStopRequested(ctx); err != nil {
			if releaseErr := l.releaseExamination(context.WithoutCancel(ctx), d); releaseErr != nil {
				return false, false, releaseErr
			}
			return false, false, err
		}
		var watched []string
		if watch != nil {
			watched = unmovedLanes(watch.lanes, watch.epochs, l.idleLaneEpochs())
		}
		l.launchExamination(ctx, d, work, at, timing, watched)
	}
	return false, false, nil
}

func (l *Loop) settleConflictAnswerOrphanedRepeat(ctx context.Context, work *pendingWork, d Decision) error {
	stageID := "unknown"
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		stageID = d.Workflow.Stages[d.NodeIndex].ID
	}
	preserveBase, pinHead := work.BaseSHA, ""
	if isConflictAnswerNode(d, "check") {
		pinHead = d.NodeBaseSHA
		if pinHead == "" {
			pinHead = work.BaseSHA
		}
		preserveBase = pinHead
	} else if !l.nonLanding && !l.laneWorktreeMissing(d.LaneID) {
		var err error
		pinHead, err = l.revParse(ctx, l.laneTarget(d.LaneID), "HEAD")
		if err != nil {
			return err
		}
	}
	detail := fmt.Sprintf("conflict-answer node %s orphaned repeatedly across restart (%s)", stageID, d.RunRequest.RunID)
	if !l.nonLanding && !(work.LaneReleased && work.Candidate == nil) && !l.laneWorktreeMissing(d.LaneID) {
		pinned, err := l.git(ctx, l.lanePinRepository(d.LaneID), "for-each-ref", "--format=%(objectname)", pinRef(d.RunRequest.RunID))
		if err != nil {
			return err
		}
		if strings.TrimSpace(pinned) == "" && pinHead != "" {
			if err := l.pinLane(ctx, d.LaneID, d.ItemID, d.RunRequest.RunID, pinHead); err != nil {
				return err
			}
		}
		if err := l.preserveWorkFromBase(ctx, d.LaneID, d.RunRequest.RunID, preserveBase, detail); err != nil {
			if stop := l.retainUnpreserved(ctx, d.LaneID, d.RunRequest.RunID, pinHead, err); stop != "" {
				return retainedAfter(d.LaneID, stop)
			}
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	if err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return run.TimeOutLeaseReclaimedRun(tx, d.RunRequest.RunID, l.cfg.Now().UTC())
	}); err != nil {
		s.Close()
		return err
	}
	s.Close()
	if err := l.nodeOutcome(ctx, d, "fault"); err != nil {
		return err
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID, BaseSHA: work.BaseSHA, HeadSHA: pinHead}, ReasonSettleFailed, detail); err != nil {
		return err
	}
	if stop := l.abandon(ctx, d.LaneID, d.RunRequest.RunID, pinHead, detail); stop != "" {
		return retainedAfter(d.LaneID, stop)
	}
	return l.markExamined(ctx, work.Decision)
}

// launchExamination runs the claimed settlement or judgment independently;
// the completion is a wake trigger and measurement, not its durable outcome.
func (l *Loop) launchExamination(ctx context.Context, d Decision, work *pendingWork, at time.Time, passTiming *PassTiming, watched []string) {
	runCtx, cancel := context.WithCancel(ctx)
	runCtx = context.WithValue(runCtx, heavyParentCtxKey{}, ctx)
	l.mu.Lock()
	l.markStepActive(d.ItemID, d.RunRequest.RunID)
	l.ensureExamineStateLocked()
	l.examiningRuns[d.RunRequest.RunID] = true
	l.examiningItems[d.ItemID]++
	if l.activeCancels == nil {
		l.activeCancels = map[string]context.CancelFunc{}
	}
	l.activeCancels[d.RunRequest.RunID] = cancel
	l.mu.Unlock()
	l.trackRunEditRevision(d.RunRequest.RunID, d.ItemID, d.EditRevision)
	l.examinations.Add(1)
	timing := PassTiming{TickID: passTiming.TickID, AtMS: passTiming.AtMS, GateBudgetMS: passTiming.GateBudgetMS}
	go func() {
		defer cancel()
		defer l.examinations.Done()
		cleared := false
		clearExamining := func() {
			if cleared {
				return
			}
			cleared = true
			l.mu.Lock()
			delete(l.examiningRuns, d.RunRequest.RunID)
			if n := l.examiningItems[d.ItemID]; n <= 1 {
				delete(l.examiningItems, d.ItemID)
			} else {
				l.examiningItems[d.ItemID] = n - 1
			}
			l.mu.Unlock()
		}
		defer clearExamining()
		defer func() {
			if permit, ok := l.takePreAcquiredGatePermit(d.RunRequest.RunID); ok {
				permit.Release()
			}
		}()
		comp := l.examineClaimed(runCtx, d, work, at, &timing, watched)
		clearExamining()
		l.sendCompletion(ctx, comp)
	}()
}

func (l *Loop) examineClaimed(ctx context.Context, d Decision, work *pendingWork, at time.Time, timing *PassTiming, watched []string) runCompletion {
	local := &LoopResult{}
	completion := runCompletion{
		id:          d.RunRequest.RunID,
		itemID:      d.ItemID,
		laneID:      d.LaneID,
		step:        d.Action,
		commandStep: commandStage(d) || joinStage(d) || (d.RunRequest != nil && d.RunRequest.Backend == "command"),
		result:      local,
		timing:      timing,
	}
	ctx, recordTiming := l.timeHandoff(ctx, work.Decision, "examination")
	defer recordTiming()
	if work.NeedsStage {
		endStage := timeHandoffPhase(ctx, "stage_pinned_candidate")
		if err := l.stagePinnedCandidate(ctx, work); err != nil {
			if refusal := asLaneRefusal(err); refusal != nil {
				// The lane's own state refused the pinned candidate: the lane leaves
				// rotation and the candidate, still pinned, is released to be offered
				// another lane. One lane's condition never stops the loop.
				if d.RunRequest != nil {
					refusal.ExcludedRunID = d.RunRequest.RunID
				}
				completion.laneRefusal = refusal
				err = l.releaseRefusedAssignment(ctx, work)
			}
			completion.outcome.err = err
		}
		endStage()
	} else if work.ReopenedPausedJudge && !d.WorkflowRelease && d.Reason != ReasonItemAlreadyTerminal {
		endStage := timeHandoffPhase(ctx, "restore_reopened_paused_lane")
		if err := l.restoreReopenedPausedLane(ctx, work, d); err != nil {
			if refusal := asLaneRefusal(err); refusal != nil {
				if d.RunRequest != nil {
					refusal.ExcludedRunID = d.RunRequest.RunID
				}
				completion.laneRefusal = refusal
			}
			completion.outcome.err = err
		}
		endStage()
	}
	var survivingOut laneOutcome
	var survivingHeld bool
	if completion.outcome.err == nil && completion.laneRefusal == nil {
		endProc := timeHandoffPhase(ctx, "check_surviving_processes")
		survivingOut, survivingHeld = l.checkSurvivingRunProcesses(ctx, d.ItemID, d.LaneID, examinationRunIDs(work)...)
		endProc()
	}
	if completion.outcome.err != nil || completion.laneRefusal != nil {
		// The claimed lane remains pending so a replacement retries staging.
	} else if survivingHeld {
		completion.outcome = survivingOut
		completion.laneRefusal = survivingOut.laneRefusal
	} else if d.Reason == ReasonItemAlreadyTerminal {
		// The plan read the terminal state and the claim's version check rebound it;
		// the settling write rereads it for the record.
		endTerminal := timeHandoffPhase(ctx, "settle_terminal")
		completion.outcome.err = l.settleTerminalItem(ctx, work, &itemTerminalError{ItemID: d.ItemID, Step: "plan"})
		endTerminal()
	} else if d.WorkflowRelease {
		endRelease := timeHandoffPhase(ctx, "workflow_release")
		var err error
		if !l.nonLanding && !(work.LaneReleased && work.Candidate == nil) {
			var owned string
			owned, err = l.stagedNodeRun(work.Decision)
			if err == nil && (owned != "" || work.Decision.NodeIndex > 0) {
				// The run pin is the release's retained head. A crash after
				// reset but before markExamined must never replace it with
				// the reset trunk head on replay.
				pinned, pinErr := l.git(ctx, l.lanePinRepository(d.LaneID), "for-each-ref", "--format=%(objectname)", pinRef(d.RunRequest.RunID))
				err = pinErr
				if err == nil && strings.TrimSpace(pinned) == "" && !l.laneWorktreeMissing(d.LaneID) {
					head, headErr := l.revParse(ctx, l.laneTarget(d.LaneID), "HEAD")
					err = headErr
					if err == nil {
						err = l.pinLane(ctx, d.LaneID, d.ItemID, d.RunRequest.RunID, head)
					}
				}
				if err == nil {
					base := d.NodeBaseSHA
					if base == "" {
						base = work.BaseSHA
					}
					if state, ended, stateErr := l.terminalItemState(ctx, d.ItemID); stateErr != nil {
						err = stateErr
					} else if ended {
						saveRunID := d.RunRequest.RunID
						if owned == "" && work.ParentRunID != "" {
							saveRunID = work.ParentRunID
						}
						_, err = l.saveEndedItemWork(ctx, d.LaneID, saveRunID, d.ItemID, state, "workflow released after item ended ("+state+")")
					} else {
						err = l.preserveWorkFromBase(ctx, d.LaneID, d.RunRequest.RunID, base, "orphaned workflow released")
					}
					if err == nil && !l.laneWorktreeMissing(d.LaneID) {
						err = l.resetLane(ctx, d.LaneID)
					}
				}
			}
		}
		if err == nil && work.LaneReleased && work.Candidate == nil && work.ParentRunID != "" {
			err = l.recordWorkflowReleased(ctx, work.ParentRunID, d.Reason)
		}
		if err == nil {
			err = l.markExamined(ctx, work.Decision)
		}
		endRelease()
		completion.outcome.err = err
	} else if d.OrphanedRepeat {
		completion.outcome.err = l.settleConflictAnswerOrphanedRepeat(ctx, work, d)
	} else if d.Action == ActionSettle && len(work.Decision.Parallel) > 0 {
		endParallel := timeHandoffPhase(ctx, "settle_parallel")
		completion.outcome = l.settleParallel(ctx, work, local, timing, watched)
		endParallel()
		if completion.outcome.err == nil && completion.outcome.stop == "" && !l.isGateCoordinatorActive() {
			completion.outcome, completion.step = l.judgeSettledCandidate(ctx, d, local, timing)
		}
	} else if d.Action == ActionSettle {
		endRead := timeHandoffPhase(ctx, "read_terminal_record")
		s, err := store.OpenRead(ctx, l.cfg.Store)
		var rec *run.Record
		if err == nil {
			err = s.ReadTx(ctx, func(r *store.Reader) error {
				var err error
				rec, err = terminalRecord(r, d.RunRequest.RunID)
				return err
			})
			s.Close()
		}
		endRead()
		if err == nil && rec == nil {
			err = fmt.Errorf("run %s lost its terminal record", d.RunRequest.RunID)
		}
		if err == nil {
			endSpend := timeHandoffPhase(ctx, "record_settlement_spend")
			err = l.recordSettlementSpend(ctx, timing.TickID, work.LoopID, *rec)
			endSpend()
		}
		if err == nil {
			l.countSettledSpend(local, *rec, work.LoopID)
			log := logTail(rec.ArtifactRefs)
			quotaPaused := false
			if quotaSingleRun(d) {
				quotaPaused, err = l.quotaInterrupted(ctx, rec.RunID)
				if err != nil {
					completion.outcome.err = err
				}
			}
			if !evaluatorNode(work.Decision) && (rec.State == run.StatePaused || work.ResumeAfterRestart) && !quotaPaused && !l.laneWorktreeMissing(d.LaneID) && completion.outcome.err == nil {
				reason := ""
				if work.ResumeAfterRestart {
					reason = work.InterruptedProvenance
					if reason == "" {
						reason = "the previous loop lost its run face, but the staged session and worktree are intact"
					}
				}
				endCont := timeHandoffPhase(ctx, "run_continuation")
				resumed, resumedLog, stop, resumeErr := l.runContinuation(ctx, d.LaneID, *d.RunRequest, l.lanePath(d.LaneID), *rec, d.RunRequest.CorrelationID, at, local, watched, reason)
				endCont()
				if resumeErr != nil || stop != "" {
					completion.outcome = laneOutcome{stop: stop, err: resumeErr}
				} else if resumed.RunID == "" {
					completion.outcome.err = Externalf("interrupted run %s cannot continue: its lane needs the staged brief and session-id", rec.RunID)
				} else {
					rec, log = &resumed, resumedLog
				}
			}
			if completion.outcome.err == nil && completion.outcome.stop == "" {
				endSpend := timeHandoffPhase(ctx, "record_settlement_spend")
				completion.outcome.err = l.recordSettlementSpend(ctx, timing.TickID, work.LoopID, *rec)
				endSpend()
			}
			if completion.outcome.err == nil && completion.outcome.stop == "" {
				endSettle := timeHandoffPhase(ctx, "settle")
				completion.outcome = l.settle(ctx, work.Decision, *rec, log, work.BaseSHA, d.RunRequest.CorrelationID, at, local, timing, watched, true)
				endSettle()
				if completion.outcome.laneRefusal != nil {
					completion.laneRefusal = completion.outcome.laneRefusal
				}
			}
			if terminal := asItemTerminal(completion.outcome.err); terminal != nil {
				endTerminal := timeHandoffPhase(ctx, "settle_terminal")
				completion.outcome = laneOutcome{err: l.settleTerminalItem(ctx, work, terminal)}
				endTerminal()
			}
		} else {
			completion.outcome.err = err
		}
		if completion.outcome.err == nil && completion.outcome.stop == "" && completion.outcome.unsettledReason == "" && completion.laneRefusal == nil && !l.isGateCoordinatorActive() {
			completion.outcome, completion.step = l.judgeSettledCandidate(ctx, d, local, timing)
		}
	} else {
		completion.outcome = l.runCandidateExamination(ctx, work, local, timing)
	}
	completion.outcome = retainedOutcome(completion.outcome)
	if completion.outcome.stop == "" && completion.outcome.err != nil {
		endHold := timeHandoffPhase(ctx, "hold_examination_failure")
		completion.outcome.err = l.holdExaminationFailure(ctx, d, work, completion.step, completion.outcome.err)
		endHold()
		completion.outcome = retainedOutcome(completion.outcome)
	}
	// If examination finished without error or refusal yet left the run still
	// unsettled and claimable, record a fault hold naming why before releasing
	// the examination so the run is not claimed again until something changes.
	if d.Action == ActionSettle && d.RunRequest != nil &&
		completion.outcome.stop == "" && completion.outcome.err == nil &&
		completion.laneRefusal == nil && !l.isRestartReplaced() && ctx.Err() == nil {
		endCheck := timeHandoffPhase(ctx, "check_unsettled_examination")
		if err := l.holdUnsettledExamination(ctx, d, work, at, completion.outcome.unsettledReason); err != nil {
			completion.outcome.err = err
		}
		endCheck()
	}
	// A retained lane keeps its lease: releasing it would let the next staging clear the
	// work that could not be preserved.
	if completion.outcome.stop != stopLaneRetained && !l.isRestartReplaced() {
		endRel := timeHandoffPhase(ctx, "release_examination")
		if err := l.releaseExamination(context.WithoutCancel(ctx), d); err != nil && completion.outcome.err == nil {
			completion.outcome.err = err
		}
		endRel()
	}
	completion.detail = local.Detail
	return completion
}

// Results cross the completion channel only after the worker stops writing them.
// The pass alone accumulates them, so running and judging different lanes never
// race on the loop's result or require the planning goroutine to wait for a sibling.
func mergeExamination(dst, src *LoopResult) {
	dst.Dispatched += src.Dispatched
	dst.Landed += src.Landed
	dst.TrunkAcquitted += src.TrunkAcquitted
	dst.Rejected += src.Rejected
	dst.Candidates += src.Candidates
	dst.InfraFailures += src.InfraFailures
	dst.StartedSpend.Merge(src.StartedSpend)
	dst.CarriedSpend.Merge(src.CarriedSpend)
	dst.SpendUSD += src.SpendUSD
	dst.Tokens += src.Tokens
	dst.SpendUnknown += src.SpendUnknown
	dst.CostUnknown += src.CostUnknown
	if dst.SpendUnknownExample == "" {
		dst.SpendUnknownExample = src.SpendUnknownExample
	}
	if dst.CostUnknownExample == "" {
		dst.CostUnknownExample = src.CostUnknownExample
	}
	mergeSpendRecords(dst, src)
	if dst.RefusedSteps == nil {
		dst.RefusedSteps = map[string]int{}
	}
	for step, count := range src.RefusedSteps {
		dst.RefusedSteps[step] += count
	}
	for _, id := range src.RefusedItems {
		seen := false
		for _, existing := range dst.RefusedItems {
			if id == existing {
				seen = true
				break
			}
		}
		if !seen {
			dst.RefusedItems = append(dst.RefusedItems, id)
		}
	}
}

// liveForks includes unfinished examinations and live leases, not only this
// plan's dispatches. Allocate events retain the item link for foreign runs before
// their terminal runs row exists. Examination keeps the fork during lease-free gaps.
// liveForks reads works, the pending runs its caller already folded (and, for a
// claim, validated against the event high-water), rather than folding them again.
func liveForks(r *store.Reader, at time.Time, works map[string]*pendingWork) ([]plannedFork, error) {
	items, err := readItems(r)
	if err != nil {
		return nil, err
	}
	return liveForksForItems(r, at, works, items)
}

func liveForksForItems(r *store.Reader, at time.Time, works map[string]*pendingWork, items []itemRow) ([]plannedFork, error) {
	held, err := readLanes(r, at)
	if err != nil {
		return nil, err
	}
	forks := map[string]string{}
	itemStates := make(map[string]string, len(items))
	for _, item := range items {
		forks[item.ItemID] = item.Delivery.ActiveFork()
		itemStates[item.ItemID] = item.State
	}
	var heldLanes []string
	for lane, isHeld := range held {
		if isHeld {
			heldLanes = append(heldLanes, lane)
		}
	}
	type laneOwner struct{ run, item string }
	owners := map[string]laneOwner{}
	liveItems := map[string]bool{}
	if len(heldLanes) > 0 {
		laneRun := map[string]string{}
		var heldRunIDs []string
		for _, lane := range heldLanes {
			var current sql.NullString
			if err := r.QueryRow(`SELECT run_id FROM lanes WHERE lane_id = ?`, lane).Scan(&current); err != nil {
				return nil, err
			}
			if current.Valid && current.String != "" {
				laneRun[lane] = current.String
				heldRunIDs = append(heldRunIDs, current.String)
			}
		}
		var missingForkItems []string
		const chunk = 400
		for start := 0; start < len(heldRunIDs); start += chunk {
			end := start + chunk
			if end > len(heldRunIDs) {
				end = len(heldRunIDs)
			}
			batch := heldRunIDs[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			values := strings.TrimSuffix(strings.Repeat("(?),", len(batch)), ",")
			rows, err := r.Query(
				`WITH want(id) AS (VALUES `+values+`)
				SELECT e.payload FROM want
				CROSS JOIN events e ON e.kind = 'run.allocate' AND json_valid(e.payload) AND json_extract(e.payload, '$.run_id') = want.id
				ORDER BY e.seq ASC`,
				args...,
			)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var payload []byte
				if err := rows.Scan(&payload); err != nil {
					rows.Close()
					return nil, err
				}
				var claim struct {
					LaneID string `json:"lane_id"`
					RunID  string `json:"run_id"`
					ItemID string `json:"item_id"`
				}
				if err := json.Unmarshal(payload, &claim); err != nil {
					rows.Close()
					return nil, err
				}
				if laneRun[claim.LaneID] == claim.RunID {
					owners[claim.LaneID] = laneOwner{claim.RunID, claim.ItemID}
					if claim.ItemID != "" {
						liveItems[claim.ItemID] = true
					}
					if _, ok := forks[claim.ItemID]; !ok && claim.ItemID != "" {
						missingForkItems = append(missingForkItems, claim.ItemID)
					}
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, err
			}
			rows.Close()
		}
		if len(missingForkItems) > 0 {
			deliveries, err := readDeliveriesForItems(r, missingForkItems)
			if err != nil {
				return nil, err
			}
			for _, id := range missingForkItems {
				forks[id] = deliveries[id].ActiveFork()
			}
		}
	}
	var out []plannedFork
	seen := map[string]bool{}
	itemOrder := make(map[string]int, len(items))
	for i, item := range items {
		itemOrder[item.ItemID] = i
	}
	var declared *definition.Definition
	for id, work := range works {
		if work.Done || forks[id] == "" {
			continue
		}
		// A blocked item with no live run and no recorded reason to keep its
		// checkout does not hold its fork once its prior step is settled and pinned.
		if !liveItems[id] && !work.BoundaryFailed && work.LaneKeepReason == "" && (work.Ready || work.Candidate != nil) {
			if declared == nil {
				d, err := definition.ForReader(r)
				if err != nil {
					return nil, err
				}
				declared = &d.Parsed
			}
			state := itemStates[id]
			if state == "" {
				_ = r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state)
			}
			blocked := state == declared.Blocked
			if !blocked {
				var depErr error
				blocked, depErr = itemDependencyBlocked(r, id)
				if depErr != nil {
					return nil, depErr
				}
			}
			if blocked {
				continue
			}
		}
		seen[id] = true
		out = append(out, plannedFork{ItemID: id, Fork: forks[id], Live: liveItems[id]})
	}
	for _, owner := range owners {
		if forks[owner.item] != "" && !seen[owner.item] {
			seen[owner.item] = true
			out = append(out, plannedFork{ItemID: owner.item, Fork: forks[owner.item], Live: true})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Live != out[j].Live {
			return out[i].Live
		}
		var si, sj int64
		if w := works[out[i].ItemID]; w != nil {
			si = w.ClaimSeq
		}
		if w := works[out[j].ItemID]; w != nil {
			sj = w.ClaimSeq
		}
		if si != sj && si > 0 && sj > 0 {
			return si < sj
		}
		oi, okI := itemOrder[out[i].ItemID]
		oj, okJ := itemOrder[out[j].ItemID]
		if okI && okJ && oi != oj {
			return oi < oj
		}
		return out[i].ItemID < out[j].ItemID
	})
	return out, nil
}

// Classification is read-only and holds no fork. Its ready successor must win
// the writer claim before it can reserve that fork, so two classifiers that
// choose the same fork cannot hold it against one another.
func awaitingForkClaim(work *pendingWork) bool {
	if work == nil || work.Decision.Workflow == nil {
		return false
	}
	d := work.Decision
	if d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
		return false
	}
	// advanceNode can record the classifier's repository HEAD before the
	// successor claims a fork. A recorded node base is not a fork claim.
	return classificationNode(d.Workflow.Stages[d.NodeIndex]) ||
		(work.Ready && d.NodeIndex == 1 && d.Reason == "workflow-next-node" && d.NodeStartRunID == "" && classificationNode(d.Workflow.Stages[0]))
}

// If staging invalidated a sibling while Git was reading it, retry without that
// sibling. Failures reading an untouched worktree or the target still surface.
func (l *Loop) snapshotIdleSiblings(ctx context.Context, target string, watched []string, epochs map[string]int, opening ...*Boundary) (*Boundary, error) {
	watched = unmovedLanes(watched, epochs, l.idleLaneEpochs())
	for {
		b, err := l.snapshot(ctx, []string{target}, watched, opening...)
		if err == nil {
			return b, nil
		}
		still := unmovedLanes(watched, epochs, l.idleLaneEpochs())
		if len(still) == len(watched) {
			return nil, err
		}
		watched = still
	}
}

// A sibling started after the bracket opened has its own writer and bracket.
// Ignore its status in both snapshots rather than convicting that authorized work.
func (l *Loop) closeAsyncBracket(ctx context.Context, d Decision, at time.Time, before *Boundary, result *LoopResult, watched []string, epochs map[string]int) (string, error) {
	worktree := l.lanePath(d.LaneID)
	after, err := l.snapshotIdleSiblings(ctx, worktree, watched, epochs, before)
	if err != nil {
		return "", err
	}
	now := l.idleLaneEpochs()
	for _, lane := range watched {
		epoch, seen := epochs[lane]
		if current, idle := now[lane]; idle && seen && current == epoch {
			continue
		}
		if before != nil && after != nil && before.Plain != nil && after.Plain != nil {
			laneDir := l.laneDirPath(lane)
			if canonical, err := canonicalDir(laneDir); err == nil {
				laneDir = canonical
			}
			delete(before.Plain.Trees, "lane:"+laneDir)
			delete(after.Plain.Trees, "lane:"+laneDir)
			continue
		}
		path := l.lanePath(lane)
		if canonical, err := canonicalDir(path); err == nil {
			path = canonical
		}
		for _, snapshot := range []*Boundary{before, after} {
			snapshot.Lanes = slices.DeleteFunc(snapshot.Lanes, func(p string) bool { return p == path })
			for i := range snapshot.Worktrees {
				if snapshot.Worktrees[i].Path == path {
					snapshot.Worktrees[i].Status = nil
				}
			}
		}
	}
	return l.finishRunBracket(ctx, worktree, *d.RunRequest, d.RunRequest.CorrelationID, at, before, after, result)
}

// drainingLanes answers the lanes outside offered that unfinished work still holds, in lane
// order. A document desk is not a lane of the count and is never listed; a lane whose work
// released it holds nothing.
func drainingLanes(works map[string]*pendingWork, offered []string) []DrainingLane {
	in := make(map[string]bool, len(offered))
	for _, lane := range offered {
		in[lane] = true
	}
	var out []DrainingLane
	seen := map[string]bool{}
	for _, work := range works {
		lane := work.Decision.LaneID
		if work.Done || work.LaneReleased || lane == "" || in[lane] || seen[lane] || documentDesk(lane) || lane == work.Decision.ItemID {
			continue
		}
		seen[lane] = true
		d := DrainingLane{LaneID: lane, ItemID: work.Decision.ItemID}
		if work.Decision.RunRequest != nil {
			d.RunID = work.Decision.RunRequest.RunID
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LaneID < out[j].LaneID })
	return out
}

var loopEditTrackers sync.Map

func (l *Loop) getEditTracker() *editTracker {
	if l == nil {
		return nil
	}
	if v, ok := loopEditTrackers.Load(l); ok {
		return v.(*editTracker)
	}
	t := newEditTracker()
	actual, _ := loopEditTrackers.LoadOrStore(l, t)
	return actual.(*editTracker)
}

func (l *Loop) trackRunEditRevision(runID, itemID string, editRevision int) {
	if runID == "" || itemID == "" {
		return
	}
	l.getEditTracker().Track(runID, itemID, editRevision)
}

func (l *Loop) untrackRunEditRevision(runID string) {
	if runID == "" {
		return
	}
	if v, ok := loopEditTrackers.Load(l); ok {
		v.(*editTracker).Untrack(runID)
	}
}

func (l *Loop) cancelStaleEditedRuns(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	v, ok := loopEditTrackers.Load(l)
	if !ok {
		return nil
	}
	tracker := v.(*editTracker)
	if len(tracker.Snapshot()) == 0 {
		return nil
	}
	var stale []activeRunEditState
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var rerr error
		stale, rerr = tracker.StaleRuns(r)
		return rerr
	}); err != nil {
		return err
	}
	if len(stale) == 0 {
		return nil
	}
	for _, st := range stale {
		l.reportf("loop: %s run %s stale under edit_revision (staged %d); cancelling for re-dispatch\n", st.ItemID, st.RunID, st.EditRevision)
		tracker.Untrack(st.RunID)
		l.stopActiveFixerRun(st.RunID)
		l.mu.Lock()
		if !l.active[st.RunID] && l.activeItems[st.ItemID] == st.RunID {
			delete(l.activeItems, st.ItemID)
		}
		l.mu.Unlock()
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		hasReadOnly, err := tableExists(r, "read_only_runs")
		if err != nil {
			return err
		}
		hasNodes, err := tableExists(r, "node_runs")
		if err != nil {
			return err
		}
		hasPauses, err := tableExists(r, "quota_pauses")
		if err != nil {
			return err
		}
		for _, st := range stale {
			if hasReadOnly {
				if err := run.SettleReadOnlyRun(tx, st.RunID); err != nil {
					return err
				}
			}
			if hasNodes {
				if _, err := tx.Exec(`UPDATE node_runs SET outcome='superseded' WHERE run_id=? AND outcome='running'`, st.RunID); err != nil {
					return err
				}
			}
			if hasPauses {
				if err := run.DeleteQuotaPausesForItem(tx, st.ItemID); err != nil {
					return err
				}
			}
			var state string
			err := r.QueryRow(`SELECT state FROM runs WHERE run_id=?`, st.RunID).Scan(&state)
			if err == nil && !isTerminalRunState(state) {
				if err := settleFixerRunRow(ctx, tx, st.RunID, at); err != nil {
					return err
				}
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err := appendEffect(tx, loopOrphanedKind, st.RunID, struct{}{}, at); err != nil {
				return err
			}
			var unexamined int
			if err := r.QueryRow(
				`SELECT EXISTS(
					SELECT 1 FROM events e
					WHERE e.kind=? AND e.object_type='run' AND e.object_id=?
					  AND NOT EXISTS(SELECT 1 FROM events x WHERE x.kind=? AND x.object_type='run' AND x.object_id=e.object_id)
				)`,
				dispatchStartedKind, st.RunID, examinationDoneKind,
			).Scan(&unexamined); err != nil {
				return err
			}
			if unexamined != 0 {
				if err := appendEffect(tx, examinationDoneKind, st.RunID, struct{}{}, at); err != nil {
					return err
				}
			}
			rows, err := r.Query(`SELECT lane_id FROM lanes WHERE state='leased' AND run_id=?`, st.RunID)
			if err != nil {
				return err
			}
			var leased []string
			for rows.Next() {
				var laneID string
				if err := rows.Scan(&laneID); err != nil {
					rows.Close()
					return err
				}
				leased = append(leased, laneID)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, laneID := range leased {
				if _, err := run.ReleaseLaneInTx(ctx, tx, laneID, "item "+st.ItemID+" edited in place", at); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	l.signalPassWake()
	return nil
}

// effectfulPassStep describes one effectful step in a drain pass that touches
// git, the store, or a process. Rule 5 (D-UD4) requires every such step to be
// enumerated here and covered by a fault-injection test asserting per-item
// fault isolation.
type effectfulPassStep struct {
	Name       string
	Category   string
	Phases     []string
	HoldReason string
	// AltHoldReasons are the other hold reasons this step's failures can take. The
	// record step holds stage-failed when the failing plan is a dispatch (the
	// applyReadyPlan record-failure branch), not the settle-failed default.
	AltHoldReasons []string
}

// effectfulPassSteps enumerates every effectful pass step in tools/tillr-drain/drain/.
// TestEffectfulPassStepsEnumerated fails if any pass phase in drain/*.go is
// missing from this table (or from the non-effectful phase allowlist) or lacks
// a corresponding fault-injection test row.
var effectfulPassSteps = []effectfulPassStep{
	{
		Name:     "stage",
		Category: "stage",
		Phases: []string{
			"stage_pinned_candidate",
			"restore_reopened_paused_lane",
			"stage_parallel",
			"render_staged_request",
			"stage_dispatch_inputs",
			"stage_prepare",
			"stage_lane",
			"stage_read",
			"stage_brief",
			"ensure_worktree",
			"ensure_node_worktree",
			"stage_write",
			"refuse_unlanded_commit",
			"list_worktrees",
			"reuse_worktree",
			"clear_worktree",
			"worktree_add",
			"worktree_checkout",
			"prepare_worker_process",
			"spawn_worker_process",
			"run_continuation",
			"conflict_fix",
		},
		HoldReason: ReasonStageFailed,
	},
	{
		Name:     "pin",
		Category: "pin",
		Phases: []string{
			"pin_candidate_head",
		},
		HoldReason: ReasonSettleFailed,
	},
	{
		Name:     "preserve",
		Category: "preserve",
		Phases: []string{
			"workflow_release",
		},
		HoldReason: ReasonSettleFailed,
	},
	{
		Name:       "retry_item_fault_admissions",
		Category:   "record",
		Phases:     []string{"retry_item_fault_admissions"},
		HoldReason: ReasonInfrastructureRepeat,
	},
	{
		Name:     "record",
		Category: "record",
		Phases: []string{
			"apply_plans",
			"write_holds",
			"reconcile_ready_step_holds",
			"settle_terminal",
			"settle_parallel",
			"resolve_proved_fixers",
			"record_settlement_spend",
			"settle",
			"check_unsettled_examination",
			"record_staged_node",
			"boundary",
			"verify_pre_gate",
			"post_gate",
			"pre_land",
			"post_land",
			"record_resumed_build",
		},
		HoldReason:     ReasonSettleFailed,
		AltHoldReasons: []string{ReasonStageFailed},
	},
	{
		Name:     "start_gate",
		Category: "start_gate",
		Phases: []string{
			"candidate_gate",
		},
		HoldReason: StopGateHarnessError,
	},
	{
		Name:     "land",
		Category: "land",
		Phases: []string{
			"land",
		},
		HoldReason: ReasonLandHarnessError,
	},
	{
		Name:     "clean_up",
		Category: "clean_up",
		Phases: []string{
			"release_candidate",
			"lane_cleanup",
			"release_examination",
			"collect_worktrees",
			"end_terminal_runs",
			"clear_item_faults",
			"release_recovered_infrastructure_repeat",
			"cancel_stale_edited_runs",
			"recover_cleared_settle_faults",
			"signal_gc_collect",
		},
		HoldReason: ReasonSettleFailed,
	},
}

// passItemBelowCutoff reports whether a planner row is held behind the milestone cutoff. It
// is the planner's admission (cutoffadmission.Decide) applied to rows already in hand, so the
// observer can classify that snapshot without opening another long state.db read
// transaction. Membership here is the roadmap heading the cutoff names, as check-in keeps it.
func passItemBelowCutoff(cutoff *heavy.MilestoneCutoff, row itemRow) bool {
	member := cutoff != nil && cutoff.Kind == "milestone" && cutoff.Milestone != "" && row.RoadmapMilestone == cutoff.Milestone
	return milestoneCutoffHoldFor(cutoff, row, member) != ""
}

// observeCutoffStalled records whether the drain is stalled above an active milestone cutoff:
// stuck holds remain above it while nothing runs or is ready anywhere in the loop. A running or
// ready item below the cutoff keeps the condition clear. It classifies the same plans
// the why summary does (cutoffsplit.Classify over the planner's membership), so the alert and
// the summary agree.
func (l *Loop) observeCutoffStalled(ctx context.Context, plans []plannedApplication, at time.Time) error {
	if l.cfg.Store == "" {
		return nil
	}
	var above cutoffsplit.AboveCounts
	var below cutoffsplit.BelowCounts
	cutoff := ""
	// loopRunning and loopReady count the whole loop, items on both sides of the cutoff, the
	// way tillr-drain why counts summary.running and summary.could_run. A stall needs both at 0.
	var loopRunning, loopReady int
	var snapshot *plannedCutoffSnapshot
	if len(plans) > 0 {
		snapshot = plans[0].cutoffSnapshot
		for _, p := range plans[1:] {
			if p.cutoffSnapshot != snapshot {
				snapshot = nil
				break
			}
		}
	}
	if snapshot != nil {
		if snapshot.active {
			cutoff = snapshot.target
		}
		for _, p := range plans {
			d := p.decision
			if !p.dispatchDeclined {
				switch {
				case d.From == "running":
					loopRunning++
				case d.Action != ActionHold:
					loopReady++
				}
			}
			cutoffsplit.Add(&above, &below, d.ItemID,
				cutoffsplit.Classify(snapshot.below[d.ItemID], d.Action == ActionHold, d.Reason, d.From == "running", p.dispatchDeclined))
		}
	} else {
		// Direct fixtures without a planner-produced snapshot retain the old complete read.
		// The live pass always supplies the already-loaded cutoff membership and declines.
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return err
		}
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			var rm heavy.CutoffState
			if err := heavy.ReadCutoffFromReader(r, &rm); err != nil {
				return err
			}
			membership, active, err := BelowMilestoneCutoffIDs(r)
			if err != nil || !active {
				return err
			}
			cutoff = rm.Cutoff.Target
			ids := make([]string, 0, len(plans))
			for _, p := range plans {
				ids = append(ids, p.decision.ItemID)
			}
			declines, err := readDispatchDeclinesForItems(r, ids)
			if err != nil {
				return err
			}
			for _, p := range plans {
				d := p.decision
				runID := ""
				if d.RunRequest != nil {
					runID = d.RunRequest.RunID
				}
				declined, err := declines[d.ItemID].AppliesTo(r, d.Action, d.DecisionID, d.LaneID, runID)
				if err != nil {
					return err
				}
				if !declined {
					switch {
					case d.From == "running":
						loopRunning++
					case d.Action != ActionHold:
						loopReady++
					}
				}
				cutoffsplit.Add(&above, &below, d.ItemID,
					cutoffsplit.Classify(membership[d.ItemID], d.Action == ActionHold, d.Reason, d.From == "running", declined))
			}
			return nil
		})
		s.Close()
		if err != nil {
			return err
		}
	}
	fact := storelog.CutoffStalledFact{
		Cutoff:       cutoff,
		Running:      above.Running,
		Ready:        above.Ready,
		StuckHeld:    above.StuckHeld,
		Blocked:      above.Blocked,
		BelowHeld:    below.Held,
		LoopRunning:  loopRunning,
		LoopReady:    loopReady,
		StuckHeldIDs: above.TopStuck(5),
	}
	stalled := cutoff != "" && above.StuckHeld > 0 && loopRunning == 0 && loopReady == 0
	_, err := storelog.RecordCutoffStalled(ctx, l.cfg.Store, l.currentSessionID(), stalled, fact, at)
	return err
}

func (l *Loop) observeSlotIdle(ctx context.Context, plans []plannedApplication, at time.Time) error {
	if l.cfg.Store == "" {
		return nil
	}
	lanes := l.lanes()
	if ordinaryLaneCount(lanes) <= 0 {
		return nil
	}
	limit := l.effectiveOrdinaryLaneLimit(lanes)
	db, err := store.OpenRead(ctx, l.cfg.Store, l.sessionOptions...)
	if err != nil {
		return err
	}
	var (
		works       map[string]*pendingWork
		byRun       map[string]*pendingWork
		expressByID map[string]bool
		active      map[string]string
	)
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		works, byRun, rerr = readPendingHistory(r)
		if rerr != nil {
			return rerr
		}
		expressByID, rerr = readExpressByID(r)
		if rerr != nil {
			return rerr
		}
		active, rerr = collectActiveOrdinaryAgents(r, at, works, byRun, expressByID)
		return rerr
	})
	db.Close()
	if err != nil {
		return err
	}
	activeSlots := len(active)
	freeSlots := max(0, limit-activeSlots)
	var readyItems, reasons []string
	seenReason := map[string]bool{}
	for _, p := range plans {
		d := p.decision
		if d.Action != ActionHold || d.Position != "queued" || expressByID[d.ItemID] || p.outsideDispatchScope || p.dispatchDeclined || !holdrules.WaitsForWorkerSlot(d.Reason) {
			continue
		}
		if d.Reason == ReasonNoLane && d.BlockConflict != nil {
			lane := d.LaneID
			if lane == "" && l.cfg.ItemWorktrees {
				lane = d.ItemID
			}
			// A conflict answer can be allowed to run but still be pinned to a
			// refused checkout. An additional worker cannot make that lane usable.
			l.laneMu.Lock()
			c := l.laneConditions[lane]
			dirty := c != nil && c.out && c.reason == ReasonLaneUncommittedWork
			l.laneMu.Unlock()
			if dirty {
				continue
			}
		}
		readyItems = append(readyItems, d.ItemID)
		if d.Reason != "" && !seenReason[d.Reason] {
			seenReason[d.Reason] = true
			reasons = append(reasons, d.Reason)
		}
	}
	sort.Strings(readyItems)
	sort.Strings(reasons)
	minLanes := l.hostPressureMinLanes()
	idle := (freeSlots > 0 || (minLanes > 0 && activeSlots < minLanes)) && len(readyItems) > 0
	_, err = l.recordSlotIdle(ctx, idle, SlotIdleFact{
		FreeSlots:     freeSlots,
		ActiveSlots:   activeSlots,
		ActiveWorkers: activeSlots,
		MinLanes:      minLanes,
		SlotLimit:     limit,
		ReadyCount:    len(readyItems),
		ReadyItems:    readyItems,
		Reasons:       reasons,
		WaitingOnDisk: idle && activeSlots > 0 && slotIdleDiskWait(reasons),
	}, at)
	return err
}

func slotIdleDiskWait(reasons []string) bool {
	diskBound := false
	for _, reason := range reasons {
		switch reason {
		case ReasonWorktreeBound:
			diskBound = true
		case ReasonBackendWindow, ReasonIntakeSourcePaused:
		default:
			if source, ok := strings.CutPrefix(reason, ReasonIntakeSourcePaused+": "); !ok || source == "" {
				return false
			}
		}
	}
	return diskBound
}

// pruneLoopState bounds the loop's in-memory maps after each pass: stopped-run marks for
// runs no longer active go, and the re-derivable caches are capped.
func (l *Loop) pruneLoopState() {
	l.mu.Lock()
	defer l.mu.Unlock()
	loopmem.Prune(l.stoppedRuns, func(id string) bool { return l.active[id] })
	loopmem.Cap(l.staleBaseChecked, loopStateCacheCap)
	loopmem.Cap(l.infraLines, loopStateCacheCap)
}

// loopStateCacheCap is the most entries a re-derivable loop cache keeps between passes.
const loopStateCacheCap = 4096
