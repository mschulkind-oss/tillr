package planner

import (
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
)

func policyHasBackend(pol *policy.Policy, backend string) bool {
	if pol == nil {
		return false
	}
	_, ok := pol.Backends[backend]
	return ok
}

// RefreshRestartRequestForBackend rebuilds a restarted run's request from
// policy for targetBackend. When targetBackend differs from prev.Backend (or
// its route changed), session-resume flags are dropped so the new backend
// starts a fresh session while keeping the lane's worktree and candidate.
func RefreshRestartRequestForBackend(pol *policy.Policy, d Decision, prev *run.Request, targetBackend string) (*run.Request, bool) {
	if pol == nil || prev == nil || targetBackend == "" || !policyHasBackend(pol, targetBackend) {
		return nil, false
	}
	fresh := pol.Request(prev.ItemID, prev.LaneID, prev.RunID, targetBackend)
	fresh.ReadOnlyGroup = prev.ReadOnlyGroup
	if prev.WorkingDir != "" {
		fresh.WorkingDir = prev.WorkingDir
	}
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		stage := d.Workflow.Stages[d.NodeIndex]
		fresh.NodeID = stage.ID
		ms := ResolveStageTimeoutMS(d.WithItemTimeout(stage), fresh.TimeoutMS, prev.TimeoutMS)
		fresh.ApplyTimeoutMS(ms)
	} else if prev.NodeID != "" {
		fresh.NodeID = prev.NodeID
	}
	fresh.ScratchEnv = prev.ScratchEnv
	if fresh.Backend == prev.Backend && fresh.Route() == prev.Route() {
		fresh.Command = prev.Command
		fresh.Resume = prev.Resume
		fresh.SessionTurn = prev.SessionTurn
		fresh.ResumePrompt = prev.ResumePrompt
		fresh.FreshSession = prev.FreshSession
	}
	if d.Workflow != nil {
		StampDecisionRequest(d, fresh)
	} else {
		fresh.Seat = prev.Seat
		fresh.Workflow = prev.Workflow
		fresh.Node = prev.Node
		if fresh.Backend != "command" && fresh.TimeoutMS <= 0 {
			if prev.TimeoutMS > 0 {
				fresh.ApplyTimeoutMS(prev.TimeoutMS)
			} else {
				fresh.ApplyTimeoutMS(DefaultNodeTimeoutMS)
			}
		}
	}
	return fresh, true
}
