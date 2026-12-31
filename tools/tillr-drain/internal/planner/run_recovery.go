package planner

import (
	"context"
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
)

var runRecoveryStepOverride func(context.Context, runrecovery.State, runrecovery.Event, any, runrecovery.Handlers) (runrecovery.TransitionResult, error)

type runRecoveryDisposition struct {
	action      string
	reason      string
	route       string
	nextBackend string
}

func routeRunRecovery(event runrecovery.Event, input any) (runRecoveryDisposition, error) {
	var res runrecovery.TransitionResult
	var err error
	ctx := context.Background()
	if runRecoveryStepOverride != nil {
		res, err = runRecoveryStepOverride(ctx, runrecovery.StateRunEnded, event, input, runrecovery.DefaultHandlers{})
	} else {
		switch event {
		case runrecovery.EventEvaluateBreaker:
			res, err = runrecovery.Step(ctx, runrecovery.StateRunEnded, runrecovery.EventEvaluateBreaker, input, runrecovery.DefaultHandlers{})
		case runrecovery.EventEvaluateRun:
			res, err = runrecovery.Step(ctx, runrecovery.StateRunEnded, runrecovery.EventEvaluateRun, input, runrecovery.DefaultHandlers{})
		case runrecovery.EventEvaluateRepeating:
			res, err = runrecovery.Step(ctx, runrecovery.StateRunEnded, runrecovery.EventEvaluateRepeating, input, runrecovery.DefaultHandlers{})
		case runrecovery.EventSettleEvidence:
			res, err = runrecovery.Step(ctx, runrecovery.StateEvidenceRerunning, runrecovery.EventSettleEvidence, input, runrecovery.DefaultHandlers{})
		default:
			res, err = runrecovery.Step(ctx, runrecovery.StateRunEnded, event, input, runrecovery.DefaultHandlers{})
		}
	}
	if err != nil {
		return runRecoveryDisposition{}, fmt.Errorf("run-recovery %s: %w", event, err)
	}
	hold := func() string { return drainmodel.ActionHold }
	unexpected := func() string { return "" }
	action, err := runrecovery.MatchState(res.To,
		unexpected, // run_ended: evaluation must leave the input state
		hold,       // retry_breaker_held
		unexpected, // mechanic_triaging
		hold,       // evidence_rerunning
		unexpected, // close_obsolete
		unexpected, // retry_with_brief
		unexpected, // amend_or_split
		unexpected, // file_defect_and_wait
		unexpected, // escalate_whale
		hold,       // run_link_missing_held
		hold,       // run_unjudged_held
		hold,       // repeating_call_held
		unexpected, // investigating
		unexpected, // breaker_repair_awaiting
		unexpected, // breaker_retry_exhausted
		func() string { return runhistory.RepeatActionFreshAttempt }, // fresh_attempt
		func() string { return drainmodel.ActionRetry },              // generation_cleared
		unexpected, // admission_exhausted
	)
	if err != nil {
		return runRecoveryDisposition{}, fmt.Errorf("run-recovery %s: %w", event, err)
	}
	if action == "" {
		return runRecoveryDisposition{}, fmt.Errorf("run-recovery %s: unexpected disposition state %q", event, res.To)
	}
	var d runRecoveryDisposition
	switch out := res.Output.(type) {
	case runrecovery.EvaluateBreakerOutput:
		d.action, d.reason = out.Action, out.Reason
	case runrecovery.EvaluateRunOutput:
		d.action, d.reason = out.Action, out.Reason
	case runrecovery.EvaluateRepeatingOutput:
		d.action, d.reason = out.Action, out.Reason
	case runrecovery.SettleRepeatingOutput:
		d.action, d.reason, d.route, d.nextBackend = out.Action, out.Reason, out.Route, out.NextBackend
	case runrecovery.SettleEvidenceOutput:
		d.action, d.reason = out.Action, out.Reason
	default:
		return runRecoveryDisposition{}, fmt.Errorf("run-recovery %s returned output type %T", event, res.Output)
	}
	if d.action != action {
		return runRecoveryDisposition{}, fmt.Errorf("run-recovery %s returned action %q for state %q, want %q", event, d.action, res.To, action)
	}
	if d.action == drainmodel.ActionHold && d.reason == "" {
		return runRecoveryDisposition{}, fmt.Errorf("run-recovery %s returned a hold without a reason", event)
	}
	return d, nil
}

// runRecoveryDecision is the planner adapter. On a router error it returns no
// action, so callers cannot accidentally convert the error into another hold.
func runRecoveryDecision(itemID string, event runrecovery.Event, input any) (Decision, error) {
	disposition, err := routeRunRecovery(event, input)
	if err != nil {
		return Decision{ItemID: itemID}, err
	}
	decision := Decision{ItemID: itemID, Reason: disposition.reason}
	if disposition.action == drainmodel.ActionHold {
		decision.Action = drainmodel.ActionHold
	}
	return decision, nil
}

func (p *planner) routeRunRecovery(itemID string, event runrecovery.Event, input any) (runRecoveryDisposition, bool) {
	disposition, err := routeRunRecovery(event, input)
	if err != nil {
		if p.runRecoveryErr == nil {
			p.runRecoveryErr = fmt.Errorf("planning %s: %w", itemID, err)
		}
		return runRecoveryDisposition{}, false
	}
	return disposition, true
}

func (p *planner) runRecoveryReason(itemID string, input runrecovery.EvaluateRunInput) string {
	disposition, ok := p.routeRunRecovery(itemID, runrecovery.EventEvaluateRun, input)
	if !ok {
		return ""
	}
	if disposition.action == drainmodel.ActionHold || (input.Interrupted && disposition.reason != "" && disposition.action == drainmodel.ActionRetry) {
		return disposition.reason
	}
	if p.runRecoveryErr == nil {
		p.runRecoveryErr = fmt.Errorf("planning %s: run-recovery evaluate_run returned action %q", itemID, disposition.action)
	}
	return ""
}

// BreakerHoldDecision routes every breaker hold, including auxiliary workflow
// ceilings, through the generated run-recovery owner.
func (p *Planner) BreakerHoldDecision(itemID, reason string) Decision {
	decision, ok := p.holdFromRunRecovery(itemID, runrecovery.EventEvaluateBreaker, runrecovery.EvaluateBreakerInput{
		BreakerTripped: true,
		BreakerReason:  reason,
	})
	if !ok {
		return Decision{ItemID: itemID}
	}
	generation := p.circuitBreakers[itemID].Reset
	decision.BreakerGeneration = &generation
	return decision
}

func (p *planner) holdFromRunRecovery(itemID string, event runrecovery.Event, input any) (Decision, bool) {
	decision, err := runRecoveryDecision(itemID, event, input)
	if err != nil {
		if p.runRecoveryErr == nil {
			p.runRecoveryErr = fmt.Errorf("planning %s: %w", itemID, err)
		}
		return Decision{ItemID: itemID}, false
	}
	if decision.Action != drainmodel.ActionHold {
		if p.runRecoveryErr == nil {
			p.runRecoveryErr = fmt.Errorf("planning %s: run-recovery %s did not select a hold", itemID, event)
		}
		return Decision{ItemID: itemID}, false
	}
	return decision, true
}

// A newer attempt consumes the grant; it must not authorize recovery of that attempt.
func (p *planner) hasRecoveryGrant(itemID string) bool {
	grant, ok := p.recoveryGrants[itemID]
	if !ok || grant.RunID == "" {
		return false
	}
	if grant.RunID == p.Latest[itemID] {
		return true
	}
	// Recovery faults record LatestFinished when a post-gate reader or excluded judge
	// finished after the writer attempt in Latest. LatestFinished is set only when the
	// newest run of any kind is terminal, so any newer run clears this match.
	return p.LatestFinished[itemID] != "" && grant.RunID == p.LatestFinished[itemID]
}
