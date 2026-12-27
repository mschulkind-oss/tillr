package item

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// The adapter exit code and retry acknowledgments that tillr-drain's AuthorizeRetry
// enforces when superseding a finished run. Keeping the exact spelling here lets
// `tillr item state` refuse a direct blocked->queue move and print the one command
// `tillr drain retry` will accept, without coupling tillr-item's module graph to drain.
const (
	blockedAdapterWallExit = 124
	blockedAckGateFailed   = "gate-failed"
	blockedAckUnjudged     = "unjudged"

	runStateExited        = "exited"
	runStateFailedToStart = "failed-to-start"
	runStateTimedOut      = "timed-out"

	runMachineSucceeded   = "succeeded"
	runMachineFailed      = "failed"
	runMachineInterrupted = "interrupted"
	runMachineCancelled   = "cancelled"
)

func formatBlockedRetryCommand(itemID, runID, ack string) string {
	cmd := fmt.Sprintf("tillr drain retry --item %s --run %s --by <who> --why <reason>", itemID, runID)
	if ack != "" {
		cmd += " --acknowledge " + ack
	}
	return cmd
}

// checkBlockedTransition refuses moving a blocked item back into an active/ready queue
// state when its latest finished run has not been superseded or acquitted. Without a
// retry record, moving only the item state leaves the drain holding the item as
// `run-link-missing` because the run that reported the obstacle was never answered.
func checkBlockedTransition(r *store.Reader, lc definition.Lifecycle, itemID, from, to string, allowConflictRelease bool) error {
	if allowConflictRelease || from != lc.Blocked || to == lc.Blocked || to == lc.Closed || lc.IsFinished(to) {
		return nil
	}

	conflicts, err := ReadConflictsForItems(r, []string{itemID})
	if err != nil {
		return Internalf("reading conflicts for %q: %v", itemID, err)
	}
	// A conflict held for the owner or the whale names its design run; `tillr drain retry`
	// accepts that run (and only that run), so the refusal prints it, not the latest node run.
	if c, ok := conflicts[itemID]; ok && (c.Status == "owner" || c.Status == "whale") && c.DesignRunID != "" && c.TriageVersion == "" {
		cmd := formatBlockedRetryCommand(itemID, c.DesignRunID, "")
		return Rejectionf("blocked-use-retry", itemID,
			"item %q is blocked with unanswered design run %q; use %s", itemID, c.DesignRunID, cmd)
	}
	if c, ok := conflicts[itemID]; ok && c.Status == "raised" && c.WaitingOn == "design" && c.TriageVersion == "" {
		// A raised design conflict already answers the unanswered run, so an operator's
		// owner hold over it is released directly: the design seat's dispatch is what the hold stops.
		waiting, _, err := ReadWaitingOn(r, itemID)
		if err != nil {
			return Internalf("reading blocked metadata for %q: %v", itemID, err)
		}
		if waiting != nil && waiting.Waiter == "owner" && waiting.Source == "state" {
			return nil
		}
	}

	hasRuns, err := hasReaderTable(r, "runs")
	if err != nil {
		return Internalf("checking runs table: %v", err)
	}
	if !hasRuns {
		return nil
	}

	hasEndCause, err := hasReaderColumn(r, "runs", "end_cause")
	if err != nil {
		return Internalf("checking runs.end_cause column: %v", err)
	}
	endCauseExpr := "''"
	if hasEndCause {
		endCauseExpr = "COALESCE(end_cause, '')"
	}

	var (
		latestRunID string
		backend     string
		runState    string
		endCause    string
		exitCode    sql.NullInt64
	)
	err = r.QueryRow(
		`SELECT run_id, backend, state, `+endCauseExpr+`, exit_code
		   FROM runs
		  WHERE item_id = ? AND state IN (?, ?, ?, ?, ?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC
		  LIMIT 1`,
		itemID, runStateExited, runStateFailedToStart, runStateTimedOut,
		runMachineSucceeded, runMachineFailed, runMachineInterrupted, runMachineCancelled,
	).Scan(&latestRunID, &backend, &runState, &endCause, &exitCode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return Internalf("reading latest finished run for %q: %v", itemID, err)
	}

	if c, ok := conflicts[itemID]; ok && c.Status == "awaiting" && c.WaitingOn == "design" && c.DesignRunID == latestRunID && c.TriageVersion == "" {
		retryAccepted, err := blockedDesignRunRetryAccepted(r, itemID, latestRunID)
		if err != nil {
			return Internalf("checking retry holds for design run %q: %v", latestRunID, err)
		}
		if !retryAccepted {
			// The retry face refuses this run because the loop alone settles it. Releasing
			// the operator block must not require a command the retry face rejects.
			return nil
		}
	}

	acquitted, err := isRunAcquittedByRepair(r, latestRunID)
	if err != nil {
		return Internalf("checking refusal events for %q: %v", latestRunID, err)
	}
	if acquitted {
		return nil
	}

	superseded, err := isRunSuperseded(r, itemID, latestRunID)
	if err != nil {
		return Internalf("checking retries for %q: %v", itemID, err)
	}
	if superseded {
		return nil
	}

	ack, err := requiredRetryAck(r, latestRunID, backend, runState, endCause, exitCode)
	if err != nil {
		return Internalf("checking retry acknowledgment for %q: %v", latestRunID, err)
	}
	cmd := formatBlockedRetryCommand(itemID, latestRunID, ack)
	return Rejectionf("blocked-use-retry", itemID,
		"item %q is blocked with unanswered run %q; use %s", itemID, latestRunID, cmd)
}

func blockedDesignRunRetryAccepted(r *store.Reader, itemID, runID string) (bool, error) {
	var retryableFault bool
	if err := r.QueryRow(
		`SELECT EXISTS (
		   SELECT 1
		     FROM events held
		    WHERE held.kind = 'drain.item-fault'
		      AND held.object_type = 'item'
		      AND held.object_id = ?
		      AND json_valid(held.payload)
		      AND json_extract(held.payload, '$.reason') IN ('resume-failed', 'settle-failed', 'judge-unreadable', 'node-answer-unread')
		      AND held.seq > COALESCE((
		            SELECT MAX(cleared.seq)
		              FROM events cleared
		             WHERE cleared.kind = 'drain.item-fault-cleared'
		               AND cleared.object_type = 'item'
		               AND cleared.object_id = held.object_id
		               AND json_valid(cleared.payload)
		               AND json_extract(cleared.payload, '$.reason') = json_extract(held.payload, '$.reason')
		          ), 0)
		 )`,
		itemID,
	).Scan(&retryableFault); err != nil {
		return false, err
	}
	if retryableFault {
		return true, nil
	}

	hasNodes, err := hasReaderTable(r, "node_runs")
	if err != nil || !hasNodes {
		return false, err
	}
	var retryableNodeHold bool
	if err := r.QueryRow(
		`SELECT EXISTS (
		   SELECT 1
		     FROM node_runs node
		    WHERE node.item_id = ?
		      AND node.run_id = ?
		      AND node.attempt = (SELECT MAX(latest.attempt) FROM node_runs latest WHERE latest.item_id = node.item_id)
		      AND node.outcome IN ('failed', 'unjudged')
		      AND NOT EXISTS (
		            SELECT 1 FROM events released
		             WHERE released.kind = 'drain.workflow-released'
		               AND released.object_type = 'run'
		               AND released.object_id = node.run_id
		          )
		 )`,
		itemID, runID,
	).Scan(&retryableNodeHold); err != nil {
		return false, err
	}
	return retryableNodeHold, nil
}

func hasReaderTable(r *store.Reader, table string) (bool, error) {
	var count int
	err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&count)
	return count > 0, err
}

func hasReaderColumn(r *store.Reader, table, column string) (bool, error) {
	var count int
	err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&count)
	return count > 0, err
}

func isRunAcquittedByRepair(r *store.Reader, runID string) (bool, error) {
	var step sql.NullString
	err := r.QueryRow(
		`SELECT json_extract(payload, '$.step')
		   FROM events
		  WHERE kind = 'drain.refusal' AND object_type = 'run' AND object_id = ?
		  ORDER BY seq DESC
		  LIMIT 1`,
		runID,
	).Scan(&step)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return step.Valid && (step.String == "trunk-already-red" || step.String == "tooling-defect"), nil
}

func isRunSuperseded(r *store.Reader, itemID, runID string) (bool, error) {
	hasRetries, err := hasReaderTable(r, "retries")
	if err != nil || !hasRetries {
		return false, err
	}
	var exists bool
	err = r.QueryRow(
		`SELECT EXISTS (
		   SELECT 1 FROM retries WHERE item_id = ? AND supersedes_run_id = ?
		   UNION ALL
		   SELECT 1
		     FROM events judge
		     JOIN retries retry
		       ON retry.item_id = ?
		      AND retry.supersedes_run_id = CASE WHEN json_valid(judge.payload)
		           THEN json_extract(judge.payload, '$.writer_run_id') END
		    WHERE judge.kind = 'drain.judge.request'
		      AND judge.object_type = 'run'
		      AND judge.object_id = ?
		      AND json_valid(judge.payload)
		      AND COALESCE(json_extract(judge.payload, '$.post_gate_reader'), '') <> ''
		 )`,
		itemID, runID, itemID, runID,
	).Scan(&exists)
	return exists, err
}

func isTimedOutEndCause(cause string) bool {
	return cause == "time-limit" || cause == "stream-silence" || cause == "lease-reclaimed" || cause == "budget-exhausted"
}

func requiredRetryAck(r *store.Reader, runID, backend, runState, endCause string, exitCode sql.NullInt64) (string, error) {
	var judged bool
	if err := r.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM events WHERE kind IN ('gate.verdict', 'drain.gate-verdict') AND object_type = 'run' AND object_id = ?)`,
		runID,
	).Scan(&judged); err != nil {
		return "", err
	}
	if judged {
		return blockedAckGateFailed, nil
	}
	timedOut := runState == runStateTimedOut || (runState == runMachineInterrupted && isTimedOutEndCause(endCause))
	exitedWall := (runState == runStateExited || runState == runMachineFailed || runState == runMachineSucceeded) && ((exitCode.Valid && exitCode.Int64 == blockedAdapterWallExit) || endCause == "budget-exhausted")
	if backend != "command" && (timedOut || exitedWall) {
		return blockedAckUnjudged, nil
	}
	return "", nil
}
