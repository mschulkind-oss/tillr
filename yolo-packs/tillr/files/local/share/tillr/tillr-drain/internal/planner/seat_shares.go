package planner

import (
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/stager"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func CommandStage(d Decision) bool {
	return d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && (d.Workflow.Stages[d.NodeIndex].Kind == "command" || d.Workflow.Stages[d.NodeIndex].Kind == "join")
}

func StampDecisionRequest(d Decision, req *run.Request) {
	if req == nil {
		return
	}
	if d.Attempt > 0 {
		req.Attempt = d.Attempt
	}
	if d.PostLandingAttempt > 0 {
		req.PostLandingAttempt = d.PostLandingAttempt
	}
	if wf := d.WorkflowRef(); wf != "" {
		req.Workflow = wf
	}
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		stage := d.Workflow.Stages[d.NodeIndex]
		if stage.Kind == "command" || stage.Kind == "join" {
			req.Seat = ""
		} else {
			if d.Seat != "" {
				req.Seat = d.Seat
			} else {
				req.Seat = stage.Seat
			}
			req.MaxTurns = ResolveStageMaxTurns(stage, req.MaxTurns)
			if req.TimeoutMS <= 0 {
				req.ApplyTimeoutMS(ResolveStageTimeoutMS(d.WithItemTimeout(stage), 0, DefaultNodeTimeoutMS))
			}
		}
		if workflow.HasConcurrentWriter(d.Workflow, stage.ID) {
			req.WorkingDir = "nodes/" + drainmodel.NodeKey(stage.ID) + "/worktree"
		} else if strings.HasPrefix(req.WorkingDir, "nodes/") {
			req.WorkingDir = stager.WorktreeDir
		}
		req.NodeID = stage.ID
		req.Node = stage.ID
		if stage.Kind == "agent" && stage.Ending != "" {
			contract, err := workflow.EndingContractJSON(&stage)
			if err != nil {
				panic(err)
			}
			req.EndingContract = contract
		}
		return
	}
	if d.Seat != "" {
		req.Seat = d.Seat
		if d.Seat == "classify" {
			req.MaxTurns = ResolveStageMaxTurns(workflow.WorkflowStage{Seat: "classify"}, req.MaxTurns)
		}
	}
	if req.Backend != "command" && req.TimeoutMS <= 0 {
		req.ApplyTimeoutMS(DefaultNodeTimeoutMS)
	}
	if d.Workflow == nil && req.Node == "" {
		req.Node = "worker"
	}
}

func UsesSeatShares(p *policy.Policy, d Decision) bool {
	return p.UsesSeatShares(d.ItemID, d.Seat, d.SelectSeat, d.WorkflowRestart)
}

// SelectSeatDispatch makes and journals the choice inside the claim transaction.
// Planning remains a read-only capacity preview. Choose before checking availability;
// a closed draw keeps its backend without creating a dispatch.
func SelectSeatDispatch(tx *store.Tx, d *Decision, p *policy.Policy, shut map[string]bool, at time.Time) (bool, error) {
	if p == nil || d.RunRequest == nil || (d.Action != drainmodel.ActionDispatch && d.Action != drainmodel.ActionRetry) {
		return true, nil
	}
	if CommandStage(*d) {
		return true, nil
	}
	if d.WorkflowRestart {
		// A parallel group's primary may already be finished. Check each
		// unfinished retained request independently at the atomic claim too.
		rec, err := runhistory.TerminalRecord(tx.Reader(), d.RunRequest.RunID)
		if err != nil {
			return false, err
		}
		if rec != nil {
			return true, nil
		}
		if !UsesSeatShares(p, *d) {
			return !shut[d.RunRequest.Backend], nil
		}
	}
	if !UsesSeatShares(p, *d) {
		return true, nil
	}
	old := d.RunRequest
	chosen, err := policy.ChooseSeatBackend(tx, p, old.RunID, d.Seat, shut)
	if err != nil {
		return false, err
	}
	request := p.Request(d.ItemID, d.LaneID, old.RunID, chosen)
	// Keep node, continuation, timeout, and correlation metadata while replacing
	// the backend-derived adapter command and model fields.
	copy := *old
	copy.Backend, copy.Command, copy.WorkingDir = request.Backend, request.Command, request.WorkingDir
	if request.MaxTurns > 0 {
		copy.MaxTurns = request.MaxTurns
	}
	if old.WorkingDir == stager.PlainDir {
		copy.WorkingDir = stager.PlainDir
	}
	ms := request.TimeoutMS
	if d.Workflow != nil {
		ms = ResolveStageTimeoutMS(d.WithItemTimeout(d.Workflow.Stages[d.NodeIndex]), ms, old.TimeoutMS)
	} else if ms <= 0 && old.TimeoutMS > 0 {
		ms = old.TimeoutMS
	}
	copy.ApplyTimeoutMS(ms)
	StampDecisionRequest(*d, &copy)
	d.RunRequest = &copy
	if d.Designer != nil {
		adapter := ""
		if d.Designer.Backend != "" {
			var err error
			adapter, err = policy.ResolveAdapterPath(p.Root, p.Backends[d.Designer.Backend].Adapter)
			if err != nil {
				return false, drainmodel.Usagef("%v", err)
			}
		}
		var holdReason string
		d.DesignerSessionID, d.DesignerReason, holdReason = desk.ChooseDesignerChecked(d.Designer, d.RunRequest, at, adapter)
		if holdReason != "" {
			return false, drainmodel.Usagef("%s", holdReason)
		}
	}
	if _, err := tx.Exec(`DELETE FROM seat_waiting_choices WHERE run_id=?`, old.RunID); err != nil {
		return false, err
	}
	if d.BackendMove != nil {
		move := *d.BackendMove
		move.ToBackend = chosen
		if move.RunID == "" {
			move.RunID = old.RunID
		}
		if move.NodeID == "" {
			move.NodeID = copy.NodeID
		}
		if move.FromBackend == move.ToBackend {
			d.BackendMove = nil
		} else {
			if err := policy.RecordBackendMoveTx(tx, move, at); err != nil {
				return false, err
			}
			d.BackendMove = nil
		}
	}
	return true, RecordSeatDispatch(tx, *d)
}

func RecordSeatDispatch(tx *store.Tx, d Decision) error {
	if d.Seat == "" || d.RunRequest == nil || d.RunRequest.Backend == "" || CommandStage(d) {
		return nil
	}
	return policy.RecordSeatDispatchRow(tx, d.RunRequest.RunID, d.Seat, d.RunRequest.Backend)
}
