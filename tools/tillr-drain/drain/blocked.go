package drain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/settleddecisions"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

// conflictDecision gives the design seat exactly one dispatch for a raised report.
// The pending-work record takes over after claim. A quota refusal raises the
// conflict again; other unanswered terminal attempts keep their disposition.
//
// The attempt is the planner's one count (nextAttempt), the same one the run id is made
// from. A count of prior runs alone skips a judged run, so it once named run a13 under
// attempt 12 and reused the a12 dispatch's decision id.
func conflictDecision(p *planner, row itemRow, c item.Conflict) Decision {
	d := Decision{ItemID: row.ItemID, Seat: c.WaitingOn, ConflictID: c.ConflictID, Attempt: p.NextAttempt(row.ItemID), From: "held", Action: ActionHold, Reason: ReasonConflictDesign, BlockConflict: &c}
	switch {
	case c.Status == "question":
		_, d.QuestionID, _ = strings.Cut(c.QuestionRef, "#")
		d.Reason = ReasonQuestionOpen
		if c.QuestionRemovedHead != "" {
			d.Reason = ReasonQuestionRemoved
			d.Seat = "operator"
		}
	case c.WaitingOn == "owner" && p.Tick.OwnerMigration && (c.Mover == "" || c.Mover == "owner"):
		if exclReason, exclDeferred := p.ExclusiveStartHold(row.ItemID, row.Exclusive); exclReason != "" {
			d.Reason, d.DeferredBy = exclReason, exclDeferred
			break
		}
		// This deterministic conversion is a real command run, not an owner hold.
		if lane, ok := p.FreeLaneForItem(row.ItemID, row.Express); ok {
			p.AssignLane(lane)
			d.Action, d.From, d.To, d.LaneID = ActionDispatch, "queued", "running", lane
			d.Seat, d.BlockConflict = "design", &c
			origin := c.DesignRunID
			if origin == "" {
				origin = c.RunID
			}
			report := "Original report from run `" + origin + "`:\n\n" + ownerReport(c) + "\nNEXT-ACTOR: owner\nRESULT: blocked\n"
			d.RunRequest = commandRequest(WorkflowStage{Command: []string{"sh", "-c", "printf '%s' \"$1\"", "owner-question", report}}, row.ItemID, lane, attemptRunID(row.ItemID, d.Attempt))
			p.RecordPlannedStart(row.ItemID, row.Exclusive, d.RunRequest.RunID)
		} else {
			d.Reason = ReasonNoLane
		}
	case c.WaitingOn == "owner" && c.Status != "question":
		c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
		c.Text += "\n\nOwner escalation is obsolete. The design seat must settle this from documents, amend the owning design, or author a contextualized Vantage OQ-* open question in that design for a genuine owner-only decision."
		return p.ConflictDecision(row, c)
	case c.WaitingOn == "whale" && strings.Contains(c.Text, escalation.TypedDiagnosisMarker):
		d.Seat = "drain"
		d.Reason = ReasonSettleFailed
		d.DeferredBy = c.DesignRunID
		if d.DeferredBy == "" {
			d.DeferredBy = c.RunID
		}
	case c.WaitingOn == "whale":
		d.Reason = ReasonConflictWhale
		d.DeferredBy = c.DesignRunID
	case (row.IntakeSource == item.IntakeSourceGenerated || IsGeneratedItem(row.ItemID)) && !p.FiledRequests[row.ItemID]:
		d.Action = ActionHold
		d.From = "held"
		d.Seat = "drain"
		d.Reason = ReasonSettleFailed
		d.DeferredBy = c.DesignRunID
		if d.DeferredBy == "" {
			d.DeferredBy = c.RunID
		}
	case c.Status != "raised" && !awaitingFinishedDesignRun(p, row.ItemID, c):
	case p.Policy == nil:
		d.Reason = ReasonNoPolicy
	case len(p.Policy.SeatList("design")) == 0:
		d.Reason = ReasonNoPolicy
	default:
		// Reopening a failed design run is not a fresh seat choice, unless the
		// active profile removed that backend or moved design to an open one.
		failedBackend := failedBackendFor(p, row.ItemID, c.DesignRunID)
		backend := failedBackend
		var move *BackendMove
		open := !p.Shut[backend]
		if backend == "" {
			backend = p.Policy.SeatList("design")[0]
			open = p.Policy.SeatMayStart(row.ItemID, "design", backend, p.Shut)
		} else {
			target, m, ok := resolveStepBackend(p.Policy, row.ItemID, "design", backend, p.Shut)
			if !ok {
				d.Seat = "design"
				d.Reason, d.DeferredBy = backendMissingReason(d.Seat, backend), backend
				break
			}
			if m != nil {
				backend, move = target, m
				open = p.Policy.SeatMayStart(row.ItemID, "design", backend, p.Shut)
			}
		}
		if !policyHasBackend(p.Policy, backend) {
			d.Seat = "design"
			d.Reason, d.DeferredBy = backendMissingReason(d.Seat, backend), backend
			break
		}
		if !open {
			d.Reason = ReasonBackendWindow
			d.Seat, d.DeferredBy = "design", backend
			break
		}
		origin := designContinuationWork(c, p.DesignHistory[c.DesignRunID])
		interrupted := false
		if origin != nil {
			for _, prior := range p.Priors[row.ItemID] {
				if prior.RunID == c.DesignRunID {
					interrupted = designInterrupted(origin, prior.Class, prior.EndCause)
					break
				}
			}
		}
		// An interrupted run wrote no mark and resumes its session, so it is never held.
		if move == nil && !interrupted {
			if prior, repeat := designDigestRepeatHold(p, row.ItemID, c); repeat {
				d.Seat, d.Reason, d.DeferredBy = "drain", ReasonSettleFailed, prior
				break
			}
		}
		if exclReason, exclDeferred := p.ExclusiveStartHold(row.ItemID, row.Exclusive); exclReason != "" {
			d.Reason, d.DeferredBy = exclReason, exclDeferred
			break
		}
		slotOpen := true
		if p.Tick.ItemWorktrees {
			slotOpen = p.AgentSlotOpenFor(row.Express, false, false, "", backend, "design", internalplanner.AuxiliaryWorkClaim(row.ItemID))
		} else {
			slotOpen = p.CapCheckOpen(backend, "design", "", internalplanner.AuxiliaryWorkClaim(row.ItemID))
		}
		hold := func() {
			d.Reason = ReasonNoLane
			if !slotOpen && (p.LastCapHold() != "" || (p.Tick.ItemWorktrees && p.RunningAgentLimit > 0)) {
				d.Reason = p.CapHoldReason()
				d.CapHold = p.LastCapHold()
				if deferred := p.LastCapDeferred(); deferred != "" {
					d.DeferredBy = deferred
				} else {
					d.DeferredBy = activeOrdinaryAgentSummary(p.ActiveOrdinaryAgents)
				}
			}
			if interrupted && p.LastCapHold() == "" {
				d.Reason, d.DeferredBy = ReasonConflictDesign, c.DesignRunID
			}
		}
		if p.Tick.MaxDispatches != nil && p.Dispatched >= *p.Tick.MaxDispatches {
			hold()
			break
		}
		lane, ok := "", false
		if origin != nil {
			lane = origin.Decision.LaneID
			ok = slotOpen && !p.Tick.OutLanes[lane] && (row.Express || !isExpressLane(lane)) && p.RetainedLaneFreeFor(lane, row.ItemID)
			// A killed run can resume only on its old lane. If that lane is
			// unavailable, another eligible lane can start a fresh design session.
			if !ok && slotOpen && (isExpressLane(lane) || interrupted || (p.Tick.ItemWorktrees && isPoolLaneName(lane))) {
				lane, ok = p.FreeLaneForItem(row.ItemID, row.Express)
			}
		} else if slotOpen {
			lane, ok = p.FreeLaneForItem(row.ItemID, row.Express)
		}
		if ok {
			p.AssignLane(lane)
			d.Action, d.From, d.To, d.LaneID = ActionDispatch, "queued", "running", lane
			d.Seat = "design"
			d.SelectSeat = failedBackend == "" || move != nil
			d.BackendMove = move
			d.BlockConflict = &c
			d.RunRequest = p.Request(row.ItemID, lane, backend)
			stampDecisionRequest(d, d.RunRequest)
			if p.Tick.ItemWorktrees {
				p.ClaimAgentSlotFor(row.Express, false, false, lane, d.RunRequest.RunID, backend, "design", internalplanner.AuxiliaryWorkClaim(row.ItemID))
			} else {
				pool := "ordinary"
				if row.Express || isExpressLane(lane) {
					pool = "express"
				}
				p.ClaimCapSlot(backend, "design", lane, pool, d.RunRequest.RunID, internalplanner.AuxiliaryWorkClaim(row.ItemID))
			}
			p.RecordPlannedStart(row.ItemID, row.Exclusive, d.RunRequest.RunID)
		} else {
			hold()
			if d.Reason == ReasonNoLane && origin != nil && p.Tick.OutLanes[origin.Decision.LaneID] {
				d.LaneID = origin.Decision.LaneID
			}
		}
	}
	identifyDecision(&d)
	return d
}

func awaitingFinishedDesignRun(p *planner, itemID string, c item.Conflict) bool {
	if c.Status != "awaiting" || c.WaitingOn != "design" || c.DesignRunID == "" || c.DesignBranchHeadSHA != "" {
		return false
	}
	if work := p.DesignHistory[c.DesignRunID]; work != nil && !work.Done {
		return false
	}
	for _, prior := range p.Priors[itemID] {
		if prior.RunID == c.DesignRunID {
			return prior.Finished && prior.State != string(run.StateRunning)
		}
	}
	if p.LatestFinished[itemID] == c.DesignRunID {
		return true
	}
	var finished bool
	_ = p.WithReader(func(r *store.Reader) error {
		rec, err := terminalRecord(r, c.DesignRunID)
		if err != nil || rec == nil {
			return err
		}
		finished = rec.State != run.StateRunning
		return nil
	})
	return finished
}

func failedBackendFor(p *planner, itemID, runID string) string {
	if runID != "" {
		if work := p.DesignHistory[runID]; work != nil && work.DesignQuotaBackend != "" {
			return work.DesignQuotaBackend
		}
		for _, prior := range p.Priors[itemID] {
			if prior.RunID == runID && prior.BackendFailure {
				return prior.Backend
			}
		}
	}
	return ""
}

func ownerDecisionDesignInstruction(question string) string {
	q := strings.TrimSpace(question)
	if q != "" {
		q = " Context: " + q
	}
	return "This conflict needs no owner hold. Resolve it from the standing rulings and repository evidence. If a genuine owner product choice remains, amend the owning design document and add a contextualized Vantage OQ-* open question, with the alternatives and consequences, so the roadmap holds on question-open." + q
}

// leadWithObstacleFinding puts the obstacle's finding, the field that names why it
// blocks, ahead of the report, so the first line of the stored reason says why.
func leadWithObstacleFinding(text string, obstacle Obstacle) string {
	for _, field := range []string{"QUESTION", "EVIDENCE", "MISSING", "CHECKS"} {
		if finding := obstacle.Field(field); finding != "" {
			return finding + "\n\n" + text
		}
	}
	return text
}

func (l *Loop) saveBlockConflict(ctx context.Context, c item.Conflict) error {
	return l.saveBlockConflictWithQuota(ctx, c, "")
}

func (l *Loop) saveBlockConflictWithQuota(ctx context.Context, c item.Conflict, backend string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var landingAnswer *landingAnswerPublication
	if c.Status == "owner" || (c.WaitingOn == "owner" && c.Status != "question") {
		c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
		c.Text += "\n\n" + ownerDecisionDesignInstruction(c.Text)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		// Recording a conflict moves the item to blocked, which item refuses for a
		// terminal item. Such an item gets no conflict: its run is settled unjudged.
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "blocked-report"); err != nil {
			return err
		}
		hasLanded, err := obstacles.HasLanded(tx.Reader(), c.ItemID)
		if err != nil {
			return err
		}
		if hasLanded {
			c.Text = obstacles.StripCloseRemedy(c.Text)
		}
		now := l.cfg.Now().UTC()
		if err := recordConflictWithRecovery(tx, c, now); err != nil {
			return err
		}
		if backend != "" {
			if err := appendEffect(tx, designQuotaRefusedKind, c.DesignRunID, backend, now); err != nil {
				return err
			}
		}
		if c.Status == "answered" {
			obstacleCall, err := isObstacleCallRun(tx.Reader(), c.RunID)
			if err != nil {
				return err
			}
			if obstacleCall {
				var err error
				landingAnswer, err = l.answerLandingRefusal(tx, Candidate{RunID: c.RunID}, refusalPayload{Step: IdenticalRepeatPrefix, Detail: resumedDesignAnswer(c)}, refusalEvidence{}, now)
				return err
			}
		}
		return nil
	})
	if err == nil {
		if publishErr := publishLandingAnswer(landingAnswer); publishErr != nil {
			return publishErr
		}
		if IsRemoteSyncItem(c.ItemID) {
			who, reason := remoteSyncObstacleMover(parseObstacle(c.Text).Kind)
			if c.WaitingOn == "whale" {
				who = "whale"
			}
			l.escalateRemoteSyncPushState(ctx, c.ItemID, who, reason)
		}
	}
	return err
}

func (l *Loop) reportedBlock(ctx context.Context, d Decision, log string) error {
	// Settlement supplies this run's pinned extracted report, or its legacy
	// plain-text log. Never read the reusable lane's report from here.
	text := strings.TrimSpace(log)
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.RunRequest != nil {
		stage := d.Workflow.Stages[d.NodeIndex]
		kind := statedending.NodeKindForStage(stage.Kind, stage.Seat, stage.Access, stage.ID)
		obs := parseObstacle(text)
		var nextActor, ev string
		switch obs.Kind {
		case ObstacleDefinition:
			nextActor = "design"
			ev = strings.TrimSpace(obs.Fields["CRITERIA"] + " " + obs.Fields["EVIDENCE"])
		case ObstacleOwner:
			nextActor = "owner"
			ev = strings.TrimSpace(obs.Fields["QUESTION"])
		case ObstacleTooling:
			nextActor = "tooling"
			ev = strings.TrimSpace(obs.Fields["PATHS"] + " " + obs.Fields["COMMAND"] + " " + obs.Fields["EVIDENCE"])
		case ObstacleSeat:
			nextActor = "seat"
			ev = strings.TrimSpace(obs.Fields["TRIED"] + " " + obs.Fields["MISSING"])
		case ObstacleTrunk:
			nextActor = "trunk"
			ev = strings.TrimSpace(obs.Fields["CHECKS"] + " " + obs.Fields["BASE"])
		case ObstacleAccess:
			nextActor = "owner"
			ev = strings.TrimSpace(obs.Fields["MISSING"] + " " + obs.Fields["EVIDENCE"])
		}
		if nextActor != "" && ev != "" {
			_ = l.recordNodeEnding(ctx, d, d.RunRequest.RunID, kind, graphstore.Ending{Cause: "objection", NextActor: nextActor, Evidence: ev}, "structured:obstacle")
		} else if d.BlockConflict != nil || stage.Seat == "design" {
			na := designNextActor(text)
			ans := parseRewriteDesignAnswer(nil, nil, text)
			if na == "" && ans.Kind == amendmentSettleNoChange {
				na = DesignNextBuild
			} else if na == "" && ans.Kind == amendmentSettleOwner {
				na = DesignNextOwner
			}
			if na != "" {
				switch ans.Kind {
				case amendmentSettleNoChange:
					ev = ans.NoChangeReason
				case amendmentSettleOwner:
					ev = ans.OwnerObstacle
				}
				if ev == "" {
					ev = text
				}
				_ = l.recordNodeEnding(ctx, d, d.RunRequest.RunID, kind, graphstore.Ending{Cause: "objection", NextActor: na, Evidence: ev}, "structured:obstacle")
			} else {
				_ = l.recordNodeEnding(ctx, d, d.RunRequest.RunID, kind, graphstore.Ending{Cause: "missing-output", Evidence: "obstacle missing next actor or evidence"}, "structured:obstacle")
			}
		} else {
			_ = l.recordNodeEnding(ctx, d, d.RunRequest.RunID, kind, graphstore.Ending{Cause: "missing-output", Evidence: "obstacle missing next actor or evidence"}, "structured:obstacle")
		}
	}
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) && d.RunRequest != nil {
		if obs := parseObstacle(text); obs.Kind == ObstacleTooling && obs.Problem == "" {
			if err := l.forgetNodeSession(ctx, d); err != nil {
				return err
			}
		}
	}
	if d.BlockConflict != nil {
		if isConflictAnswerNode(d, "check") {
			// A check node's non-verdict exits settle in settleConflictCheckNoVerdict. Reaching
			// here would reset the conflict to an empty design run and discard answer's candidate.
			return fmt.Errorf("conflict-answer check node %s reached reportedBlock; it must settle through settleConflictCheckNoVerdict", d.ItemID)
		}
		c := *d.BlockConflict
		c.Text += "\n\nDesign run " + d.RunRequest.RunID + ":\n" + text
		// Only a report that settles an answer sets the answer; any other report, such as a
		// missing actor, clears the answer an earlier design run left on the conflict.
		c.DesignAnswer, c.DesignAnswerRunID = "", ""
		if c.TriageVersion != "" {
			c.DesignRunID = d.RunRequest.RunID
		}
		c.Mover = ""
		if c.TriageVersion == "" && !IsGeneratedItem(c.ItemID) && evidenceClaimsAlreadyFixed(text) {
			// A design answer that says the trunk already satisfies the item is a claim,
			// not a closing: the read-only check decides it.
			claim := Obstacle{Kind: ObstacleDefinition, Fields: map[string]string{"EVIDENCE": text}}
			res, err := l.closingCheckAlreadyOnTrunk(ctx, d, claim)
			if err != nil {
				return err
			}
			if res.Resolved {
				return nil
			}
			if res.Unmet != "" {
				c.DesignRunID = d.RunRequest.RunID
				c.Status, c.WaitingOn, c.Mover = "answered", "build", ""
				c.Text += "\n\n" + res.Unmet
				c.DesignAnswer, c.DesignAnswerRunID = strings.TrimSpace(text+"\n\n"+res.Unmet), d.RunRequest.RunID
				return l.saveBlockConflict(ctx, c)
			}
		}
		if c.TriageVersion == "" {
			if obs := parseObstacle(text); obs.Kind == ObstacleTooling && obs.Problem == "" && designNextActor(text) == "" && !IsGeneratedRepair(c.ItemID) {
				// A design run that names a complete tooling obstacle reports a defective tool,
				// not a missing actor: the loop files or joins its defect item and holds the item.
				return l.holdToolingDefect(ctx, d, obs)
			}
			nextActor := designNextActor(text)
			if nextActor == "" {
				if obs := parseObstacle(text); obs.Kind == ObstacleOwner {
					nextActor = DesignNextOwner
				} else if ans := parseRewriteDesignAnswer(nil, nil, text); ans.Kind == amendmentSettleNoChange {
					nextActor = DesignNextBuild
				}
			}
			switch designReadingOf(false, true, true, nextActor) {
			case designObjectionOwner:
				if parked, err := l.parkOnTrunkOpenQuestion(ctx, d, parseObstacle(text)); err != nil || parked {
					return err
				}
				c.DesignRunID = d.RunRequest.RunID
				c.Status, c.WaitingOn, c.Mover = "whale", "whale", "whale"
				c.Text += "\n\nThe design seat returned an owner request without a committed Vantage OQ. " + escalation.TypedDiagnosisMarker + "; resolve it from settled documents or commit a contextualized OQ-* before retrying."
			case designObjectionBuild:
				// The design seat says the block stands as written: the worker builds it,
				// with no owner act and no design commit.
				if c.DesignRunID == "" {
					c.DesignRunID = d.RunRequest.RunID
				}
				c.Status, c.WaitingOn, c.Mover, c.AnswerDetail = "answered", "build", "", text
				c.DesignAnswer, c.DesignAnswerRunID = strings.TrimSpace(text), d.RunRequest.RunID
				l.reportf("loop: %s conflict %s goes back to its worker: design run %s says the block stands as written\n", c.ItemID, c.ConflictID, d.RunRequest.RunID)
			case designMissingActor:
				// No commit and no actor is a missing output: the design seat states its
				// actor, uncounted, unless this is an identical repeat of an earlier design
				// ending (design_repeat.go). The owner is reached only by an objection naming
				// the owner, the loop's own on a repeat.
				runID := d.RunRequest.RunID
				return l.settleDesignStatement(ctx, c, runID, d.NodeBaseSHA, designCauseMissingActor, "named no next actor", func(c *item.Conflict) {
					c.Status, c.WaitingOn, c.DesignRunID, c.Mover = "raised", "design", "", ""
					c.Text += "\n\nDesign run " + runID + " committed nothing and named no next actor. A design run either commits its answer, or objects with a report line `" + DesignNextActorField + ": owner` (a ruling only the owner can make) or `" + DesignNextActorField + ": build` (the block stands as written and the worker builds it). The design seat is dispatched again to state it."
					l.reportf("loop: %s conflict %s is raised again for the design seat: design run %s named no next actor\n", c.ItemID, c.ConflictID, runID)
				})
			default:
				if err := l.routeEscalation(ctx, &c, false); err != nil {
					return err
				}
			}
		} else {
			ownerOnly := designNextActor(text) == DesignNextOwner || parseObstacle(text).Kind == ObstacleOwner
			if err := l.routeEscalation(ctx, &c, ownerOnly); err != nil {
				return err
			}
		}
		return l.saveBlockConflict(ctx, c)
	}
	c := item.Conflict{ConflictID: "conflict-" + d.RunRequest.RunID, ItemID: d.ItemID, RunID: d.RunRequest.RunID, Text: text, Status: "raised", WaitingOn: "design", BlockedCriteria: []string{}}
	var isRequest bool
	var previous item.Conflict
	var generatedDiagnosedByDesign bool
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		if err := tx.QueryRow(`SELECT COALESCE(body_ref, '') FROM items WHERE item_id = ?`, d.ItemID).Scan(&c.BodyRef); err != nil {
			return err
		}
		var reqErr error
		if isRequest, reqErr = isFiledRequest(tx, d.ItemID); reqErr != nil {
			return reqErr
		}
		if !IsGeneratedItem(d.ItemID) {
			var raw []byte
			if err := tx.QueryRow(`SELECT COALESCE((SELECT payload FROM events WHERE kind=? AND object_type='item' AND object_id=? ORDER BY seq DESC LIMIT 1), '{}')`, item.ConflictKind, d.ItemID).Scan(&raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &previous); err != nil {
				return err
			}
		} else {
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='item' AND object_id=? AND COALESCE(json_extract(payload,'$.design_run_id'), '') != '')`, item.ConflictKind, d.ItemID).Scan(&generatedDiagnosedByDesign); err != nil {
				return err
			}
		}
		rows, err := tx.Query(`SELECT criterion_id FROM item_criteria WHERE item_id = ? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), d.ItemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			if regexp.MustCompile(`\b` + regexp.QuoteMeta(id) + `\b`).MatchString(text) {
				c.BlockedCriteria = append(c.BlockedCriteria, id)
			}
		}
		return rows.Err()
	})
	r.Close()
	if err != nil {
		return err
	}
	// A report that names no criterion is not permission to guess which one it
	// meant. Keep that absence explicit alongside the full report for the designer.
	if len(c.BlockedCriteria) == 0 {
		c.BlockedCriteria = []string{"not stated in report"}
	}
	obstacle := parseObstacle(text)
	if obstacle.Kind == ObstacleAccess {
		if obstacle.Problem == "" && IsTrunkFixer(d.ItemID) {
			if closed, err := l.closeFixerThatNoLongerReproduces(ctx, d, text); err != nil || closed {
				return err
			}
		}
		return l.recordObstacleHold(ctx, d, obstacle)
	}
	if err := l.snapshotConflictProvenance(ctx, &c, obstacle, text, isRequest); err != nil {
		return err
	}
	if !IsGeneratedItem(d.ItemID) && obstacle.Problem == "" && obstacle.Kind == ObstacleTooling && d.RunRequest != nil {
		return l.holdToolingDefect(ctx, d, obstacle)
	}
	if l.nonLanding {
		return l.recordObstacleHold(ctx, d, obstacle)
	}
	if !IsGeneratedItem(d.ItemID) && obstacle.Problem == "" && obstacle.Kind == ObstacleOwner {
		if held, err := l.holdOnCitedQuestion(ctx, d, obstacle); err != nil || held {
			return err
		}
	}
	if !IsGeneratedItem(d.ItemID) && obstacle.Problem == "" && obstacle.Kind == ObstacleDefinition {
		if resolved, err := l.resolveDefinitionAlreadyFixed(ctx, d, obstacle); err != nil {
			return err
		} else if resolved {
			return nil
		}
	}
	if IsTrunkFixer(d.ItemID) && obstacle.Problem == "" {
		if closed, err := l.closeFixerThatNoLongerReproduces(ctx, d, text); err != nil || closed {
			return err
		}
	}
	hasDesignSeat := l.cfg.Policy != nil && len(l.cfg.Policy.SeatList("design")) > 0
	var bypassSettled bool
	if !IsGeneratedItem(d.ItemID) && !repeatedAnsweredObstacle(previous, c, obstacle) && len(c.CitedDecisions) > 0 {
		cited := make([]settleddecisions.Cited, len(c.CitedDecisions))
		for i, cd := range c.CitedDecisions {
			cited[i] = settleddecisions.Cited{Authority: cd.Authority, NamedInRequest: cd.NamedInRequest}
		}
		attached, err := l.foregroundWatchAttached(ctx)
		if err != nil {
			return err
		}
		if bypass, _ := settleddecisions.RouteFirstConflict(cited, isRequest, c.FiledBy, attached); bypass {
			bypassSettled = true
			c.Status, c.WaitingOn, c.DesignRunID, c.Mover = "raised", "design", "", ""
			c.Text += "\n\n" + ownerDecisionDesignInstruction(text)
		}
	}
	if IsGeneratedItem(d.ItemID) {
		// A generated item has no design block of its own to amend; non-owner obstacles,
		// worker-raised NEXT-ACTOR: owner, and first identical repeats route to designer
		// first (if configured), then whale (if active) -> owner. Owner and access
		// obstacles go directly to owner. Any other report returns to the worker.
		if question := generatedQuestion(d.ItemID, obstacle); obstacle.Problem == "" && question != "" {
			if obstacle.Kind == ObstacleOwner || obstacle.Kind == ObstacleAccess {
				if hasDesignSeat {
					c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
					c.Text += "\n\n" + ownerDecisionDesignInstruction(text)
				} else {
					if err := l.routeEscalation(ctx, &c, false); err != nil {
						return err
					}
				}
			} else if hasDesignSeat {
				c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
			} else if err := l.routeEscalation(ctx, &c, false); err != nil {
				return err
			}
			c.Text += "\n\n" + question
		} else if designNextActor(text) == DesignNextOwner || (d.Seat == "design" && obstacle.Kind == ObstacleOwner) {
			if d.Seat == "design" {
				c.DesignRunID = d.RunRequest.RunID
				c.Status, c.WaitingOn, c.Mover = "whale", "whale", "whale"
				c.Text += "\n\nThe design seat returned an owner request without a committed Vantage OQ. " + escalation.TypedDiagnosisMarker + "; resolve it from settled documents or commit a contextualized OQ-* before retrying."
			} else if hasDesignSeat {
				c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
			} else if err := l.routeEscalation(ctx, &c, false); err != nil {
				return err
			}
		} else if earlier, key, err := l.generatedBlockRepeat(ctx, d.ItemID, d.RunRequest.RunID, obstacle); err != nil {
			return err
		} else if earlier != "" {
			if hasDesignSeat && !generatedDiagnosedByDesign {
				c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
			} else if err := l.routeEscalation(ctx, &c, false); err != nil {
				return err
			}
			c.Text += "\n\n" + generatedRepeatQuestion(d.ItemID, earlier, d.RunRequest.RunID, key)
			l.reportf("loop: %s ended blocked as run %s did (%s): an identical repeat, so it goes to %s\n", d.ItemID, earlier, key, c.WaitingOn)
		} else {
			c.WaitingOn, c.Status, c.Mover = "build", "answered", ""
			c.Text += "\n\n" + GeneratedRepairRule
		}
	} else if d.Seat == "design" && (designNextActor(text) == DesignNextOwner || obstacle.Kind == ObstacleOwner) {
		if parked, err := l.parkOnTrunkOpenQuestion(ctx, d, obstacle); err != nil || parked {
			return err
		}
		c.DesignRunID = d.RunRequest.RunID
		c.Status, c.WaitingOn, c.Mover = "whale", "whale", "whale"
		c.Text += "\n\nThe design seat returned an owner request without a committed Vantage OQ. " + escalation.TypedDiagnosisMarker + "; resolve it from settled documents or commit a contextualized OQ-* before retrying."
	} else if repeatedAnsweredObstacle(previous, c, obstacle) {
		if obstacle.Kind == ObstacleOwner || obstacle.Kind == ObstacleAccess {
			if hasDesignSeat {
				c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
				c.Text += "\n\n" + ownerDecisionDesignInstruction(text)
			} else if err := l.routeEscalation(ctx, &c, false); err != nil {
				return err
			}
		} else if err := l.routeEscalation(ctx, &c, false); err != nil {
			return err
		}
		answerRef := previous.AnswerHead
		if answerRef == "" {
			answerRef = previous.DesignRunID
		}
		c.Text += repeatedObstacleMarker + " (run " + previous.RunID + ", answer " + answerRef + "):\n" + workerConflictReport(previous.Text) + "\n\nHeld for the " + c.WaitingOn + ": the next worker reported the same obstacle after the design answer."
	} else if isRequest && isOutsideWorkBuildRequest(d.Seat, c.FiledBy) && obstacle.Problem == "" && (obstacle.Kind == ObstacleDefinition || obstacle.Kind == ObstacleSeat) {
		// An outside-work build report is a tactical request filed by a worker, not
		// authority for the design seat to amend settled documents. Hold it for an
		// operator to refile, retry, or close instead of entering the amendment loop.
		return l.recordObstacleHold(ctx, d, obstacle)
	} else if bypassSettled {
		// First settled-decision conflict bypasses design per D-SDC1 / D-SDC2.
	} else if isRequest && obstacle.Problem == "" && (obstacle.Kind == ObstacleDefinition || obstacle.Kind == ObstacleSeat) && hasDesignSeat {
		// A filed request has no item block, so a definition or seat technical hold
		// goes directly to the existing design seat to answer on the item, amend/split,
		// answer in docs/ without adding an item block, or escalate to owner (D-OD3 / OQ-OD3).
		// When policy maps no design seat, fall through to the recorded obstacle hold
		// rather than faulting the loop on no-policy.
		if instruction := requestObstacleDesignInstruction(obstacle); instruction != "" {
			c.Text += "\n\n" + instruction
		}
	} else if c.BodyRef == "" {
		if isRequest && obstacle.Kind != "" && obstacle.Kind != ObstacleOwner && obstacle.Problem == "" {
			return l.recordObstacleHold(ctx, d, obstacle)
		}
		if hasDesignSeat && previous.TriageVersion == "" && previous.DesignRunID == "" {
			c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
		} else {
			if err := l.routeEscalation(ctx, &c, false); err != nil {
				return err
			}
			if isRequest {
				c.Text += "\n\nDeliver the answer in the next run's brief with: " + retryCommand(d.ItemID, d.RunRequest.RunID, "")
			}
		}
	} else if instruction := obstacleDesignInstruction(obstacle); obstacle.Problem == "" && instruction != "" {
		c.Text += "\n\n" + instruction
	}
	// Legacy conflict holds use the first line as their reason. For an
	// extracted report, or a formatted obstacle report, lead with the finding, not the
	// adapter's heading or the obstacle's kind line.
	if strings.HasPrefix(c.Text, "# run report\n") {
		if _, body, wrapped := strings.Cut(c.Text, "\n---\n"); wrapped {
			c.Text = strings.TrimSpace(body)
			c.Text = leadWithObstacleFinding(c.Text, obstacle)
		}
	} else if strings.HasPrefix(c.Text, ObstacleField+": ") {
		c.Text = leadWithObstacleFinding(c.Text, obstacle)
	}
	if c.WaitingOn == "design" && c.Status == "raised" && !IsGeneratedItem(c.ItemID) {
		l.pinConflictObjectorLineage(ctx, d, &c)
	}
	l.reportf("loop: %s conflict %s waits on %s: %s\n", c.ItemID, c.ConflictID, c.WaitingOn, c.Text)
	if err := l.saveBlockConflict(ctx, c); err != nil {
		return err
	}
	if IsRemoteSyncItem(c.ItemID) && c.Status == "owner" {
		who, reason := remoteSyncObstacleMover(obstacle.Kind)
		l.escalateRemoteSyncPushState(ctx, c.ItemID, who, reason)
	}
	return nil
}

func isOutsideWorkBuildRequest(seat, filedBy string) bool {
	if strings.TrimSpace(seat) != item.SeatBuild {
		return false
	}
	filer := strings.TrimSpace(filedBy)
	return strings.HasPrefix(filer, "worker:") && strings.Contains(strings.TrimPrefix(filer, "worker:"), "/")
}

func (l *Loop) foregroundWatchAttached(ctx context.Context) (bool, error) {
	if l == nil || l.cfg.Store == "" {
		return false, nil
	}
	return escalation.WhaleActive(ctx, l.cfg.Store)
}

func (l *Loop) routeEscalation(ctx context.Context, c *item.Conflict, ownerOnly bool) error {
	if !ownerOnly {
		// Mechanical and repeat conflicts need a typed drain-owned clearing path;
		// the conflict remains available for diagnosis after that fault is cleared.
		runID := c.DesignRunID
		if runID == "" {
			runID = c.RunID
		}
		if err := l.holdItemFault(ctx, Candidate{ItemID: c.ItemID, RunID: runID}, ReasonSettleFailed,
			"conflict "+c.ConflictID+" needs drain diagnosis: "+c.Text); err != nil {
			return err
		}
	}
	route := escalation.RouteEscalation(escalation.Input{OwnerOnly: ownerOnly})
	c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
	return nil
}

// snapshotConflictProvenance records, on a conflict about to be saved, the obstacle kind,
// the request's filer and the settled decisions the report broke, as they stand now. It
// changes no routing: it only fills the optional provenance fields. Only a complete
// definition obstacle is checked against the closed settled-decision index.
func (l *Loop) snapshotConflictProvenance(ctx context.Context, c *item.Conflict, o Obstacle, text string, isRequest bool) error {
	if o.Problem != "" {
		return nil
	}
	c.ObstacleKind = o.Kind
	var rows []settleddecisions.StoreRow
	var words string
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		if isRequest {
			by, err := item.RequestFiler(tx, c.ItemID)
			if err != nil {
				return err
			}
			c.FiledBy = by
			raw, err := item.RequestWords(tx, c.ItemID)
			if err != nil {
				return err
			}
			words = string(raw)
		}
		if o.Kind != ObstacleDefinition {
			return nil
		}
		found, err := tx.Query(`SELECT decision_id, text, decided_by FROM decisions WHERE status = 'active' ORDER BY decision_id`)
		if err != nil {
			return err
		}
		defer found.Close()
		for found.Next() {
			var row settleddecisions.StoreRow
			if err := found.Scan(&row.ID, &row.Text, &row.DecidedBy); err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return found.Err()
	})
	r.Close()
	if err != nil || o.Kind != ObstacleDefinition {
		return err
	}
	declared := o.List("DECISIONS")
	evidence := o.Field("EVIDENCE")
	if evidence == "" {
		evidence = text
	}
	match := settleddecisions.Build(rows, l.trunkDocs(ctx)).Verify(declared, evidence, words)
	for _, d := range match.Decisions {
		c.CitedDecisionIDs = append(c.CitedDecisionIDs, d.ID)
		c.CitedDecisions = append(c.CitedDecisions, item.CitedDecision{ID: d.ID, Authority: d.Authority, Source: d.Source, Summary: d.Summary, NamedInRequest: isRequest && match.Named[d.ID]})
	}
	c.UnverifiedDecisions = match.Unverified
	return nil
}

// trunkDocs reads the tracked Markdown under docs/ at the trunk ref. A read that fails
// yields no documents, so the index then rests on the store's decisions alone: the
// snapshot is provenance and never gates the conflict being recorded.
func (l *Loop) trunkDocs(ctx context.Context) []settleddecisions.Doc {
	sha, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		l.reportf("loop: settled-decision index reads no documents: %v\n", err)
		return nil
	}
	names, err := l.git(ctx, l.cfg.Root, "ls-tree", "-r", "--name-only", "-z", sha, "--", "docs/")
	if err != nil {
		l.reportf("loop: settled-decision index reads no documents: %v\n", err)
		return nil
	}
	var docs []settleddecisions.Doc
	for _, name := range strings.Split(names, "\x00") {
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		body, err := l.git(ctx, l.cfg.Root, "show", sha+":"+name)
		if err != nil {
			l.reportf("loop: settled-decision index skips %s: %v\n", name, err)
			continue
		}
		docs = append(docs, settleddecisions.Doc{Path: name, Body: []byte(body)})
	}
	return docs
}

func (l *Loop) blockReference(ctx context.Context, id string) (string, error) {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer r.Close()
	var ref string
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		return tx.QueryRow(`SELECT COALESCE(body_ref, '') FROM items WHERE item_id = ?`, id).Scan(&ref)
	})
	return ref, err
}

// workerForkPoint is the commit the worker's own changes are measured from. A candidate's
// recorded base can predate trunk commits its head already sits on (a lane rebased onto a
// newer trunk), and the block differs across that gap by the trunk's edits, not the
// worker's. When the head's merge-base with the trunk is a descendant of the recorded base,
// it is the fork point; otherwise the recorded base stands.
func (l *Loop) workerForkPoint(ctx context.Context, c Candidate) string {
	if c.BaseSHA == "" || c.HeadSHA == "" {
		return c.BaseSHA
	}
	mb, err := l.git(ctx, c.Worktree, "merge-base", c.HeadSHA, l.trunkRef())
	mb = strings.TrimSpace(mb)
	if err != nil || mb == "" || mb == c.BaseSHA || mb == strings.TrimSpace(c.HeadSHA) {
		return c.BaseSHA
	}
	if _, err := l.git(ctx, c.Worktree, "merge-base", "--is-ancestor", c.BaseSHA, mb); err != nil {
		return c.BaseSHA
	}
	return mb
}

// definitionChanged compares the pinned blobs, not the lane's mutable filesystem.
// Unrelated sections of the same document remain outside the protected block.
func (l *Loop) definitionChanged(ctx context.Context, c Candidate, ref string) (bool, error) {
	file, _, _ := strings.Cut(ref, "#")
	if file == "" {
		return false, nil
	}
	if filepath.IsAbs(file) || strings.HasPrefix(filepath.Clean(file), "..") {
		return false, Usagef("item block %s is not repository-relative", ref)
	}
	if mirror, err := l.mirroredDesign(ctx, c, ref); err != nil || mirror {
		return false, err
	}
	bodies, raws := []string{}, []string{}
	for _, sha := range []string{l.workerForkPoint(ctx, c), c.HeadSHA} {
		// A deleted/new blob is an explicit input; other git failures are errors.
		files, err := l.git(ctx, c.Worktree, "ls-tree", "--name-only", sha, "--", file)
		if err != nil {
			return false, err
		}
		if strings.TrimSpace(files) == "" {
			bodies, raws = append(bodies, "document missing"), append(raws, "")
			continue
		}
		raw, err := l.git(ctx, c.Worktree, "show", sha+":"+file)
		if err != nil {
			return false, err
		}
		bodies, raws = append(bodies, item.DefinitionBodyContent(ref, c.ItemID, []byte(raw))), append(raws, raw)
	}
	if bodies[0] == bodies[1] {
		return false, nil
	}
	// A conflict-fix run (a returned conflict resume node) of a
	// candidate the loop retired may carry that retirement: the prepared head it re-applies
	// holds the loop's own commit removing this block. That removal is the loop's, not the
	// worker's, so the head is compared against exactly what the loop's retirement makes of
	// this base — never excused as any edit to the block.
	if raws[0] != "" && raws[1] != "" {
		origRunID, err := l.priorConflictRunID(ctx, c.ItemID)
		if err != nil {
			return false, err
		}
		if origRunID != "" {
			retired, err := l.retiredOriginal(ctx, origRunID)
			if err != nil {
				return false, err
			}
			if retired {
				if text, found := item.RetireItemBlock(raws[0], c.ItemID); found && item.DefinitionBodyContent(ref, c.ItemID, []byte(text)) == bodies[1] {
					return false, nil
				}
			}
		}
	}
	return true, nil
}

// mirroredDesign reports whether ref is a mirrored design item's whole design document:
// an item-design-<slug> row that `tillr item sync` made for a roadmap-linked design, whose
// body_ref names the document with no anchor while the base holds no item block for it.
// That document is the item's work product, not a definition the worker was handed, so
// editing it is the work itself. On 2026-11-27 the fence refused every such candidate as
// a worker editing its own item block, and no mirrored design item could land.
func (l *Loop) mirroredDesign(ctx context.Context, c Candidate, ref string) (bool, error) {
	file, anchor, _ := strings.Cut(ref, "#")
	if anchor != "" || (!isDesignItemWithSource(c.Kind, c.IntakeSource, c.ItemID) && !strings.HasPrefix(c.ItemID, "item-graduate-")) {
		return false, nil
	}
	raw, err := l.fileAt(ctx, c.Worktree, c.BaseSHA, file)
	if err != nil {
		return false, err
	}
	return !item.DefinitionBlockExists(file, c.ItemID, []byte(raw)), nil
}

// priorConflictRunID returns the run_id of itemID's most recent refusal when that refusal
// was a squash conflict (RefusalConflict), or "" otherwise.
func (l *Loop) priorConflictRunID(ctx context.Context, itemID string) (string, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var runID string
	var raw []byte
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT COALESCE(object_id, ''), payload FROM events WHERE kind = ? AND object_type = 'run' AND json_extract(payload, '$.item_id') = ? ORDER BY seq DESC LIMIT 1`, RefusalKind, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&runID, &raw); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil || raw == nil {
		return "", err
	}
	var payload struct {
		Step string `json:"step"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", err
	}
	if payload.Step != RefusalConflict {
		return "", nil
	}
	return runID, nil
}

// answerDefinitionError is a landed answer whose document does not declare its item as
// the trunk now holds it: that one item's condition, held as its fault, never the loop's.
type answerDefinitionError struct{ detail string }

func (e *answerDefinitionError) Error() string { return e.detail }

// answerStatementError is a landed answer's n1 statement that the store refuses when it is filed
// (for example a split part over the request criteria cap). The write that raised it is rolled
// back whole, and the statement is refused back to design instead of held as settle-failed (D-WBE7).
type answerStatementError struct {
	kind   string
	detail string
}

func (e *answerStatementError) Error() string { return e.detail }

// answerBlock records a landed design answer: the trunk's document is synced and the
// conflict answered for the build seat. A prose-rewrite item is generated, never declared,
// and its block is its original item's (item.ProseRewriteOriginal), so the document is
// read for that id. A document that does not declare the item holds only that item
// (definition-sync-failed, whose mover corrects the definition): on 2026-11-17 the check
// read a rewrite item's own id, failed, and stopped the loop twice.
func (l *Loop) answerBlock(ctx context.Context, candidate Candidate) error {
	err := l.recordBlockAnswer(ctx, candidate)
	var held *answerDefinitionError
	if errors.As(err, &held) {
		return l.holdItemFault(ctx, candidate, ReasonDefinitionSyncFailed, held.detail)
	}
	var refused *answerStatementError
	if errors.As(err, &refused) {
		return l.refuseObstacleAmendment(ctx, *candidate.BlockConflict, statementRunID(candidate), refused.kind, refused.detail)
	}
	return err
}

// committedDesignQuestion names the open Vantage OQ that a landed answer commit adds to its design
// document, when the commit is an OQ-only change to that design document: it changes no other
// path (in particular not the companion plan), removes no line, re-states no question the design
// already carried at BaseSHA, and adds at least one open question. Such an answer has no definition to sync
// for the item: if the document does not declare the item (answerDefinitionError), the item parks on
// the committed question rather than faulting definition-sync-failed. It returns the reference
// (design document, "#", OQ id), or "" when the answer is not such a commit.
func (l *Loop) committedDesignQuestion(ctx context.Context, candidate Candidate, file string) string {
	if file == "" || l.cfg.Root == "" || candidate.BaseSHA == "" || candidate.HeadSHA == "" || candidate.BaseSHA == candidate.HeadSHA {
		return ""
	}
	design := file
	if strings.HasSuffix(file, "-plan.md") {
		design = strings.TrimSuffix(file, "-plan.md") + ".md"
	}
	out, err := l.git(ctx, l.cfg.Root, "diff-tree", "-r", "--name-only", "--no-renames", candidate.BaseSHA, candidate.HeadSHA)
	if err != nil {
		return ""
	}
	paths := strings.Fields(out)
	if len(paths) != 1 || paths[0] != design {
		return ""
	}
	// The commit must only add lines: any removed or re-worded line is an edit to a question the
	// design already carried, not an addition of an open one.
	stat, err := l.git(ctx, l.cfg.Root, "diff", "--numstat", "--no-renames", candidate.BaseSHA, candidate.HeadSHA, "--", design)
	if err != nil {
		return ""
	}
	fields := strings.Fields(stat)
	if len(fields) < 2 || fields[1] != "0" {
		return ""
	}
	text, err := l.fileAt(ctx, l.cfg.Root, candidate.HeadSHA, design)
	if err != nil {
		return ""
	}
	// Only a question the answer itself adds counts. Every question the design carried at BaseSHA
	// must survive unchanged in state (an answer that settles or re-words an old question is not an
	// OQ-only addition), and the question chosen is the first new open one in document order.
	before := map[string]string{}
	if old, err := l.fileAt(ctx, l.cfg.Root, candidate.BaseSHA, design); err == nil {
		for id, state := range vantageQuestionStates(design, []byte(old)) {
			before[id] = state
		}
	}
	after := vantageQuestionStates(design, []byte(text))
	for id := range before {
		if state, ok := after[id]; !ok || state != before[id] {
			return ""
		}
	}
	for _, q := range vantageQuestionsOrdered(design, []byte(text)) {
		if _, existed := before[q.ID]; !existed && after[q.ID] != docquestions.QuestionAnswered {
			if !l.additionsStayInQuestion(ctx, candidate, design, text, q) {
				return ""
			}
			return design + "#" + q.ID
		}
	}
	return ""
}

// additionsStayInQuestion reports whether every line the answer added to the design document lies
// inside the question's own block (its list item, through the indented lines that continue it), so
// a decision appended elsewhere in the same document is not mistaken for an OQ-only answer.
func (l *Loop) additionsStayInQuestion(ctx context.Context, candidate Candidate, design, text string, q docquestions.Question) bool {
	diff, err := l.git(ctx, l.cfg.Root, "diff", "-U0", "--no-renames", candidate.BaseSHA, candidate.HeadSHA, "--", design)
	if err != nil {
		return false
	}
	lines := strings.Split(text, "\n")
	start, end := questionBlockBounds(lines, q.Line)
	// The Open Questions heading that introduces the block may be part of the same addition.
	from := start
	for k := start - 1; k >= 1; k-- {
		if strings.TrimSpace(lines[k-1]) == "" {
			continue
		}
		if openQuestionsHeadingRe.MatchString(lines[k-1]) {
			from = k
		}
		break
	}
	for _, h := range hunkHeaderRe.FindAllStringSubmatch(diff, -1) {
		first, _ := strconv.Atoi(h[1])
		count := 1
		if h[2] != "" {
			count, _ = strconv.Atoi(h[2])
		}
		for n := first; n < first+count; n++ {
			if n < from || n > end {
				if n-1 < len(lines) && strings.TrimSpace(lines[n-1]) == "" {
					continue
				}
				return false
			}
		}
	}
	return true
}

// openQuestionsHeadingRe matches the heading that introduces a document's Open Questions section.
var openQuestionsHeadingRe = regexp.MustCompile(`(?i)^#{1,6}\s+(?:\d+(?:\.\d+)*\.?\s+)?Open\s+Questions\b`)

// hunkHeaderRe reads the new-side start and length of a unified diff hunk.
var hunkHeaderRe = regexp.MustCompile(`(?m)^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@`)

// questionBlockBounds returns the 1-based first and last line of the list item that carries the
// question at line (its directive line). The item starts at the nearest column-0 line at or above
// it and runs through the indented lines after it; blank lines inside it are part of it.
func questionBlockBounds(lines []string, line int) (int, int) {
	start := line
	for k := line; k > 1; k-- {
		prev := lines[k-2]
		if strings.TrimSpace(prev) == "" || prev[0] == ' ' || prev[0] == '\t' {
			continue
		}
		start = k - 1
		break
	}
	end := line
	for end < len(lines) {
		next := lines[end]
		if strings.TrimSpace(next) == "" {
			end++
			continue
		}
		if next[0] != ' ' && next[0] != '\t' {
			break
		}
		end++
	}
	return start, end
}

// vantageQuestionsOrdered lists a document's Vantage OQs in document order.
func vantageQuestionsOrdered(relPath string, raw []byte) []docquestions.Question {
	var qs []docquestions.Question
	for _, q := range docquestions.ParseDocument(relPath, raw, docquestions.DefaultStages()).Questions {
		if q.ID != "" {
			qs = append(qs, q)
		}
	}
	return qs
}

// vantageQuestionStates maps every question id a document carries to its state, whatever the state.
func vantageQuestionStates(relPath string, raw []byte) map[string]string {
	states := map[string]string{}
	for _, q := range docquestions.ParseDocument(relPath, raw, docquestions.DefaultStages()).Questions {
		if q.ID != "" {
			states[q.ID] = q.State
		}
	}
	return states
}

// vantageQuestionOrder lists the ids of a document's Vantage OQs in document order.
func vantageQuestionOrder(relPath string, raw []byte) []string {
	var ids []string
	for _, q := range docquestions.ParseDocument(relPath, raw, docquestions.DefaultStages()).Questions {
		if q.ID != "" {
			ids = append(ids, q.ID)
		}
	}
	return ids
}

func (l *Loop) recordBlockAnswer(ctx context.Context, candidate Candidate) error {
	return l.recordBlockAnswerThen(ctx, candidate, nil)
}

// recordBlockAnswerThen records the answer and, when it is recorded, runs then in the
// same transaction (a held answer's fault is cleared with its answer).
func (l *Loop) recordBlockAnswerThen(ctx context.Context, candidate Candidate, then func(*store.Tx) error) error {
	c := *candidate.BlockConflict
	var amendRaw, splitRaw []byte
	if c.QuestionRef == "" && c.TriageVersion == "" && c.BodyRef == "" && candidate.LaneID != "" && candidate.RunID != "" {
		amendRaw, splitRaw = l.readRewriteAnswerFiles(candidate.LaneID, statementRunID(candidate))
	}
	return l.recordBlockAnswerWith(ctx, candidate, amendRaw, splitRaw, then)
}

// statementRunID is the design run whose statement files a candidate answers with: the
// conflict-answer n1 run for a conflict-answer check (n2), else the candidate's own run (D-WBE7).
func statementRunID(candidate Candidate) string {
	if candidate.AnswerRunID != "" {
		return candidate.AnswerRunID
	}
	return candidate.RunID
}

// statementRefusal types a store refusal of an n1 statement as an answerStatementError, so the
// write rolls back and answerBlock refuses the statement. Any other error propagates unchanged.
func statementRefusal(kind string, err error) error {
	if isStatementRejection(err) {
		return &answerStatementError{kind: kind, detail: err.Error()}
	}
	return err
}

// recordBlockAnswerWith is recordBlockAnswerThen with a filed request's amendment bytes passed
// in, so a caller that already read and validated them records those bytes and no second read
// can swap them for an empty answer.
func (l *Loop) recordBlockAnswerWith(ctx context.Context, candidate Candidate, amendRaw, splitRaw []byte, then func(*store.Tx) error) error {
	c := *candidate.BlockConflict
	stmtRun := statementRunID(candidate)
	blockID := c.ItemID
	if original := item.ProseRewriteOriginal(c.ItemID); original != "" {
		blockID = original
	}
	file, _, _ := strings.Cut(c.BodyRef, "#")
	// A filed request has no item block (validateRequest refused any touch of one before the
	// gate), so there is no document to read or sync for its answer.
	var raw string
	if file != "" {
		showRef := l.trunkRef()
		repoDir := l.cfg.Root
		if candidate.LandingKind != "early" && candidate.BlockConflict != nil && candidate.BlockConflict.ObjectorHeadSHA != "" && !candidate.ConflictAnswerOnTrunk && candidate.HeadSHA != "" {
			showRef = candidate.HeadSHA
			if candidate.Worktree != "" {
				repoDir = candidate.Worktree
			}
		}
		var err error
		if raw, err = l.git(ctx, repoDir, "show", showRef+":"+file); err != nil {
			// A graduation deletes its source design document on purpose (design seat `git rm`):
			// its answer has no document to sync, so an absent file is not a settle failure.
			// Any other item, or a file present but unreadable, still fails.
			if !strings.HasPrefix(c.ItemID, "item-graduate-") || !l.docAbsentAt(ctx, repoDir, showRef, file) {
				return err
			}
			file, raw = "", ""
		}
	}
	var answerDetail string
	if c.QuestionRef == "" {
		answerDetail = l.designAnswerSummary(ctx, candidate, file)
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var trunkTip string
	var landingAnswer *landingAnswerPublication
	var answerLead string
	// A filed request has no document body, so a design commit that records no answer and no
	// amendment answers with its commit message: the design seat's own answer text.
	commitAnswer := ""
	if file == "" {
		commitAnswer = l.designCommitAnswer(ctx, candidate.HeadSHA)
	}
	if !l.nonLanding && l.cfg.Root != "" {
		if tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef()); err == nil && tip != "" {
			trunkTip = tip
			_, _ = l.refreshTrunkCache(ctx, trunkTip)
		}
	}
	// The git reads for a parked answer run before the write transaction (git is refused inside it).
	committedRef := l.committedDesignQuestion(ctx, candidate, file)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		// An answered conflict returns its item to the queue; a terminal item stays put.
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "conflict-answer"); err != nil {
			return err
		}
		if c.DesignAnswer != "" && c.DesignAnswerRunID == candidate.RunID {
			answerLead = strings.TrimSpace(c.DesignAnswer)
		}
		if file != "" {
			if err := l.syncAnswerBlock(ctx, tx, c, blockID, file, raw); err != nil {
				var undeclared *answerDefinitionError
				if !errors.As(err, &undeclared) || committedRef == "" {
					return err
				}
				c.QuestionRef, c.QuestionRunID = committedRef, candidate.RunID
			}
		}
		if c.QuestionRef != "" {
			c.QuestionHead, c.AnswerHead, c.AnswerDetail = candidate.HeadSHA, "", ""
			c.Status, c.WaitingOn, c.Mover = "question", "owner", ""
			if err := recordConflictWithRecovery(tx, c, l.cfg.Now().UTC()); err != nil {
				return err
			}
		} else if ans := parseRewriteDesignAnswer(amendRaw, splitRaw, ""); ans.Kind == amendmentSettleSplit {
			statement, err := parseSplitStatement(ans.Raw)
			if err != nil {
				return statementRefusal("split statement", err)
			}
			if _, err := item.FileSplit(ctx, tx, c.ItemID, statement, l.cfg.Now().UTC()); err != nil {
				return statementRefusal("split statement", err)
			}
			c.Status, c.WaitingOn, c.Mover = "closed", "build", ""
			c.DesignRunID, c.AnswerHead, c.AnswerDetail = stmtRun, candidate.HeadSHA, "Split statement filed"
			if err := item.RecordConflict(tx, c, l.cfg.Now().UTC()); err != nil {
				return err
			}
		} else if len(amendRaw) > 0 {
			c.AnswerHead = candidate.HeadSHA
			if _, updated, err := recordObstacleAmendment(ctx, tx, c, stmtRun, amendRaw, l.cfg.Now().UTC()); err != nil {
				return statementRefusal("amendment statement", err)
			} else {
				c = updated
				// The recorded amendment is the latest design answer: it leads the resumed result.
				answerLead = strings.TrimSpace(c.AnswerDetail)
			}
		} else {
			if candidate.LandingKind != "early" && c.ObjectorHeadSHA != "" && !candidate.ConflictAnswerOnTrunk && candidate.HeadSHA != "" {
				c.DesignRunID = candidate.RunID
				c.DesignBranchHeadSHA = candidate.HeadSHA
			}
			c.Status, c.WaitingOn, c.Mover, c.AnswerHead, c.AnswerDetail = "answered", "build", "", candidate.HeadSHA, answerDetail
			if err := item.RecordConflict(tx, c, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		if c.Status == "answered" {
			var offeredCall bool
			if err := tx.Reader().QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=?)`, callOffered, c.RunID).Scan(&offeredCall); err != nil {
				return err
			}
			obstacleCall := false
			if offeredCall && !strings.HasPrefix(c.Text, IdenticalRepeatPrefix) {
				var err error
				obstacleCall, err = isObstacleCallRun(tx.Reader(), c.RunID)
				if err != nil {
					return err
				}
			}
			if offeredCall && (strings.HasPrefix(c.Text, IdenticalRepeatPrefix) || obstacleCall) {
				design := candidate
				design.RunID = c.RunID
				body := ""
				if file != "" {
					body = item.DefinitionBodyContent(c.BodyRef, blockID, []byte(raw))
				}
				var detail string
				if obstacleCall {
					lead := answerLead
					if lead == "" {
						lead = commitAnswer
					}
					detail = designAnswerDetail(lead, candidate.HeadSHA, c.AnswerDetail, body)
				} else {
					detail = fmt.Sprintf("Design answer commit: %s", candidate.HeadSHA)
					if c.AnswerDetail != "" {
						detail += "\n" + c.AnswerDetail
					}
					if file != "" {
						detail += "\n" + body
					}
				}
				var err error
				landingAnswer, err = l.answerLandingRefusal(tx, design, refusalPayload{Step: IdenticalRepeatPrefix, Detail: detail}, refusalEvidence{}, l.cfg.Now().UTC())
				if err != nil {
					return err
				}
			}
		}
		if then != nil {
			return then(tx)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := publishLandingAnswer(landingAnswer); err != nil {
		return err
	}
	if trunkTip != "" {
		if _, err := l.refreshTrunkCache(ctx, trunkTip); err != nil {
			return err
		}
		l.signalTrunkProofWake()
	}
	return nil
}

var (
	diffHunkStartRe = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
)

// designAnswerDetail is the payload of a parked obstacle call answered by a design commit. It
// leads with the answer itself: the design run's recorded answer, else the committed document
// body. Then come the commit line and the conflict's answer detail, each only if not already
// shown above, so a truncated tool result still shows the answer.
func designAnswerDetail(lead, headSHA, answerDetail, body string) string {
	lead, answerDetail, body = strings.TrimSpace(lead), strings.TrimSpace(answerDetail), strings.TrimSpace(body)
	if lead == "" {
		lead = body
	}
	detail := fmt.Sprintf("Design answer commit: %s", headSHA)
	if lead != "" {
		detail = lead + "\n" + detail
	}
	if answerDetail != "" && answerDetail != lead {
		detail += "\n" + answerDetail
	}
	if body != "" && body != lead {
		detail += "\n" + body
	}
	return detail
}

// designCommitAnswer is the text of a design commit's message, the answer it carries when no
// answer or amendment is recorded. It is empty when the commit cannot be read.
func (l *Loop) designCommitAnswer(ctx context.Context, head string) string {
	if l.cfg.Root == "" || head == "" {
		return ""
	}
	msg, err := l.git(ctx, l.cfg.Root, "log", "-1", "--format=%B", head)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(msg)
}

// resumedDesignAnswer is the text a parked obstacle call is answered with when a design report
// settles it. It is the latest design run's answer alone: the answer recorded on the conflict,
// else the answer detail, else a one-line pointer to the design run. It never echoes the conflict
// text, which carries the worker's obstacle and the design seat's prompt.
func resumedDesignAnswer(c item.Conflict) string {
	if answer := strings.TrimSpace(c.DesignAnswer); answer != "" {
		return answer
	}
	if detail := strings.TrimSpace(c.AnswerDetail); detail != "" {
		return detail
	}
	return "Design run " + c.DesignRunID + " answered this conflict; its report is recorded on the conflict."
}

// docAbsentAt reports whether file is not in the tree at ref. A failed listing answers false.
func (l *Loop) docAbsentAt(ctx context.Context, dir, ref, file string) bool {
	listed, err := l.git(ctx, dir, "ls-tree", "--name-only", ref, "--", file)
	return err == nil && strings.TrimSpace(listed) == ""
}

func (l *Loop) designAnswerSummary(ctx context.Context, candidate Candidate, file string) string {
	if l.cfg.Root == "" {
		if file != "" && candidate.BlockConflict != nil {
			return fmt.Sprintf("Updated %s", candidate.BlockConflict.BodyRef)
		}
		return ""
	}
	base, head := candidate.BaseSHA, candidate.HeadSHA
	ref := head
	var pathsOut string
	var err error
	if base != "" && head != "" {
		if base == head {
			if file != "" && candidate.BlockConflict != nil {
				return fmt.Sprintf("Updated %s", candidate.BlockConflict.BodyRef)
			}
			return ""
		}
		pathsOut, err = l.git(ctx, l.cfg.Root, "diff-tree", "--no-commit-id", "--name-only", "-r", base, head)
	}
	if err != nil || strings.TrimSpace(pathsOut) == "" {
		base = ""
		if head != "" {
			pathsOut, err = l.git(ctx, l.cfg.Root, "diff-tree", "--no-commit-id", "--name-only", "-r", "--root", head)
		}
		if err != nil || strings.TrimSpace(pathsOut) == "" {
			ref = l.trunkRef()
			pathsOut, err = l.git(ctx, l.cfg.Root, "diff-tree", "--no-commit-id", "--name-only", "-r", "--root", ref)
		}
	}
	var paths []string
	for _, line := range strings.Split(pathsOut, "\n") {
		if p := strings.TrimSpace(line); p != "" {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	var mdRecords, otherRecords []string
	for _, p := range paths {
		if strings.HasSuffix(strings.ToLower(p), ".md") {
			if heading := l.designRecordHeading(ctx, base, ref, p); heading != "" {
				mdRecords = append(mdRecords, fmt.Sprintf("- `%s` — %s", p, heading))
			} else {
				mdRecords = append(mdRecords, fmt.Sprintf("- `%s`", p))
			}
		} else {
			otherRecords = append(otherRecords, fmt.Sprintf("- `%s`", p))
		}
	}
	records := mdRecords
	if len(records) == 0 {
		records = otherRecords
	}
	if len(records) > 0 {
		return "Landed design record(s):\n" + strings.Join(records, "\n")
	}
	if file != "" && candidate.BlockConflict != nil {
		return fmt.Sprintf("Updated %s", candidate.BlockConflict.BodyRef)
	}
	return ""
}

func (l *Loop) designRecordHeading(ctx context.Context, base, ref, path string) string {
	var diffOut string
	var err error
	if base != "" {
		diffOut, err = l.git(ctx, l.cfg.Root, "diff", "-U0", base, ref, "--", path)
	} else {
		diffOut, err = l.git(ctx, l.cfg.Root, "show", "--format=", "-U0", ref, "--", path)
	}
	firstLine := 0
	if err == nil && diffOut != "" {
		for _, line := range strings.Split(diffOut, "\n") {
			if firstLine == 0 {
				if m := diffHunkStartRe.FindStringSubmatch(line); len(m) == 2 {
					if n, convErr := strconv.Atoi(m[1]); convErr == nil {
						firstLine = n
					}
				}
			}
			if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
				if m := markdownHeadingRe.FindStringSubmatch(line[1:]); len(m) == 2 {
					return m[1]
				}
			}
		}
	}
	raw, err := l.git(ctx, l.cfg.Root, "show", ref+":"+path)
	if err != nil {
		raw, err = l.git(ctx, l.cfg.Root, "show", l.trunkRef()+":"+path)
	}
	if err != nil || raw == "" {
		return ""
	}
	return headingForLine(raw, firstLine)
}

var errBranchAnswerPreview = errors.New("branch answer preview")

// branchAnswerAddsTasksOrDependencies reports whether syncing candidate's
// document edit on the branch would create new items or leave candidate's item
// with unsatisfied blocked_by/after dependencies. It runs inside a rolled-back
// write transaction so no premature store state is persisted ahead of trunk.
func (l *Loop) branchAnswerAddsTasksOrDependencies(ctx context.Context, candidate Candidate) bool {
	if l.cfg.Store == "" || candidate.BlockConflict == nil {
		return false
	}
	c := *candidate.BlockConflict
	blockID := c.ItemID
	if original := item.ProseRewriteOriginal(c.ItemID); original != "" {
		blockID = original
	}
	file, _, _ := strings.Cut(c.BodyRef, "#")
	if file == "" || candidate.HeadSHA == "" {
		return false
	}
	repoDir := l.cfg.Root
	if candidate.Worktree != "" {
		repoDir = candidate.Worktree
	}
	raw, err := l.git(ctx, repoDir, "show", candidate.HeadSHA+":"+file)
	if err != nil {
		return false
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false
	}
	defer s.Close()
	rules, err := l.readDefinition(ctx)
	if err != nil {
		rules = defaultDefinition()
	}
	deferForCut := false
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		report, syncErr := l.syncAnswerBlockReport(ctx, tx, c, blockID, file, raw)
		if syncErr != nil {
			return errBranchAnswerPreview
		}
		if len(report.Created) > 0 {
			deferForCut = true
			return errBranchAnswerPreview
		}
		edges, edgeErr := readItemEdges(tx.Reader(), c.ItemID)
		if edgeErr == nil && len(edges) > 0 {
			for _, edge := range edges {
				var targetState string
				var hasFinding bool
				_ = tx.Reader().QueryRow(`SELECT state FROM items WHERE item_id = ?`, edge.Target).Scan(&targetState)
				if targetState == "" || !edgeSatisfied(rules, edge.Kind, targetState, hasFinding) {
					deferForCut = true
					break
				}
			}
		}
		return errBranchAnswerPreview
	})
	return deferForCut
}

// syncAnswerBlock syncs the landed document and refuses an answer whose document does not
// declare the item as the trunk now holds it.
func (l *Loop) syncAnswerBlock(ctx context.Context, tx *store.Tx, c item.Conflict, blockID, file, raw string) error {
	_, err := l.syncAnswerBlockReport(ctx, tx, c, blockID, file, raw)
	return err
}

func (l *Loop) syncAnswerBlockReport(ctx context.Context, tx *store.Tx, c item.Conflict, blockID, file, raw string) (item.SyncReport, error) {
	// A defective verdict routed this item to the design seat (routeDefectiveToDesign), and the
	// answer that amends its criterion lands while that verdict stands. Withdraw the defective
	// verdicts in this transaction first, so sync does not refuse the answer as definition-frozen.
	// A rolled-back preview or a failed sync discards the withdrawal with the rest.
	if _, err := withdrawDefectiveVerdicts(ctx, tx, l.cfg.Now().UTC(), c.ItemID, blockID); err != nil {
		return item.SyncReport{}, err
	}
	docs := []item.SyncDocument{{Path: file, Content: []byte(raw)}}
	if parent := item.CompanionParentPath(file); parent != "" && l.cfg.Root != "" {
		if parentRaw, err := os.ReadFile(filepath.Join(l.cfg.Root, filepath.FromSlash(parent))); err == nil {
			docs = append(docs, item.SyncDocument{Path: parent, Content: parentRaw})
		}
	}
	report, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{
		Root:         l.cfg.Root,
		Partial:      true,
		Documents:    docs,
		QuestionsCmd: l.cfg.QuestionsCmd,
		At:           l.cfg.Now().UTC(),
	})
	if err != nil {
		return item.SyncReport{}, err
	}
	// A finding skips the whole file, so it fails this answer whichever item it names;
	// a frozen definition is that item's alone, and another item's frozen block in the
	// same document is no reason to refuse this one (item-heavy-revert-time-to-verdict
	// was held on 2026-11-18 for a sibling's frozen block).
	frozen := false
	for _, n := range report.Frozen {
		if n.ItemID == blockID {
			frozen = true
		}
	}
	if len(report.Findings) != 0 || frozen {
		return item.SyncReport{}, &answerDefinitionError{detail: fmt.Sprintf("landed conflict answer %s could not sync its definition: %s", c.ConflictID, mustJSON(report))}
	}
	found := false
	for _, ids := range [][]string{report.Created, report.Updated, report.Unchanged} {
		for _, id := range ids {
			if id == blockID {
				found = true
			}
		}
	}
	if !found {
		mirrored, err := isMirroredDesignItem(tx.Reader(), blockID, file)
		if err != nil {
			return item.SyncReport{}, err
		}
		if !mirrored {
			return item.SyncReport{}, &answerDefinitionError{detail: fmt.Sprintf("landed conflict answer %s does not declare item %s in %s", c.ConflictID, blockID, file)}
		}
	}
	return report, nil
}

func isMirroredDesignItem(r *store.Reader, itemID, file string) (bool, error) {
	var hasIntakeSource, hasKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'intake_source')`).Scan(&hasIntakeSource); err != nil {
		return false, err
	}
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return false, err
	}
	intakeCol := "''"
	if hasIntakeSource {
		intakeCol = "COALESCE(intake_source, '')"
	}
	kindCol := "''"
	if hasKind {
		kindCol = "COALESCE(kind, '')"
	}
	var intakeSource, kind, designDoc string
	err := r.QueryRow(
		fmt.Sprintf(`SELECT %s, %s, COALESCE(design_doc, '') FROM items WHERE item_id = ?`, intakeCol, kindCol),
		itemID,
	).Scan(&intakeSource, &kind, &designDoc)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if intakeSource == item.IntakeSourceSyncDesign {
		return true, nil
	}
	cleanFile := filepath.ToSlash(filepath.Clean(file))
	if kind == "design" && designDoc != "" && filepath.ToSlash(filepath.Clean(designDoc)) == cleanFile {
		return true, nil
	}
	return false, nil
}

func isObstacleCallRun(r *store.Reader, runID string) (bool, error) {
	var ok bool
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? AND json_extract(payload,'$.tool')='obstacle')`, callOffered, runID).Scan(&ok)
	if err != nil {
		return false, readFailure(err)
	}
	return ok, nil
}

// closeFixerThatNoLongerReproduces ends a trunk fixer whose worker reports that the named
// failure does not reproduce, instead of holding it for the owner. The report is a claim,
// so the fixer's checks are replayed on the trunk tip, and the fixer closes as resolved
// elsewhere only when every one passes there. An unjudged replay or a check still red on
// the tip leaves the report to the ordinary route.
func (l *Loop) closeFixerThatNoLongerReproduces(ctx context.Context, d Decision, text string) (bool, error) {
	if !noLongerReproducesPhrase.MatchString(text) && !evidenceClaimsAlreadyFixed(text) {
		return false, nil
	}
	replay, ok := l.cfg.Steps.(ReplayStep)
	if !ok {
		return false, nil
	}
	checks, err := l.fixerNamedChecks(ctx, d.ItemID)
	if err != nil || len(checks) == 0 {
		return false, err
	}
	tip, err := heavyGitOutput(ctx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
	if err != nil {
		return false, err
	}
	candidate := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, BaseSHA: tip, HeadSHA: tip, WholeCheckReplay: true}
	if d.RunRequest != nil {
		candidate.RunID = d.RunRequest.RunID
	}
	red, _, known, err := l.redOnTip(ctx, replay, candidate, tip, checks)
	if err != nil || !known || len(red) > 0 {
		return false, err
	}
	reason := "its worker reported that the named failure does not reproduce, and every check the fixer names (" + strings.Join(checks, ", ") + ") passes on the trunk tip " + tip
	if err := l.resolveFixerPassingOnTip(ctx, d.ItemID, tip, checks, reason); err != nil {
		return false, err
	}
	return true, nil
}

func (l *Loop) refuseObstacleAmendment(ctx context.Context, c item.Conflict, runID, kind, errReason string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "conflict-answer-refused"); err != nil {
			return err
		}
		_, err := refuseObstacleStatement(ctx, tx, c, runID, kind, errReason, l.cfg.Now().UTC())
		return err
	})
}

func (l *Loop) settleFiledRequestConflictNoCommit(ctx context.Context, decision Decision, request run.Request, lane, headSHA, baseSHA, log string, at time.Time) (laneOutcome, bool) {
	amendRaw, splitRaw := l.readRewriteAnswerFiles(lane, request.RunID)
	ans := parseRewriteDesignAnswer(amendRaw, splitRaw, log)
	c := *decision.BlockConflict
	switch ans.Kind {
	case amendmentSettleAmended:
		if reason := amendmentClaimsUnlandedDocsEdit(ans.Raw, nil, false); reason != "" {
			if refErr := l.refuseObstacleAmendment(ctx, c, request.RunID, "amendment statement", reason); refErr != nil {
				return laneOutcome{err: refErr}, true
			}
			return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, headSHA, baseSHA, "amendment claimed docs edits without committing")}, true
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}, true
		}
		var landingAnswer *landingAnswerPublication
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			if err := refuseTerminalItem(tx.Reader(), c.ItemID, "conflict-answer"); err != nil {
				return err
			}
			c.AnswerHead = ""
			_, updated, err := recordObstacleAmendment(ctx, tx, c, request.RunID, ans.Raw, at)
			if err != nil {
				return err
			}
			obstacleCall, err := isObstacleCallRun(tx.Reader(), updated.RunID)
			if err != nil {
				return err
			}
			if obstacleCall {
				design := Candidate{ItemID: updated.ItemID, LaneID: lane, RunID: updated.RunID}
				detail := updated.AnswerDetail
				landingAnswer, err = l.answerLandingRefusal(tx, design, refusalPayload{Step: IdenticalRepeatPrefix, Detail: detail}, refusalEvidence{}, at)
				if err != nil {
					return err
				}
			}
			return nil
		})
		s.Close()
		if writeErr != nil {
			if refErr := l.refuseObstacleAmendment(ctx, c, request.RunID, "amendment statement", writeErr.Error()); refErr != nil {
				return laneOutcome{err: refErr}, true
			}
			return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, headSHA, baseSHA, "malformed amendment statement")}, true
		}
		if err := publishLandingAnswer(landingAnswer); err != nil {
			return laneOutcome{err: err}, true
		}
		return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, headSHA, baseSHA, "amendment recorded for conflict")}, true
	case amendmentSettleNoChange:
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}, true
		}
		var landingAnswer *landingAnswerPublication
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			if err := refuseTerminalItem(tx.Reader(), c.ItemID, "conflict-answer"); err != nil {
				return err
			}
			updated, err := recordObstacleNoAmendment(ctx, tx, c, request.RunID, ans.NoChangeReason, at)
			if err != nil {
				return err
			}
			obstacleCall, err := isObstacleCallRun(tx.Reader(), updated.RunID)
			if err != nil {
				return err
			}
			if obstacleCall {
				design := Candidate{ItemID: updated.ItemID, LaneID: lane, RunID: updated.RunID}
				landingAnswer, err = l.answerLandingRefusal(tx, design, refusalPayload{Step: IdenticalRepeatPrefix, Detail: updated.AnswerDetail}, refusalEvidence{}, at)
				if err != nil {
					return err
				}
			}
			return nil
		})
		s.Close()
		if writeErr != nil {
			return laneOutcome{err: writeErr}, true
		}
		if err := publishLandingAnswer(landingAnswer); err != nil {
			return laneOutcome{err: err}, true
		}
		return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, headSHA, baseSHA, "no-amendment recorded for conflict")}, true
	case amendmentSettleSplit:
		statement, err := parseSplitStatement(ans.Raw)
		if err != nil {
			if refErr := l.refuseObstacleAmendment(ctx, c, request.RunID, "split statement", err.Error()); refErr != nil {
				return laneOutcome{err: refErr}, true
			}
			return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, headSHA, baseSHA, "malformed split statement")}, true
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return laneOutcome{err: err}, true
		}
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			if err := refuseTerminalItem(tx.Reader(), c.ItemID, "conflict-answer"); err != nil {
				return err
			}
			if _, err := item.FileSplit(ctx, tx, request.ItemID, statement, at); err != nil {
				return err
			}
			c.Status = "closed"
			c.WaitingOn = "build"
			c.DesignRunID = request.RunID
			c.AnswerHead = ""
			c.AnswerDetail = "Split statement filed"
			return item.RecordConflict(tx, c, at)
		})
		s.Close()
		if writeErr != nil {
			if refErr := l.refuseObstacleAmendment(ctx, c, request.RunID, "split statement", writeErr.Error()); refErr != nil {
				return laneOutcome{err: refErr}, true
			}
			return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, headSHA, baseSHA, "rejected split statement")}, true
		}
		return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, headSHA, baseSHA, "split statement filed for conflict")}, true
	case amendmentSettleMalformed:
		if refErr := l.refuseObstacleAmendment(ctx, c, request.RunID, "amendment answer", ans.ErrorReason); refErr != nil {
			return laneOutcome{err: refErr}, true
		}
		return laneOutcome{stop: l.abandonFromBase(ctx, lane, request.RunID, headSHA, baseSHA, "malformed amendment answer")}, true
	default:
		return laneOutcome{}, false
	}
}

func (l *Loop) pinConflictObjectorLineage(ctx context.Context, d Decision, c *item.Conflict) {
	if !l.nonLanding && d.LaneID != "" && l.cfg.LaneRoot != "" {
		c.ObjectorHeadSHA = l.headOf(ctx, d.LaneID)
	}
	var lastTakeIn string
	if d.LaneID != "" {
		lastTakeIn = l.laneBase(d.LaneID)
	}
	if lastTakeIn == "" {
		lastTakeIn = d.NodeBaseSHA
	}
	c.LastTakeInSHA = lastTakeIn
	if d.RunRequest != nil {
		c.ObjectorBackend = d.RunRequest.Backend
		c.ObjectorRoute = d.RunRequest.Route()
		if d.RunRequest.RunID != "" && l.cfg.Root != "" {
			if id, err := ReadSessionID(RunDir(l.cfg.Root, d.RunRequest.RunID)); err == nil && id != "" {
				c.ObjectorSessionID = id
			}
		}
	}
	if c.ObjectorSessionID == "" && d.LaneID != "" {
		if id, err := ReadSessionID(l.laneDirPath(d.LaneID)); err == nil && id != "" {
			c.ObjectorSessionID = id
		}
	}
}

func (l *Loop) conflictRetainsItemBranch(ctx context.Context, runID string) (bool, error) {
	if l.cfg.Store == "" || runID == "" {
		return false, nil
	}
	var retain bool
	err := l.readStore(ctx, func(r *store.Reader) error {
		var raw []byte
		err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'item'
 AND object_id = (SELECT object_id FROM events WHERE kind = ? AND object_type = 'item' AND json_extract(payload, '$.run_id') = ? ORDER BY seq DESC LIMIT 1)
 ORDER BY seq DESC LIMIT 1`, item.ConflictKind, item.ConflictKind, runID).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var c item.Conflict
		if err := json.Unmarshal(raw, &c); err != nil {
			return err
		}
		retain = c.RunID == runID && c.Status == "raised" && c.WaitingOn == "design" && c.ObjectorHeadSHA != ""
		return nil
	})
	return retain, err
}

// stageConflictForItem is conflictForItem for staging. A stored objector head that is spent
// (D-SCH1) is left out of the record, so staging does not replay it and starts from trunk.
func (l *Loop) stageConflictForItem(ctx context.Context, itemID string) (item.Conflict, bool, error) {
	c, found, err := l.conflictForItem(ctx, itemID)
	if err != nil || !found || c.ObjectorHeadSHA == "" {
		return c, found, err
	}
	var spent bool
	err = l.readStore(ctx, func(r *store.Reader) error {
		var spentErr error
		spent, spentErr = internalplanner.SpentConflictHead(r, itemID, c, c.ObjectorHeadSHA)
		return spentErr
	})
	if err != nil {
		return item.Conflict{}, false, err
	}
	if spent {
		c.ObjectorHeadSHA = ""
	}
	return c, found, nil
}

func (l *Loop) conflictForItem(ctx context.Context, itemID string) (item.Conflict, bool, error) {
	if l.cfg.Store == "" || itemID == "" {
		return item.Conflict{}, false, nil
	}
	var c item.Conflict
	var found bool
	err := l.readStore(ctx, func(r *store.Reader) error {
		m, err := item.ReadConflictsForItems(r, []string{itemID})
		if err != nil {
			return err
		}
		c, found = m[itemID]
		return nil
	})
	return c, found, err
}

// objectorHeadStale reports that a conflict's objector head carries no preserved build
// commit: it equals the trunk tip the objection was taken in on. Pinning a design run
// to it would keep staging on a trunk that has since moved.
func objectorHeadStale(c *item.Conflict) bool {
	return c != nil && c.ObjectorHeadSHA != "" && c.ObjectorHeadSHA == c.LastTakeInSHA
}

// conflictAnswerSkipsObjectorHead reports whether a conflict-answer@v1 run should stage
// on the current trunk tip rather than pinning to BlockConflict.ObjectorHeadSHA: either
// because ObjectorHeadSHA carries no build commits (ObjectorHeadSHA == LastTakeInSHA),
// the prior candidate conflicted at landing, or an OBSTACLE: trunk refusal returned it
// for a fresh trunk-based retry. Other no-op refusals must not discard a genuine
// unlanded objector commit merely because the attempt produced no answer commit.
func conflictAnswerSkipsObjectorHead(d Decision) bool {
	if d.BlockConflict == nil || d.Workflow == nil || d.Workflow.Name != "conflict-answer" {
		return false
	}
	if objectorHeadStale(d.BlockConflict) {
		return true
	}
	if d.Returned != nil {
		if d.Returned.Cause == RefusalConflict {
			return true
		}
		if d.Returned.Cause == RefusalNoOp && strings.Contains(d.Returned.Detail, "OBSTACLE: trunk") {
			return true
		}
	}
	return d.ConflictAnswerOnTrunk
}

// orphanedConflictCheck is a conflict left awaiting on a settled-pass check run whose
// candidate the lane lost (conflict-check-pass-lost-candidate.md, D-CCPL1).
type orphanedConflictCheck struct {
	itemID        string
	conflict      item.Conflict
	laneID        string
	answerRunID   string
	receipt       *landedReceipt
	landRefused   bool
	refusalStep   string
	refusalDetail string
	repeat        bool
}

type landedReceipt struct{ baseSHA, headSHA string }

// reconcileOrphanedConflictChecks recovers every conflict that waits on a passed
// conflict-answer check run which no longer has a live pending candidate: it settles the
// conflict when the run's landed receipt and recorded answer can be replayed, raises it again
// when they cannot, and holds a repeat (D-CCPL2, D-CCPL3). Each item is handled on its own, so
// one item's error is reported and does not stop the pass.
func (l *Loop) reconcileOrphanedConflictChecks(ctx context.Context, at time.Time) error {
	if l.cfg.Store == "" || l.nonLanding {
		return nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var found []orphanedConflictCheck
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		found, err = l.readOrphanedConflictChecks(r)
		return err
	})
	s.Close()
	if err != nil {
		return err
	}
	for _, o := range found {
		// Verdict validation reads from the worktree filesystem and is deliberately after
		// the SQLite snapshot closes. A slow or remote verdict read must not fence WAL.
		if !orphanedConflictVerdictPass(l, o.conflict.DesignRunID) {
			continue
		}
		if err := l.reconcileOrphanedConflictCheck(ctx, o, at); err != nil {
			l.reportf("loop: %s conflict %s: orphaned check run %s not reconciled: %v\n", o.itemID, o.conflict.ConflictID, o.conflict.DesignRunID, err)
		}
	}
	return nil
}

// readOrphanedConflictChecks applies the D-CCPL1 predicate to every conflict.
func (l *Loop) readOrphanedConflictChecks(r *store.Reader) ([]orphanedConflictCheck, error) {
	conflicts, err := l.readConflictsCached(r)
	if err != nil {
		return nil, err
	}
	var candidates []string
	for itemID, c := range conflicts {
		if c.Status == "awaiting" && c.WaitingOn == "design" && c.DesignRunID != "" && c.DesignBranchHeadSHA == "" {
			candidates = append(candidates, itemID)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	slices.Sort(candidates)
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	runIDs := make([]string, 0, len(candidates))
	for _, itemID := range candidates {
		runIDs = append(runIDs, conflicts[itemID].DesignRunID)
	}
	works, byRun, err := readPendingHistoryForItems(r, candidates, runIDs)
	if err != nil {
		return nil, err
	}
	hasClaims, err := tableExists(r, "landing_claims")
	if err != nil {
		return nil, err
	}
	var found []orphanedConflictCheck
	for _, itemID := range candidates {
		c := conflicts[itemID]
		runID := c.DesignRunID
		if _, held := faults[itemID]; held || l.isActive(runID) {
			continue
		}
		if err := refuseTerminalItem(r, itemID, "conflict-rearm"); err != nil {
			var terminal *itemTerminalError
			if errors.As(err, &terminal) {
				continue
			}
			return nil, err
		}
		if w := byRun[runID]; w != nil && !w.Done && works[itemID] == w && w.Decision.RunRequest != nil {
			continue
		}
		rec, err := terminalRecord(r, runID)
		if err != nil {
			return nil, err
		}
		if rec == nil || rec.State == run.StateRunning || rec.ExitCode == nil || *rec.ExitCode != 0 || rec.LaneID == "" {
			continue
		}
		var checkPassed bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_runs WHERE run_id = ? AND node_id = 'check' AND outcome = 'passed')`, runID).Scan(&checkPassed); err != nil {
			return nil, err
		}
		if !checkPassed {
			continue
		}
		if hasClaims {
			var claimed bool
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM landing_claims WHERE item_id = ?)`, itemID).Scan(&claimed); err != nil {
				return nil, err
			}
			if claimed {
				continue
			}
		}
		o := orphanedConflictCheck{itemID: itemID, conflict: c, laneID: rec.LaneID}
		answerRunID, err := orphanedAnswerRunID(r, itemID, runID, byRun[runID])
		if err != nil {
			return nil, err
		}
		o.answerRunID = answerRunID
		var result, reason, base, head, pathsRaw string
		switch err := r.QueryRow(`SELECT result, COALESCE(reason,''), base_sha, head_sha, COALESCE(conflict_paths,'[]') FROM landings WHERE item_id = ? AND run_id = ? AND COALESCE(kind,'final') = 'final' ORDER BY event_seq DESC LIMIT 1`, itemID, runID).Scan(&result, &reason, &base, &head, &pathsRaw); {
		case err == nil:
			if result == "landed" {
				o.receipt = &landedReceipt{baseSHA: base, headSHA: head}
			} else if result == LandRefused {
				var paths []string
				if err := json.Unmarshal([]byte(pathsRaw), &paths); err != nil {
					return nil, err
				}
				o.landRefused = true
				o.refusalDetail = landRefusalDetail(LandOutcome{Result: result, Reason: reason, ConflictPaths: paths})
			}
		case !errors.Is(err, sql.ErrNoRows):
			return nil, err
		}
		if o.receipt == nil && !o.landRefused {
			var raw []byte
			err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&raw)
			switch {
			case err == nil:
				var refusal refusalPayload
				if err := json.Unmarshal(raw, &refusal); err != nil {
					return nil, err
				}
				o.refusalStep, o.refusalDetail = refusal.Step, strings.TrimSpace(refusal.Detail)
				if o.refusalDetail == "" {
					o.refusalDetail = strings.TrimSpace(refusal.Evidence)
				}
			case !errors.Is(err, sql.ErrNoRows):
				return nil, err
			}
		}
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? AND json_extract(payload, '$.conflict_id') = ?)`, conflictCheckRearmedKind, itemID, c.ConflictID).Scan(&o.repeat); err != nil {
			return nil, err
		}
		found = append(found, o)
	}
	return found, nil
}

// orphanedAnswerRunID is the n1 conflict-answer run whose statement files an orphaned check (n2)
// answers with: the pending history's answer or parent run, else the same attempt's answer node
// run, else the check run itself (D-WBE7).
func orphanedAnswerRunID(r *store.Reader, itemID, runID string, w *pendingWork) (string, error) {
	if w != nil {
		if w.Decision.AnswerRunID != "" {
			return w.Decision.AnswerRunID, nil
		}
		if w.ParentRunID != "" {
			return w.ParentRunID, nil
		}
	}
	var answer string
	err := r.QueryRow(`SELECT run_id FROM node_runs WHERE item_id = ? AND node_id = 'answer' AND attempt = (SELECT attempt FROM node_runs WHERE run_id = ?)`, itemID, runID).Scan(&answer)
	switch {
	case err == nil:
		return answer, nil
	case errors.Is(err, sql.ErrNoRows):
		return runID, nil
	}
	return "", err
}

var orphanedConflictVerdictPass = func(l *Loop, runID string) bool {
	return l.checkVerdictIsPass(runID)
}

// checkVerdictIsPass reports whether runID's own verdict file strictly decodes as a pass with
// no contradictions.
func (l *Loop) checkVerdictIsPass(runID string) bool {
	raw, err := os.ReadFile(filepath.Join(nodeOutputsDir(l.cfg.Root, runID), "verdict"))
	if err != nil {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var v conflictcheck.Verdict
	if err := dec.Decode(&v); err != nil || dec.More() {
		return false
	}
	return v.Verdict == "pass" && len(v.Contradictions) == 0
}

func (l *Loop) reconcileOrphanedConflictCheck(ctx context.Context, o orphanedConflictCheck, at time.Time) error {
	c, runID := o.conflict, o.conflict.DesignRunID
	stmtRun := o.answerRunID
	if stmtRun == "" {
		stmtRun = runID
	}
	cause, amendRaw, splitRaw := "no-receipt", []byte(nil), []byte(nil)
	switch {
	case o.landRefused:
		cause = "land-refused"
	case o.receipt == nil && o.refusalStep != "":
		cause = "candidate-refused"
	case o.receipt == nil:
	case c.TriageVersion != "" && c.ObjectorHeadSHA != "":
		cause = "trunk-reading-unknown"
	case c.QuestionRef != "" || c.TriageVersion != "" || c.BodyRef != "":
		cause = ""
	default:
		cause = "no-statement"
		raw, split := l.readRewriteAnswerFiles(o.laneID, stmtRun)
		switch ans := parseRewriteDesignAnswer(raw, split, ""); ans.Kind {
		case amendmentSettleAmended:
			if err := validateObstacleAmendment(ctx, l.cfg.Store, item.AmendmentInput{ItemID: o.itemID, DesignRunID: stmtRun, Statement: ans.Raw, At: at}); err == nil {
				cause, amendRaw = "", ans.Raw
			}
		case amendmentSettleSplit:
			err := validateObstacleSplit(ctx, l.cfg.Store, o.itemID, ans.Raw, at)
			switch {
			case err == nil:
				cause, splitRaw = "", ans.Raw
			case !isStatementRejection(err):
				return err
			}
		}
	}
	if err := l.ensureRunReleased(ctx, releaseRunRequest{ItemID: o.itemID, RunID: runID, NodeID: "check", LaneID: o.laneID}); err != nil {
		if isRunReleaseFailed(err) {
			return nil
		}
		return err
	}
	switch {
	case cause == "":
		return l.settleOrphanedConflictCheck(ctx, o, amendRaw, splitRaw, at)
	case !o.repeat:
		return l.raiseOrphanedConflictCheck(ctx, o, cause, at)
	case c.TriageVersion == "":
		return l.holdOrphanedConflictCheck(ctx, o, at)
	}
	return l.routeOrphanedTriageConflictCheck(ctx, o, at)
}

func (l *Loop) settleOrphanedConflictCheck(ctx context.Context, o orphanedConflictCheck, amendRaw, splitRaw []byte, at time.Time) error {
	c, runID := o.conflict, o.conflict.DesignRunID
	if c.DesignAnswer == "" || c.DesignAnswerRunID != runID {
		c.DesignAnswer, c.DesignAnswerRunID = "", ""
		if answer := orphanedDesignAnswer(c, runID); answer != "" {
			c.DesignAnswer, c.DesignAnswerRunID = answer, runID
		}
	}
	candidate := Candidate{ItemID: o.itemID, RunID: runID, AnswerRunID: o.answerRunID, LaneID: o.laneID, BaseSHA: o.receipt.baseSHA, HeadSHA: o.receipt.headSHA, BlockConflict: &c, ConflictAnswerOnTrunk: true}
	err := l.recordBlockAnswerWith(ctx, candidate, amendRaw, splitRaw, func(tx *store.Tx) error {
		return closeStaleExaminationTx(tx, o.laneID, runID, at)
	})
	var refused *answerStatementError
	if errors.As(err, &refused) {
		return l.writeOrphanedConflictCheck(ctx, func(tx *store.Tx) error {
			if _, err := refuseObstacleStatement(ctx, tx, c, statementRunID(candidate), refused.kind, refused.detail, at); err != nil {
				return err
			}
			return closeStaleExaminationTx(tx, o.laneID, runID, at)
		})
	}
	var held *answerDefinitionError
	if !errors.As(err, &held) {
		if err == nil {
			l.reportf("loop: %s conflict %s is settled from the landed answer of check run %s\n", o.itemID, c.ConflictID, runID)
		}
		return err
	}
	return l.writeOrphanedConflictCheck(ctx, func(tx *store.Tx) error {
		if err := l.holdItemFaultTx(tx, candidate, ReasonDefinitionSyncFailed, held.detail); err != nil {
			return err
		}
		return closeStaleExaminationTx(tx, o.laneID, runID, at)
	})
}

// orphanedDesignAnswer is the latest design run's answer for a conflict settled from a landed
// receipt, where the run's report was not stored as the conflict's design answer. It takes the
// report recorded under the run's "Design run" heading, never the worker's obstacle text before
// it. When no report is recorded it returns "", so the committed document body leads the reply
// instead; it never falls back to a stored answer that may belong to an older design run.
func orphanedDesignAnswer(c item.Conflict, runID string) string {
	marker := "\n\nDesign run " + runID + ":\n"
	if i := strings.LastIndex(c.Text, marker); i >= 0 {
		return strings.TrimSpace(c.Text[i+len(marker):])
	}
	return ""
}

func (l *Loop) raiseOrphanedConflictCheck(ctx context.Context, o orphanedConflictCheck, cause string, at time.Time) error {
	c, runID := o.conflict, o.conflict.DesignRunID
	why := map[string]string{
		"no-receipt":            "passed and its candidate was lost, with no landed receipt",
		"land-refused":          "passed, but tillr-land refused its candidate: " + o.refusalDetail,
		"candidate-refused":     "passed, but its candidate was refused at step=" + o.refusalStep + ": " + o.refusalDetail,
		"no-statement":          "landed, but no replayable amendment statement was found",
		"trunk-reading-unknown": "landed, but the block reading of its triage answer is unknown",
	}[cause]
	err := l.writeOrphanedConflictCheck(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), o.itemID, "conflict-rearm"); err != nil {
			return err
		}
		c.Status, c.WaitingOn, c.Mover = "raised", "design", ""
		if o.landRefused || o.refusalStep != "" {
			// Keep the producing design run as the continuation origin. Its durable pin and
			// refusal head are how the next design seat repairs this candidate instead of
			// reproducing the same answer from trunk. A machinery-only loss still starts fresh.
			c.DesignRunID = o.answerRunID
			if c.DesignRunID == "" {
				c.DesignRunID = runID
			}
		} else {
			c.DesignRunID = ""
		}
		c.Text += "\n\nThe conflict-answer check run " + runID + " " + why + ". The design seat is dispatched again."
		if err := item.RecordConflict(tx, c, at); err != nil {
			return err
		}
		payload := map[string]string{"conflict_id": c.ConflictID, "check_run_id": runID, "cause": cause}
		if o.refusalDetail != "" {
			payload["detail"] = o.refusalDetail
		}
		if o.refusalStep != "" {
			payload["refusal_step"] = o.refusalStep
		}
		if err := appendEffectOn(tx, conflictCheckRearmedKind, "item", o.itemID, payload, at); err != nil {
			return err
		}
		return closeStaleExaminationTx(tx, o.laneID, runID, at)
	})
	if err == nil {
		l.reportf("loop: %s conflict %s is raised again: check run %s %s\n", o.itemID, c.ConflictID, runID, why)
	}
	return err
}

func (l *Loop) holdOrphanedConflictCheck(ctx context.Context, o orphanedConflictCheck, at time.Time) error {
	runID := o.conflict.DesignRunID
	detail := fmt.Sprintf("conflict-answer check run %s passed again with its candidate lost in lane %s, and an earlier check run of conflict %s was raised again for the same cause. The retry raises the conflict once more: %s", runID, o.laneID, o.conflict.ConflictID, retryCommand(o.itemID, runID, ""))
	if o.landRefused {
		detail += "; preserved land refusal: " + o.refusalDetail
	} else if o.refusalStep != "" {
		detail += "; preserved candidate refusal: step=" + o.refusalStep + ": " + o.refusalDetail
	}
	err := l.writeOrphanedConflictCheck(ctx, func(tx *store.Tx) error {
		if err := l.holdItemFaultTx(tx, Candidate{ItemID: o.itemID, RunID: runID, LaneID: o.laneID}, ReasonSettleFailed, detail); err != nil {
			return err
		}
		return closeStaleExaminationTx(tx, o.laneID, runID, at)
	})
	if err == nil {
		l.reportf("loop: %s held: %s\n", o.itemID, detail)
	}
	return err
}

func (l *Loop) routeOrphanedTriageConflictCheck(ctx context.Context, o orphanedConflictCheck, at time.Time) error {
	c, runID := o.conflict, o.conflict.DesignRunID
	return l.writeOrphanedConflictCheck(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), o.itemID, "conflict-retry"); err != nil {
			return err
		}
		route := escalation.RouteEscalation(escalation.Input{OwnerOnly: true})
		c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
		c.Text += "\n\nThe conflict-answer check run " + runID + " passed with its candidate lost, and an earlier check run of this conflict was raised again for the same cause."
		if o.landRefused {
			c.Text += " Preserved land refusal: " + o.refusalDetail + "."
		} else if o.refusalStep != "" {
			c.Text += " Preserved candidate refusal: step=" + o.refusalStep + ": " + o.refusalDetail + "."
		}
		c.Text += " " + triageConflictRemedy(tx.Reader(), o.itemID)
		if err := item.RecordConflict(tx, c, at); err != nil {
			return err
		}
		return closeStaleExaminationTx(tx, o.laneID, runID, at)
	})
}

func (l *Loop) writeOrphanedConflictCheck(ctx context.Context, fn func(*store.Tx) error) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, fn)
}

// closeRunningNode closes runID's node when nothing has closed it yet. It leaves a closed
// node, and the ending already recorded for it, as they are.
func closeRunningNode(tx *store.Tx, runID, outcome string) error {
	_, err := tx.Exec(`UPDATE node_runs SET outcome = ? WHERE run_id = ? AND outcome = 'running'`, outcome, runID)
	return err
}

// closeObstacleNode closes the workflow node of a run whose obstacle the settlement just
// routed. An implicit or single-worker workflow hands its blocked ending to the loop, so
// without this its node stays running and the item can later hold on run-link-missing.
func (l *Loop) closeObstacleNode(ctx context.Context, runID string, outcome laneOutcome) laneOutcome {
	if outcome.err != nil || l.cfg.Store == "" {
		return outcome
	}
	node := "blocked"
	if outcome.refused {
		node = "refused"
	}
	if err := l.writeOrphanedConflictCheck(ctx, func(tx *store.Tx) error { return closeRunningNode(tx, runID, node) }); err != nil {
		return laneOutcome{err: err}
	}
	return outcome
}

// parkedObstacle is an item's latest run that exited normally and was examined while its
// node still says running: its settlement was lost, or did not close the node.
type parkedObstacle struct {
	decision Decision
	record   run.Record
	call     *landingCall
	// settled says a conflict or hold already names the run, or its call is closed.
	settled bool
	// release is why the item goes back to build with no conflict to answer.
	release string
}

// reconcileParkedObstacles routes the obstacle of every run whose settlement was lost after
// it parked (D-POL1..D-POL4). A run that left no obstacle is not touched: an ordinary normal
// exit stays held on run-link-missing. Each item is handled on its own, so one item's error
// is reported and does not stop the pass.
func (l *Loop) reconcileParkedObstacles(ctx context.Context, at time.Time) error {
	if l.cfg.Store == "" || l.nonLanding {
		return nil
	}
	var found []parkedObstacle
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		found, err = l.readParkedObstacles(r)
		return err
	}); err != nil {
		return err
	}
	for _, o := range found {
		if err := l.reconcileParkedObstacle(ctx, o, at); err != nil {
			l.reportf("loop: %s: parked obstacle of run %s not reconciled: %v\n", o.decision.ItemID, o.record.RunID, err)
		}
	}
	return nil
}

func (l *Loop) readParkedObstacles(r *store.Reader) ([]parkedObstacle, error) {
	rows, err := r.Query(`SELECT n.item_id, n.run_id FROM node_runs n JOIN runs r ON r.run_id = n.run_id
		WHERE n.outcome = 'running' AND r.state = ? AND r.end_cause = ? AND r.exit_code = 0 AND r.backend <> 'command'
		AND NOT EXISTS (SELECT 1 FROM runs later WHERE later.item_id = r.item_id AND later.rowid > r.rowid)
		ORDER BY n.item_id`, run.StateExited, run.EndNormalExit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var itemIDs, runIDs []string
	for rows.Next() {
		var itemID, runID string
		if err := rows.Scan(&itemID, &runID); err != nil {
			return nil, err
		}
		if !l.isActive(runID) {
			itemIDs, runIDs = append(itemIDs, itemID), append(runIDs, runID)
		}
	}
	if err := rows.Err(); err != nil || len(runIDs) == 0 {
		return nil, err
	}
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	conflicts, err := l.readConflictsCached(r)
	if err != nil {
		return nil, err
	}
	works, byRun, err := readPendingHistoryForItems(r, itemIDs, runIDs)
	if err != nil {
		return nil, err
	}
	var found []parkedObstacle
	for i, runID := range runIDs {
		itemID, w := itemIDs[i], byRun[runID]
		// An unexamined run still belongs to its own settlement, and newer work supersedes it.
		if w == nil || !w.Done || w.Decision.RunRequest == nil || (works[itemID] != nil && works[itemID] != w) {
			continue
		}
		if _, held := faults[itemID]; held {
			continue
		}
		if err := refuseTerminalItem(r, itemID, "parked-obstacle"); err != nil {
			var terminal *itemTerminalError
			if errors.As(err, &terminal) {
				continue
			}
			return nil, err
		}
		rec, err := terminalRecord(r, runID)
		if err != nil {
			return nil, err
		}
		if rec == nil {
			continue
		}
		o := parkedObstacle{decision: w.Decision, record: *rec}
		keep, err := o.read(r, conflicts[itemID])
		if err != nil {
			return nil, err
		}
		if keep {
			found = append(found, o)
		}
	}
	return found, nil
}

// read fills what the store says about the run's obstacle. It answers false when another
// record already explains the run's ending, so the run is not an unsettled one.
func (o *parkedObstacle) read(r *store.Reader, conflict item.Conflict) (bool, error) {
	itemID, runID := o.decision.ItemID, o.record.RunID
	var judged bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?, ?))
		OR EXISTS(SELECT 1 FROM landings WHERE run_id = ?)`, runID, RefusalKind, staleBaseKind, workflowReleasedKind, runID).Scan(&judged); err != nil || judged {
		return false, err
	}
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'call' AND json_extract(payload, '$.run_id') = ? ORDER BY seq DESC LIMIT 1`, callOffered, runID).Scan(&raw)
	switch {
	case err == nil:
		o.call = &landingCall{}
		if err := json.Unmarshal(raw, o.call); err != nil {
			return false, err
		}
		if o.call.recordedOffer().toolName() != "obstacle" {
			return false, nil
		}
	case !errors.Is(err, sql.ErrNoRows):
		return false, err
	}
	var held, amended bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? AND json_extract(payload, '$.run_id') = ?),
		EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? AND seq > ?)`,
		obstacles.HeldKind, itemID, runID, item.AmendedKind, itemID, o.record.EventSeq).Scan(&held, &amended); err != nil {
		return false, err
	}
	o.settled = held || conflict.RunID == runID
	if o.settled {
		return true, nil
	}
	if o.call != nil {
		var answered sql.NullString
		var closed bool
		if err := r.QueryRow(`SELECT (SELECT json_extract(payload, '$.kind') FROM events WHERE kind = ? AND object_type = 'call' AND object_id = ? LIMIT 1),
			EXISTS(SELECT 1 FROM events WHERE kind IN (?, ?) AND object_type = 'call' AND object_id = ?)`,
			callAnswered, o.call.CallID, callAnswered, callClosed, o.call.CallID).Scan(&answered, &closed); err != nil {
			return false, err
		}
		o.settled = closed
		if answered.String == "design-answer" {
			o.release = "parked-obstacle-answered"
		}
	}
	if !o.settled && amended {
		o.release = "parked-obstacle-superseded-by-design-answer"
	}
	return true, nil
}

func (l *Loop) reconcileParkedObstacle(ctx context.Context, o parkedObstacle, at time.Time) error {
	itemID, runID, laneID := o.decision.ItemID, o.record.RunID, o.record.LaneID
	path, raw, err := l.parkedOfferFile(laneID, runID)
	if err != nil {
		return err
	}
	if o.call == nil && raw == nil && !o.settled {
		return nil
	}
	procs, err := survivingRunProcesses(l.cfg.Store, runID)
	if err != nil {
		return err
	}
	if len(procs) > 0 {
		return &survivingProcessesError{RunID: runID, Step: "read landing offer", Processes: procs}
	}
	var call landingCall
	if !o.settled {
		var invalid string
		var parked bool
		call, invalid, parked, err = l.parkedCall(o, path, raw)
		if err != nil || !parked {
			return err
		}
		if invalid != "" {
			return l.holdParkedOffer(ctx, o, invalid, at)
		}
	}
	if err := l.ensureRunReleased(ctx, releaseRunRequest{ItemID: itemID, RunID: runID, LaneID: laneID}); err != nil {
		if isRunReleaseFailed(err) {
			return nil
		}
		return err
	}
	if !o.settled && o.call == nil {
		duplicate := ""
		if err := l.writeOrphanedConflictCheck(ctx, func(tx *store.Tx) error {
			seen, err := judgmentSeen(tx, callOffered, "call", call.CallID)
			if err != nil {
				return err
			}
			if seen != 0 {
				// Read the record that already claims the call ID, so the hold names both candidates.
				duplicate, err = recordedCallOwner(tx.Reader(), call.CallID)
				return err
			}
			return appendLandingCallEvent(tx, callOffered, call.CallID, call, at)
		}); err != nil {
			return err
		}
		if duplicate != "" {
			return l.holdParkedOffer(ctx, o, fmt.Sprintf("(duplicate-call-id): %s names call %s, which %s already recorded; parked run %s on item %s conflicts with that candidate and is held", path, call.CallID, duplicate, runID, itemID), at)
		}
	}
	if !o.settled && o.release == "" {
		d := o.decision
		if d.NodeBaseSHA == "" {
			d.NodeBaseSHA = call.Base
		}
		// The design or the trunk may have moved since the run parked: a run whose base lacked
		// what made its item ready is staged again rather than asked about (D-POL3).
		stale, err := l.staleBlockedReport(ctx, d)
		if err != nil {
			return err
		}
		if !stale {
			if err := l.reportedBlock(ctx, d, formatObstacleReport(obstacleFromOffer(call.Obstacle))); err != nil {
				return err
			}
			l.reportf("loop: %s: routed the obstacle run %s parked with after its settlement was lost\n", itemID, runID)
		}
	}
	return l.writeOrphanedConflictCheck(ctx, func(tx *store.Tx) error {
		if o.release != "" {
			if err := refuseTerminalItem(tx.Reader(), itemID, "parked-obstacle"); err != nil {
				return err
			}
			if err := appendEffect(tx, workflowReleasedKind, runID, struct {
				Reason string `json:"reason"`
			}{o.release}, at); err != nil {
				return err
			}
		}
		if err := closeRunningNode(tx, runID, "blocked"); err != nil {
			return err
		}
		return closeStaleExaminationTx(tx, laneID, runID, at)
	})
}

// parkedOfferFile reads the run's durable landing offer, or answers nil when it left none.
func (l *Loop) parkedOfferFile(laneID, runID string) (string, []byte, error) {
	for _, dir := range []string{run.DurableDir(l.laneDirPath(laneID), runID), RunDir(l.cfg.Root, runID)} {
		path := filepath.Join(dir, landingOfferFile)
		raw, err := os.ReadFile(path)
		if err == nil {
			return path, raw, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", nil, err
		}
	}
	return "", nil, nil
}

// parkedCall answers the obstacle call a parked run made, the recorded one first and its
// durable offer otherwise. parked is false when the offer is not an obstacle. invalid says,
// as "(<subcause>): <facts>", why the offer cannot be used.
func (l *Loop) parkedCall(o parkedObstacle, path string, raw []byte) (call landingCall, invalid string, parked bool, err error) {
	runID := o.record.RunID
	var offer landingOffer
	if raw != nil {
		if err := json.Unmarshal(raw, &offer); err != nil {
			return call, fmt.Sprintf("(unreadable-json): %s: %v", path, err), true, nil
		}
		if o.call == nil && offer.toolName() != "obstacle" {
			return call, "", false, nil
		}
	}
	if o.call != nil {
		if raw != nil && !o.call.recordedOffer().equalOffer(offer) {
			return call, fmt.Sprintf("(immutable-offer-changed): %s differs from the recorded call %s", path, o.call.CallID), true, nil
		}
		call = *o.call
	} else {
		laneDir := l.laneDirPath(o.record.LaneID)
		call = landingCall{landingOffer: offer, ItemID: o.decision.ItemID, RunID: runID, TerminalSeq: o.record.EventSeq,
			RunLog: filepath.Join(laneDir, runID+".log"), Worktree: l.laneTarget(o.record.LaneID), Scratch: run.DurableDir(laneDir, runID), Tool: "obstacle"}
		if d := o.decision; d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
			call.NodeID = d.Workflow.Stages[d.NodeIndex].ID
		}
		if len(o.decision.RunRequest.Command) > 0 {
			call.Adapter = o.decision.RunRequest.Command[0]
		}
	}
	problem := obstacleFromOffer(call.Obstacle).Problem
	switch {
	case strings.TrimSpace(call.CallID) == "":
		problem = "it names no call_id"
	case call.Base == "":
		problem = "it names no base"
	}
	if problem != "" {
		return call, fmt.Sprintf("(incomplete-offer): run %s: %s", runID, problem), true, nil
	}
	if o.call != nil {
		return call, "", true, nil
	}
	// The run's own staged copies answer here. The lane may have been staged again since.
	if call.SessionID, err = ReadSessionID(RunDir(l.cfg.Root, runID)); err != nil {
		return call, "", true, err
	}
	if call.SessionID == "" {
		return call, fmt.Sprintf("(missing-session): run %s has no staged session", runID), true, nil
	}
	if call.Capability, err = stagedEndingCapability(RunDir(l.cfg.Root, runID)); err != nil {
		return call, "", true, err
	}
	staged, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, runID), BaseSHAFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return call, "", true, err
	}
	if base := strings.TrimSpace(string(staged)); base != "" && base != call.Base {
		// As in a live settlement, a moved base is recorded and the obstacle still stands.
		call.BaseIssue = &landingOfferBaseIssue{Reason: "obstacle offer base does not match its staged base", OfferedBase: call.Base, StagedBase: base}
	}
	return call, "", true, nil
}

func (l *Loop) holdParkedOffer(ctx context.Context, o parkedObstacle, invalid string, at time.Time) error {
	itemID, runID, laneID := o.decision.ItemID, o.record.RunID, o.record.LaneID
	err := l.writeOrphanedConflictCheck(ctx, func(tx *store.Tx) error {
		if err := l.holdItemFaultTx(tx, Candidate{ItemID: itemID, RunID: runID, LaneID: laneID}, ReasonCandidateMismatch, "parked-obstacle-offer-invalid "+invalid); err != nil {
			return err
		}
		if err := closeRunningNode(tx, runID, "fault"); err != nil {
			return err
		}
		return closeStaleExaminationTx(tx, laneID, runID, at)
	})
	if err == nil {
		l.reportf("loop: %s held: parked-obstacle-offer-invalid %s\n", itemID, invalid)
	}
	return err
}

// closeStaleExaminationTx records the examination of runID done (unless it already is) and
// releases the examination's no-expiry lease on laneID, inside the caller's transaction. It never
// calls markExamined, which owns its own transaction and routes repeated endings.
func closeStaleExaminationTx(tx *store.Tx, laneID, runID string, at time.Time) error {
	_, byRun, err := readPendingHistory(tx.Reader())
	if err != nil {
		return err
	}
	var needsDone bool
	if w := byRun[runID]; w != nil {
		needsDone = !w.Done
	} else {
		var examined bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?)`, examinationDoneKind, runID).Scan(&examined); err != nil {
			return err
		}
		needsDone = !examined
	}
	if needsDone {
		if err := appendEffect(tx, examinationDoneKind, runID, struct{}{}, at); err != nil {
			return err
		}
	}
	var hasRunRow bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE run_id = ?)`, runID).Scan(&hasRunRow); err != nil {
		return err
	}
	released, err := run.ReleaseLaneByRun(tx, laneID, runID, hasRunRow, at)
	if err != nil || !released {
		return err
	}
	return appendEffect(tx, laneReleasedKind, runID, laneReleased{LaneID: laneID, Cause: laneReleaseExamined}, at)
}

// designDigestRepeatHold answers the earlier unanswered run this conflict's latest run repeats
// on unchanged inputs. A store that cannot be read holds nothing, and so does a latest run that
// ended on a model or transport error: that run resumes with the design seat, not the whale.
func designDigestRepeatHold(p *planner, itemID string, c item.Conflict) (string, bool) {
	var prior string
	var repeat bool
	_ = p.WithReader(func(r *store.Reader) error {
		all, err := readDesignUnanswered(r)
		if err != nil {
			return err
		}
		if c.DesignRunID != "" {
			rec, err := terminalRecord(r, c.DesignRunID)
			if err != nil {
				return err
			}
			if rec != nil && hasPiTransportError(*rec) {
				return nil
			}
		}
		retries, err := desk.ReadDesignRetries(r)
		if err != nil {
			return err
		}
		prior, repeat = desk.DesignDigestHoldOf(conflictDesignMarks(all[c.ConflictID], c.ConflictID), retries, itemID)
		return nil
	})
	return prior, repeat
}
