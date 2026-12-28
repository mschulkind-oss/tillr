package desk

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// RetryCommand is the exact command this face accepts for itemID and runID. The two
// placeholders are the only words an operator supplies.
func RetryCommand(itemID, runID, ack string) string {
	cmd := fmt.Sprintf("tillr drain retry --item %s --run %s --by <who> --why <reason>", itemID, runID)
	if ack != "" {
		cmd += " --acknowledge " + ack
	}
	return cmd
}

// NoRetryCommand states that no retry command is accepted, and who moves.
func NoRetryCommand(mover string) string {
	return "No retry command is accepted: " + mover + "."
}

// reasonNodeAnswerUnread is the fault reason a node whose answer could not be read holds an item
// on (drain docintake.ReasonNodeAnswerUnread).
const reasonNodeAnswerUnread = "node-answer-unread"

// AcceptedAck is the acknowledgment a run's record demands: gate-failed for a run whose
// gate failed, unjudged for a wall-cut run with no verdict, and none otherwise.
func AcceptedAck(judged, gateFailed bool, class policy.AttemptClass) string {
	switch {
	case gateFailed:
		return runhistory.RetryAckGateFailed
	case !judged && class == policy.AttemptUnjudged:
		return runhistory.RetryAckUnjudged
	}
	return ""
}

// LatestRunCommand names the item's latest finished run as the run a retry would name, or
// states that the item has none.
func LatestRunCommand(r *store.Reader, itemID string) string {
	var runID string
	err := r.QueryRow(
		`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&runID)
	if err != nil || runID == "" {
		return NoRetryCommand(fmt.Sprintf("item %q has no finished run, so the loop moves: it dispatches the item on the next pass that admits it", itemID))
	}
	return fmt.Sprintf("Item %q's latest finished run is %s. A retry names it: %s", itemID, runID, RetryCommand(itemID, runID, ""))
}

// TriageConflictRemedy states that no retry command clears a triage conflict and names the
// owner's moves: close is offered only while the item has no final landing.
func TriageConflictRemedy(r *store.Reader, itemID string) string {
	remedy := "the owner moves: amend the request (tillr item apply), or release or close the item"
	if hasLanded, err := obstacles.HasLanded(r, itemID); err == nil && hasLanded {
		remedy = "the owner moves: amend the request (tillr item apply), or release the item"
	}
	return NoRetryCommand(remedy)
}

// AuthorizeDesignRetry is the retry face's design form. When the named run is a design
// run of the item's conflict, it answers the authorization (or the refusal), and the
// caller writes nothing else; it answers nil, nil when the run is no design run, so the
// build retry applies.
func AuthorizeDesignRetry(ctx context.Context, tx *store.Tx, req runhistory.RetryRequest, at time.Time, refuseTerminal func(*store.Reader, string, string) error, nodeHold func(*store.Reader, string) (string, error), workflowReleasedKind string) (*runhistory.Retry, error) {
	r := tx.Reader()
	designRuns, err := DesignRunsOf(r, req.ItemID)
	if err != nil {
		return nil, err
	}
	if !designRuns[req.RunID] {
		return nil, nil
	}
	conflicts, err := item.ReadConflicts(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	faults, err := runhistory.ReadItemFaults(r)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	fault, hasFault := faults[req.ItemID]
	clearableFault := hasFault && (fault.Reason == drainmodel.ReasonResumeFailed || fault.Reason == runhistory.ReasonSettleFailed || fault.Reason == drainmodel.ReasonJudgeUnreadable || fault.Reason == reasonNodeAnswerUnread || fault.Reason == drainmodel.ReasonRunLinkMissing)
	c := conflicts[req.ItemID]
	nodeFailed := false
	runLinkMissing := false
	if (c.Status == "raised" || c.Status == "awaiting") && !clearableFault {
		nodeFailed, err = isDesignNodeFailedHold(r, req.ItemID, req.RunID, req.Acknowledge, nodeHold, workflowReleasedKind)
		if err != nil {
			return nil, err
		}
		if !nodeFailed {
			namedAwaitingRun := c.Status == "awaiting" && c.WaitingOn == "design" && c.DesignRunID == req.RunID
			runLinkMissing, err = isRunLinkMissingDesignHold(r, req.ItemID, req.RunID, namedAwaitingRun)
			if err != nil {
				return nil, err
			}
		}
	}
	operatorCleared := false
	resumeConflictCheck := false
	circuitHeld := false
	if c.Status == "raised" || c.Status == "answered" {
		states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{req.ItemID})
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		circuitHeld = states[req.ItemID].Tripped
	}
	switch {
	case c.TriageVersion != "":
		return nil, drainmodel.Usagef("run %q is a triage run of item %q's request: a triage conflict is raised again when the request changes. %s", req.RunID, req.ItemID, TriageConflictRemedy(r, req.ItemID))
	case (c.Status == "owner" || c.Status == "whale") && c.DesignRunID == req.RunID:
		// Legacy store rows remain explicitly retryable by their named design run.
	case (c.Status == "raised" || c.Status == "awaiting") && (c.WaitingOn == "whale" || c.WaitingOn == "owner") && c.DesignRunID == req.RunID:
		// Legacy waiter rows are read for compatibility; new escalations route to design or a typed drain fault.
	case (c.Status == "owner" || c.Status == "whale" || ((c.Status == "raised" || c.Status == "awaiting") && (c.WaitingOn == "whale" || c.WaitingOn == "owner"))) && c.DesignRunID != "":
		return nil, drainmodel.Usagef("design run %q is not the one item %q's conflict %s now names: that is design run %s. The accepted command: %s", req.RunID, req.ItemID, c.ConflictID, c.DesignRunID, RetryCommand(req.ItemID, c.DesignRunID, ""))
	case (c.Status == "raised" || c.Status == "awaiting") && (clearableFault || nodeFailed || runLinkMissing):
		// An active resume-failed, settle-failed, judge-unreadable, node-answer-unread or
		// run-link-missing fault, or a node-failed hold (or, acknowledged as unjudged, a
		// run-unjudged hold) on the named design run, prevents the loop from dispatching the design seat:
		// clear the hold and raise the conflict again.
	case c.Status == "raised" && circuitHeld:
		// The retry circuit breaker holds this raised conflict (planner: the breaker hold
		// precedes the conflict's dispatch), and the design seat is never dispatched while it
		// holds. The retry is the operator's explicit authorization: its design retry event
		// starts a fresh breaker generation, so the raised conflict dispatches the design seat
		// on the next pass.
	case c.Status == "answered" && circuitHeld:
		// The retry circuit breaker holds the item on an answered conflict (its answer
		// stands, so the design seat is not dispatched again). The retry is the operator's
		// explicit authorization: its design retry event starts a fresh breaker generation,
		// and the answer is kept, so the build dispatches from it on the next pass.
	case c.Status == "awaiting" || c.Status == "raised":
		wait, _, err := item.ReadWaitingOn(r, req.ItemID)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		if c.HasIndependentWait(wait) {
			blocker, err := item.LandedBlocker(r, wait)
			if err != nil {
				return nil, storelog.ReadFailure(err)
			}
			if blocker != "" {
				return nil, drainmodel.Usagef("item %q's blocker %s landed. %s", req.ItemID, blocker,
					NoRetryCommand(fmt.Sprintf("the loop releases the wait on its next pass, or use tillr item state --item %s --state in-queue", req.ItemID)))
			}
		}
		// No existing branch accepted: an operator obstacle hold on the named design run is the
		// one fallback. It is read only here, so the branches above never consult it.
		held, err := operatorHoldOnDesignRun(r, req, c)
		if err != nil {
			return nil, err
		}
		if held {
			operatorCleared = true
			resumeConflictCheck, err = conflictCheckRetry(r, c, req.RunID)
			if err != nil {
				return nil, err
			}
			break
		}
		waits := "the design seat's next dispatch"
		if c.Status == "awaiting" {
			waits = "the settlement of design run " + c.DesignRunID
		}
		return nil, drainmodel.Usagef("item %q's conflict %s is %s, waiting on %s. %s", req.ItemID, c.ConflictID, c.Status, waits, NoRetryCommand("the loop moves"))
	default:
		return nil, drainmodel.Usagef("design run %q no longer holds item %q: its conflict %s is %q. %s", req.RunID, req.ItemID, c.ConflictID, c.Status, NoRetryCommand("the loop moves, from the conflict's own state (tillr drain why)"))
	}
	if refuseTerminal != nil {
		if err := refuseTerminal(r, req.ItemID, "design-retry"); err != nil {
			return nil, drainmodel.Usagef("%v. %s", err, NoRetryCommand("the owner moves: tillr item reopen puts the item back first"))
		}
	}
	if clearableFault || fault.Reason == drainmodel.ReasonRetryCircuitBreaker {
		if err := runhistory.ClearItemFaultByTx(tx, fault, at, req.By); err != nil {
			return nil, drainmodel.Internalf("clearing %s fault for %q: %v", fault.Reason, req.ItemID, err)
		}
	}
	if operatorCleared {
		body, err := json.Marshal(obstacles.ClearPayload{ItemID: req.ItemID, RunID: req.RunID, Reason: "design-retry"})
		if err != nil {
			return nil, drainmodel.Internalf("encoding the obstacle hold clear for %q: %v", req.ItemID, err)
		}
		id := req.ItemID
		if _, err := tx.Append(event.Event{Kind: obstacles.ClearedKind, ObjectType: "item", ObjectID: &id, Payload: body, At: at}); err != nil {
			return nil, drainmodel.Internalf("clearing the obstacle hold for %q: %v", req.ItemID, err)
		}
	}
	if nodeFailed {
		releaseBody, err := json.Marshal(struct {
			Reason string `json:"reason,omitempty"`
		}{Reason: "design-retry"})
		if err != nil {
			return nil, drainmodel.Internalf("encoding workflow release for %q: %v", req.ItemID, err)
		}
		id := req.RunID
		if _, err := tx.Append(event.Event{Kind: workflowReleasedKind, ObjectType: "run", ObjectID: &id, Payload: releaseBody, At: at}); err != nil {
			return nil, drainmodel.Internalf("recording workflow release for %q: %v", req.ItemID, err)
		}
	}
	retry := runhistory.Retry{
		RetryID:         "retry-design-" + req.ItemID + "-" + req.RunID,
		ItemID:          req.ItemID,
		SupersedesRunID: req.RunID,
		RequestedBy:     req.By,
		Reason:          req.Why,
		RequestedAt:     at,
	}
	if !resumeConflictCheck {
		retry.ReraisesConflict = c.ConflictID
	}
	if c.Status != "answered" && !resumeConflictCheck {
		c.Text += "\n\n" + req.By + " raised the conflict again after design run " + req.RunID + " (tillr drain retry): " + req.Why + ". The design seat gets one more design run; the owner decides again only if it objects naming the owner."
		c.Status, c.WaitingOn, c.DesignRunID = "raised", "design", ""
		if err := item.RecordConflict(tx, c, at); err != nil {
			return nil, drainmodel.Internalf("raising conflict %s for %q: %v", c.ConflictID, req.ItemID, err)
		}
	}
	body, err := json.Marshal(retry)
	if err != nil {
		return nil, drainmodel.Internalf("encoding the design retry for %q: %v", req.ItemID, err)
	}
	id := req.RunID
	if _, err := tx.Append(event.Event{Kind: runhistory.DesignRetryKind, ObjectType: "run", ObjectID: &id, Payload: body, At: at}); err != nil {
		return nil, drainmodel.Internalf("recording the design retry for %q: %v", req.ItemID, err)
	}
	return &retry, nil
}

// conflictCheckRetry reports a retry that can resume the check node of a conflict-answer
// workflow. The answer node passed in the same workflow attempt, and the conflict still waits
// on this exact check run, so clearing its obstacle must not raise a request for a new answer.
func conflictCheckRetry(r *store.Reader, c item.Conflict, runID string) (bool, error) {
	if c.Status != "awaiting" || c.WaitingOn != "design" || c.DesignRunID != runID || c.TriageVersion != "" {
		return false, nil
	}
	var attempt int
	var nodeID, outcome string
	err := r.QueryRow(`SELECT attempt,node_id,outcome FROM node_runs WHERE run_id=?`, runID).Scan(&attempt, &nodeID, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, storelog.ReadFailure(err)
	}
	if nodeID != "check" || outcome != "blocked" {
		return false, nil
	}
	var answerPassed bool
	err = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_runs WHERE item_id=? AND attempt=? AND node_id='answer' AND outcome='passed')`, c.ItemID, attempt).Scan(&answerPassed)
	if err != nil {
		return false, storelog.ReadFailure(err)
	}
	return answerPassed, nil
}

// operatorHoldOnDesignRun answers whether the item's active obstacle hold is an operator hold on
// the design run the retry names, for a conflict waiting on the design seat. An awaiting
// conflict must name that run as its DesignRunID; a raised one needs no run match.
func operatorHoldOnDesignRun(r *store.Reader, req runhistory.RetryRequest, c item.Conflict) (bool, error) {
	if c.WaitingOn != "design" {
		return false, nil
	}
	if c.Status == "awaiting" && c.DesignRunID != req.RunID {
		return false, nil
	}
	holds, _, err := obstacles.ReadForItems(r, []string{req.ItemID}, nil)
	if err != nil {
		return false, storelog.ReadFailure(err)
	}
	hold, ok := holds[req.ItemID]
	return ok && hold.Mover == "operator" && hold.RunID == req.RunID, nil
}

// isRunLinkMissingDesignHold answers whether runID is the terminal design run that left
// the conflict unclassified as run-link-missing. An awaiting conflict names its design run
// directly; a raised conflict must still refer to the item's latest terminal run. A blocked
// answer node is the reported shape: it ended without refusing or landing, so retry returns
// the conflict to the design seat.
func isRunLinkMissingDesignHold(r *store.Reader, itemID, runID string, namedAwaitingRun bool) (bool, error) {
	if namedAwaitingRun {
		var state string
		err := r.QueryRow(`SELECT state FROM runs WHERE item_id = ? AND run_id = ?`, itemID, runID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, storelog.ReadFailure(err)
		}
		if state != run.StateExited && state != run.StateFailedToStart && state != run.StateTimedOut {
			return false, nil
		}
	} else {
		var latest string
		err := r.QueryRow(
			`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
			  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
			itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
		).Scan(&latest)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, storelog.ReadFailure(err)
		}
		if latest != runID {
			return false, nil
		}
	}
	var outcome sql.NullString
	err := r.QueryRow(
		`SELECT outcome FROM node_runs WHERE item_id=? AND run_id=? ORDER BY rowid DESC LIMIT 1`,
		itemID, runID,
	).Scan(&outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, storelog.ReadFailure(err)
	}
	if outcome.Valid && outcome.String == "blocked" {
		return true, nil
	}
	return false, nil
}

// isDesignNodeFailedHold answers whether the item's hold is a node hold on runID: a node-failed
// hold, or a run-unjudged hold the operator acknowledges as unjudged (a design run a wall cut
// short, or a stream-silence stall, left unjudged). An unacknowledged run-unjudged hold is not
// this retry's to clear.
func isDesignNodeFailedHold(r *store.Reader, itemID, runID, ack string, nodeHold func(*store.Reader, string) (string, error), workflowReleasedKind string) (bool, error) {
	if nodeHold == nil || workflowReleasedKind == "" {
		return false, nil
	}
	var released bool
	if err := r.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?)`,
		workflowReleasedKind, runID,
	).Scan(&released); err != nil {
		return false, storelog.ReadFailure(err)
	}
	if released {
		return false, nil
	}
	hasNodes, err := runhistory.TableExists(r, "node_runs")
	if err != nil {
		return false, storelog.ReadFailure(err)
	}
	if !hasNodes {
		return false, nil
	}
	hold, err := nodeHold(r, itemID)
	if err != nil {
		return false, storelog.ReadFailure(err)
	}
	var outcome string
	switch {
	case strings.HasPrefix(hold, "node-failed: "):
		outcome = "failed"
	case hold == drainmodel.ReasonRunUnjudged && ack == runhistory.RetryAckUnjudged:
		outcome = "unjudged"
	default:
		return false, nil
	}
	var failedRunID string
	err = r.QueryRow(
		`SELECT n.run_id FROM node_runs n JOIN runs r ON r.run_id = n.run_id
		 WHERE n.item_id = ? AND n.attempt = (SELECT MAX(attempt) FROM node_runs WHERE item_id = ?)
		   AND n.outcome = ?
		 ORDER BY n.rowid DESC LIMIT 1`,
		itemID, itemID, outcome,
	).Scan(&failedRunID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, storelog.ReadFailure(err)
	}
	return failedRunID == runID, nil
}

// DesignRunsOf answers every design run any of the item's conflict transitions has named.
func DesignRunsOf(r *store.Reader, itemID string) (map[string]bool, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq`, item.ConflictKind)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return map[string]bool{}, nil
		}
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		var c item.Conflict
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, drainmodel.Internalf("reading a conflict transition: %v", err)
		}
		if c.ItemID == itemID && c.DesignRunID != "" {
			out[c.DesignRunID] = true
		}
	}
	return out, rows.Err()
}
