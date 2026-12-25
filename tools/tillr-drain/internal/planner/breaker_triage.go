package planner

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const BreakerTriageKind = "drain.breaker-triage"
const BreakerTriageNode = "breaker-triage"

func init() {
	if err := event.Register(BreakerTriageKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// BreakerTriage records the one diagnosis across retry and amendment generations.
type BreakerTriage struct {
	RunID       string            `json:"run_id"`
	Attempt     int               `json:"attempt"`
	Disposition runrecovery.State `json:"disposition"`
	Diagnosis   string            `json:"diagnosis"`
}

func readBreakerTriages(r *store.Reader) (map[string]BreakerTriage, error) {
	rows, err := r.Query(`SELECT object_id, payload FROM events WHERE kind = ? ORDER BY seq`, BreakerTriageKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]BreakerTriage{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var t BreakerTriage
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}

func (p *Planner) BreakerRetryBrief(id string) string {
	t := p.breakerTriages[id]
	if t.Disposition == runrecovery.StateRetryWithBrief && t.Attempt+1 == p.nextAttempt(id) {
		return t.Diagnosis
	}
	return ""
}

// MechanicResetSince reports whether a mechanic retry_with_brief settled after the attempt
// that produced a worker session. That session predates the diagnosis and its worktree
// was reset to base, so it must not be resumed. A session with an unknown attempt (0)
// counts as pre-mechanic: a fresh session is the safe answer when provenance is missing.
func (p *Planner) MechanicResetSince(id string, attempt int) bool {
	t, ok := p.breakerTriages[id]
	return ok && t.Disposition == runrecovery.StateRetryWithBrief && attempt <= t.Attempt
}

func (p *Planner) BreakerTriageDecision(row ItemRow, reason string, mayAmend bool) Decision {
	d := p.BreakerHoldDecision(row.ItemID, reason)
	if d.Action == "" {
		return d
	}
	d.Attempt = p.nextAttempt(row.ItemID)
	d.From = "held"
	d.SupersedesRunID = p.LatestFinished[row.ItemID]
	if d.SupersedesRunID == "" {
		d.SupersedesRunID = p.Latest[row.ItemID]
	}
	triage, used := p.breakerTriages[row.ItemID]
	completed := 0
	if used {
		completed++
	}
	var backends []string
	if p.Policy != nil {
		backends = p.Policy.SeatList(item.SeatMechanic)
	}
	routed, err := runrecovery.Step(context.Background(), runrecovery.StateRetryBreakerHeld, runrecovery.EventTriageBreaker,
		runrecovery.TriageBreakerInput{CompletedTriages: completed, MechanicAvailable: len(backends) > 0}, runrecovery.DefaultHandlers{})
	if err != nil {
		p.runRecoveryErr = fmt.Errorf("planning %s: triage breaker: %w", row.ItemID, err)
		return Decision{ItemID: row.ItemID}
	}
	if routed.To == runrecovery.StateEscalateWhale {
		if used {
			d.Reason += "; mechanic diagnosis: " + triage.Diagnosis
		}
		identifyDecision(&d)
		return d
	}
	if p.heldBehindMilestoneCutoff(row) != "" || (p.Tick.MaxDispatches != nil && p.Dispatched >= *p.Tick.MaxDispatches) {
		return d
	}
	backend, _, ok := policy.ResolveStepBackend(p.Policy, row.ItemID, item.SeatMechanic, backends[0], p.Shut)
	if !ok || !p.Policy.SeatMayStart(row.ItemID, item.SeatMechanic, backend, p.Shut) {
		return d
	}
	if reason, deferred := p.exclusiveStartHold(row.ItemID, row.Exclusive); reason != "" {
		d.Reason, d.DeferredBy = reason, deferred
		return d
	}
	runID := drainmodel.AttemptRunID(row.ItemID, d.Attempt)
	if !p.agentSlotOpenFor(row.Express, true, false, runID, backend, item.SeatMechanic, WorkClaim{ItemID: row.ItemID, Keys: WorkKeysOf("", row.ItemID, true)}) {
		d.Reason, d.DeferredBy, d.CapHold = p.capHoldReason(), p.agentSlotDeferredBy(true), p.lastCapHold
		return d
	}
	if reached, mover := p.worktreeBoundReached(row.ItemID); reached {
		d.Reason, d.DeferredBy = drainmodel.ReasonWorktreeBound, mover
		return d
	}
	lane, ok := p.freeLaneForItem(row.ItemID, row.Express)
	if !ok {
		d.Reason = drainmodel.ReasonNoLane
		return d
	}
	p.assignLane(lane)
	p.claimAgentSlotFor(row.Express, true, false, lane, runID, backend, item.SeatMechanic, WorkClaim{ItemID: row.ItemID, Keys: WorkKeysOf("", row.ItemID, true)})
	p.recordPlannedStart(row.ItemID, row.Exclusive, runID)
	d.Action, d.From, d.To = drainmodel.ActionDispatch, "queued", "running"
	d.LaneID, d.Seat, d.SelectSeat = lane, item.SeatMechanic, true
	d.BreakerTriage, d.BreakerMayAmend = true, mayAmend
	d.RunRequest = p.request(row.ItemID, lane, backend)
	d.RunRequest.Node = BreakerTriageNode
	stage := workflow.WorkflowStage{ID: BreakerTriageNode, Ending: string(workflow.EndingMechanic)}
	d.RunRequest.EndingContract, err = workflow.EndingContractJSON(&stage)
	if err != nil {
		p.runRecoveryErr = err
		return Decision{ItemID: row.ItemID}
	}
	StampDecisionRequest(d, d.RunRequest)
	identifyDecision(&d)
	return d
}
