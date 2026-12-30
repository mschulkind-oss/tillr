package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func attemptNoChangeFinding(r *store.Reader, itemID string, attempt int) (*noChangeRecord, error) {
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND json_valid(payload) AND json_extract(payload,'$.item_id')=? AND json_extract(payload,'$.attempt')=? ORDER BY seq DESC LIMIT 1`,
		noChangeKind, itemID, attempt).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var payload struct {
		ItemID  string              `json:"item_id"`
		Attempt int                 `json:"attempt"`
		NodeID  string              `json:"node_id"`
		RunID   string              `json:"run_id"`
		BaseSHA string              `json:"base_sha"`
		Finding landingOfferFinding `json:"finding"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return &noChangeRecord{
		ItemID:      payload.ItemID,
		Attempt:     payload.Attempt,
		NodeID:      payload.NodeID,
		RunID:       payload.RunID,
		BaseSHA:     payload.BaseSHA,
		Cause:       payload.Finding.Cause,
		Evidence:    payload.Finding.Evidence,
		WhyNoChange: payload.Finding.WhyNoChange,
	}, nil
}

func attemptPlanQuickRefused(r *store.Reader, itemID string, attempt int) (bool, error) {
	var exists bool
	err := r.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND json_valid(payload) AND json_extract(payload,'$.item_id')=? AND json_extract(payload,'$.attempt')=?)`,
		planQuickRefusedKind, itemID, attempt,
	).Scan(&exists)
	return exists, err
}

// nextWorkflowNode waits for incoming producers to settle, then follows any
// matching edge. This admits joins of mutually exclusive pass/fail branches;
// a node with no followed incoming edge is skipped, never dispatched.
func (l *Loop) nextWorkflowNode(ctx context.Context, d Decision) (int, error) {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return -1, err
	}
	defer s.Close()
	index := -1
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		outcomes, err := workflowOutcomes(tx.Reader(), d.ItemID, d.Attempt)
		if err != nil {
			return err
		}
		done, err := workflowAttemptDone(tx.Reader(), d.Workflow, d.ItemID, d.Attempt, outcomes)
		if err != nil {
			return err
		}
		if done || (d.SplitDonor != nil && evaluatorNode(d) && outcomes[evaluatorSlot(d.Workflow)] == "passed") {
			return nil
		}
		planSkippedWork := false
		if outcomes["work"] == "skipped" {
			nc, err := attemptNoChangeFinding(tx.Reader(), d.ItemID, d.Attempt)
			if err != nil {
				return err
			}
			if nc != nil && nc.NodeID == "plan" {
				planSkippedWork = true
			} else {
				planSkippedWork, err = attemptPlanQuickRefused(tx.Reader(), d.ItemID, d.Attempt)
				if err != nil {
					return err
				}
			}
		}
		for i, stage := range d.Workflow.Stages {
			if outcomes[stage.ID] != "" {
				continue
			}
			incoming, settled, followed := false, true, false
			for _, edge := range d.Workflow.Edges {
				if edge.To != stage.ID {
					continue
				}
				incoming = true
				outcome := outcomes[edge.From]
				if outcome == "" || outcome == "running" {
					settled = false
				}
				matches := outcome == "passed" || (outcome == "skipped" && workflow.IsStageSkippable(d.Workflow, edge.From))
				switch edge.WhenOutcome {
				case "pass":
					matches = outcome == "passed"
				case "fail":
					matches = outcome == "handled-fail"
				case "skip":
					matches = outcome == "skipped"
				}
				if planSkippedWork && stage.ID == evaluatorSlot(d.Workflow) && edge.From == "work" && outcome == "skipped" {
					matches = true
				}
				for _, id := range edge.RequiresPassed {
					matches = matches && outcomes[id] == "passed"
					if outcomes[id] == "" || outcomes[id] == "running" {
						settled = false
					}
				}
				followed = followed || matches
			}
			if !settled {
				continue
			}
			if !incoming || followed {
				index = i
				return nil
			}
			_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?, 'skipped') ON CONFLICT(item_id,attempt,node_id) DO NOTHING`, d.ItemID, d.Attempt, stage.ID, workflowNodeRunID(d, i))
			if err != nil {
				return err
			}
			outcomes[stage.ID] = "skipped"
		}
		return nil
	})
	return index, err
}

func commandNodeHold(r *store.Reader, id string) (string, error) {
	hold, err := readCommandNodeHold(r, id)
	return hold.Reason, err
}

func readCommandNodeHold(r *store.Reader, id string) (internalplanner.CommandNodeHold, error) {
	question, err := publishedOwnerQuestion(r, id)
	if err != nil {
		return internalplanner.CommandNodeHold{}, err
	}
	if question {
		// A published question is the planner's question-open (or question-removed)
		// decision. An older workflow node must not replace the owner wait with a
		// node retry, even when that node recorded failed rather than blocked.
		return internalplanner.CommandNodeHold{}, nil
	}
	var node, outcome, runID string
	err = r.QueryRow(`SELECT n.node_id,n.outcome,n.run_id FROM node_runs n JOIN runs r ON r.run_id=n.run_id
 WHERE n.item_id=? AND n.attempt=(SELECT MAX(attempt) FROM node_runs WHERE item_id=?)
 AND n.outcome IN ('failed','fault','refused','unjudged','repeating-call') ORDER BY n.rowid DESC LIMIT 1`, id, id).Scan(&node, &outcome, &runID)
	if err == sql.ErrNoRows {
		reason, err := unreadAnswerHold(r, id)
		return internalplanner.CommandNodeHold{Reason: reason}, err
	}
	if err != nil {
		return internalplanner.CommandNodeHold{}, err
	}
	reason, err := commandNodeHoldReason(r, id, node, outcome, runID)
	return internalplanner.CommandNodeHold{Reason: reason, RunID: runID}, err
}

func commandNodeHoldReason(r *store.Reader, id, node, outcome, runID string) (string, error) {
	var released bool
	if err := r.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?)`,
		workflowReleasedKind, runID,
	).Scan(&released); err != nil {
		return "", err
	}
	if released {
		return "", nil
	}
	if outcome == "unjudged" {
		var settled bool
		err := r.QueryRow(
			`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?)`,
			missingWorktreeSettledKind, runID,
		).Scan(&settled)
		if err != nil {
			return "", err
		}
		if settled {
			return "", nil
		}
		return ReasonRunUnjudged, nil
	}
	if outcome == "refused" {
		var step string
		err := r.QueryRow(`SELECT json_extract(payload,'$.step') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&step)
		if err != nil && err != sql.ErrNoRows {
			return "", err
		}
		// A build step that reported the plan wrong refused nothing about its checkout: the
		// item goes back to the plan step (RefusalPlanWrong) rather than holding. A first
		// report-missing refusal on a serial node returns to its builder (D-JL38); a repeat
		// escalates through readRepeatedEnding. A parallel read-only reader that reaches
		// report-missing already spent its one unread-report restart, so it holds rather
		// than re-running the whole reader group.
		if step == RefusalPlanWrong || step == RefusalNoOp || step == RefusalLeftUndoneNotRequest || step == RefusalLeftUndoneInvalid {
			return "", nil
		}
		if step == RefusalReportMissing {
			inReadOnly, roErr := runInReadOnlyRuns(r, runID)
			if roErr != nil {
				return "", roErr
			}
			if !inReadOnly {
				return "", nil
			}
		}
		// An identical repeat of the refusal raised its conflict for this run (the design
		// seat's, or the owner's when no design seat exists): that conflict is the hold,
		// named as the conflict, not as the refusal it repeats.
		if repeat, err := repeatConflictOpen(r, id, runID); err != nil || repeat {
			return "", err
		}
		if step == RefusalNodeOutput {
			raised, err := conflictRaisedForDesign(r, id)
			if err != nil {
				return "", err
			}
			if raised {
				return "", nil
			}
			escalated, err := conflictHeldForEscalation(r, id)
			if err != nil {
				return "", err
			}
			if escalated {
				return "", nil
			}
			return RefusalNodeOutput, nil
		}
		if step == RefusalVerifyNotDone {
			var rawRefusal []byte
			err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&rawRefusal)
			if err != nil && err != sql.ErrNoRows {
				return "", err
			}
			var refusal refusalPayload
			if len(rawRefusal) > 0 {
				if err := json.Unmarshal(rawRefusal, &refusal); err != nil {
					return "", err
				}
			}
			if isPreVerifyS1Refusal(refusal) {
				_, noSplitCalls, err := readSplitCallsForPlannerForItems(r, []string{id})
				if err != nil {
					return "", err
				}
				if call, ok := noSplitCalls[id]; ok && call.RunID == runID {
					return "", nil
				}
			}
		}
		// A piece that wrote outside its own write_scope but inside its item's goes back
		// to that piece (verify_return.go), and a first read-only agent worktree violation
		// goes back to the same read-only step (D-JL41).
		var escapes sql.NullString
		var readOnlyEscape sql.NullBool
		err = r.QueryRow(`SELECT json_extract(payload,'$.scope_escapes'), json_extract(payload,'$.read_only_escape') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&escapes, &readOnlyEscape)
		if err != nil && err != sql.ErrNoRows {
			return "", err
		}
		if step == RefusalFence && ((escapes.Valid && escapes.String != "" && escapes.String != "[]") || (readOnlyEscape.Valid && readOnlyEscape.Bool)) {
			return "", nil
		}
		// A design run that was refused because it removed its item block leaves its conflict
		// raised for the design seat: the loop dispatches that seat again with the refusal
		// as feedback, so no boundary report holds the item. Holding it for the owner would
		// disagree with the retry face, which accepts no retry while the loop moves.
		raised, err := conflictRaisedForDesign(r, id)
		if err != nil {
			return "", err
		}
		if raised {
			return "", nil
		}
		escalated, err := conflictHeldForEscalation(r, id)
		if err != nil {
			return "", err
		}
		if escalated {
			return "", nil
		}
		switch step {
		case "", RefusalFence:
			// A plan-task-invalid fence refusal is a companion-plan validation refusal, not a
			// scope escape: it returns to the plan step with its diagnostics, as plan-wrong does.
			detail, err := refusalDetailOf(r, runID)
			if err != nil {
				return "", err
			}
			if strings.Contains(detail, ": unformatted files (") && strings.HasSuffix(detail, "; run `just format` before finishing") {
				return ReasonGateFailed, nil
			}
			if drainmodel.IsPlanTaskInvalidRefusal(detail) {
				return "", nil
			}
			return ReasonBoundaryScopeEscape, nil
		case RefusalGate:
			return ReasonGateFailed, nil
		case RefusalVerifyNotDone:
			// An amended split call for this run is the planner's next step, not a hold.
			amended, err := readAmendedSplitCalls(r, []string{id})
			if err != nil {
				return "", err
			}
			if ac, ok := amended[id]; ok && ac.Call.RunID == runID {
				return "", nil
			}
			return RefusalVerifyNotDone, nil
		default:
			return step, nil
		}
	}
	if outcome == "fault" {
		return ReasonCommandFault, nil
	}
	if outcome == ReasonRepeatingCall {
		return ReasonRepeatingCall, nil
	}
	// A successful harness with a missing declared file is not a failed task.
	// Read the refusal for this producer, not the last sibling to finish.
	var step string
	err := r.QueryRow(`SELECT json_extract(payload,'$.step') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&step)
	if err != nil && err != sql.ErrNoRows {
		return "", err
	}
	if step == RefusalPlanOutput || step == RefusalClassifyNoDecision || step == RefusalReportMissing || step == RefusalLeftUndoneNotRequest || step == RefusalLeftUndoneInvalid || step == RefusalVerifyNotDone {
		return "", nil
	}
	raised, err := conflictRaisedForDesign(r, id)
	if err != nil {
		return "", err
	}
	if raised {
		return "", nil
	}
	escalated, err := conflictHeldForEscalation(r, id)
	if err != nil {
		return "", err
	}
	if escalated {
		return "", nil
	}
	if step == RefusalNodeOutput {
		return RefusalNodeOutput, nil
	}
	return fmt.Sprintf("%s: %s", ReasonNodeFailed, node), nil
}

// publishedOwnerQuestion reports whether the item's conflict is a committed owner
// question. Its current document state, rather than an older node outcome, decides
// whether the planner names question-open or question-removed.
func publishedOwnerQuestion(r *store.Reader, id string) (bool, error) {
	conflicts, err := item.ReadConflictsForItems(r, []string{id})
	if err != nil {
		return false, err
	}
	c, ok := conflicts[id]
	return ok && c.Status == "question" && c.WaitingOn == "owner" && c.QuestionRef != "", nil
}

// unreadAnswerHold names a node recorded `blocked` whose own report does not say blocked.
// A settlement that misread a footer — `**RESULT: done**` read as "done**" before
// reportFooter read through emphasis — recorded exactly that, raised no conflict and
// recorded no cause, so the planner had nothing to name but run-link-missing. The run's
// recorded report is the node's answer, so it is the evidence read here; the hold names
// the node, and its row names the retry that keeps every read-only node that passed.
func unreadAnswerHold(r *store.Reader, id string) (string, error) {
	var node, runID, refs string
	err := r.QueryRow(`SELECT n.node_id,n.run_id,r.artifact_refs FROM node_runs n JOIN runs r ON r.run_id=n.run_id
 WHERE n.item_id=? AND n.attempt=(SELECT MAX(attempt) FROM node_runs WHERE item_id=?)
 AND n.outcome='blocked' ORDER BY n.rowid DESC LIMIT 1`, id, id).Scan(&node, &runID, &refs)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	obstacleCall, err := isObstacleCallRun(r, runID)
	if err != nil {
		return "", err
	}
	if obstacleCall {
		return "", nil
	}
	var artifacts []run.ArtifactRef
	if err := json.Unmarshal([]byte(refs), &artifacts); err != nil {
		return "", nil
	}
	report := logTail(artifacts)
	if report == "" {
		return "", nil
	}
	switch reportFooter(report) {
	case "blocked", "trunk-broken":
		return "", nil
	}
	// An answered conflict is the loop's to move: the retry face accepts no command for it,
	// so holding the item for a retry would deadlock it.
	conflicts, err := item.ReadConflictsForItems(r, []string{id})
	if err != nil {
		return "", err
	}
	if c, ok := conflicts[id]; ok {
		if c.Status == "answered" {
			return "", nil
		}
		// A question already routed to the owner or whale is a live board wait, not an
		// unread writer answer. In that state the next move cannot be a node retry.
		if c.Status != "closed" && (c.WaitingOn == "owner" || c.Status == "owner" || c.Status == "question") {
			return "", nil
		}
	}
	// A raised design conflict is dispatched to the design seat on the next pass, and the
	// retry face refuses a retry while it waits ("the loop moves"): holding the item here
	// too would deadlock both. A conflict raised for the owner or the whale stays a hold.
	raised, err := conflictRaisedForDesign(r, id)
	if err != nil {
		return "", err
	}
	if raised {
		return "", nil
	}
	escalated, err := conflictHeldForEscalation(r, id)
	if err != nil {
		return "", err
	}
	if escalated {
		return "", nil
	}
	return fmt.Sprintf("%s: %s", ReasonNodeAnswerUnread, node), nil
}

// carryRetainedReaders records a retry's kept nodes against the new attempt at claim, each
// pointing at the attempt whose run passed it, so outcomes, sibling selection and input
// paths read them as this attempt's own (effectiveNodeRuns, nodeInputPaths).
func carryRetainedReaders(tx *store.Tx, d Decision) error {
	for _, id := range d.ReusedNodes {
		source, err := nodeSourceAttempt(tx.Reader(), d.ItemID, d.ReusedAttempt, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_reused(item_id,attempt,node_id,source_attempt) VALUES(?,?,?,?) ON CONFLICT(item_id,attempt,node_id) DO NOTHING`, d.ItemID, d.Attempt, id, source); err != nil {
			return err
		}
	}
	return nil
}

// conflictRaisedForDesign reports whether the item's conflict is raised and waits on the
// design seat's next dispatch.
func conflictRaisedForDesign(r *store.Reader, itemID string) (bool, error) {
	conflicts, err := item.ReadConflictsForItems(r, []string{itemID})
	if err != nil {
		return false, err
	}
	c, ok := conflicts[itemID]
	if !ok || c.Status != "raised" || c.WaitingOn != "design" || c.TriageVersion != "" {
		return false, nil
	}
	if internalplanner.IsOpenPostGateConflict(c) {
		superseded, err := internalplanner.PostGateConflictSuperseded(r, c)
		if err != nil {
			return false, err
		}
		if superseded {
			return false, nil
		}
	}
	return true, nil
}

// conflictHeldForEscalation reports whether a live conflict routes the item to the whale
// or owner. That conflict is the planner's hold, so an older workflow-node failure must not
// mask its richer reason.
func conflictHeldForEscalation(r *store.Reader, itemID string) (bool, error) {
	conflicts, err := item.ReadConflictsForItems(r, []string{itemID})
	if err != nil {
		return false, err
	}
	c, ok := conflicts[itemID]
	if !ok || c.Status == "closed" || c.Status == "answered" {
		return false, nil
	}
	if c.Status != "whale" && c.Status != "owner" && c.WaitingOn != "whale" && c.WaitingOn != "owner" {
		return false, nil
	}
	if internalplanner.IsOpenPostGateConflict(c) {
		superseded, err := internalplanner.PostGateConflictSuperseded(r, c)
		if err != nil {
			return false, err
		}
		if superseded {
			return false, nil
		}
	}
	return true, nil
}

// repeatConflictOpen answers whether the item has an open conflict that the identical-repeat
// rule raised on runID.
func repeatConflictOpen(r *store.Reader, itemID, runID string) (bool, error) {
	conflicts, err := item.ReadConflictsForItems(r, []string{itemID})
	if err != nil {
		return false, err
	}
	c, ok := conflicts[itemID]
	return ok && c.RunID == runID && c.Status != "closed" && c.Status != "answered" && strings.HasPrefix(c.Text, IdenticalRepeatPrefix), nil
}

func runInReadOnlyRuns(r *store.Reader, runID string) (bool, error) {
	hasTable, err := tableExists(r, "read_only_runs")
	if err != nil || !hasTable {
		return false, err
	}
	var inReadOnly bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM read_only_runs WHERE run_id = ?)`, runID).Scan(&inReadOnly); err != nil {
		return false, err
	}
	return inReadOnly, nil
}

// refusalDetailOf reads the detail of the latest refusal recorded for a run.
func refusalDetailOf(r *store.Reader, runID string) (string, error) {
	var detail sql.NullString
	err := r.QueryRow(`SELECT json_extract(payload,'$.detail') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&detail)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return detail.String, err
}
