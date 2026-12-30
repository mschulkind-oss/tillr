package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/internal/leftundonequote"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// FileSplit receives a person-filed design statement. Automatic calls to the
// design seat and donor carving are separate from this entry point.
func FileSplit(ctx context.Context, root, path, parent string, input io.Reader, at time.Time) (map[string]string, error) {
	raw, err := io.ReadAll(input)
	if err != nil {
		return nil, Externalf("reading split statement: %v", err)
	}
	statement, err := parseSplitStatement(raw)
	if err != nil {
		return nil, err
	}
	if err := item.RequestWorkflowCheck(root, item.RequestDefaultWorkflow["build"]); err != nil {
		return nil, err
	}
	s, err := store.Open(ctx, path, true)
	if err != nil {
		return nil, Incompatiblef("opening split store: %v", err)
	}
	defer s.Close()
	var head int64
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		if w := works[parent]; w != nil && !w.Done {
			return item.Rejectionf("split-in-flight", parent, "settle the parent's current attempt before filing a split")
		}
		head, err = pendingHistoryHead(r)
		return err
	}); err != nil {
		return nil, err
	}
	var parts map[string]string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		// A loop start between the read and the write can claim the parent.
		changed, err := pendingHistoryChanged(tx.Reader(), head)
		if err != nil {
			return err
		}
		if changed {
			return item.Rejectionf("split-queue-changed", parent, "dispatch history changed while checking the parent; retry the split")
		}
		parts, err = item.FileSplit(ctx, tx, parent, statement, at)
		return err
	})
	if err != nil {
		return nil, err
	}
	return parts, nil
}

// splitWait describes a blocked parent without releasing it, reading the current
// split-closing state when all required parts have landed.
func splitWait(r *store.Reader, row *WhyRow, parent string, blockers []string, states, closeReasons map[string]string, findings map[string]bool, def definition.Definition) error {
	row.ClassSource = "store"
	row.WaitingOn = []string{}
	for _, id := range blockers {
		if !splitclosing.RequiredPartSatisfied(states[id], closeReasons[id], findings[id]) {
			row.WaitingOn = append(row.WaitingOn, id)
		}
	}
	if len(row.WaitingOn) == 0 {
		st, err := splitclosing.ReadState(r, parent)
		if err != nil {
			return err
		}
		if st.Held != nil {
			row.Class, row.Mover = splitClosingHoldPresentation(st.Held)
			row.Why = st.Held.Reason
			row.SetTableReason(row.Why)
			return nil
		}
		if st.Finding != nil {
			row.Class = "waits on work"
			row.Mover = "design"
			why := splitclosing.FormatFindingWhy(st.Finding)
			if st.Refused != nil && strings.TrimSpace(st.Refused.Reason) != "" {
				why += "; prior extension refused: " + st.Refused.Reason
			}
			row.Why = why
			row.SetTableReason(row.Why)
			return nil
		}
		row.Class, row.Mover = "waits on work", "review"
		row.Why = "required parts have landed; waiting on the closing check"
		row.SetTableReason(row.Why)
		return nil
	}
	row.Class, row.Why = "waits on work", "waiting for required parts to land"
	row.Mover = strings.Join(row.WaitingOn, ", ")
	for _, id := range row.WaitingOn {
		if finishedState(def, states[id]) {
			var closeReason string
			if err := r.QueryRow(`SELECT close_reason FROM items WHERE item_id=?`, id).Scan(&closeReason); err != nil && !errors.Is(err, sql.ErrNoRows) && !strings.Contains(err.Error(), "no such column: close_reason") {
				return err
			}
			if item.IsDefectiveClose(states[id], closeReason) {
				st, err := splitclosing.ReadState(r, parent)
				if err != nil {
					return err
				}
				if st.Held != nil {
					row.Class, row.Mover = splitClosingHoldPresentation(st.Held)
					row.Why = st.Held.Reason
					row.SetTableReason(row.Why)
					return nil
				}
				row.Class, row.Mover = "waits on work", "design"
				row.Why = "required part closed as defective: " + id + "; waiting on design seat"
				if st.Refused != nil && strings.TrimSpace(st.Refused.Reason) != "" {
					row.Why += "; prior extension refused: " + st.Refused.Reason
				}
				row.SetTableReason(row.Why)
				return nil
			}
			row.Class, row.Mover = "needs you", "owner; required part did not land: "+id
			row.Why = "required part did not land: " + id + " (" + states[id] + ")"
			return nil
		}
	}
	return nil
}

func decorateSplitParents(answer *WhyAnswer, splits map[string]item.SplitStatement, states, closeReasons map[string]string, findings map[string]bool, splitStates map[string]splitclosing.State, def definition.Definition) {
	if len(splits) == 0 || len(answer.Rows) == 0 {
		return
	}
	rowByID := make(map[string]*WhyRow, len(answer.Rows))
	for i := range answer.Rows {
		rowByID[answer.Rows[i].ItemID] = &answer.Rows[i]
	}
	for i := range answer.Rows {
		row := &answer.Rows[i]
		st, ok := splits[row.ItemID]
		if !ok {
			continue
		}
		sp := &WhySplitParent{}
		var closedRequired []string
		var defectiveRequired []string
		var unlandedRequired []string
		for _, p := range st.Parts {
			if len(p.ReplacedBy) > 0 {
				continue
			}
			sp.TotalParts++
			partID := item.StoredSplitPartID(row.ItemID, p)
			req := p.Required != nil && *p.Required
			if req {
				sp.RequiredParts++
			}
			partState := states[partID]
			switch {
			case partState == StateLanded:
				sp.Landed++
				if req {
					sp.RequiredLanded++
				}
			case finishedState(def, partState):
				sp.Closed++
				if req {
					switch {
					case item.IsDefectiveClose(partState, closeReasons[partID]):
						defectiveRequired = append(defectiveRequired, partID)
						unlandedRequired = append(unlandedRequired, partID)
					case splitclosing.RequiredPartSatisfied(partState, closeReasons[partID], findings[partID]):
						sp.RequiredLanded++
					default:
						closedRequired = append(closedRequired, partID)
						unlandedRequired = append(unlandedRequired, partID)
					}
				}
			default:
				if req {
					unlandedRequired = append(unlandedRequired, partID)
				}
				partRow := rowByID[partID]
				if partRow != nil && (partRow.Position == "running" || partRow.Class == "moving") {
					sp.Working++
				} else if partRow != nil && (partRow.Class == "needs you" || partRow.Class == "alarm" || partRow.Class == "needs a cause") {
					sp.Held++
					sp.HeldParts = append(sp.HeldParts, WhySplitHeldPart{
						ItemID: partID,
						Label:  p.Label,
						Reason: partRow.TableReason(),
						Mover:  partRow.Mover,
					})
				} else {
					sp.Queued++
				}
			}
		}
		sp.ProgressSummary = fmt.Sprintf("%d of %d required parts landed", sp.RequiredLanded, sp.RequiredParts)
		row.SplitParent = sp
		if finishedState(def, row.State) {
			continue
		}
		summary := formatSplitCounts(sp.TotalParts, sp.Landed, sp.Working, sp.Held, sp.Queued, sp.Closed)
		switch {
		case len(closedRequired) > 0:
			id := closedRequired[0]
			row.Class = "needs you"
			row.Mover = "owner; required part did not land: " + id
			row.Why = summary + "; required part did not land: " + id + " (" + states[id] + ")"
			row.SetTableReason(row.Why)
		case len(defectiveRequired) > 0:
			id := defectiveRequired[0]
			cst := splitStates[row.ItemID]
			if cst.Held != nil {
				row.Class, row.Mover = splitClosingHoldPresentation(cst.Held)
				row.Why = summary + "; " + cst.Held.Reason
			} else {
				row.Class = "waits on work"
				row.Mover = "design"
				row.Why = summary + "; required part closed as defective: " + id + "; waiting on design seat"
				if cst.Refused != nil && strings.TrimSpace(cst.Refused.Reason) != "" {
					row.Why += "; prior extension refused: " + cst.Refused.Reason
				}
			}
			row.SetTableReason(row.Why)
		case sp.RequiredLanded == sp.RequiredParts:
			if cst := splitStates[row.ItemID]; cst.Held != nil {
				row.Class, row.Mover = splitClosingHoldPresentation(cst.Held)
				row.Why = summary + "; " + cst.Held.Reason
			} else if row.Why != "" {
				row.Why = summary + "; " + row.Why
			} else {
				row.Why = summary + "; waiting on the closing check"
			}
			row.SetTableReason(row.Why)
		case len(sp.HeldParts) > 0:
			heldDetails := make([]string, 0, len(sp.HeldParts))
			heldMovers := make([]string, 0, len(sp.HeldParts))
			for _, hp := range sp.HeldParts {
				heldDetails = append(heldDetails, fmt.Sprintf("%s (%s; mover: %s)", hp.Label, hp.Reason, hp.Mover))
				if hp.Mover != "" {
					heldMovers = append(heldMovers, hp.Label+": "+hp.Mover)
				}
			}
			row.Why = summary + "; held: " + strings.Join(heldDetails, ", ")
			row.SetTableReason(row.Why)
			if len(heldMovers) > 0 {
				row.Mover = strings.Join(heldMovers, "; ")
			} else if len(unlandedRequired) > 0 {
				row.Mover = strings.Join(unlandedRequired, ", ")
			}
		default:
			row.Why = summary
			row.SetTableReason(summary)
			if len(unlandedRequired) > 0 {
				row.Mover = strings.Join(unlandedRequired, ", ")
			}
		}
	}
}

// verifierSplitSignalFor evaluates S1 and S12 for a candidate. S12 counts only
// substantive verifier refusals in the current landing cycle; infrastructure
// and other non-verdict attempts do not advance its threshold. S12 is also an
// indivisibility check for one-file, one-criterion sync-design items: a split
// call cannot produce smaller independent parts, so the normal retry path is
// the useful response. S1 still applies when that one-file candidate exceeds a
// measured size limit.
func (l *Loop) verifierSplitSignalFor(ctx context.Context, itemID string, size candidateSize, currentVerifierRunID string) (item.SplitSignal, bool, error) {
	if sig, ok := splitSignalFor(size, 0); ok {
		return sig, true, nil
	}
	attempts, err := l.substantiveVerifierRefusals(ctx, itemID, currentVerifierRunID)
	if err != nil {
		return item.SplitSignal{}, false, err
	}
	if currentVerifierRunID != "" {
		attempts++
	}
	if attempts < item.AttemptSplitLimit {
		return item.SplitSignal{}, false, nil
	}
	sig, _ := splitSignalFor(size, attempts)
	if size.Files > 1 {
		return sig, true, nil
	}
	var intakeSource string
	var criteria int
	err = l.readStore(ctx, func(r *store.Reader) error {
		err := r.QueryRow(`SELECT COALESCE(intake_source, ''),
			(SELECT COUNT(*) FROM item_criteria WHERE item_id = items.item_id)
			FROM items WHERE item_id = ?`, itemID).Scan(&intakeSource, &criteria)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return item.SplitSignal{}, false, err
	}
	if intakeSource == item.IntakeSourceSyncDesign && criteria <= 1 {
		return item.SplitSignal{}, false, nil
	}
	return sig, true, nil
}

func (l *Loop) substantiveVerifierRefusals(ctx context.Context, itemID, currentVerifierRunID string) (int, error) {
	var attempts int
	err := l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(DISTINCT object_id) FROM events
			WHERE kind = ? AND json_valid(payload)
			AND json_extract(payload, '$.item_id') = ?
			AND json_extract(payload, '$.step') = ?
			AND json_type(payload, '$.verify_feedback') = 'object'
			AND (? = '' OR object_id <> ?)
			AND seq > COALESCE((
				SELECT MAX(seq) FROM events
				WHERE kind = 'land.landing' AND json_valid(payload)
				AND json_extract(payload, '$.result') = 'landed'
				AND json_extract(payload, '$.item_id') = ?
			), 0)`, RefusalKind, itemID, RefusalVerifyNotDone, currentVerifierRunID, currentVerifierRunID, itemID).Scan(&attempts)
	})
	return attempts, err
}

// verifierSplitCall evaluates whether a refusal (or the step before verify) should
// record a verifier split call. It routes on measured S1 or S12, never re-raises a
// reading covered by a split answer, and never splits a candidate its verifier
// already accepted (D-SP4).
func (l *Loop) verifierSplitCall(ctx context.Context, candidate Candidate, size *candidateSize, failure []string, at time.Time) (*item.SplitCall, error) {
	if size == nil {
		return nil, nil
	}
	currentVerifierRunID := ""
	if candidate.VerifyFeedback != nil {
		currentVerifierRunID = candidate.RunID
	}
	sig, ok, err := l.verifierSplitSignalFor(ctx, candidate.ItemID, *size, currentVerifierRunID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	donor, err := l.candidateDonorPaths(ctx, candidate)
	if err != nil {
		return nil, err
	}
	failure = sortedUniqueKeys(failure)
	var answered, accepted bool
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		answered, err = verifierSplitAnswerCovers(r, candidate, sig, donor, failure)
		if err != nil || answered {
			return err
		}
		accepted, err = verifierAcceptedHead(r, candidate.ItemID, candidate.HeadSHA)
		return err
	}); err != nil {
		return nil, err
	}
	if answered || accepted {
		return nil, nil
	}
	return &item.SplitCall{
		Caller:          item.SplitCallerVerifier,
		Timestamp:       at,
		ItemID:          candidate.ItemID,
		RunID:           candidate.RunID,
		DonorRef:        pinRef(candidate.RunID),
		DonorSHA:        candidate.HeadSHA,
		BaseSHA:         candidate.BaseSHA,
		Signals:         []item.SplitSignal{sig},
		Status:          item.SplitCallStatusPending,
		DonorPaths:      donor,
		FailureEvidence: failure,
	}, nil
}

// refusalFailureKeys names the failure causes a refusal carries, the keys
// split_calls.failure_evidence records.
func refusalFailureKeys(causes []RefusalCause) []string {
	keys := make([]string, 0, len(causes))
	for _, c := range causes {
		if c.Cause != "" {
			keys = append(keys, c.Cause)
		}
	}
	return keys
}

func sortedUniqueKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := slices.Clone(keys)
	slices.Sort(out)
	return slices.Compact(out)
}

// verifierSplitAnswerCovers reports whether a prior verifier no-split or amended answer
// still covers this candidate (D-CAD5): the item scope is unchanged, the donor paths and
// failure causes do not expand beyond what the answer saw, and the measured trigger has
// not grown. Legacy rows without a scope digest fall back to the exact base and head.
func verifierSplitAnswerCovers(r *store.Reader, candidate Candidate, sig item.SplitSignal, donor, failure []string) (bool, error) {
	calls, err := item.ReadSplitCalls(r, candidate.ItemID)
	if err != nil {
		return false, err
	}
	var scope item.SplitScope
	for _, call := range calls {
		if call.Caller != item.SplitCallerVerifier ||
			(call.Status != item.SplitCallStatusNoSplit && call.Status != item.SplitCallStatusAmended) {
			continue
		}
		if call.ScopeDigest == "" {
			if call.BaseSHA != candidate.BaseSHA || call.DonorSHA != candidate.HeadSHA {
				continue
			}
		} else {
			if scope.Digest == "" {
				if scope, err = item.CurrentSplitScope(r, candidate.ItemID); err != nil {
					return false, err
				}
			}
			if !scope.Matches(call.ScopeDigest) {
				continue
			}
		}
		if !subsetOf(failure, call.FailureEvidence) {
			continue
		}
		if len(call.DonorPaths) > 0 && !subsetOf(donor, call.DonorPaths) {
			continue
		}
		if verifierSplitSignalCovered(call, sig) {
			return true, nil
		}
	}
	return false, nil
}

// verifierSplitSignalCovered applies the signal rule of D-CAD5: an S12 answer covers
// later S12, while an S1 answer covers S1 growth below the material re-trigger boundary.
// An S12 answer never covers an S1 breach it did not see.
func verifierSplitSignalCovered(call item.SplitCall, sig item.SplitSignal) bool {
	for _, previous := range call.Signals {
		switch sig.Signal {
		case item.SplitSignalS12:
			if previous.Signal == item.SplitSignalS12 || previous.Signal == item.SplitSignalS1 {
				return true
			}
		case item.SplitSignalS1:
			if previous.Signal == item.SplitSignalS1 && !materialS1LineGrowth(previous, sig) {
				return true
			}
		}
	}
	return false
}

const s1NoSplitMaterialLineGrowth = 1000

func materialS1LineGrowth(previous, current item.SplitSignal) bool {
	growth := current.AddedLines - previous.AddedLines
	if growth <= 0 {
		return false
	}
	return growth >= s1NoSplitMaterialLineGrowth || growth >= previous.AddedLines/2+previous.AddedLines%2
}

// subsetOf reports whether every key in want is present in have.
func subsetOf(want, have []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

// verifierAcceptedHead reports whether a verifier recorded a done verdict for the
// head and no unfinished verdict for it: the candidate was accepted whole.
func verifierAcceptedHead(r *store.Reader, itemID, head string) (bool, error) {
	if head == "" {
		return false, nil
	}
	var done, open int
	err := r.QueryRow(`SELECT
  COALESCE(SUM(json_extract(payload,'$.verdict')=?),0),
  COALESCE(SUM(json_extract(payload,'$.verdict')<>?),0)
FROM events WHERE kind=? AND object_type='item' AND object_id=? AND json_valid(payload)
  AND json_extract(payload,'$.evaluated_head')=?
  AND COALESCE(json_extract(payload,'$.actor_kind'),'')<>?`,
		item.VerdictDone, item.VerdictDone, item.VerdictRecordKind, itemID, head, item.ActorMechanical).Scan(&done, &open)
	return done > 0 && open == 0, err
}

func reconstructSplitCallWorkflow(r *store.Reader, call item.SplitCall) (*Workflow, string, string) {
	if r == nil || call.RunID == "" {
		return nil, "", ""
	}
	var raw []byte
	if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, dispatchStartedKind, call.RunID).Scan(&raw); err != nil {
		return nil, "", ""
	}
	var w pendingWork
	if err := json.Unmarshal(raw, &w); err != nil || w.Decision.Workflow == nil {
		return nil, "", ""
	}
	if err := hydrateDecision(r, &w.Decision); err != nil {
		return nil, "", ""
	}
	return w.Decision.Workflow, w.Decision.LaneID, w.BaseSHA
}

func reconstructSplitCallWorkerSession(r *store.Reader, call item.SplitCall) *WorkerSession {
	wf, laneID, workBase := reconstructSplitCallWorkflow(r, call)
	if wf == nil {
		return nil
	}
	evalIdx := -1
	for i, s := range wf.Stages {
		if s.ID == evaluatorSlot(wf) {
			evalIdx = i
		}
	}
	if evalIdx < 0 {
		return nil
	}
	writeIdx := -1
	for i := evalIdx - 1; i >= 0; i-- {
		if wf.Stages[i].Access == "write" {
			writeIdx = i
			break
		}
	}
	if writeIdx < 0 {
		return nil
	}
	baseSHA := call.BaseSHA
	if baseSHA == "" {
		baseSHA = workBase
	}
	return &WorkerSession{
		RunID:       call.RunID,
		LaneID:      laneID,
		Workflow:    wf,
		NodeIndex:   writeIdx,
		BaseSHA:     baseSHA,
		NodeBaseSHA: baseSHA,
		HeadSHA:     call.DonorSHA,
	}
}

func auxiliaryAgentSlotOpen(p *planner, express bool, itemID, backend, seat string) bool {
	if p.Tick.ItemWorktrees {
		return p.AgentSlotOpenFor(express, false, false, "", backend, seat, internalplanner.AuxiliaryWorkClaim(itemID))
	}
	return p.CapCheckOpen(backend, seat, "", internalplanner.AuxiliaryWorkClaim(itemID))
}

func claimAuxiliaryAgentSlot(p *planner, express bool, lane, runID, itemID, backend, seat string) {
	if p.Tick.ItemWorktrees {
		p.ClaimAgentSlotFor(express, false, false, lane, runID, backend, seat, internalplanner.AuxiliaryWorkClaim(itemID))
		return
	}
	pool := "ordinary"
	if express || isExpressLane(lane) {
		pool = "express"
	}
	p.ClaimCapSlot(backend, seat, lane, pool, runID, internalplanner.AuxiliaryWorkClaim(itemID))
}

// holdAuxiliaryAgentCap holds an auxiliary run whose slot check was refused. The reason is the
// cap that refused it, or agent-limit when a lane or pool count did.
func holdAuxiliaryAgentCap(p *planner, d *Decision) {
	d.Reason = p.CapHoldReason()
	d.CapHold = p.LastCapHold()
	if deferred := p.LastCapDeferred(); deferred != "" {
		d.DeferredBy = deferred
	} else {
		d.DeferredBy = activeOrdinaryAgentSummary(p.ActiveOrdinaryAgents)
	}
}

func splitCallDecision(p *planner, row itemRow, sc item.SplitCall) Decision {
	fingerprint := splitCallFingerprint(sc)
	if d := auxiliaryCapHold(p, row, auxSplitCall, fingerprint, auxOutcomeFailure+"=2"); d.Action != "" {
		return d
	}
	d := Decision{
		ItemID:               row.ItemID,
		Seat:                 "design",
		Attempt:              p.NextAttempt(row.ItemID),
		From:                 "held",
		Action:               ActionHold,
		Reason:               ReasonSplitCallDesign,
		SplitCall:            &sc,
		AuxiliaryFingerprint: fingerprint,
	}
	switch {
	case p.Policy == nil:
	case len(p.Policy.SeatList("design")) == 0:
	default:
		backend := p.Policy.SeatList("design")[0]
		if !policyHasBackend(p.Policy, backend) {
			d.DeferredBy = backend
			break
		}
		if !p.Policy.SeatMayStart(row.ItemID, "design", backend, p.Shut) {
			d.DeferredBy = backend
			break
		}
		if p.Tick.MaxDispatches != nil && p.Dispatched >= *p.Tick.MaxDispatches {
			break
		}
		if exclReason, exclDeferred := p.ExclusiveStartHold(row.ItemID, row.Exclusive); exclReason != "" {
			d.Reason, d.DeferredBy = exclReason, exclDeferred
			break
		}
		// Under item-owned worktrees the split design run takes the item's own
		// directory and an ordinary agent slot, like every other dispatch; a bare
		// freeLane here placed it on a pool lane.
		if !auxiliaryAgentSlotOpen(p, row.Express, row.ItemID, backend, "design") {
			holdAuxiliaryAgentCap(p, &d)
			break
		}
		lane, ok := p.FreeLaneForItem(row.ItemID, row.Express)
		if !ok {
			break
		}
		p.AssignLane(lane)
		d.Action, d.From, d.To, d.LaneID = ActionDispatch, "queued", "running", lane
		d.SelectSeat = true
		d.RunRequest = p.Request(row.ItemID, lane, backend)
		stampDecisionRequest(d, d.RunRequest)
		claimAuxiliaryAgentSlot(p, row.Express, lane, d.RunRequest.RunID, row.ItemID, backend, "design")
		p.RecordPlannedStart(row.ItemID, row.Exclusive, d.RunRequest.RunID)
	}
	identifyDecision(&d)
	return d
}

func repeatedUnfixedDecision(p *planner, row itemRow, ru verifyRepeatedUnfixed) Decision {
	fingerprint := repeatedUnfixedFingerprint(ru)
	if d := auxiliaryCapHold(p, row, auxRepeatedUnfixed, fingerprint, auxOutcomeEscalation+"=2"); d.Action != "" {
		return d
	}
	d := Decision{
		ItemID:               row.ItemID,
		Seat:                 "design",
		Attempt:              p.NextAttempt(row.ItemID),
		From:                 "held",
		Action:               ActionHold,
		Reason:               ReasonVerifyRepeatedUnfixed,
		RepeatedUnfixed:      &ru,
		AuxiliaryFingerprint: fingerprint,
	}
	switch {
	case p.Policy == nil:
	case len(p.Policy.SeatList("design")) == 0:
	default:
		backend := p.Policy.SeatList("design")[0]
		if !policyHasBackend(p.Policy, backend) {
			d.DeferredBy = backend
			break
		}
		if !p.Policy.SeatMayStart(row.ItemID, "design", backend, p.Shut) {
			d.DeferredBy = backend
			break
		}
		if p.Tick.MaxDispatches != nil && p.Dispatched >= *p.Tick.MaxDispatches {
			break
		}
		if exclReason, exclDeferred := p.ExclusiveStartHold(row.ItemID, row.Exclusive); exclReason != "" {
			d.Reason, d.DeferredBy = exclReason, exclDeferred
			break
		}
		if !auxiliaryAgentSlotOpen(p, row.Express, row.ItemID, backend, "design") {
			holdAuxiliaryAgentCap(p, &d)
			break
		}
		lane, ok := p.FreeLaneForItem(row.ItemID, row.Express)
		if !ok {
			break
		}
		p.AssignLane(lane)
		d.Action, d.From, d.To, d.LaneID = ActionDispatch, "queued", "running", lane
		d.SelectSeat = true
		d.RunRequest = p.Request(row.ItemID, lane, backend)
		stampDecisionRequest(d, d.RunRequest)
		claimAuxiliaryAgentSlot(p, row.Express, lane, d.RunRequest.RunID, row.ItemID, backend, "design")
		p.RecordPlannedStart(row.ItemID, row.Exclusive, d.RunRequest.RunID)
	}
	identifyDecision(&d)
	return d
}

func (l *Loop) settleRepeatedUnfixedRun(ctx context.Context, decision Decision, request run.Request, record run.Record, lane, log string, at time.Time) laneOutcome {
	fingerprint := decision.AuxiliaryFingerprint
	if fingerprint == "" && decision.RepeatedUnfixed != nil {
		fingerprint = repeatedUnfixedFingerprint(*decision.RepeatedUnfixed)
	}
	if err := l.recordAuxiliaryAttempt(ctx, request.ItemID, auxRepeatedUnfixed, fingerprint, auxOutcomeEscalation, request.RunID, "repeated-unfixed diagnosis dispatched", at); err != nil {
		return laneOutcome{err: err}
	}
	if record.State != run.StateExited || record.ExitCode == nil || *record.ExitCode != 0 {
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "repeated-unfixed design run failed")}
	}
	amendRaw, splitRaw := l.readRewriteAnswerFiles(lane, request.RunID)
	if len(splitRaw) > 0 {
		statement, err := parseSplitStatement(splitRaw)
		if err != nil {
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "malformed split statement")}
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := item.FileSplit(ctx, tx, request.ItemID, statement, at); err != nil {
				return err
			}
			if err := appendEffectOn(tx, verifyRepeatedUnfixedClearedKind, "item", request.ItemID, struct{}{}, at); err != nil {
				return err
			}
			return appendEffectOn(tx, verifyTriageResetKind, "item", request.ItemID, struct{}{}, at)
		})
		s.Close()
		if writeErr != nil {
			return laneOutcome{err: writeErr}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "split statement filed")}
	}
	if len(amendRaw) > 0 {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
				ItemID:      request.ItemID,
				DesignRunID: request.RunID,
				Statement:   amendRaw,
				At:          at,
			}); err != nil {
				return err
			}
			if err := appendEffectOn(tx, verifyRepeatedUnfixedClearedKind, "item", request.ItemID, struct{}{}, at); err != nil {
				return err
			}
			return appendEffectOn(tx, verifyTriageResetKind, "item", request.ItemID, struct{}{}, at)
		})
		s.Close()
		if writeErr != nil {
			return laneOutcome{err: writeErr}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "amendment recorded")}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, verifyRepeatedUnfixedClearedKind, "item", request.ItemID, struct{}{}, at); err != nil {
			return err
		}
		if err := appendEffectOn(tx, verifyTriageResetKind, "item", request.ItemID, struct{}{}, at); err != nil {
			return err
		}
		ru := decision.RepeatedUnfixed
		refRunID := request.RunID
		if ru != nil && ru.RunID != "" {
			refRunID = ru.RunID
		}
		return appendEffect(tx, DesignRetryKind, request.ItemID, Retry{
			RetryID:         request.RunID,
			ItemID:          request.ItemID,
			SupersedesRunID: refRunID,
			RequestedBy:     "design",
			Reason:          strings.TrimSpace(log),
			RequestedAt:     at,
		}, at)
	})
	s.Close()
	if writeErr != nil {
		return laneOutcome{err: writeErr}
	}
	return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "design diagnosis recorded")}
}

func (l *Loop) recordSplitCallRejection(ctx context.Context, itemID, designRunID, reason string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := item.RecordSplitRejection(ctx, tx, itemID, designRunID, reason); err != nil {
			return err
		}
		pending, err := item.PendingSplitCall(tx.Reader(), itemID)
		if err != nil {
			return err
		}
		fingerprint := auxiliaryHash(auxSplitCall, itemID, designRunID)
		if pending != nil {
			fingerprint = splitCallFingerprint(*pending)
		}
		return appendEffect(tx, auxiliaryAttemptKind, itemID, auxiliaryAttempt{Family: auxSplitCall, Fingerprint: fingerprint, Outcome: auxOutcomeFailure, RunID: designRunID, Detail: reason}, time.Now().UTC())
	})
}

func (l *Loop) settleSplitCallUnanswered(ctx context.Context, decision Decision, request run.Request, lane, outcome string, at time.Time) laneOutcome {
	fingerprint := decision.AuxiliaryFingerprint
	if fingerprint == "" && decision.SplitCall != nil {
		fingerprint = splitCallFingerprint(*decision.SplitCall)
	}
	if err := l.recordAuxiliaryAttempt(ctx, request.ItemID, auxSplitCall, fingerprint, auxOutcomeFailure, request.RunID, outcome, at); err != nil {
		return laneOutcome{err: err}
	}
	sc := *decision.SplitCall
	conflictID := fmt.Sprintf("split-call-%d", sc.CallID)
	if sc.CallID == 0 {
		conflictID = "split-call-" + sc.RunID
	}
	block := evidenceDigest(sc.DonorSHA+"\x00"+sc.LastRejectionReason, "")
	mark := designUnanswered{ConflictID: conflictID, ItemID: sc.ItemID, RunID: request.RunID, Outcome: outcome, Changes: []string{}, Reraised: true}
	mark.Cause, mark.Key = designEndingKey(designEndingFacts{Step: designCauseMissingActor, ConflictID: conflictID, Block: block, RunID: request.RunID})
	marks, err := l.readItemDesignMarks(ctx, sc.ItemID)
	if err != nil {
		return laneOutcome{err: err}
	}
	if earlier, repeat := designRepeatOf(marks, mark); repeat {
		c := item.Conflict{
			ConflictID:      conflictID,
			ItemID:          sc.ItemID,
			RunID:           sc.RunID,
			Text:            fmt.Sprintf("Split call %d (donor %s) unanswered by design run %s.", sc.CallID, sc.DonorSHA, request.RunID),
			Status:          "raised",
			WaitingOn:       "design",
			BlockedCriteria: []string{},
		}
		l.routeDesignRepeat(ctx, &c, &mark, earlier)
		if err := l.saveDesignEnding(ctx, c, mark); err != nil {
			return laneOutcome{err: err}
		}
	} else {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			return appendEffect(tx, designUnansweredKind, mark.RunID, mark, at)
		})
		s.Close()
		if writeErr != nil {
			return laneOutcome{err: writeErr}
		}
	}
	return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), outcome)}
}

func (l *Loop) settleSplitCallRun(ctx context.Context, decision Decision, request run.Request, record run.Record, lane, log string, at time.Time) laneOutcome {
	if record.State != run.StateExited || record.ExitCode == nil || *record.ExitCode != 0 {
		return l.settleSplitCallUnanswered(ctx, decision, request, lane, "design run failed", at)
	}
	amendRaw, splitFileRaw := l.readRewriteAnswerFiles(lane, request.RunID)
	raw, _, noSplit, noSplitReason := l.readSplitAnswerRaw(lane, request.RunID, log)
	if isAmend, amendBytes, conflictErr := parseSplitCallAmendment(amendRaw, splitFileRaw, noSplit, log); isAmend {
		if conflictErr != "" {
			if recErr := l.recordSplitCallRejection(ctx, request.ItemID, request.RunID, conflictErr); recErr != nil {
				return laneOutcome{err: recErr}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "ambiguous split-call answer")}
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		amendmentHead := ""
		if !l.nonLanding && decision.SplitCall != nil && lane != "" {
			head := l.headOf(ctx, lane)
			if head != "" && head != decision.SplitCall.DonorSHA {
				if decision.SplitCall.DonorSHA == "" || l.isCommitAncestor(ctx, l.laneTarget(lane), decision.SplitCall.DonorSHA, head) {
					amendmentHead = head
				}
			}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			am, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
				ItemID:      request.ItemID,
				DesignRunID: request.RunID,
				Statement:   amendBytes,
				At:          at,
			})
			if err != nil {
				return err
			}
			settled, err := item.MarkSplitCallAmended(ctx, tx, request.ItemID, request.RunID, am.AmendmentID, at)
			if err != nil || amendmentHead == "" {
				return err
			}
			_, err = tx.Exec(`UPDATE split_calls SET donor_ref=?, donor_sha=? WHERE call_id=? AND design_run_id=?`, pinRef(request.RunID), amendmentHead, settled.CallID, request.RunID)
			return err
		})
		s.Close()
		if writeErr != nil {
			if recErr := l.recordSplitCallRejection(ctx, request.ItemID, request.RunID, writeErr.Error()); recErr != nil {
				return laneOutcome{err: recErr}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "malformed amendment statement")}
		}
		if amendmentHead != "" {
			if err := l.pinLane(ctx, lane, request.ItemID, request.RunID, amendmentHead); err != nil {
				return laneOutcome{err: err}
			}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "split call answered with amendment")}
	}
	if noSplit {
		if strings.TrimSpace(noSplitReason) == "" {
			if err := l.recordSplitCallRejection(ctx, request.ItemID, request.RunID, "no-split answer requires a non-empty reason"); err != nil {
				return laneOutcome{err: err}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "no-split missing reason")}
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.AnswerSplitNoSplit(ctx, tx, request.ItemID, request.RunID, noSplitReason, at)
			return err
		})
		s.Close()
		if writeErr != nil {
			return laneOutcome{err: writeErr}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "split call answered no-split")}
	}
	if len(raw) == 0 {
		return l.settleSplitCallUnanswered(ctx, decision, request, lane, "design run ended without a split statement or no-split answer", at)
	}
	statement, err := parseSplitStatement(raw)
	if err != nil {
		if recErr := l.recordSplitCallRejection(ctx, request.ItemID, request.RunID, err.Error()); recErr != nil {
			return laneOutcome{err: recErr}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "malformed split statement")}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.FileSplit(ctx, tx, request.ItemID, statement, at); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE split_calls SET design_run_id=? WHERE item_id=? AND status=? AND design_run_id=''`, request.RunID, request.ItemID, item.SplitCallStatusSplit)
		return err
	})
	s.Close()
	if writeErr != nil {
		if recErr := l.recordSplitCallRejection(ctx, request.ItemID, request.RunID, writeErr.Error()); recErr != nil {
			return laneOutcome{err: recErr}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "rejected split statement")}
	}
	return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "split statement filed")}
}

type splitClosingState struct {
	advanceMu        sync.Mutex
	active           map[string]bool
	results          map[string]splitclosing.RunResult
	inheritedPending bool
}

func (l *Loop) hasSplitClosingWork() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.splitClosing.active) > 0 || len(l.splitClosing.results) > 0 || l.splitClosing.inheritedPending
}

func (l *Loop) hasSplitClosingResults() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.splitClosing.results) > 0
}

func (l *Loop) startSplitClosingRun(ctx context.Context, req run.Request) error {
	_, laneDir, _ := splitclosing.Dirs(l.cfg.Root, l.cfg.LaneRoot, l.laneDirPath, req.RunID)
	pinRequestBriefToLane(&req, laneDir)
	runCtx := ctx
	if loopCtx := l.getLoopCtx(); loopCtx != nil {
		runCtx = loopCtx
	}
	l.mu.Lock()
	if l.splitClosing.active == nil {
		l.splitClosing.active = map[string]bool{}
	}
	if l.splitClosing.active[req.RunID] {
		l.mu.Unlock()
		return nil
	}
	l.splitClosing.active[req.RunID] = true
	l.mu.Unlock()

	go func() {
		var rec run.Record
		release, runErr := l.waitAcquireAdHocCapSlot(runCtx, req.RunID, req.LaneID, req.ItemID, req.Backend, req.Seat, "split-closing", "")
		if runErr == nil {
			func() {
				defer release()
				rec, _, runErr = l.runRestartable(runCtx, req)
			}()
		}
		l.mu.Lock()
		delete(l.splitClosing.active, req.RunID)
		if !errors.Is(runErr, errRestartPending) && runCtx.Err() == nil {
			if l.splitClosing.results == nil {
				l.splitClosing.results = map[string]splitclosing.RunResult{}
			}
			l.splitClosing.results[req.RunID] = splitclosing.RunResult{
				Record: rec,
				Err:    runErr,
			}
		}
		l.mu.Unlock()
		l.signalPassWake()
		l.signalTrunkProofWake()
	}()
	return nil
}

func (l *Loop) checkSplitClosingRun(ctx context.Context, runID string) (splitclosing.RunResult, splitclosing.RunState, error) {
	l.mu.Lock()
	if l.splitClosing.active[runID] {
		l.mu.Unlock()
		return splitclosing.RunResult{}, splitclosing.RunStateRunning, nil
	}
	if res, ok := l.splitClosing.results[runID]; ok {
		l.mu.Unlock()
		return res, splitclosing.RunStateFinished, nil
	}
	l.mu.Unlock()

	// Not tracked in this process (for example after a loop restart). Check the
	// store for a terminal run record first.
	readTerminal := func() (*run.Record, error) {
		db, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return nil, err
		}
		defer db.Close()
		var rec *run.Record
		err = db.ReadTx(ctx, func(r *store.Reader) error {
			var rerr error
			rec, rerr = terminalRecord(r, runID)
			return rerr
		})
		return rec, err
	}
	rec, err := readTerminal()
	if err != nil {
		return splitclosing.RunResult{}, splitclosing.RunStateRunning, err
	}
	if rec != nil && rec.State != "" && rec.State != "running" {
		return splitclosing.RunResult{Record: *rec}, splitclosing.RunStateFinished, nil
	}

	here, err := currentLoopOwner()
	if err != nil {
		return splitclosing.RunResult{}, splitclosing.RunStateRunning, err
	}
	liveFaces, err := liveRunFaces(l.cfg.Store, runID, here)
	if err != nil {
		return splitclosing.RunResult{}, splitclosing.RunStateRunning, err
	}
	if len(liveFaces) > 0 {
		return splitclosing.RunResult{}, splitclosing.RunStateRunning, nil
	}

	// Re-check the store after observing no live face to close the exit race
	// where the run face wrote its terminal record and exited in between.
	rec, err = readTerminal()
	if err != nil {
		return splitclosing.RunResult{}, splitclosing.RunStateRunning, err
	}
	if rec != nil && rec.State != "" && rec.State != "running" {
		return splitclosing.RunResult{Record: *rec}, splitclosing.RunStateFinished, nil
	}

	return splitclosing.RunResult{
		Err: fmt.Errorf("run %s %w", runID, splitclosing.ErrNoTerminalRecord),
	}, splitclosing.RunStateFinished, nil
}

func (l *Loop) consumeSplitClosingRun(runID string) {
	l.mu.Lock()
	delete(l.splitClosing.results, runID)
	l.mu.Unlock()
}

func (l *Loop) advanceSplitClosingChecks(ctx context.Context, mainSHA string, result *LoopResult) (bool, error) {
	l.splitClosing.advanceMu.Lock()
	defer l.splitClosing.advanceMu.Unlock()
	adv, err := splitclosing.Advance(ctx, splitclosing.Env{
		NonLanding:       l.nonLanding,
		Root:             l.cfg.Root,
		Store:            l.cfg.Store,
		LaneRoot:         l.cfg.LaneRoot,
		TrunkRef:         l.trunkRef(),
		Now:              l.cfg.Now,
		LaneDir:          l.laneDirPath,
		BeginLaneStaging: l.beginLaneStaging,
		RevParse:         l.revParse,
		ContainsCommit:   containsCommit,
		IsCommitAncestor: containsCommit,
		OnClose: func(ctx context.Context, itemID string) {
			l.runLifecycleHooks(ctx, LifecycleHookClose, itemID, "closed", "")
		},
		SelectSeats: func(seat string) (splitclosing.SeatSelection, bool) {
			p := l.currentPolicy()
			if p == nil {
				return splitclosing.SeatSelection{}, false
			}
			return splitclosing.SeatSelection{
				Backends:  p.SeatList(seat),
				SeatLines: seatLines(p),
				Request: func(itemID, laneID, runID, backend string) run.Request {
					return *p.Request(itemID, laneID, runID, backend)
				},
			}, true
		},
		CanStart: func(ctx context.Context) bool {
			return l.checkRestartAdmission(ctx, false) == nil
		},
		StartRun:   l.startSplitClosingRun,
		CheckRun:   l.checkSplitClosingRun,
		ConsumeRun: l.consumeSplitClosingRun,
		CountSpend: func(rec run.Record) { l.countSpend(result, rec) },
		SetItemState: func(ctx context.Context, id, runID, state string) error {
			return l.cfg.Steps.ItemState(ctx, id, runID, state)
		},
		RequestWordsSuffix: requestWordsSuffix,
		BraceLiteralCount:  braceLiteralCount,
	}, mainSHA)
	l.mu.Lock()
	l.splitClosing.inheritedPending = adv.Pending && len(l.splitClosing.active) == 0
	l.mu.Unlock()
	return adv.Worked, err
}

func isMechanicalRewriteFlaw(flaw string) bool {
	switch flaw {
	case "F3", "F6", "F7":
		return true
	default:
		return false
	}
}

func rewriteCallTouchesDesign(row itemRow, rc item.RewriteCall) bool {
	if strings.TrimSpace(row.DesignDoc) != "" {
		return true
	}
	for _, allowed := range row.Allowed {
		if strings.Contains(filepath.ToSlash(allowed), "docs/design/") {
			return true
		}
	}
	if strings.Contains(rc.Evidence, "docs/design/") {
		return true
	}
	if strings.Contains(strings.ToLower(rc.Evidence), "architectural") {
		return true
	}
	return false
}

func rewriteCallSeat(p *planner, row itemRow, rc item.RewriteCall) string {
	if len(rc.Flaws) == 0 || rewriteCallTouchesDesign(row, rc) {
		return "design"
	}
	for _, flaw := range rc.Flaws {
		if !isMechanicalRewriteFlaw(flaw) {
			return "design"
		}
	}
	if p != nil && p.Policy != nil {
		if len(p.Policy.SeatList("plan")) > 0 {
			return "plan"
		}
		if len(p.Policy.SeatList("build")) > 0 {
			return "build"
		}
	}
	return "design"
}

func rewriteCallDecision(p *planner, row itemRow, rc item.RewriteCall, work *pendingWork) Decision {
	fingerprint := rewriteCallFingerprint(rc)
	if d := auxiliaryCapHold(p, row, auxRewriteCall, fingerprint, auxOutcomeFailure+"=2"); d.Action != "" {
		return d
	}
	seat := rewriteCallSeat(p, row, rc)
	d := Decision{
		ItemID:               row.ItemID,
		Seat:                 seat,
		Attempt:              p.NextAttempt(row.ItemID),
		From:                 "held",
		Action:               ActionHold,
		Reason:               ReasonRewriteCallDesign,
		RewriteCall:          &rc,
		AuxiliaryFingerprint: fingerprint,
	}
	if work != nil && work.Decision.Workflow != nil {
		d.RewriteWorkflow = work.Decision.Workflow
		d.ItemTimeoutMS = work.Decision.ItemTimeoutMS
		d.RewriteNodeIndex = work.Decision.NodeIndex
		d.RewriteNodeBase = work.Decision.NodeBaseSHA
		d.RewriteAttempt = work.Decision.Attempt
		d.RewritePreviousReport = work.Decision.PreviousReport
		d.RewriteProposal = work.Decision.Workflow.Revision > 0
		d.RewriteCandidate = work.Candidate
	}
	switch {
	case p.Policy == nil:
	case len(p.Policy.SeatList(seat)) == 0:
	default:
		backend := p.Policy.SeatList(seat)[0]
		if !policyHasBackend(p.Policy, backend) {
			d.DeferredBy = backend
			break
		}
		if !p.Policy.SeatMayStart(row.ItemID, seat, backend, p.Shut) {
			d.DeferredBy = backend
			break
		}
		if p.Tick.MaxDispatches != nil && p.Dispatched >= *p.Tick.MaxDispatches {
			break
		}
		if exclReason, exclDeferred := p.ExclusiveStartHold(row.ItemID, row.Exclusive); exclReason != "" {
			d.Reason, d.DeferredBy = exclReason, exclDeferred
			break
		}
		if !auxiliaryAgentSlotOpen(p, row.Express, row.ItemID, backend, seat) {
			holdAuxiliaryAgentCap(p, &d)
			break
		}
		lane, ok := p.FreeLaneForItem(row.ItemID, row.Express)
		if !ok {
			break
		}
		p.AssignLane(lane)
		d.Action, d.From, d.To, d.LaneID = ActionDispatch, "queued", "running", lane
		d.SelectSeat = true
		d.RunRequest = p.Request(row.ItemID, lane, backend)
		stampDecisionRequest(d, d.RunRequest)
		claimAuxiliaryAgentSlot(p, row.Express, lane, d.RunRequest.RunID, row.ItemID, backend, seat)
		p.RecordPlannedStart(row.ItemID, row.Exclusive, d.RunRequest.RunID)
	}
	identifyDecision(&d)
	return d
}

func (l *Loop) recordRewriteRejection(ctx context.Context, itemID, callID, designRunID, reason string, at time.Time) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := recordRewriteCallRejection(ctx, tx, itemID, callID, designRunID, reason, at); err != nil {
			return err
		}
		calls, err := item.RewriteCalls(tx.Reader(), itemID)
		if err != nil {
			return err
		}
		fingerprint := auxiliaryHash(auxRewriteCall, callID)
		for _, call := range calls {
			if call.CallID == callID {
				fingerprint = rewriteCallFingerprint(call)
				break
			}
		}
		return appendEffect(tx, auxiliaryAttemptKind, itemID, auxiliaryAttempt{Family: auxRewriteCall, Fingerprint: fingerprint, Outcome: auxOutcomeFailure, RunID: designRunID, Detail: reason}, at)
	})
}

// captureDesignStatements copies a design run's non-empty amendment and split statements from its
// scratch durable directory into nodeOutputsDir (D-WBE7), which the scratch collectors never sweep,
// so n2 can still audit and execute them after n1's scratch is collected.
func (l *Loop) captureDesignStatements(lane, runID string) error {
	if l.cfg.Root == "" || runID == "" {
		return nil
	}
	durable := run.DurableDir(filepath.Join(l.cfg.LaneRoot, lane), runID)
	outDir := nodeOutputsDir(l.cfg.Root, runID)
	for _, name := range []string{amendmentStatementFile, rewriteSplitFile, leftUndoneAnswerFile} {
		b, err := os.ReadFile(filepath.Join(durable, name))
		if err != nil || len(strings.TrimSpace(string(b))) == 0 {
			continue
		}
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(outDir, name+".tmp-*")
		if err != nil {
			return err
		}
		if _, err := tmp.Write(b); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
			return err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmp.Name())
			return err
		}
		if err := os.Rename(tmp.Name(), filepath.Join(outDir, name)); err != nil {
			_ = os.Remove(tmp.Name())
			return err
		}
	}
	return nil
}

func (l *Loop) readRewriteAnswerFiles(lane, runID string) (amendRaw, splitRaw []byte) {
	dirs := []string{run.DurableDir(filepath.Join(l.cfg.LaneRoot, lane), runID)}
	if l.cfg.Root != "" {
		dirs = append(dirs, nodeOutputsDir(l.cfg.Root, runID))
	}
	for _, dir := range dirs {
		if len(amendRaw) == 0 {
			if b, err := os.ReadFile(filepath.Join(dir, amendmentStatementFile)); err == nil && len(strings.TrimSpace(string(b))) > 0 {
				amendRaw = b
			}
		}
		if len(splitRaw) == 0 {
			if b, err := os.ReadFile(filepath.Join(dir, rewriteSplitFile)); err == nil && len(strings.TrimSpace(string(b))) > 0 {
				splitRaw = b
			}
		}
	}
	return amendRaw, splitRaw
}

func (l *Loop) settleRewriteCallUnanswered(ctx context.Context, decision Decision, request run.Request, lane, outcome string, at time.Time) laneOutcome {
	fingerprint := decision.AuxiliaryFingerprint
	if fingerprint == "" && decision.RewriteCall != nil {
		fingerprint = rewriteCallFingerprint(*decision.RewriteCall)
	}
	if err := l.recordAuxiliaryAttempt(ctx, request.ItemID, auxRewriteCall, fingerprint, auxOutcomeFailure, request.RunID, outcome, at); err != nil {
		return laneOutcome{err: err}
	}
	rc := *decision.RewriteCall
	conflictID := "rewrite-call-" + rc.CallID
	block := evidenceDigest(rc.Evidence, "")
	mark := designUnanswered{ConflictID: conflictID, ItemID: rc.ItemID, RunID: request.RunID, Outcome: outcome, Changes: []string{}, Reraised: true}
	mark.Cause, mark.Key = designEndingKey(designEndingFacts{Step: designCauseMissingActor, ConflictID: conflictID, Block: block, RunID: request.RunID})
	marks, err := l.readItemDesignMarks(ctx, rc.ItemID)
	if err != nil {
		return laneOutcome{err: err}
	}
	if earlier, repeat := designRepeatOf(marks, mark); repeat {
		c := item.Conflict{
			ConflictID:      conflictID,
			ItemID:          rc.ItemID,
			RunID:           request.RunID,
			Text:            fmt.Sprintf("Rewrite call %s (%s) unanswered by design run %s.", rc.CallID, strings.Join(rc.Flaws, ", "), request.RunID),
			Status:          "raised",
			WaitingOn:       "design",
			BlockedCriteria: []string{},
		}
		l.routeDesignRepeat(ctx, &c, &mark, earlier)
		if err := l.saveDesignEnding(ctx, c, mark); err != nil {
			return laneOutcome{err: err}
		}
	} else {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			return appendEffect(tx, designUnansweredKind, mark.RunID, mark, at)
		})
		s.Close()
		if writeErr != nil {
			return laneOutcome{err: writeErr}
		}
	}
	return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), outcome)}
}

func (l *Loop) settleRewriteCallRun(ctx context.Context, decision Decision, request run.Request, record run.Record, lane, log string, at time.Time) laneOutcome {
	return l.settleRewriteCallRunWithContext(ctx, decision, request, record, lane, "", "", log, at, &LoopResult{}, &PassTiming{}, false, nil)
}

func (l *Loop) settleRewriteCallRunWithContext(ctx context.Context, decision Decision, request run.Request, record run.Record, lane, tick, mainSHA, log string, at time.Time, result *LoopResult, timing *PassTiming, deferJudge bool, prepared *bool) laneOutcome {
	if record.State != run.StateExited || record.ExitCode == nil || *record.ExitCode != 0 {
		return l.settleRewriteCallUnanswered(ctx, decision, request, lane, "design run failed", at)
	}
	rc := *decision.RewriteCall
	amendRaw, splitRaw := l.readRewriteAnswerFiles(lane, request.RunID)
	ans := parseRewriteDesignAnswer(amendRaw, splitRaw, log)
	if ans.Kind == amendmentSettleOwner || ans.Kind == amendmentSettleUnanswered {
		if outcome, handled := l.trySettleRewriteCallDraftDesign(ctx, decision, request, lane, tick, mainSHA, log, at, result, timing, deferJudge, prepared); handled {
			return outcome
		}
	}
	switch ans.Kind {
	case amendmentSettleAmended:
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		var am item.Amendment
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			am, err = item.RecordAmendment(ctx, tx, item.AmendmentInput{
				ItemID:      request.ItemID,
				DesignRunID: request.RunID,
				CallIDs:     []string{rc.CallID},
				Statement:   ans.Raw,
				At:          at,
			})
			return err
		})
		s.Close()
		if writeErr != nil {
			if recErr := l.recordRewriteRejection(ctx, request.ItemID, rc.CallID, request.RunID, writeErr.Error(), at); recErr != nil {
				return laneOutcome{err: recErr}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "malformed amendment statement")}
		}
		if decision.RewriteWorkflow != nil && decision.RewriteProposal && !amendmentAltersPlan(am.Statement) {
			return l.restoreRewriteWorkflow(ctx, decision, request, lane, "amendment recorded", at)
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "amendment recorded")}
	case amendmentSettleSplit:
		statement, err := parseSplitStatement(ans.Raw)
		if err != nil {
			if recErr := l.recordRewriteRejection(ctx, request.ItemID, rc.CallID, request.RunID, err.Error(), at); recErr != nil {
				return laneOutcome{err: recErr}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "malformed split statement")}
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := item.FileSplit(ctx, tx, request.ItemID, statement, at); err != nil {
				return err
			}
			return markRewriteCallSplit(ctx, tx, rc.CallID, request.RunID, at)
		})
		s.Close()
		if writeErr != nil {
			if recErr := l.recordRewriteRejection(ctx, request.ItemID, rc.CallID, request.RunID, writeErr.Error(), at); recErr != nil {
				return laneOutcome{err: recErr}
			}
			return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "rejected split statement")}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "split statement filed")}
	case amendmentSettleNoChange:
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.AnswerRewriteNoChange(ctx, tx, rc.CallID, request.RunID, ans.NoChangeReason, at)
			return err
		})
		s.Close()
		if writeErr != nil {
			return laneOutcome{err: writeErr}
		}
		if decision.RewriteWorkflow != nil {
			return l.restoreRewriteWorkflow(ctx, decision, request, lane, "rewrite call answered no-change", at)
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "rewrite call answered no-change")}
	case amendmentSettleOwner:
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			return markRewriteCallOwner(ctx, tx, rc, request.RunID, ans.OwnerObstacle, at)
		})
		s.Close()
		if writeErr != nil {
			return laneOutcome{err: writeErr}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "rewrite call escalated to owner")}
	case amendmentSettleMalformed:
		if recErr := l.recordRewriteRejection(ctx, request.ItemID, rc.CallID, request.RunID, ans.ErrorReason, at); recErr != nil {
			return laneOutcome{err: recErr}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "malformed rewrite answer")}
	default:
		return l.settleRewriteCallUnanswered(ctx, decision, request, lane, ans.ErrorReason, at)
	}
}

func (l *Loop) trySettleRewriteCallDraftDesign(ctx context.Context, decision Decision, request run.Request, lane, tick, mainSHA, log string, at time.Time, result *LoopResult, timing *PassTiming, deferJudge bool, prepared *bool) (laneOutcome, bool) {
	target := l.laneTarget(lane)
	baseSHA := l.settleBase(lane, mainSHA)
	headSHA := l.headOf(ctx, lane)
	if headSHA == "" || baseSHA == "" || headSHA == baseSHA {
		return laneOutcome{}, false
	}
	def, err := l.ownerQuestionDefinition(ctx, decision)
	if err != nil {
		return laneOutcome{err: err}, true
	}
	qFile, qID, _, nonDocChanged, err := l.findCommittedOwnerQuestion(ctx, target, baseSHA, headSHA, def)
	if err != nil {
		return laneOutcome{err: err}, true
	}
	if qFile == "" || qID == "" || len(nonDocChanged) > 0 {
		return laneOutcome{}, false
	}
	rc := *decision.RewriteCall
	ref := qFile + "#" + qID
	route := escalation.RouteEscalation(escalation.Input{Question: true})
	bc := &item.Conflict{
		ConflictID:          "rewrite-call-" + rc.CallID,
		ItemID:              rc.ItemID,
		RunID:               request.RunID,
		DesignRunID:         request.RunID,
		DesignBranchHeadSHA: headSHA,
		LastTakeInSHA:       baseSHA,
		QuestionRef:         ref,
		QuestionRunID:       request.RunID,
		Text:                fmt.Sprintf("Amendment call %s (%s) authored draft design %s on design run %s.\n\nOwner question: %s", rc.CallID, strings.Join(rc.Flaws, ", "), ref, request.RunID, ref),
		Status:              "question",
		WaitingOn:           route.WaitingOn,
		BlockedCriteria:     []string{},
	}
	if strings.TrimSpace(log) != "" {
		bc.Text += "\n\nDesign run " + request.RunID + ":\n" + strings.TrimSpace(log)
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}, true
	}
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := markRewriteCallOwnerStatus(ctx, tx, rc, request.RunID, at); err != nil {
			return err
		}
		if l.nonLanding || l.cfg.Root == "" {
			return item.RecordConflict(tx, *bc, at)
		}
		return nil
	})
	s.Close()
	if writeErr != nil {
		return laneOutcome{err: writeErr}, true
	}
	if l.nonLanding || l.cfg.Root == "" {
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, headSHA, "rewrite call authored draft design with Vantage OQ")}, true
	}
	decision.BlockConflict = bc
	return l.settleOwnerQuestionCut(ctx, decision, request, lane, tick, mainSHA, baseSHA, headSHA, qFile, result, timing, deferJudge, prepared), true
}

func (l *Loop) restoreRewriteWorkflow(ctx context.Context, decision Decision, request run.Request, lane, reason string, at time.Time) laneOutcome {
	if stop := l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), reason); stop != "" {
		return laneOutcome{stop: stop}
	}
	stage := decision.RewriteWorkflow.Stages[decision.RewriteNodeIndex]
	restored := pendingWork{
		Decision: Decision{
			ItemID:         request.ItemID,
			LaneID:         lane,
			Seat:           stage.Seat,
			Attempt:        decision.RewriteAttempt,
			Action:         ActionDispatch,
			Reason:         "workflow-next-node",
			From:           "running",
			To:             "running",
			Workflow:       decision.RewriteWorkflow,
			ItemTimeoutMS:  decision.ItemTimeoutMS,
			NodeIndex:      decision.RewriteNodeIndex,
			NodeBaseSHA:    decision.RewriteNodeBase,
			PreviousReport: decision.RewritePreviousReport,
			FreshNodeStage: true,
		},
		Ready:        true,
		LaneReleased: true,
		Candidate:    decision.RewriteCandidate,
	}
	runID := workflowNodeRunID(restored.Decision, restored.Decision.NodeIndex)
	if stage.Kind == "command" || stage.Kind == "join" {
		restored.Decision.RunRequest = commandRequest(stage, request.ItemID, lane, runID)
	} else if l.cfg.Policy != nil {
		backend := l.cfg.Policy.FirstBackend(request.ItemID, stage.Seat)
		restored.Decision.RunRequest = l.cfg.Policy.Request(request.ItemID, lane, runID, backend)
		if ms := resolveStageTimeoutMS(restored.Decision.WithItemTimeout(stage), restored.Decision.RunRequest.TimeoutMS, l.cfg.DefaultNodeTimeoutMS); ms > 0 {
			restored.Decision.RunRequest.ApplyTimeoutMS(ms)
		}
	} else {
		restored.Decision.RunRequest = &run.Request{
			ItemID:  request.ItemID,
			RunID:   runID,
			LaneID:  lane,
			Backend: request.Backend,
		}
	}
	restored.Decision.RunRequest.NodeID = stage.ID
	stampDecisionRequest(restored.Decision, restored.Decision.RunRequest)
	identifyDecision(&restored.Decision)

	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, nodeAdvancedKind, restored.Decision.RunRequest.RunID, restored, at)
	}); err != nil {
		return laneOutcome{err: err}
	}
	return laneOutcome{}
}

func leftUndoneDecision(p *planner, row itemRow, work *pendingWork, entries []item.LeftUndoneEntry) Decision {
	d := Decision{
		ItemID:              row.ItemID,
		Seat:                "design",
		Attempt:             work.Decision.Attempt,
		From:                "candidate",
		Action:              ActionHold,
		Reason:              ReasonLeftUndoneDesign,
		LeftUndone:          entries,
		LeftUndoneCandidate: work.Candidate,
	}
	if work.Decision.Workflow != nil {
		d.LeftUndoneWorkflow = work.Decision.Workflow
		d.ItemTimeoutMS = work.Decision.ItemTimeoutMS
		d.LeftUndoneNodeIndex = work.Decision.NodeIndex
		d.LeftUndoneNodeBase = work.Decision.NodeBaseSHA
	}
	switch {
	case p.Policy == nil:
	case len(p.Policy.SeatList("design")) == 0:
	default:
		backend := p.Policy.SeatList("design")[0]
		if !policyHasBackend(p.Policy, backend) {
			d.DeferredBy = backend
			break
		}
		if !p.Policy.SeatMayStart(row.ItemID, "design", backend, p.Shut) {
			d.DeferredBy = backend
			break
		}
		if p.Tick.MaxDispatches != nil && p.Dispatched >= *p.Tick.MaxDispatches {
			break
		}
		if exclReason, exclDeferred := p.ExclusiveStartHold(row.ItemID, row.Exclusive); exclReason != "" {
			d.Reason, d.DeferredBy = exclReason, exclDeferred
			break
		}
		if !auxiliaryAgentSlotOpen(p, row.Express, row.ItemID, backend, "design") {
			holdAuxiliaryAgentCap(p, &d)
			break
		}
		lane := work.Decision.LaneID
		if lane == "" || p.Assigned[lane] {
			var ok bool
			lane, ok = p.FreeLaneForItem(row.ItemID, row.Express)
			if !ok {
				break
			}
		}
		p.AssignLane(lane)
		d.Action, d.To, d.LaneID = ActionDispatch, "running", lane
		d.SelectSeat = true
		d.RunRequest = p.Request(row.ItemID, lane, backend)
		d.RunRequest.ReadOnlyGroup = d.RunRequest.RunID
		d.RunRequest.NodeID = ReasonLeftUndoneDesign
		stampDecisionRequest(d, d.RunRequest)
		claimAuxiliaryAgentSlot(p, row.Express, lane, d.RunRequest.RunID, row.ItemID, backend, "design")
		p.RecordPlannedStart(row.ItemID, row.Exclusive, d.RunRequest.RunID)
	}
	identifyDecision(&d)
	return d
}

func (l *Loop) readLeftUndoneAnswerFile(lane, runID string) []byte {
	dirs := []string{run.DurableDir(filepath.Join(l.cfg.LaneRoot, lane), runID)}
	if l.cfg.Root != "" {
		dirs = append(dirs, nodeOutputsDir(l.cfg.Root, runID))
	}
	for _, dir := range dirs {
		if b, err := os.ReadFile(filepath.Join(dir, leftUndoneAnswerFile)); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			return b
		}
	}
	return nil
}

func (l *Loop) settleLeftUndoneRun(ctx context.Context, decision Decision, request run.Request, record run.Record, lane, log string, at time.Time, result *LoopResult) laneOutcome {
	if record.State != run.StateExited || record.ExitCode == nil || *record.ExitCode != 0 {
		return l.refuseLeftUndoneDesignRun(ctx, decision, request, lane, "left-undone design run did not finish; inspect the retained answer and candidate", at, result)
	}
	var alreadyAdvanced bool
	if err := l.readStore(ctx, func(r *store.Reader) error {
		return leftUndoneAdvanceRecorded(r, request.RunID, &alreadyAdvanced)
	}); err != nil || alreadyAdvanced {
		return laneOutcome{err: err}
	}

	var pending []item.LeftUndoneEntry
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var rerr error
		pending, rerr = item.PendingLeftUndone(r, request.ItemID)
		return rerr
	}); err != nil {
		return laneOutcome{err: err}
	}
	if len(pending) == 0 {
		pending = decision.LeftUndone
	}
	ansRaw := l.readLeftUndoneAnswerFile(lane, request.RunID)
	amendRaw, splitRaw := l.readRewriteAnswerFiles(lane, request.RunID)
	ans := parseLeftUndoneDesignAnswerWithSplit(ansRaw, amendRaw, splitRaw, pending, log)
	newHead := ""
	oldHead := ""
	if decision.LeftUndoneCandidate != nil {
		oldHead = decision.LeftUndoneCandidate.HeadSHA
	} else if len(pending) > 0 {
		oldHead = pending[0].HeadSHA
	}
	docsCommitted := false
	if !l.nonLanding && lane != "" {
		newHead = l.headOf(ctx, lane)
		if newHead != "" && oldHead != "" && newHead != oldHead {
			if out, err := l.git(ctx, l.laneTarget(lane), "diff", "--name-only", oldHead+".."+newHead, "--", "docs/"); err == nil && strings.TrimSpace(out) != "" {
				docsCommitted = true
			}
		}
	}
	switch ans.Kind {
	case leftUndoneSettleStands:
		if !l.nonLanding {
			if reason := amendmentClaimsUnlandedDocsEdit(ans.AmendRaw, pending, docsCommitted); reason != "" {
				return l.refuseLeftUndoneDesignRun(ctx, decision, request, lane, reason, at, result)
			}
		}
		var statement item.AmendmentStatement
		if err := json.Unmarshal(ans.AmendRaw, &statement); err != nil {
			return l.refuseLeftUndoneDesignRun(ctx, decision, request, lane, err.Error(), at, result)
		}

		if !l.nonLanding && lane != "" && newHead != "" && newHead != oldHead {
			if err := l.pinLane(ctx, lane, request.ItemID, request.RunID, newHead); err != nil {
				return laneOutcome{err: err}
			}
		}
		restored := pendingWork{
			Decision: Decision{
				ItemID:        request.ItemID,
				LaneID:        lane,
				Attempt:       decision.Attempt,
				Workflow:      decision.LeftUndoneWorkflow,
				ItemTimeoutMS: decision.ItemTimeoutMS,
				NodeIndex:     decision.LeftUndoneNodeIndex,
				NodeBaseSHA:   decision.LeftUndoneNodeBase,
			},
			Ready:     decision.LeftUndoneWorkflow != nil,
			Candidate: decision.LeftUndoneCandidate,
		}
		if statement.RequiresCandidateChange && restored.Decision.Workflow != nil && len(restored.Decision.Workflow.Stages) > 0 {
			stage := restored.Decision.Workflow.Stages[0]
			restored.Decision.Action = ActionDispatch
			restored.Decision.Reason = "workflow-next-node"
			restored.Decision.From = "running"
			restored.Decision.To = "running"
			restored.Decision.NodeIndex = 0
			restored.Decision.Seat = stage.Seat
			restored.Decision.FreshNodeStage = true
			if newHead != "" {
				restored.Decision.NodeBaseSHA = newHead
			}
			if decision.LeftUndoneCandidate != nil {
				kept := *decision.LeftUndoneCandidate
				if newHead != "" {
					kept.HeadSHA = newHead
				}
				restored.Decision.LeftUndoneCandidate = &kept
			} else if newHead != "" {
				restored.Decision.LeftUndoneCandidate = &Candidate{
					ItemID:  request.ItemID,
					LaneID:  lane,
					RunID:   request.RunID,
					BaseSHA: l.settleBase(lane, ""),
					HeadSHA: newHead,
				}
			}
			restored.Candidate = nil
			restored.Decision.Attempt++
			if restored.Decision.Attempt <= 1 {
				restored.Decision.Attempt = 2
			}
			var runID string
			if err := l.readStore(ctx, func(r *store.Reader) error {
				for {
					runID = workflowNodeRunID(restored.Decision, 0)
					var exists int
					qErr := r.QueryRow(`SELECT 1 FROM runs WHERE run_id=?`, runID).Scan(&exists)
					if qErr == sql.ErrNoRows {
						return nil
					}
					if qErr != nil {
						return qErr
					}
					restored.Decision.Attempt++
				}
			}); err != nil {
				return laneOutcome{err: err}
			}
			if stage.Kind == "command" || stage.Kind == "join" {
				restored.Decision.RunRequest = commandRequest(stage, request.ItemID, lane, runID)
			} else if l.cfg.Policy != nil {
				backend := l.cfg.Policy.FirstBackend(request.ItemID, stage.Seat)
				restored.Decision.RunRequest = l.cfg.Policy.Request(request.ItemID, lane, runID, backend)
				if ms := resolveStageTimeoutMS(restored.Decision.WithItemTimeout(stage), restored.Decision.RunRequest.TimeoutMS, l.cfg.DefaultNodeTimeoutMS); ms > 0 {
					restored.Decision.RunRequest.ApplyTimeoutMS(ms)
				}
			} else {
				restored.Decision.RunRequest = &run.Request{
					ItemID:  request.ItemID,
					RunID:   runID,
					LaneID:  lane,
					Backend: request.Backend,
				}
			}
			restored.Decision.RunRequest.NodeID = stage.ID
			stampDecisionRequest(restored.Decision, restored.Decision.RunRequest)
			identifyDecision(&restored.Decision)
		} else if newHead != "" && newHead != oldHead {
			cand := Candidate{
				ItemID:   request.ItemID,
				LaneID:   lane,
				RunID:    request.RunID,
				Worktree: l.laneTarget(lane),
				BaseSHA:  l.settleBase(lane, decision.LeftUndoneNodeBase),
				HeadSHA:  newHead,
			}
			if restored.Candidate != nil {
				cand = *restored.Candidate
				cand.HeadSHA = newHead
				restored.Candidate = &cand
			}
			restored.Decision.LeftUndoneCandidate = &cand
			restored.Decision.NodeBaseSHA = newHead
			if cand.Request != nil {
				restored.Decision.RunRequest = cand.Request
			}
			if cand.Seat != "" {
				restored.Decision.Seat = cand.Seat
			}
		} else if restored.Candidate != nil {
			restored.Decision.RunRequest = restored.Candidate.Request
			restored.Decision.Seat = restored.Candidate.Seat
		}
		if restored.Decision.RunRequest == nil {
			restored.Decision.RunRequest = &run.Request{
				ItemID:  request.ItemID,
				RunID:   pending[0].RunID,
				LaneID:  lane,
				Backend: request.Backend,
			}
		}
		s2, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		advErr := s2.WriteTx(ctx, func(tx *store.Tx) error {
			var exists bool
			if err := leftUndoneAdvanceRecorded(tx.Reader(), request.RunID, &exists); err != nil || exists {
				return err
			}
			am, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
				ItemID: request.ItemID, DesignRunID: request.RunID, Statement: ans.AmendRaw, At: at,
			})
			if err != nil {
				return err
			}
			if _, err := item.AnswerLeftUndone(ctx, tx, item.LeftUndoneAnswerInput{
				ItemID: request.ItemID, DesignRunID: request.RunID, AmendmentID: am.AmendmentID, Answers: ans.Answers, At: at,
			}); err != nil {
				return err
			}
			return appendEffect(tx, nodeAdvancedKind, request.RunID, restored, at)
		})
		s2.Close()
		if isStatementRejection(advErr) {
			return l.refuseLeftUndoneDesignRun(ctx, decision, request, lane, advErr.Error(), at, result)
		}
		return laneOutcome{err: advErr}

	case leftUndoneSettleSplit:
		statement, err := parseSplitStatement(ans.SplitRaw)
		if err != nil {
			return l.refuseLeftUndoneDesignRun(ctx, decision, request, lane, err.Error(), at, result)
		}
		answers := make([]item.LeftUndoneEntryAnswer, 0, len(pending))
		for _, e := range pending {
			answers = append(answers, item.LeftUndoneEntryAnswer{
				EntryID: e.EntryID,
				Status:  item.LeftUndoneStatusStands,
				Note:    "split into parts",
			})
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := item.FileSplit(ctx, tx, request.ItemID, statement, at); err != nil {
				return err
			}
			_, err := item.AnswerLeftUndone(ctx, tx, item.LeftUndoneAnswerInput{
				ItemID:      request.ItemID,
				DesignRunID: request.RunID,
				Answers:     answers,
				At:          at,
			})
			return err
		})
		s.Close()
		if writeErr != nil {
			return l.refuseLeftUndoneDesignRun(ctx, decision, request, lane, writeErr.Error(), at, result)
		}
		if err := l.markExamined(ctx, decision); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "split statement filed")}

	case leftUndoneSettleRejected:
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			var amendID string
			if len(ans.AmendRaw) > 0 {
				am, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
					ItemID:      request.ItemID,
					DesignRunID: request.RunID,
					Statement:   ans.AmendRaw,
					At:          at,
				})
				if err != nil {
					return err
				}
				amendID = am.AmendmentID
			}
			_, err := item.AnswerLeftUndone(ctx, tx, item.LeftUndoneAnswerInput{
				ItemID:      request.ItemID,
				DesignRunID: request.RunID,
				AmendmentID: amendID,
				Answers:     ans.Answers,
				At:          at,
			})
			return err
		})
		s.Close()
		if writeErr != nil {
			return l.refuseLeftUndoneDesignRun(ctx, decision, request, lane, writeErr.Error(), at, result)
		}
		var cand Candidate
		if decision.LeftUndoneCandidate != nil {
			cand = *decision.LeftUndoneCandidate
		} else {
			wfName := ""
			if decision.LeftUndoneWorkflow != nil {
				wfName = decision.LeftUndoneWorkflow.Name
			}
			cand = Candidate{
				ItemID:   request.ItemID,
				LaneID:   lane,
				RunID:    pending[0].RunID,
				Worktree: l.laneTarget(lane),
				HeadSHA:  pending[0].HeadSHA,
				BaseSHA:  l.settleBase(lane, ""),
				Workflow: wfName,
			}
		}
		cand.RefusalDetail = formatRejectedLeftUndone(pending, ans.Answers)
		if err := l.refuse(ctx, cand, result, RefusalVerifyNotDone); err != nil {
			return laneOutcome{err: err}
		}
		if err := l.markExamined(ctx, decision); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, cand.RunID, cand.HeadSHA, "left-undone entries rejected by design")}

	case leftUndoneSettleOwner:
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			return markLeftUndoneOwner(ctx, tx, request.ItemID, request.RunID, pending, ans.Answers, ans.OwnerQuestion, at)
		})
		s.Close()
		if writeErr != nil {
			return laneOutcome{err: writeErr}
		}
		if err := l.markExamined(ctx, decision); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "left-undone review escalated to owner")}

	default:
		return l.refuseLeftUndoneDesignRun(ctx, decision, request, lane, ans.ErrorReason, at, result)
	}
}

func leftUndoneAdvanceRecorded(r *store.Reader, runID string, exists *bool) error {
	return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_type='run' AND object_id=? AND kind=?)`, runID, nodeAdvancedKind).Scan(exists)
}

func (l *Loop) refuseLeftUndoneDesignRun(ctx context.Context, decision Decision, request run.Request, lane, reason string, at time.Time, result *LoopResult) laneOutcome {
	if recErr := l.recordRewriteRejection(ctx, request.ItemID, request.ItemID, request.RunID, reason, at); recErr != nil {
		return laneOutcome{err: recErr}
	}
	return laneOutcome{err: l.holdInvalidDesignOutput(ctx, decision, run.Record{RunID: request.RunID}, l.laneTarget(lane), l.settleBase(lane, ""), l.headOf(ctx, lane), reason)}
}

func leftUndoneRecordRefusal(err error) (string, string) {
	if rej, ok := item.RejectionOf(err); ok {
		if rej.Rule == "not-a-request" {
			return RefusalLeftUndoneNotRequest, fmt.Sprintf(
				"%s; left_undone is only supported on filed requests, not document-declared or sync-plan items — either finish the remaining criteria on this partial commit or report obstacle(kind: \"definition\") naming the criteria and evidence",
				err.Error(),
			)
		}
		return RefusalLeftUndoneInvalid, fmt.Sprintf(
			"%s; correct the rejected LEFT-UNDONE entry and submit it again; reason must be one of other-seat, tree-does-not-establish, tree-contradicts, ruling-forbids",
			err.Error(),
		)
	}
	return RefusalNodeOutput, err.Error()
}

// parkedLeftUndoneRefusal maps a rejected left_undone list on a parked land(left_undone=[...])
// call. The call is parked and the candidate kept, so a rejection the worker can fix returns the
// worker (RefusalLeftUndoneInvalid, retryable) rather than holding the item on node-output-missing
// with no retry. A quote or criterion rejection carries the saved request words through
// leftundonequote.Reprompt. Not-a-request keeps its own refusal.
func parkedLeftUndoneRefusal(ctx context.Context, storePath, itemID string, entries []item.LeftUndoneEntryInput, err error) (string, string, error) {
	if _, ok := item.RejectionOf(err); !ok {
		// A storage or other non-validator failure is not the worker's to fix.
		return RefusalNodeOutput, err.Error(), nil
	}
	step, detail := leftUndoneRecordRefusal(err)
	if step == RefusalLeftUndoneNotRequest {
		return step, detail, nil
	}
	if step == RefusalNodeOutput {
		return step, detail, nil
	}
	guidance := "name a filer criterion_id from the request, or a verbatim quote copied from the saved words, and call land again"
	prompt, rerr := leftundonequote.Reprompt(ctx, storePath, itemID, entries)
	if rerr != nil {
		return "", "", rerr
	}
	if prompt != "" {
		guidance = prompt
	}
	return RefusalLeftUndoneInvalid, fmt.Sprintf("%s; %s", err.Error(), guidance), nil
}

func workflowHasPlanStage(w *Workflow) bool {
	if w == nil {
		return false
	}
	for _, s := range w.Stages {
		if (s.Kind == "" || s.Kind == "agent") && s.Seat == "plan" {
			return true
		}
	}
	return false
}

var (
	// concreteRepoPathRe matches concrete repository file paths (e.g. tools/foo/bar.go,
	// docs/design/spec.md, src/app.ts) while rejecting URLs.
	concreteRepoPathRe = regexp.MustCompile(`(?:^|[\s` + "`" + `"'(\[])(?:\./)?[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+\.(?:go|ts|tsx|js|jsx|mjs|cjs|py|md|json|toml|ya?ml|sh|sql|sm|txt|rs|c|h|cc|cpp|rb|java|kt|css|html|tmpl)\b`)
	// concreteSourceFileRe matches standalone source filenames with code extensions
	// (e.g. split.go, handler.ts, schema.sql).
	concreteSourceFileRe = regexp.MustCompile(`(?:^|[\s` + "`" + `"'(\[])[A-Za-z0-9._-]+\.(?:go|ts|tsx|js|jsx|py|rs|sql|sm|sh|toml)\b`)
	// concreteDesignLinkRe matches links or references to design/spec/plan documents.
	concreteDesignLinkRe = regexp.MustCompile(`(?i)(?:docs/(?:design|reference|plans?|specs?|tillr)/[^\s` + "`" + `"')>\]]+|\]\([^)\s]+\.md(?:#[^)\s]*)?\))`)
	// explicitScopeOrPlanRe matches explicit scope/plan headings or structured field markers.
	explicitScopeOrPlanRe = regexp.MustCompile(`(?im)^(?:#{1,6}\s+(?:scope|plan|implementation\s+plan|requirements|target\s+files)\b|[-*]\s+\*\*(?:paths|scope|plan|files|targets):\*\*|\*\*(?:paths|scope|plan|files|targets):\*\*)`)
	// concreteSymbolTargetRe matches backtick-quoted Go/TS receiver or qualified symbol targets.
	concreteSymbolTargetRe = regexp.MustCompile("`(?:\\(\\*?[A-Z][A-Za-z0-9_]*\\)\\.[A-Za-z_][A-Za-z0-9_]*|[a-z][A-Za-z0-9_]*\\.[A-Z][A-Za-z0-9_]*)`")
)

var concreteFileExts = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true,
	".py": true, ".md": true, ".json": true, ".toml": true, ".yaml": true, ".yml": true,
	".sh": true, ".sql": true, ".sm": true, ".txt": true, ".rs": true, ".c": true, ".h": true,
	".cc": true, ".cpp": true, ".rb": true, ".java": true, ".kt": true, ".css": true, ".html": true,
}

func isConcreteRepoFilePath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" || strings.HasSuffix(p, "/") || strings.ContainsAny(p, "*?") {
		return false
	}
	base := filepath.Base(p)
	switch strings.ToLower(base) {
	case "makefile", "justfile", "dockerfile", "go.mod", "go.sum", "package.json", "pyproject.toml", "cargo.toml":
		return true
	}
	return concreteFileExts[strings.ToLower(filepath.Ext(base))]
}

func textHasConcreteTarget(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	// Strip http(s) URLs before matching repo-relative paths so URLs do not count as file paths.
	cleaned := stripURLs(text)
	return concreteRepoPathRe.MatchString(cleaned) ||
		concreteSourceFileRe.MatchString(cleaned) ||
		concreteDesignLinkRe.MatchString(cleaned) ||
		explicitScopeOrPlanRe.MatchString(cleaned) ||
		concreteSymbolTargetRe.MatchString(cleaned)
}

func stripURLs(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "http://") || strings.HasPrefix(s[i:], "https://") {
			for i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '\n' && s[i] != '\r' && s[i] != ')' && s[i] != ']' && s[i] != '>' && s[i] != '"' && s[i] != '\'' && s[i] != '`' {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// filingReadAlreadyScoped reports whether an item already names concrete file/symbol
// targets, links a design/spec document, or carries an explicit scope/plan — in which
// case the pre-worker filing-read scout pass is redundant (Operating Ruling 3.7).
func filingReadAlreadyScoped(row itemRow, words string) bool {
	if strings.TrimSpace(row.DesignDoc) != "" || strings.TrimSpace(row.BodyRef) != "" {
		return true
	}
	for _, p := range row.Allowed {
		if isConcreteRepoFilePath(p) {
			return true
		}
	}
	return textHasConcreteTarget(words) || textHasConcreteTarget(row.Title)
}

func needsFilingRead(p *planner, row itemRow, readyState string, depBlocked bool) bool {
	if p.Tick.DisableFilingRead || !p.Lands() || row.State != readyState || depBlocked {
		return false
	}
	if p.Definition != nil && p.Definition.Name == "git-lean" {
		return false
	}
	if IsGeneratedRepair(row.ItemID) || strings.HasPrefix(row.ItemID, "item-part-") {
		return false
	}
	if !p.FiledRequests[row.ItemID] {
		return false
	}
	if _, alreadyRead := p.FilingReads[row.ItemID]; alreadyRead {
		return false
	}
	if p.WorkflowHasPlan[row.ItemID] {
		return false
	}
	if filingReadAlreadyScoped(row, p.FiledRequestWords[row.ItemID]) {
		return false
	}
	return p.Policy != nil && len(p.Policy.SeatList(item.SeatScout)) > 0
}

func filingReadDecision(p *planner, row itemRow) Decision {
	fingerprint := filingReadFingerprint(row, p.FiledRequestWords[row.ItemID])
	if d := auxiliaryCapHold(p, row, auxFilingRead, fingerprint, auxOutcomeFailure+"=1", auxOutcomeMalformed+"=2"); d.Action != "" {
		return d
	}
	d := Decision{
		ItemID:               row.ItemID,
		Seat:                 item.SeatScout,
		Attempt:              p.NextAttempt(row.ItemID),
		From:                 "held",
		Action:               ActionHold,
		Reason:               ReasonFilingRead,
		FilingRead:           true,
		AuxiliaryFingerprint: fingerprint,
	}
	switch {
	case p.Policy == nil:
	case len(p.Policy.SeatList(item.SeatScout)) == 0:
	default:
		backend := p.Policy.SeatList(item.SeatScout)[0]
		if !policyHasBackend(p.Policy, backend) {
			d.DeferredBy = backend
			break
		}
		if !p.Policy.SeatMayStart(row.ItemID, item.SeatScout, backend, p.Shut) {
			d.Reason, d.DeferredBy = ReasonBackendWindow, backend
			break
		}
		if p.Tick.MaxDispatches != nil && p.Dispatched >= *p.Tick.MaxDispatches {
			d.Reason = ReasonNoLane
			break
		}
		if exclReason, exclDeferred := p.ExclusiveStartHold(row.ItemID, row.Exclusive); exclReason != "" {
			d.Reason, d.DeferredBy = exclReason, exclDeferred
			break
		}
		if !auxiliaryAgentSlotOpen(p, row.Express, row.ItemID, backend, item.SeatScout) {
			holdAuxiliaryAgentCap(p, &d)
			break
		}
		lane, ok := p.FreeLaneForItem(row.ItemID, row.Express)
		if !ok {
			d.Reason = ReasonNoLane
			break
		}
		p.AssignLane(lane)
		d.Action, d.From, d.To, d.LaneID = ActionDispatch, "queued", "running", lane
		d.SelectSeat = true
		d.RunRequest = p.Request(row.ItemID, lane, backend)
		d.RunRequest.NodeID = ReasonFilingRead
		stampDecisionRequest(d, d.RunRequest)
		claimAuxiliaryAgentSlot(p, row.Express, lane, d.RunRequest.RunID, row.ItemID, backend, item.SeatScout)
		p.RecordPlannedStart(row.ItemID, row.Exclusive, d.RunRequest.RunID)
	}
	identifyDecision(&d)
	return d
}

func (l *Loop) readFilingReadOutput(lane, runID string) []byte {
	dirs := []string{run.DurableDir(filepath.Join(l.cfg.LaneRoot, lane), runID)}
	if l.cfg.Root != "" {
		dirs = append(dirs, nodeOutputsDir(l.cfg.Root, runID))
	}
	for _, dir := range dirs {
		if raw, err := os.ReadFile(filepath.Join(dir, filingReadFile)); err == nil {
			return raw
		}
	}
	return nil
}

func (l *Loop) settleFilingReadRun(ctx context.Context, decision Decision, request run.Request, record run.Record, lane, log string, at time.Time) laneOutcome {
	fingerprint := decision.AuxiliaryFingerprint
	if record.State != run.StateExited || record.ExitCode == nil || *record.ExitCode != 0 {
		if err := l.recordAuxiliaryAttempt(ctx, request.ItemID, auxFilingRead, fingerprint, auxOutcomeFailure, request.RunID, "filing read run failed", at); err != nil {
			return laneOutcome{err: err}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "filing read run failed")}
	}
	raw := l.readFilingReadOutput(lane, request.RunID)
	res, err := parseFilingReadResult(raw)
	if err != nil {
		detail := "malformed filing-read output: " + err.Error()
		if attemptErr := l.recordAuxiliaryAttempt(ctx, request.ItemID, auxFilingRead, fingerprint, auxOutcomeMalformed, request.RunID, detail, at); attemptErr != nil {
			return laneOutcome{err: attemptErr}
		}
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), detail)}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return laneOutcome{err: err}
	}
	var suppressed bool
	writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, sup, err := recordFilingReadOutcome(ctx, tx, request.ItemID, request.RunID, res, at)
		suppressed = sup
		return err
	})
	s.Close()
	if writeErr != nil {
		return laneOutcome{err: writeErr}
	}
	outcome := "filing read clean"
	if !res.Clean {
		if suppressed {
			outcome = "filing read flaws suppressed (no-change)"
		} else {
			outcome = "filing read flagged flaws"
		}
	}
	return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), outcome)}
}

// escalateNoSplitFence acts on a fence refusal for an item whose design answer was
// SPLIT-ANSWER: no-split. The designer has already answered and the cohesive candidate
// still cannot fit the item's fence, so the item climbs the ladder: a whale-status
// conflict when a whale is attached (drain:whaleBoundPromote hands it to the owner after
// the bound), an owner conflict with its notice otherwise. It never stays on a prose mover.
func (l *Loop) escalateNoSplitFence(ctx context.Context, c Candidate) error {
	var answered bool
	var intakeSource string
	if err := l.readStore(ctx, func(r *store.Reader) error {
		_, noSplit, err := readSplitCallsForPlannerForItems(r, []string{c.ItemID})
		_, answered = noSplit[c.ItemID]
		if err != nil || !answered {
			return err
		}
		return r.QueryRow(`SELECT COALESCE(intake_source, '') FROM items WHERE item_id = ?`, c.ItemID).Scan(&intakeSource)
	}); err != nil || !answered {
		return err
	}
	conflict := item.Conflict{
		ConflictID:      escalation.NoSplitConflictPrefix + c.RunID,
		ItemID:          c.ItemID,
		RunID:           c.RunID,
		Text:            fmt.Sprintf("Run %s was refused by the fence (%s) after the design seat answered SPLIT-ANSWER: no-split, so the cohesive change cannot be split to fit. %s", c.RunID, ReasonBoundaryScopeEscape, escalation.NoSplitFenceRemedy(c.ItemID, intakeSource)),
		Status:          "raised",
		WaitingOn:       "design",
		BlockedCriteria: []string{},
	}
	conflict.Status, conflict.WaitingOn, conflict.Mover = "whale", "whale", "whale"
	return l.saveBlockConflict(ctx, conflict)
}
