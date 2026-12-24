package planner

import (
	"context"
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
)

var runRecoveryStep = runrecovery.Step

type runRecoveryDisposition struct {
	state       runrecovery.State
	action      string
	reason      string
	route       string
	nextBackend string
}

func routeRunRecovery(event runrecovery.Event, input any) (runRecoveryDisposition, error) {
	res, err := runRecoveryStep(context.Background(), runrecovery.StateRunEnded, event, input, runrecovery.DefaultHandlers{})
	if err != nil {
		return runRecoveryDisposition{}, fmt.Errorf("run-recovery %s: %w", event, err)
	}
	d := runRecoveryDisposition{state: res.To}
	switch out := res.Output.(type) {
	case runrecovery.EvaluateBreakerOutput:
		d.action, d.reason = out.Action, out.Reason
	case runrecovery.EvaluateRunOutput:
		d.action, d.reason = out.Action, out.Reason
	case runrecovery.EvaluateRepeatingOutput:
		d.action, d.reason = out.Action, out.Reason
	case runrecovery.SettleRepeatingOutput:
		d.action, d.reason, d.route, d.nextBackend = out.Action, out.Reason, out.Route, out.NextBackend
	default:
		return runRecoveryDisposition{}, fmt.Errorf("run-recovery %s returned output type %T", event, res.Output)
	}
	if d.action == "" {
		return runRecoveryDisposition{}, fmt.Errorf("run-recovery %s returned an empty action", event)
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
