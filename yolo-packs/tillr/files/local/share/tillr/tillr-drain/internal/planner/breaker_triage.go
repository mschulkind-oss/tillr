package planner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const BreakerTriageKind = "drain.breaker-triage"

// BreakerTriageInvalidKind records a mechanic run that ended without a valid verdict. It
// spends none of the item's mechanic allowance (D-MC12).
const BreakerTriageInvalidKind = "drain.breaker-triage-invalid"
const BreakerTriageNode = "breaker-triage"

// MaxInfraInvalidEndings is the number of mechanic endings without a verdict after which an
// item's mechanic is never re-armed (D-MC12).
const MaxInfraInvalidEndings = 3

// legacyNoVerdictPrefix opens the generated diagnosis that older drains wrote, as a spent
// drain.breaker-triage, for a mechanic run that ended without a valid verdict.
const legacyNoVerdictPrefix = "mechanic ended without a valid verdict ("

func init() {
	if err := event.Register(BreakerTriageKind, drainmodel.Utility); err != nil {
		panic(err)
	}
	if err := event.Register(BreakerTriageInvalidKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// BreakerTriage records the one valid diagnosis across retry and amendment generations.
type BreakerTriage struct {
	Retry       *BreakerRetry     `json:"retry,omitempty"`
	RunID       string            `json:"run_id"`
	Attempt     int               `json:"attempt"`
	Disposition runrecovery.State `json:"disposition"`
	Diagnosis   string            `json:"diagnosis"`
	EventSeq    int64             `json:"-"`
	EventAtMS   int64             `json:"-"`
}

// MechanicEnvironment is what could make the same mechanic run end differently: the running
// drain binary, the backend chosen for the run, and a hash of that backend's policy entry. An
// empty Digest is unknown, and an unknown digest never counts as a change.
type MechanicEnvironment struct {
	Digest     string `json:"digest,omitempty"`
	Backend    string `json:"backend,omitempty"`
	PolicyHash string `json:"policy_hash,omitempty"`
}

// BreakerTriageInvalid is the drain.breaker-triage-invalid payload: one run, once.
type BreakerTriageInvalid struct {
	RunID       string              `json:"run_id"`
	Attempt     int                 `json:"attempt"`
	Reason      string              `json:"reason"`
	Environment MechanicEnvironment `json:"environment"`
}

// BreakerInvalid is one infra-invalid ending of an item's mechanic. A legacy ending carries no
// recorded environment.
type BreakerInvalid struct {
	RunID       string
	Environment MechanicEnvironment
}

// isLegacyNoVerdict reports whether a drain.breaker-triage event is the generated no-verdict
// diagnosis of an older drain. Such an event is an infra-invalid ending, not a spent verdict.
func isLegacyNoVerdict(t BreakerTriage) bool {
	if t.Disposition != runrecovery.StateEscalateWhale || !strings.HasPrefix(t.Diagnosis, legacyNoVerdictPrefix) {
		return false
	}
	rest, ok := strings.CutSuffix(strings.TrimPrefix(t.Diagnosis, legacyNoVerdictPrefix), ")")
	return ok && !strings.ContainsAny(rest, "()")
}

// ReadBreakerLedger reads each item's mechanic history: its valid triage (the one that spends
// the allowance) and its infra-invalid endings, in event order.
func ReadBreakerLedger(r *store.Reader) (map[string]BreakerTriage, map[string][]BreakerInvalid, error) {
	rows, err := r.Query(`SELECT seq, ts, kind, object_id, payload FROM events WHERE kind IN (?, ?) ORDER BY seq`, BreakerTriageKind, BreakerTriageInvalidKind)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	valid := map[string]BreakerTriage{}
	invalid := map[string][]BreakerInvalid{}
	if err := scanBreakerLedgerRows(rows, valid, invalid); err != nil {
		return nil, nil, err
	}
	return valid, invalid, nil
}

// ReadBreakerLedgerForItems reads mechanic history scoped to itemIDs via events_by_object.
func ReadBreakerLedgerForItems(r *store.Reader, itemIDs []string) (map[string]BreakerTriage, map[string][]BreakerInvalid, error) {
	valid := map[string]BreakerTriage{}
	invalid := map[string][]BreakerInvalid{}
	if len(itemIDs) == 0 {
		return valid, invalid, nil
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := min(start+chunk, len(itemIDs))
		batch := itemIDs[start:end]
		args := make([]any, 0, len(batch)+2)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, BreakerTriageKind, BreakerTriageInvalidKind)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT seq, ts, kind, object_id, payload FROM events WHERE object_id IN (`+placeholders+`) AND kind IN (?, ?) ORDER BY seq`, args...)
		if err != nil {
			return nil, nil, err
		}
		err = scanBreakerLedgerRows(rows, valid, invalid)
		rows.Close()
		if err != nil {
			return nil, nil, err
		}
	}
	return valid, invalid, nil
}

func scanBreakerLedgerRows(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}, valid map[string]BreakerTriage, invalid map[string][]BreakerInvalid) error {
	for rows.Next() {
		var seq int64
		var atRaw any
		var kind, id, raw string
		if err := rows.Scan(&seq, &atRaw, &kind, &id, &raw); err != nil {
			return err
		}
		if kind == BreakerTriageInvalidKind {
			var t BreakerTriageInvalid
			if err := json.Unmarshal([]byte(raw), &t); err != nil {
				return err
			}
			invalid[id] = append(invalid[id], BreakerInvalid{RunID: t.RunID, Environment: t.Environment})
			continue
		}
		var t BreakerTriage
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return err
		}
		if isLegacyNoVerdict(t) {
			invalid[id] = append(invalid[id], BreakerInvalid{RunID: t.RunID})
			continue
		}
		atMS, err := runhistory.ParseTimestampMS(atRaw)
		if err != nil {
			return err
		}
		t.EventSeq, t.EventAtMS = seq, atMS
		valid[id] = t
	}
	return rows.Err()
}

// ValidBreakerTriageRecorded reports whether an item already has a valid, spent mechanic verdict.
func ValidBreakerTriageRecorded(r *store.Reader, itemID string) (bool, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq`, BreakerTriageKind, itemID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	recorded := false
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		var t BreakerTriage
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return false, err
		}
		if !isLegacyNoVerdict(t) {
			recorded = true
		}
	}
	return recorded, rows.Err()
}

// InfraInvalidRecorded reports whether a run already has its infra-invalid ending recorded.
func InfraInvalidRecorded(r *store.Reader, runID string) (bool, error) {
	var n int
	err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ? AND json_extract(payload, '$.run_id') = ?`, BreakerTriageInvalidKind, runID).Scan(&n)
	return n > 0, err
}

// MechanicRearmAllowed reports whether the mechanic may run again after infra-invalid endings.
// The current environment must be identified and differ from the environment of every earlier
// ending, and the item must have fewer than MaxInfraInvalidEndings of them (D-MC12).
func MechanicRearmAllowed(cur MechanicEnvironment, invalid []BreakerInvalid) bool {
	if cur.Digest == "" || len(invalid) >= MaxInfraInvalidEndings {
		return false
	}
	for _, e := range invalid {
		if e.Environment == cur {
			return false
		}
	}
	return true
}

func (p *Planner) isBreakerTriageRun(id, runID string) bool {
	if runID == "" {
		return false
	}
	if t, ok := p.breakerTriages[id]; ok && t.RunID == runID {
		return true
	}
	for _, inv := range p.breakerInvalid[id] {
		if inv.RunID == runID {
			return true
		}
	}
	return false
}

func (p *Planner) breakerRetry(id string) (BreakerTriage, string) {
	t := p.breakerTriages[id]
	if t.Disposition != runrecovery.StateRetryWithBrief {
		return BreakerTriage{}, ""
	}
	if triageFromPriorGeneration(t, p.circuitBreakers[id].Reset) {
		return BreakerTriage{}, "breaker generation changed"
	}
	if t.Retry == nil {
		if t.Attempt > 0 && p.nextAttempt(id) > t.Attempt+1 {
			return BreakerTriage{}, "mechanic retry already spent"
		}
		return BreakerTriage{}, "mechanic retry has no bound authorization"
	}
	var reason string
	err := p.withReader(func(r *store.Reader) error {
		var err error
		reason, err = CheckBreakerRetry(r, id, t.RunID, &t.Retry.Binding)
		return err
	})
	if err != nil {
		p.runRecoveryErr = err
		return BreakerTriage{}, ""
	}
	if reason != "" {
		return BreakerTriage{}, reason
	}
	return t, ""
}

func (p *Planner) BreakerRetryBrief(id string) string {
	t, _ := p.breakerRetry(id)
	if t.Retry != nil {
		return t.RetryBrief()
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

// mechanicEnvironment is the environment a mechanic run on backend would start in. It is
// unknown (empty) when no backend resolved.
func (p *Planner) mechanicEnvironment(backend string, resolved bool) MechanicEnvironment {
	var env MechanicEnvironment
	if !resolved {
		return env
	}
	if p.Tick.Build != nil {
		env.Digest = p.Tick.Build.Digest
	}
	env.Backend = backend
	if p.Policy != nil {
		if entry, ok := p.Policy.Backends[backend]; ok {
			raw, err := json.Marshal(entry)
			if err == nil {
				sum := sha256.Sum256(raw)
				env.PolicyHash = hex.EncodeToString(sum[:])
			}
		}
	}
	return env
}

// triageFromPriorGeneration reports whether a recorded mechanic verdict predates the
// current breaker generation's reset boundary. A prior-generation verdict still spends the
// item's lifetime mechanic allowance (D-MC12), but its retry authorization belonged to the
// superseded generation and must not be reported as a current retry refusal.
func triageFromPriorGeneration(t BreakerTriage, reset runhistory.CircuitBreakerReset) bool {
	if reset.EventSeq > 0 && t.EventSeq > 0 {
		return t.EventSeq <= reset.EventSeq
	}
	return reset.AtMS > 0 && t.EventAtMS > 0 && t.EventAtMS < reset.AtMS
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
	invalid := p.breakerInvalid[row.ItemID]
	var backends []string
	if p.Policy != nil {
		backends = p.Policy.SeatList(item.SeatMechanic)
	}
	var backend string
	var backendOK bool
	if len(backends) > 0 {
		backend, _, backendOK = policy.ResolveStepBackend(p.Policy, row.ItemID, item.SeatMechanic, backends[0], p.Shut)
	}
	env := p.mechanicEnvironment(backend, backendOK)
	rearmDenied := len(invalid) > 0 && !MechanicRearmAllowed(env, invalid)
	routed, err := runrecovery.Step(context.Background(), runrecovery.StateRetryBreakerHeld, runrecovery.EventTriageBreaker,
		runrecovery.TriageBreakerInput{CompletedTriages: completed, MechanicAvailable: len(backends) > 0, RearmDenied: rearmDenied}, runrecovery.DefaultHandlers{})
	if err != nil {
		p.runRecoveryErr = fmt.Errorf("planning %s: triage breaker: %w", row.ItemID, err)
		return Decision{ItemID: row.ItemID}
	}
	if routed.To == runrecovery.StateEscalateWhale {
		d.RunRecoveryEscalated = true
		if used {
			if triageFromPriorGeneration(triage, p.circuitBreakers[row.ItemID].Reset) {
				if triage.RunID != "" {
					d.Reason += "; mechanic allowance already spent in a prior breaker generation (" + triage.RunID + "; stale diagnosis omitted)"
				} else {
					d.Reason += "; mechanic allowance already spent in a prior breaker generation (stale diagnosis omitted)"
				}
			} else {
				d.Reason += "; mechanic diagnosis: " + triage.Diagnosis
				if _, reason := p.breakerRetry(row.ItemID); reason != "" {
					d.Reason += "; retry refused: " + reason
				}
			}
		} else if rearmDenied {
			d.Reason += "; mechanic returned no verdict (" + strconv.Itoa(len(invalid)) + " infra-invalid ending(s)); it runs again only after the mechanic environment changes, and never after " + strconv.Itoa(MaxInfraInvalidEndings)
		}
		identifyDecision(&d)
		return d
	}
	if p.heldBehindMilestoneCutoff(row) != "" || (p.Tick.MaxDispatches != nil && p.Dispatched >= *p.Tick.MaxDispatches) {
		return d
	}
	if !backendOK || !p.Policy.SeatMayStart(row.ItemID, item.SeatMechanic, backend, p.Shut) {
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
	d.BreakerEnvironment = &env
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
