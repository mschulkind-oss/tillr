package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-drain/internal/selfheal"
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/handaction"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

// answeredDesignRunCircuitRetry distinguishes an answered conflict-design run from a
// retryable design run. The circuit breaker is a planner hold, so an explicit retry of
// that latest run must use the ordinary retries row: its timestamp starts a fresh
// generation, and the answered conflict then resumes the build on the next pass.
func answeredDesignRunCircuitRetry(r *store.Reader, itemID, runID string) (answered, retryable bool, err error) {
	conflicts, err := item.ReadConflictsForItems(r, []string{itemID})
	if err != nil {
		return false, false, readFailure(err)
	}
	c, ok := conflicts[itemID]
	if !ok || c.Status != "answered" || c.DesignRunID != runID || c.TriageVersion != "" {
		return false, false, nil
	}
	designRuns, err := designRunsOf(r, itemID)
	if err != nil {
		return false, false, err
	}
	if !designRuns[runID] {
		return false, false, nil
	}
	var latest string
	if err := r.QueryRow(
		`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&latest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, false, nil
		}
		return false, false, readFailure(err)
	}
	if latest != runID {
		return true, false, nil
	}
	states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{itemID})
	if err != nil {
		return false, false, err
	}
	return true, states[itemID].Tripped, nil
}

// postGateRetryRuns resolves either spelling of a held post-gate attempt to the reader run
// whose outcome is validated and the writer run the planner must retry. This keeps the old
// reader-run command valid while allowing operators to name the worker attempt directly.
func postGateRetryRuns(r *store.Reader, itemID, requestedRunID string) (inspectRunID, supersedeRunID string, err error) {
	var requestedItem, requestedState string
	if err := r.QueryRow(
		`SELECT COALESCE(item_id, ''), state FROM runs WHERE run_id = ?`, requestedRunID,
	).Scan(&requestedItem, &requestedState); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return requestedRunID, requestedRunID, nil
		}
		return "", "", readFailure(err)
	}
	if requestedItem != itemID || !terminalRunStates[requestedState] {
		return requestedRunID, requestedRunID, nil
	}

	var writerRunID string
	if err := r.QueryRow(
		`SELECT COALESCE(json_extract(payload, '$.writer_run_id'), '')
		   FROM events
		  WHERE kind = ? AND object_type = 'run' AND object_id = ? AND json_valid(payload)
		    AND COALESCE(json_extract(payload, '$.post_gate_reader'), '') <> ''
		  ORDER BY seq DESC LIMIT 1`, judgeRequestKind, requestedRunID,
	).Scan(&writerRunID); err == nil && writerRunID != "" {
		var writerItem, writerState string
		if err := r.QueryRow(`SELECT COALESCE(item_id, ''), state FROM runs WHERE run_id = ?`, writerRunID).Scan(&writerItem, &writerState); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return requestedRunID, requestedRunID, nil
			}
			return "", "", readFailure(err)
		}
		if writerItem == itemID && terminalRunStates[writerState] {
			return requestedRunID, writerRunID, nil
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", readFailure(err)
	}

	var latest string
	if err := r.QueryRow(
		`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&latest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return requestedRunID, requestedRunID, nil
		}
		return "", "", readFailure(err)
	}
	if latest == requestedRunID {
		return requestedRunID, requestedRunID, nil
	}

	var child bool
	if err := r.QueryRow(
		`SELECT EXISTS (
		   SELECT 1 FROM events
		   WHERE kind = ? AND object_type = 'run' AND object_id = ?
		     AND json_valid(payload)
		     AND COALESCE(json_extract(payload, '$.writer_run_id'), '') = ?
		     AND COALESCE(json_extract(payload, '$.post_gate_reader'), '') <> ''
		 )`, judgeRequestKind, latest, requestedRunID,
	).Scan(&child); err != nil {
		return "", "", readFailure(err)
	}
	if child {
		return latest, requestedRunID, nil
	}
	return requestedRunID, requestedRunID, nil
}

func latestRetryRunCommand(r *store.Reader, itemID string) string {
	var latest string
	if err := r.QueryRow(
		`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&latest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return desk.LatestRunCommand(r, itemID)
		}
		return noRetryCommand("the latest run cannot be read, so the loop moves from its recorded state (tillr drain why)")
	}
	answered, retryable, err := answeredDesignRunCircuitRetry(r, itemID, latest)
	if err != nil {
		return noRetryCommand("the latest run's retry state cannot be read, so the loop moves from its recorded state (tillr drain why)")
	}
	if answered && !retryable {
		return fmt.Sprintf("Item %q's latest finished run is %s. %s", itemID, latest,
			noRetryCommand("the loop moves, from the answered conflict's state (tillr drain why)"))
	}
	cmd, err := acceptedBuildRetryCommand(r, itemID, latest)
	if err != nil {
		return noRetryCommand("the latest run's acknowledgment cannot be read, so inspect it before retrying (tillr drain why)")
	}
	return fmt.Sprintf("Item %q's latest finished run is %s. A retry names it: %s", itemID, latest, cmd)
}

// AuthorizeRetry records one operator's authorization to re-dispatch an item's run, and
// puts the item back in the queue when the failed attempt left it out of it.
//
// The structural checks are this face's: the item exists and is not terminal, the run exists
// and belongs to that item, and the run is terminal. The judgment checks are the same rule
// `plan` applies, refused here too so an operator learns immediately instead of creating an
// authorization the plan cannot honour: a judged run needs a gate-failed acknowledgment,
// and a run a wall cut short needs an unjudged acknowledgment after inspection.
//
// The one check this face deliberately leaves to `plan` is "the run is still the latest":
// a newer run can appear between the authorization and the next tick, and `plan` then
// reads the authorization as no longer speaking: the item routes by its latest run, as
// it would with no authorization.
func AuthorizeRetry(ctx context.Context, tx *store.Tx, req RetryRequest) (Retry, error) {
	if req.ItemID == "" {
		return Retry{}, Usagef("a retry authorization needs an item: --item <id>")
	}
	if req.RunID == "" {
		return Retry{}, Usagef("a retry authorization needs the run it supersedes: --run <id>")
	}
	if req.By == "" {
		return Retry{}, Usagef("a retry authorization needs who asked for it: --by <who>")
	}
	if req.Why == "" {
		return Retry{}, Usagef("a retry authorization needs a reason: --why <reason>")
	}
	if req.At.IsZero() {
		return Retry{}, Usagef("a retry authorization needs the injected clock: --now <RFC 3339>")
	}
	if req.RaiseTokenCeiling > 0 && req.RaiseTokenCeiling <= runhistory.DefaultCircuitBreakerMaxTokens {
		return Retry{}, Usagef("--raise-token-ceiling must be greater than the default %d", runhistory.DefaultCircuitBreakerMaxTokens)
	}
	if err := requireCommandRetryPreflight(tx.Reader(), req); err != nil {
		return Retry{}, err
	}
	at := req.At.UTC()

	var state string
	state, kind, err := readItemStateAndKind(tx.Reader(), req.ItemID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Retry{}, Usagef("the store holds no item %q. %s", req.ItemID, noRetryCommand("the owner moves: tillr item apply records the item from its document block"))
		}
		return Retry{}, readFailure(err)
	}
	declared, err := definition.ForReader(tx.Reader())
	if err != nil {
		return Retry{}, readFailure(err)
	}
	lc := lifecycleFor(declared.Parsed, kind)
	inspectRunID, retrySupersedesRunID, err := postGateRetryRuns(tx.Reader(), req.ItemID, req.RunID)
	if err != nil {
		return Retry{}, err
	}
	req.RunID = inspectRunID
	// splitHeld is true when the run this retry supersedes is the closing check holding a
	// split parent on its parts. Such a parent stays blocked on waiting_on.source="split":
	// the retry is recorded, and the split closing check releases the hold it names.
	// checkSplitMove refuses a move of such a parent back to the queue. It is read before
	// this call writes the retry row, which would clear the hold.
	splitHeld := false
	if state == lc.Blocked {
		var source string
		if err := tx.Reader().QueryRow(`SELECT COALESCE(CASE WHEN json_valid(waiting_on) THEN json_extract(waiting_on, '$.source') END, '') FROM items WHERE item_id=?`, req.ItemID).Scan(&source); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Retry{}, readFailure(err)
		}
		if source == item.SplitWaitSource {
			held, err := splitclosing.ReadState(tx.Reader(), req.ItemID)
			if err != nil {
				return Retry{}, readFailure(err)
			}
			splitHeld = held.Held != nil && held.Held.RunID == req.RunID
		}
	}
	if lc.IsFinished(state) {
		return Retry{}, Usagef("item %q is %q: a retry does not re-open a terminal item. %s", req.ItemID, state, noRetryCommand("the owner moves: tillr item reopen puts the item back first"))
	}
	part, partErr := statepartition.PartitionSnapshotForItems(tx.Reader(), []string{req.ItemID})
	if partErr != nil {
		return Retry{}, readFailure(partErr)
	}
	var livePIDs map[string]bool
	loadLivePIDs := func() (map[string]bool, error) {
		if livePIDs != nil || req.StorePath == "" {
			return livePIDs, nil
		}
		m, err := liveRunIDs(req.StorePath)
		if err != nil {
			return nil, err
		}
		livePIDs = m
		return livePIDs, nil
	}

	switch part.Of(req.ItemID) {
	case statepartition.BucketTerminal:
		return Retry{}, Usagef("item %q is %q: a retry does not re-open a terminal item. %s", req.ItemID, state, noRetryCommand("the owner moves: tillr item reopen puts the item back first"))
	case statepartition.BucketInvalid:
		// An item reopened/continued after an earlier landing carries FaultFinalReceiptOpen;
		// allow retrying its later held run while refusing genuine cross-table contradictions.
		onlyEarlierLanding := false
		for _, flt := range part.Faults {
			if flt.ItemID != req.ItemID {
				continue
			}
			if flt.Kind != statepartition.FaultFinalReceiptOpen {
				onlyEarlierLanding = false
				break
			}
			onlyEarlierLanding = true
		}
		if !onlyEarlierLanding {
			return Retry{}, Usagef("item %q has an invalid cross-table state tuple; resolve the reconciliation fault before retrying", req.ItemID)
		}
	case statepartition.BucketActive:
		// Allow retrying a reclaimed/cut-off evaluator run when the operator explicitly
		// acknowledges unjudged, a run held on run-release-failed whose release-run
		// hook just succeeded, or an orphaned run with no live OS worker process;
		// reject only when a live OS worker process is still running.
		if req.Acknowledge != RetryAckUnjudged {
			faults, fErr := ReadItemFaults(tx.Reader())
			if fErr != nil || faults[req.ItemID].Reason != ReasonRunReleaseFailed {
				live, liveErr := itemHasLiveOSWorker(tx.Reader(), req.StorePath, req.ItemID, loadLivePIDs)
				if liveErr != nil {
					return Retry{}, readFailure(liveErr)
				}
				if live {
					return Retry{}, Usagef("item %q has an active running attempt; wait for it to settle before retrying", req.ItemID)
				}
			}
		}
	}

	var (
		runItemID   sql.NullString
		rec         run.Record
		exitCode    sql.NullInt64
		refs        string
		startedAtMS int64
		runnerPID   int
		runnerStart string
	)
	scanRun := func(runID string) error {
		return tx.QueryRow(
			`SELECT COALESCE(item_id, ''), run_id, COALESCE(lane_id, ''), backend, COALESCE(seat, ''), COALESCE(workflow, ''), COALESCE(node, ''), state, COALESCE(end_cause, ''), exit_code, artifact_refs, COALESCE(started_at, 0), COALESCE(runner_pid, 0), COALESCE(runner_start, '')
			   FROM runs WHERE run_id = ?`, runID,
		).Scan(&runItemID, &rec.RunID, &rec.LaneID, &rec.Backend, &rec.Seat, &rec.Workflow, &rec.Node, &rec.State, &rec.EndCause, &exitCode, &refs, &startedAtMS, &runnerPID, &runnerStart)
	}
	if err := scanRun(req.RunID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			faults, err := ReadItemFaults(tx.Reader())
			if err != nil {
				return Retry{}, readFailure(err)
			}
			f := faults[req.ItemID]
			if f.RunID == req.RunID && f.Reason == ReasonStageFailed {
				if req.Acknowledge != "" {
					return Retry{}, Usagef("--acknowledge %q is not accepted for an unstarted stage-failed run %q. The accepted command: %s", req.Acknowledge, req.RunID, retryCommand(req.ItemID, req.RunID, ""))
				}
				if strings.Contains(f.Detail, "node-input-missing") {
					var latestID string
					lErr := tx.Reader().QueryRow(
						`SELECT run_id FROM runs WHERE item_id = ? AND state IN ('exited','failed_to_start','timed_out') ORDER BY COALESCE(finished_at, started_at, 0) DESC, rowid DESC LIMIT 1`,
						req.ItemID,
					).Scan(&latestID)
					if lErr != nil && !errors.Is(lErr, sql.ErrNoRows) {
						return Retry{}, readFailure(lErr)
					}
					if latestID != "" {
						var exists bool
						if eErr := tx.Reader().QueryRow(`SELECT EXISTS(SELECT 1 FROM retries WHERE item_id=? AND supersedes_run_id=?)`, req.ItemID, latestID).Scan(&exists); eErr != nil {
							return Retry{}, readFailure(eErr)
						}
						if !exists {
							if sErr := scanRun(latestID); sErr == nil {
								req.RunID = latestID
								retrySupersedesRunID = latestID
								goto runLoaded
							} else if !errors.Is(sErr, sql.ErrNoRows) {
								return Retry{}, readFailure(sErr)
							}
						}
					}
				}
				return authorizeStageRetry(tx, req, f, at)
			}
			if f.RunID == req.RunID && f.Reason == ReasonRunReleaseFailed {
				var released bool
				if err := tx.Reader().QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_type='run' AND object_id=? AND kind=?)`, f.RunID, runReleasedKind).Scan(&released); err != nil {
					return Retry{}, readFailure(err)
				}
				if !released {
					return Retry{}, Usagef("item %q is held by %s for run %q; release-run has not succeeded yet", req.ItemID, ReasonRunReleaseFailed, f.RunID)
				}
				if f.LaneID != "" {
					if _, err := run.ReleaseLaneAnyRun(tx, f.LaneID, []string{f.RunID, req.RunID}, true, false, at); err != nil {
						return Retry{}, Internalf("releasing quarantined lane %q for %q: %v", f.LaneID, req.ItemID, err)
					}
				}
				return authorizeStageRetry(tx, req, f, at)
			}
			if f.RunID == req.RunID && execSetupRefused(f) {
				return Retry{}, Usagef("the store holds no run %q: the run face refused before the worker started. No retry command is accepted. After repairing the cause, run:\n%s", req.RunID, f.ClearCommand(req.StorePath))
			}
			return Retry{}, Usagef("the store holds no run %q. %s", req.RunID, latestRunCommand(tx.Reader(), req.ItemID))
		}
		return Retry{}, readFailure(err)
	}
runLoaded:
	if !runItemID.Valid || runItemID.String != req.ItemID {
		if runItemID.Valid {
			return Retry{}, Usagef("run %q belongs to item %q, not %q. The accepted command names its item: %s", req.RunID, runItemID.String, req.ItemID, retryCommand(runItemID.String, req.RunID, ""))
		}
		return Retry{}, Usagef("run %q belongs to no item at all, not %q. %s", req.RunID, req.ItemID, latestRunCommand(tx.Reader(), req.ItemID))
	}
	orphanedSettled := false
	if !terminalRunStates[rec.State] {
		if rec.State == run.StateRunning && req.StorePath != "" {
			live, liveErr := runHasLiveOSWorker(req.RunID, runnerPID, runnerStart, loadLivePIDs)
			if liveErr != nil {
				return Retry{}, readFailure(liveErr)
			}
			if live {
				return Retry{}, Usagef("item %q has an active running attempt; wait for it to settle before retrying", req.ItemID)
			}
			if err := settleOrphanedRunForRetry(ctx, tx, req.ItemID, rec, startedAtMS, runnerPID, runnerStart, at); err != nil {
				return Retry{}, Internalf("settling orphaned run %q for %q: %v", req.RunID, req.ItemID, err)
			}
			rec.State = run.StateTimedOut
			rec.EndCause = run.EndLeaseReclaimed
			orphanedSettled = true
		} else {
			return Retry{}, Usagef("run %q is %q: a retry supersedes a finished run. %s", req.RunID, rec.State, noRetryCommand("the loop moves: the run ends first, and a retry is accepted then"))
		}
	}
	faults, err := ReadItemFaults(tx.Reader())
	if err != nil {
		return Retry{}, readFailure(err)
	}
	triage := faults[req.ItemID]
	if triage.Reason == ReasonRetryCircuitBreaker && triage.RunID != req.RunID {
		return Retry{}, Usagef("run %q does not match the current breaker fault (%q): authorize the refused run", req.RunID, triage.RunID)
	}
	if !orphanedSettled && (triage.Reason == "" || triage.RunID != req.RunID) {
		_, byRun, err := readPendingHistoryForItems(tx.Reader(), []string{req.ItemID}, []string{req.RunID})
		if err != nil {
			return Retry{}, readFailure(err)
		}
		// A terminal worker record can still be under examination. A candidate
		// or a recorded fault has a disposition and can already be retried.
		if w := byRun[req.RunID]; w != nil && !w.Done && w.Candidate == nil && (w.Examining || w.Examiner != nil) {
			return Retry{}, Usagef("run %q is still under examination; wait for its examination to settle before retrying", req.RunID)
		}
	}
	var retryRouteOut holdlifecycle.AuthorizeRetryOutput
	var released bool
	if triage.Reason == ReasonRunReleaseFailed {
		targetRun := triage.RunID
		if targetRun == "" {
			targetRun = req.RunID
		}
		if err := tx.Reader().QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_type='run' AND object_id=? AND kind=?)`, targetRun, runReleasedKind).Scan(&released); err != nil {
			return Retry{}, readFailure(err)
		}
		if !released {
			return Retry{}, Usagef("item %q is held by %s for run %q; release-run has not succeeded yet", req.ItemID, ReasonRunReleaseFailed, targetRun)
		}
	}
	if triage.Reason == reasonVerifyTriage && triage.RunID != req.RunID {
		return Retry{}, Usagef("item %q needs an operator retry of its held run: %s", req.ItemID, retryCommand(req.ItemID, triage.RunID, triage.RetryAck))
	}
	curState := holdlifecycle.ClassifyFaultState(triage.Reason)
	if triage.ClearKind == "item" && triage.ClearItem != "" &&
		(curState == holdlifecycle.StateTransientFaultHeld || curState == holdlifecycle.StateTriageFaultHeld || curState == holdlifecycle.StateStaleBaseFaultHeld) {
		curState = holdlifecycle.StateInvestigating
	}
	if curState != holdlifecycle.StateNonRetryableFaultHeld {
		res, stepErr := holdlifecycle.Step(ctx, curState, holdlifecycle.EventAuthorizeRetry, holdlifecycle.AuthorizeRetryInput{
			ItemID:      req.ItemID,
			RunID:       req.RunID,
			FaultReason: triage.Reason,
			FaultRunID:  triage.RunID,
			HasRunRow:   true,
			RunReleased: released,
			Acknowledge: req.Acknowledge,
		}, holdlifecycle.DefaultHandlers{})
		if stepErr == nil {
			if out, ok := res.Output.(holdlifecycle.AuthorizeRetryOutput); ok {
				retryRouteOut = out
			}
		}
	}
	// A stale raised conflict from an earlier attempt, under an owner hold, is superseded
	// below rather than refused as a design wait the design seat never reaches.
	staleConflict, err := staleOwnerConflict(tx.Reader(), req.ItemID, req.RunID, state == lc.Blocked)
	if err != nil {
		return Retry{}, readFailure(err)
	}
	// A recovered verifier hold can name a later design run. The command
	// answers the triage hold, not that run's design disposition or answer. An
	// answered design run that is the latest run of a tripped circuit breaker is
	// different: recording an ordinary retry starts the next breaker generation;
	// re-raising the already answered conflict would send it back to design.
	_, circuitRetry, err := answeredDesignRunCircuitRetry(tx.Reader(), req.ItemID, req.RunID)
	if err != nil {
		return Retry{}, err
	}
	if triage.Reason != reasonVerifyTriage && triage.Reason != ReasonRetryCircuitBreaker && staleConflict == nil && !circuitRetry {
		if design, err := authorizeDesignRetry(ctx, tx, req, at); err != nil || design != nil {
			if design == nil {
				return Retry{}, err
			}
			return *design, nil
		}
	}
	// The plan honors a build retry only while the run it names is the item's latest
	// finished run (retryFor), so an authorization naming an earlier one is recorded and
	// then silently ignored. Refuse it here, naming the run the plan would accept.
	var latest string
	breakerHeld := triage.Reason == ReasonRetryCircuitBreaker
	if err := tx.QueryRow(
		`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  AND (NOT ? OR COALESCE(node,'') != ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		req.ItemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut, breakerHeld, internalplanner.BreakerTriageNode,
	).Scan(&latest); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Retry{}, readFailure(err)
	}
	if !breakerHeld && latest != "" && latest != req.RunID {
		return Retry{}, Usagef("run %q is not item %q's latest finished run, and a build retry supersedes the latest: %s", req.RunID, req.ItemID, latestRunCommand(tx.Reader(), req.ItemID))
	}
	if exitCode.Valid {
		code := int(exitCode.Int64)
		rec.ExitCode = &code
	}
	var artifactRefs []run.ArtifactRef
	if err := json.Unmarshal([]byte(refs), &artifactRefs); err != nil {
		return Retry{}, Internalf("reading the artifact refs of run %q: %v", req.RunID, err)
	}

	judged, result, err := runGateResult(tx.Reader(), req.RunID)
	if err != nil {
		return Retry{}, err
	}
	gateFailed := judged && gateResultFailed(result)
	gatePassed := judged && gateResultPassed(result)
	if !judged && (rec.EndCause == run.EndProviderError || rec.EndCause == run.EndStreamSilence) {
		return Retry{}, Usagef("run %q ended on a provider failure; wait for backend recovery or an eligible backend rather than resetting the item generation", req.RunID)
	}
	class := ClassifyAttempt(rec, logTail(artifactRefs))
	// The acknowledgment is validated against the store's own record before the row is
	// written: an operator who acknowledges the wrong outcome learns here, where the face
	// can name the run, rather than leaving a retry the plan will refuse on every tick.
	switch req.Acknowledge {
	case "":
	case RetryAckGateFailed:
		if !judged || (!gateFailed && !gatePassed) {
			return Retry{}, Usagef("--acknowledge %s names a run the gate did not judge: %q. The accepted command: %s", RetryAckGateFailed, req.RunID, retryCommand(req.ItemID, req.RunID, acceptedAck(judged, gateFailed, class)))
		}
		if !gateFailed {
			return Retry{}, Usagef("--acknowledge %s names a run whose gate passed: %q. The accepted command: %s", RetryAckGateFailed, req.RunID, retryCommand(req.ItemID, req.RunID, acceptedAck(judged, gateFailed, class)))
		}
	case RetryAckUnjudged:
		if judged || class != AttemptUnjudged {
			return Retry{}, Usagef("--acknowledge %s names a run a wall did not cut short: %q. The accepted command: %s", RetryAckUnjudged, req.RunID, retryCommand(req.ItemID, req.RunID, acceptedAck(judged, gateFailed, class)))
		}
	case RetryAckCommandFixed:
		var hasCommandEpisode bool
		if epErr := tx.Reader().QueryRow(
			`SELECT EXISTS(SELECT 1 FROM recovery_episodes WHERE item_id=? AND slot=? AND generation=(SELECT generation FROM items WHERE item_id=?))`,
			req.ItemID, commandPreflightSlot, req.ItemID,
		).Scan(&hasCommandEpisode); epErr != nil {
			return Retry{}, readFailure(epErr)
		}
		if !hasCommandEpisode {
			return Retry{}, Usagef("--acknowledge %s names a run with no command-preflight recovery episode: %q. The accepted command: %s", RetryAckCommandFixed, req.RunID, retryCommand(req.ItemID, req.RunID, acceptedAck(judged, gateFailed, class)))
		}
	default:
		return Retry{}, Usagef("--acknowledge %q is not an outcome: want %q, %q, or %q. The accepted command: %s", req.Acknowledge, RetryAckGateFailed, RetryAckUnjudged, RetryAckCommandFixed, retryCommand(req.ItemID, req.RunID, acceptedAck(judged, gateFailed, class)))
	}
	if gateFailed && req.Acknowledge != RetryAckGateFailed {
		return Retry{}, Usagef("run %q was judged by the gate: a judged candidate is not retryable by link. An operator who has read the verdict acknowledges it: %s", req.RunID, retryCommand(req.ItemID, req.RunID, RetryAckGateFailed))
	}
	// Guarded by `!judged`: a walled run can also have committed and reached the gate, and
	// once a `gate.verdict` exists the gate's word is the one a retry follows (design
	// D-RW2). Without the guard both branches demand an acknowledgment and neither accepts
	// the other's.
	if !judged && class == AttemptUnjudged && req.Acknowledge != RetryAckUnjudged && triage.Reason != ReasonRunReleaseFailed && !orphanedSettled {
		return Retry{}, Usagef("run %q was cut short by a wall: an unjudged run is inspected, not retried. An operator who has inspected the tree acknowledges it: %s", req.RunID, retryCommand(req.ItemID, req.RunID, RetryAckUnjudged))
	}

	retry := Retry{
		RetryID:         retryID(req.ItemID, retrySupersedesRunID),
		ItemID:          req.ItemID,
		SupersedesRunID: retrySupersedesRunID,
		RequestedBy:     req.By,
		Reason:          req.Why,
		RequestedAt:     at,
	}
	breakers, err := runhistory.ReadCircuitBreakerStatesForItems(tx.Reader(), []string{req.ItemID})
	if err != nil {
		return Retry{}, err
	}
	recovery := runrecovery.InvestigationFault(triage.Reason)
	// The breaker holds the generation, not just the run that tripped it.
	recoveringFault := recovery != "" && (triage.RunID == "" || triage.RunID == retrySupersedesRunID || triage.Reason == ReasonRetryCircuitBreaker)
	if recoveringFault && triage.Reason == ReasonRetryCircuitBreaker && triage.ClearKind == "item" {
		recovery = runrecovery.StateBreakerRepairAwaiting
	} else if recoveringFault && triage.ClearKind == "item" {
		recovery = runrecovery.StateInvestigating
	} else if !recoveringFault && breakers[req.ItemID].Tripped {
		recovery = runrecovery.StateEscalateWhale
	} else if !recoveringFault {
		recovery = ""
	}
	if recovery != "" {
		_, err = runrecovery.Step(ctx, recovery, runrecovery.EventRecover,
			runrecovery.RecoverInput{ItemID: req.ItemID},
			heldRunRetryHandlers{tx: tx, req: req, retry: retry, fault: triage})
	} else {
		err = recordBuildRetry(ctx, tx, req, retry, triage)
	}
	if err != nil {
		return Retry{}, err
	}
	if req.RaiseTokenCeiling > 0 {
		body, err := json.Marshal(struct {
			ItemID    string `json:"item_id"`
			MaxTokens int64  `json:"max_tokens"`
		}{req.ItemID, req.RaiseTokenCeiling})
		if err != nil {
			return Retry{}, Internalf("encoding the token ceiling raise for %q: %v", req.ItemID, err)
		}
		if _, err := tx.Append(event.Event{
			Kind: runhistory.CircuitBreakerCeilingKind, ObjectType: "item", ObjectID: &req.ItemID,
			Payload: body, At: at,
		}); err != nil {
			return Retry{}, Internalf("recording the token ceiling raise for %q: %v", req.ItemID, err)
		}
	}
	ack := req.Acknowledge
	if ack == "" && orphanedSettled && !judged && class == AttemptUnjudged {
		ack = RetryAckUnjudged
	}
	if ack != "" {
		body, err := json.Marshal(retryAckPayload{Acknowledge: ack})
		if err != nil {
			return Retry{}, Internalf("encoding the retry acknowledgment for %q: %v", req.ItemID, err)
		}
		id := retry.RetryID
		if _, err := tx.Append(event.Event{
			Kind: RetryAckKind, ObjectType: "retry", ObjectID: &id, Payload: body, At: at,
		}); err != nil {
			return Retry{}, Internalf("recording the retry acknowledgment for %q: %v", req.ItemID, err)
		}
	}

	// Bind the triage window to this authorization, not to fault clearance or a
	// wall-clock comparison. There need not be a hold yet for a retry to reset it.
	// A retry that also answers a hold is kind 1, and one that releases a fault is kind 4.
	inferred := handaction.Answer
	if triage.Reason != "" {
		inferred = handaction.ClearFault
	}
	resetFields := map[string]any{"by": req.By}
	if kind := handaction.For(req.By, handaction.Kind(req.HandAction), inferred); kind != 0 {
		resetFields[handaction.Field] = int(kind)
	}
	resetBody, err := json.Marshal(resetFields)
	if err != nil {
		return Retry{}, Internalf("encoding the retry authorization for %q: %v", req.ItemID, err)
	}
	if _, err := tx.Append(event.Event{
		Kind: verifyTriageResetKind, ObjectType: "item", ObjectID: &req.ItemID, Payload: resetBody, At: at,
	}); err != nil {
		return Retry{}, Internalf("resetting verifier triage for %q: %v", req.ItemID, err)
	}
	if retryRouteOut.ClearFault || recoveringFault {
		if err := clearItemFault(tx, triage, at); err != nil {
			return Retry{}, Internalf("releasing %s hold for %q: %v", triage.Reason, req.ItemID, err)
		}
	}
	if retryRouteOut.ReleaseLane && triage.LaneID != "" {
		if _, err := run.ReleaseLaneAnyRun(tx, triage.LaneID, []string{triage.RunID, req.RunID}, true, false, at); err != nil {
			return Retry{}, Internalf("releasing quarantined lane %q for %q: %v", triage.LaneID, req.ItemID, err)
		}
	}

	// A run that consumed its item — the fence refusal, the candidate-no-op — leaves the
	// item in the queue now, and a retry changes nothing there. A legacy `in-progress` row
	// or a blocked item whose finished run this call supersedes returns to the ready state
	// in the same transaction, so `tillr drain retry` is the single command that answers
	// the run and releases the hold.
	var openCallID string
	if err := tx.Reader().QueryRow(`SELECT COALESCE(object_id, '') FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? ORDER BY seq DESC LIMIT 1`, callOffered, req.RunID).Scan(&openCallID); err == nil && openCallID != "" {
		if err := projectLandingCall(tx, openCallID, "", "superseded", at); err != nil {
			return Retry{}, Internalf("closing open call %q on %q: %v", openCallID, req.RunID, err)
		}
	}
	releaseBlocked := false
	retryOwnsBlockedWait := true
	if state == lc.Blocked {
		waiting, _, err := item.ReadWaitingOn(tx.Reader(), req.ItemID)
		if err != nil {
			return Retry{}, readFailure(err)
		}
		if waiting != nil && strings.HasPrefix(waiting.Waiter, "item:") {
			retryOwnsBlockedWait = false
		}

		// A run that ended on an obstacle-owner hold leaves its item blocked on the owner
		// with no conflict to close. The retry answers that hold, so the item returns to
		// the queue even when a verify-triage fault names the same run.
		ownerHeld, err := runHeldOnOwner(tx.Reader(), req.ItemID, req.RunID)
		if err != nil {
			return Retry{}, readFailure(err)
		}
		conflicts, err := item.ReadConflicts(tx.Reader())
		if err != nil {
			return Retry{}, readFailure(err)
		}
		if c, ok := conflicts[req.ItemID]; ok && c.Status == "question" {
			// A published owner question remains a separate human decision. Authorizing
			// the preceding retry cannot answer or clear it.
			retryOwnsBlockedWait = false
		}
		if staleConflict != nil {
			// The owner hold is cleared with the stale conflict superseded: it is closed
			// and the item returns to the queue, so the planner dispatches it fresh.
			c := *staleConflict
			c.Text += "\n\n" + req.By + " superseded this conflict by retry " + req.RunID + " (tillr drain retry): " + req.Why + ". Its owner hold is cleared and the item is dispatched fresh."
			c.Status, c.WaitingOn, c.Mover = "closed", "worker", ""
			if err := item.RecordConflict(tx, c, at); err != nil {
				return Retry{}, Internalf("superseding stale conflict %q for %q: %v", c.ConflictID, req.ItemID, err)
			}
			releaseBlocked = true
		} else if c, ok := conflicts[req.ItemID]; ok && retryRouteOut.ClearFault && triage.Reason == ReasonSettleFailed && c.Status == "raised" && c.RunID == req.RunID && c.DesignRunID == "" {
			// The operator answers the diagnosis hold on the blocked run: the answer goes to the
			// next run's brief and the item is dispatched, not sent back to the design seat.
			c.Text += "\n\n" + req.By + " answered the drain diagnosis hold by retry " + req.RunID + " (tillr drain retry): " + req.Why
			c.Status, c.WaitingOn, c.Mover, c.AnswerDetail = "answered", "build", "", req.Why
			if err := item.RecordConflict(tx, c, at); err != nil {
				return Retry{}, Internalf("answering diagnosis conflict %q for %q: %v", c.ConflictID, req.ItemID, err)
			}
			releaseBlocked = true
		} else if c, ok := conflicts[req.ItemID]; ok {
			if c.Status == "awaiting" && c.WaitingOn == "design" && c.RunID != req.RunID && c.DesignRunID != req.RunID {
				answered, err := settledLeftUndoneByRun(tx.Reader(), req.ItemID, req.RunID)
				if err != nil {
					return Retry{}, readFailure(err)
				}
				if answered {
					c.Text += "\n\n" + req.By + " released the earlier design wait by retrying left-undone answer run " + req.RunID + " (tillr drain retry): " + req.Why
					c.Status, c.WaitingOn, c.Mover = "closed", "worker", ""
					if err := item.RecordConflict(tx, c, at); err != nil {
						return Retry{}, Internalf("closing answered left-undone conflict %q for %q: %v", c.ConflictID, req.ItemID, err)
					}
					releaseBlocked = true
				}
			}
			gateRepeat := strings.HasPrefix(c.Text, fmt.Sprintf("%s run %s ended (refused at %s)", IdenticalRepeatPrefix, req.RunID, RefusalGate))
			if gateRepeat && c.Status == "raised" && c.WaitingOn == "design" && c.RunID == req.RunID && c.ConflictID != "" &&
				c.DesignRunID == "" && c.ObstacleKind == "" && c.TriageVersion == "" && !breakers[req.ItemID].Tripped && retryOwnsBlockedWait {
				// An explicit build retry supersedes just this gate repeat. An obstacle,
				// a design run, or a circuit-breaker reset has its own disposition.
				c.Text += "\n\n" + req.By + " superseded this conflict by retry " + req.RunID + " (tillr drain retry): " + req.Why + ". The raised conflict is closed and the item is dispatched fresh."
				c.Status, c.WaitingOn, c.Mover = "closed", "worker", ""
				if err := item.RecordConflict(tx, c, at); err != nil {
					return Retry{}, Internalf("closing raised retry conflict %q for %q: %v", c.ConflictID, req.ItemID, err)
				}
				releaseBlocked = true
			} else if triage.Reason == reasonVerifyTriage && triage.RepeatConflictID == c.ConflictID && legacyVerifyRepeat(c) {
				// Only retire the old route this hold superseded. An answered
				// or unrelated conflict is not part of the triage release.
				c.Status, c.WaitingOn = "closed", "worker"
				if err := item.RecordConflict(tx, c, at); err != nil {
					return Retry{}, Internalf("releasing legacy verifier repeat for %q: %v", req.ItemID, err)
				}
			} else if (triage.Reason != reasonVerifyTriage || (c.Status == "whale" && c.RunID == req.RunID)) && c.Status != "awaiting" && c.Status != "raised" && c.DesignRunID == "" && c.TriageVersion == "" {
				releaseBlocked = true
				if c.Status == "owner" || c.Status == "whale" {
					c.Status, c.WaitingOn, c.Mover = "closed", "worker", ""
					if err := item.RecordConflict(tx, c, at); err != nil {
						return Retry{}, Internalf("closing bypassed conflict for %q: %v", req.ItemID, err)
					}
				}
				var callID string
				if err := tx.Reader().QueryRow(`SELECT COALESCE(object_id, '') FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? ORDER BY seq DESC LIMIT 1`, callOffered, c.RunID).Scan(&callID); err == nil && callID != "" {
					if err := projectLandingCall(tx, callID, "", "superseded", at); err != nil {
						return Retry{}, Internalf("closing open call %q on %q: %v", callID, c.RunID, err)
					}
				}
			}
		} else if retryRouteOut.ClearFault || triage.Reason != reasonVerifyTriage || ownerHeld {
			releaseBlocked = true
		}
	}
	// A split parent waiting on its parts stays blocked on waiting_on.source="split": the
	// retry is recorded above, and the split closing check releases the hold it names.
	// checkSplitMove refuses a move of such a parent back to the queue.
	if (state == StateInProgress || (releaseBlocked && retryOwnsBlockedWait)) && !splitHeld {
		if _, err := item.SetState(ctx, tx, req.ItemID, lc.Ready, at); err != nil {
			return Retry{}, Internalf("moving item %q back to the queue: %v", req.ItemID, err)
		}
	}
	for _, cause := range []string{item.HoldCauseConflictOwner, item.HoldCauseGateStall} {
		if err := item.ClearActiveHoldsByCause(tx, req.ItemID, cause, "operator", "retry:"+req.RunID, at); err != nil {
			return Retry{}, Internalf("clearing %s hold for %q: %v", cause, req.ItemID, err)
		}
	}
	if req.FromNode != "" {
		if err := recordRetryFromNode(tx, req, retry, at); err != nil {
			return Retry{}, err
		}
	}
	return retry, nil
}

func recordRetryFromNode(tx *store.Tx, req RetryRequest, retry Retry, at time.Time) error {
	var sourceAttempt int
	if err := tx.Reader().QueryRow(`SELECT attempt FROM node_runs WHERE run_id = ?`, req.RunID).Scan(&sourceAttempt); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return readFailure(err)
		}
		sourceAttempt = drainmodel.AttemptFromRunID(req.ItemID, req.RunID)
	}
	if sourceAttempt <= 0 {
		return Usagef("retry --from-node needs a workflow run with a known attempt (%q has none)", req.RunID)
	}
	wf, err := loadItemWorkflowForRecovery(tx.Reader(), req.Root, req.ItemID)
	if err != nil {
		return err
	}
	fromIdx := -1
	for i, st := range wf.Stages {
		if st.ID == req.FromNode {
			fromIdx = i
			break
		}
	}
	if fromIdx < 0 {
		return Usagef("workflow for item %q has no stage %q", req.ItemID, req.FromNode)
	}
	upstream := upstreamWorkflowStageIDs(wf, req.FromNode)
	hasWriter := false
	var writerRunIDs []string
	for _, upID := range upstream {
		var upStage WorkflowStage
		for _, st := range wf.Stages {
			if st.ID == upID {
				upStage = st
				break
			}
		}
		isWriter := upStage.Access == "write" || upStage.Access == ""
		if isWriter {
			hasWriter = true
		}
		srcAttempt, err := nodeSourceAttempt(tx.Reader(), req.ItemID, sourceAttempt, upID)
		if err != nil {
			return readFailure(err)
		}
		var outcome, upRunID string
		if err := tx.Reader().QueryRow(
			`SELECT outcome, COALESCE(run_id, '') FROM node_runs WHERE item_id=? AND attempt=? AND node_id=?`,
			req.ItemID, srcAttempt, upID,
		).Scan(&outcome, &upRunID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return Usagef("cannot retry --from-node %q: upstream stage %q has no run in attempt %d", req.FromNode, upID, sourceAttempt)
			}
			return readFailure(err)
		}
		if outcome != "passed" {
			return Usagef("cannot retry --from-node %q: upstream stage %q has outcome %q, want \"passed\"", req.FromNode, upID, outcome)
		}
		if isWriter && upRunID != "" {
			writerRunIDs = append(writerRunIDs, upRunID)
		}
		for outName, outType := range upStage.Outputs {
			if outType == "graph.proposal" {
				continue
			}
			var count int
			if err := tx.Reader().QueryRow(
				`SELECT COUNT(*) FROM node_artifacts WHERE item_id=? AND attempt=? AND node_id=? AND name=?`,
				req.ItemID, srcAttempt, upID, outName,
			).Scan(&count); err != nil {
				return readFailure(err)
			}
			if count == 0 {
				return Usagef("cannot retry --from-node %q: upstream stage %q is missing output %q in node_artifacts (run `tillr-drain re-settle` first if outputs are on disk)", req.FromNode, upID, outName)
			}
		}
	}
	headSHA := ""
	if hasWriter {
		if req.Root != "" {
			for i := len(writerRunIDs) - 1; i >= 0 && headSHA == ""; i-- {
				headSHA = resolveGitCommit(req.Root, pinRef(writerRunIDs[i]))
			}
			if headSHA == "" {
				headSHA = resolveGitCommit(req.Root, itemPinRef(req.ItemID))
			}
		}
		if headSHA == "" {
			if err := tx.Reader().QueryRow(
				`SELECT COALESCE(head_sha, '') FROM candidates WHERE item_id = ? AND head_sha != '' ORDER BY event_seq DESC LIMIT 1`,
				req.ItemID,
			).Scan(&headSHA); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return readFailure(err)
			}
		}
		if headSHA == "" && req.Root != "" && len(writerRunIDs) > 0 {
			var laneID string
			if err := tx.Reader().QueryRow(
				`SELECT COALESCE(lane_id, '') FROM runs WHERE run_id = ?`,
				writerRunIDs[len(writerRunIDs)-1],
			).Scan(&laneID); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return readFailure(err)
			}
			if laneID != "" {
				out, err := exec.Command("git", "-C", req.Root, "for-each-ref", "--format=%(objectname)", "refs/heads/tillr/*/"+laneID).Output()
				if err == nil {
					for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
						if sha := strings.TrimSpace(line); sha != "" {
							headSHA = sha
							break
						}
					}
				}
			}
		}
		if headSHA == "" {
			return Usagef("cannot retry --from-node %q: no upstream commit SHA found for reused writer stage(s)", req.FromNode)
		}
	}
	payload, err := json.Marshal(runhistory.RetryFromNodePayload{
		RetryID:         retry.RetryID,
		ItemID:          req.ItemID,
		SupersedesRunID: retry.SupersedesRunID,
		FromNode:        req.FromNode,
		SourceAttempt:   sourceAttempt,
		HeadSHA:         headSHA,
		ReusedNodes:     upstream,
	})
	if err != nil {
		return Internalf("encoding retry --from-node event: %v", err)
	}
	_, err = tx.Append(event.Event{
		Kind:       runhistory.RetryFromNodeKind,
		ObjectType: "item",
		ObjectID:   &req.ItemID,
		Payload:    payload,
		At:         at,
	})
	return err
}

func resolveGitCommit(root, rev string) string {
	if root == "" || rev == "" {
		return ""
	}
	out, err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", rev+"^{commit}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func upstreamWorkflowStageIDs(wf *Workflow, target string) []string {
	if wf == nil {
		return nil
	}
	ancestors := map[string]bool{}
	queue := []string{target}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, e := range wf.Edges {
			if e.To == cur && e.From != "" && e.From != target && !ancestors[e.From] {
				ancestors[e.From] = true
				queue = append(queue, e.From)
			}
		}
	}
	var ordered []string
	for _, st := range wf.Stages {
		if ancestors[st.ID] {
			ordered = append(ordered, st.ID)
		}
	}
	return ordered
}

// settledLeftUndoneByRun reports whether runID supplied a complete, accepted answer to the
// item's left-undone evidence. Pending, owner-routed, or differently attributed evidence
// cannot release an unrelated design wait.
func settledLeftUndoneByRun(r *store.Reader, itemID, runID string) (bool, error) {
	var latest string
	if err := r.QueryRow(
		`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&latest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if latest != runID {
		return false, nil
	}
	entries, err := item.LeftUndoneEntries(r, itemID)
	if err != nil {
		return false, err
	}
	if len(entries) == 0 {
		return false, nil
	}
	matched := false
	for _, entry := range entries {
		if entry.DesignRunID != runID || (entry.Status != item.LeftUndoneStatusStands && entry.Status != item.LeftUndoneStatusRejected) {
			return false, nil
		}
		matched = true
	}
	return matched, nil
}

// staleOwnerConflict answers the item's raised conflict when the item is blocked on the
// owner and the owner hold does not name that conflict as its source (waiting_on.source):
// the conflict is left over from an earlier attempt or a different wait. It answers nil when
// there is no such conflict. The retry's own run is not exempt: its conflict is stale too
// unless the owner hold is that conflict's wait.
func staleOwnerConflict(r *store.Reader, itemID, runID string, blocked bool) (*item.Conflict, error) {
	if !blocked {
		return nil, nil
	}
	wait, _, err := item.ReadWaitingOn(r, itemID)
	if err != nil {
		return nil, err
	}
	if wait == nil || wait.Waiter != "owner" {
		return nil, nil
	}
	conflicts, err := item.ReadConflicts(r)
	if err != nil {
		return nil, err
	}
	c, ok := conflicts[itemID]
	if !ok || c.Status != "raised" || c.TriageVersion != "" || !c.HasIndependentWait(wait) {
		return nil, nil
	}
	return &c, nil
}

// RegateRequest describes an operator's request to gate a refused candidate's
// unchanged head again without dispatching a worker run.
type RegateRequest struct {
	StorePath  string
	Root       string
	LaneRoot   string
	ItemID     string
	RunID      string
	By         string
	Why        string
	At         time.Time
	HandAction int
}

// Regate records an operator's authorization to gate a refused candidate's
// same head again without a worker run.
type Regate struct {
	ItemID      string    `json:"item_id"`
	RunID       string    `json:"run_id"`
	LaneID      string    `json:"lane_id"`
	HeadSHA     string    `json:"head_sha"`
	RequestedBy string    `json:"requested_by"`
	Reason      string    `json:"reason"`
	RequestedAt time.Time `json:"requested_at"`
	HandAction  int       `json:"hand_action,omitempty"`
}

// RegateEnvelope encodes a Regate authorization as a record.Envelope for CLI output.
func RegateEnvelope(regate Regate) (record.Envelope, error) {
	payload, err := json.Marshal(regate)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the re-gate payload: %v", err)
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          CandidateRegateKind,
		ID:            regate.RunID,
		Producer:      record.Producer{System: record.System, Utility: Utility},
		CreatedAt:     regate.RequestedAt.UTC(),
		Payload:       payload,
	}, nil
}

// heldRunRetryHandlers clears the generation by recording the same durable
// authorization as an ordinary build retry, in the operator's transaction.
type heldRunRetryHandlers struct {
	runrecovery.DefaultHandlers
	tx    *store.Tx
	req   RetryRequest
	retry Retry
	fault ItemFault
}

func (h heldRunRetryHandlers) ClearHeldRecovery(ctx context.Context, _ runrecovery.RecoverInput) (runrecovery.RecoverOutput, error) {
	return runrecovery.RecoverOutput{Action: ActionRetry}, recordBuildRetry(ctx, h.tx, h.req, h.retry, h.fault)
}

func recordBuildRetry(ctx context.Context, tx *store.Tx, req RetryRequest, retry Retry, fault ItemFault) error {
	if fault.Reason == ReasonRetryCircuitBreaker {
		// A retry row itself resets the breaker. Match the active fault's exact
		// evidence and episode before writing it; a child result is not authority.
		current, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		if current[req.ItemID] != fault || fault.RunID != req.RunID || fault.Seq == 0 {
			return Usagef("breaker recovery evidence changed for %q; inspect the current hold before authorizing a retry", req.ItemID)
		}
		var episodeID, refusedRun, state string
		var generationMatches bool
		err = tx.QueryRow(`SELECT e.episode_id,e.refused_run_id,e.state,e.generation=i.generation
 FROM recovery_episodes e JOIN items i USING(item_id)
 WHERE e.item_id=? AND e.slot=? AND e.admission_seq=?`, req.ItemID, breakerRecoverySlot, fault.Seq).
			Scan(&episodeID, &refusedRun, &state, &generationMatches)
		if errors.Is(err, sql.ErrNoRows) {
			return Usagef("retry for %q has no reconciled breaker episode; wait for recovery reconciliation", req.ItemID)
		}
		if err != nil {
			return readFailure(err)
		}
		if refusedRun != req.RunID || !generationMatches {
			return Usagef("retry for %q does not match the current breaker episode", req.ItemID)
		}
		if state == "awaiting" {
			if _, err := settleRecoveryEpisode(tx, episodeID, req.ItemID, "retry-authorized", retry.RetryID, retry.RequestedAt); err != nil {
				return err
			}
		}
	}

	var existingItemID, existingRunID string
	rowErr := tx.QueryRow(
		`SELECT item_id, supersedes_run_id FROM retries WHERE retry_id = ?`, retry.RetryID,
	).Scan(&existingItemID, &existingRunID)
	if rowErr != nil && !errors.Is(rowErr, sql.ErrNoRows) {
		return readFailure(rowErr)
	}
	if rowErr == nil {
		// Keep one authorization per run. The only replacement is an explicit gate
		// acknowledgment when the existing authorization does not cover the verdict.
		replace := false
		if existingItemID == req.ItemID && existingRunID == retry.SupersedesRunID && req.Acknowledge == RetryAckGateFailed {
			acks, err := readRetryAcks(tx.Reader())
			if err != nil {
				return err
			}
			if acks[retry.RetryID] != RetryAckGateFailed {
				res, err := holdlifecycle.Step(ctx, holdlifecycle.StateRetryRefused, holdlifecycle.EventAuthorizeRetry, holdlifecycle.AuthorizeRetryInput{
					ItemID: req.ItemID, RunID: req.RunID, Acknowledge: req.Acknowledge,
				}, holdlifecycle.DefaultHandlers{})
				if err != nil {
					return Internalf("routing replacement retry acknowledgment: %v", err)
				}
				replace = res.To == holdlifecycle.StateRetryAuthorized
			}
		}
		if !replace {
			return Usagef("run %q is already authorized for retry: the authorization %q survives in the store. %s", req.RunID, retry.RetryID, noRetryCommand("the loop moves: its next pass dispatches the retry, or holds it naming why (tillr drain why)"))
		}
		if _, err := tx.Exec(
			`UPDATE retries SET requested_by = ?, reason = ?, requested_at = ? WHERE retry_id = ?`,
			retry.RequestedBy, retry.Reason, retry.RequestedAt.UnixMilli(), retry.RetryID,
		); err != nil {
			return Internalf("recording the retry for %q: %v", req.ItemID, err)
		}
	} else {
		if _, err := tx.Exec(
			`INSERT INTO retries (retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			retry.RetryID, retry.ItemID, retry.SupersedesRunID, retry.RequestedBy, retry.Reason,
			retry.RequestedAt.UnixMilli(),
		); err != nil {
			return Internalf("recording the retry for %q: %v", req.ItemID, err)
		}
	}
	return nil
}

// withdrawRefusedRetries withdraws each authorization this pass's plan refused with
// retry_refused (design section 8.7): one event per refused instance, naming its version and
// keeping its refusal text. It never supplies an acknowledgment. A replaced instance is no-op.
func (l *Loop) withdrawRefusedRetries(ctx context.Context, plans []plannedApplication) (bool, error) {
	var refused []runhistory.RetryWithdrawPayload
	for _, p := range plans {
		d := p.decision
		if d.Action != ActionHold || d.RetryID == "" || d.RetryRequestedAt == 0 {
			continue
		}
		if holdlifecycle.ClassifyFaultState(d.Reason) != holdlifecycle.StateRetryRefused {
			continue
		}
		refused = append(refused, runhistory.RetryWithdrawPayload{
			RetryID: d.RetryID, ItemID: d.ItemID, SupersedesRunID: d.SupersedesRunID,
			RequestedAt: d.RetryRequestedAt, Refusal: d.Reason,
		})
	}
	if len(refused) == 0 {
		return false, nil
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var withdrawn []runhistory.RetryWithdrawPayload
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		withdrawn = withdrawn[:0]
		for _, w := range refused {
			ok, err := runhistory.WithdrawRefusedRetry(tx, w, at)
			if err != nil {
				return err
			}
			if ok {
				withdrawn = append(withdrawn, w)
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	// The router steps once the withdrawals are committed, so a replaced or failed
	// instance never moves the item out of retry_refused.
	for _, w := range withdrawn {
		if _, err := holdlifecycle.Step(ctx, holdlifecycle.StateRetryRefused, holdlifecycle.EventWithdrawRefusedRetry, holdlifecycle.WithdrawRefusedRetryInput{
			ItemID:  w.ItemID,
			RetryID: w.RetryID,
			Refusal: w.Refusal,
		}, holdlifecycle.DefaultHandlers{}); err != nil {
			return true, fmt.Errorf("withdraw refused retry %q through hold lifecycle: %w", w.RetryID, err)
		}
		l.reportf("loop: withdrew refused retry %s for %s: %s\n", w.RetryID, w.ItemID, w.Refusal)
	}
	return len(withdrawn) > 0, nil
}

// AuthorizeRegate records an operator's authorization to gate a refused candidate's
// unchanged head again without a worker run. It keeps any earlier gate.verdict in the
// store and refuses when the lane no longer holds that head.
func AuthorizeRegate(ctx context.Context, tx *store.Tx, req RegateRequest) (Regate, error) {
	if req.ItemID == "" {
		return Regate{}, Usagef("a re-gate needs an item: --item <id>")
	}
	if req.RunID == "" {
		return Regate{}, Usagef("a re-gate needs the refused run: --run <id>")
	}
	if req.By == "" {
		return Regate{}, Usagef("a re-gate needs who asked for it: --by <who>")
	}
	if req.Why == "" {
		return Regate{}, Usagef("a re-gate needs a reason: --why <reason>")
	}
	if req.At.IsZero() {
		return Regate{}, Usagef("a re-gate needs the injected clock: --now <RFC 3339>")
	}
	at := req.At.UTC()

	state, kind, err := readItemStateAndKind(tx.Reader(), req.ItemID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Regate{}, Usagef("the store holds no item %q", req.ItemID)
		}
		return Regate{}, readFailure(err)
	}
	declared, err := definition.ForReader(tx.Reader())
	if err != nil {
		return Regate{}, readFailure(err)
	}
	lc := lifecycleFor(declared.Parsed, kind)
	if lc.IsFinished(state) {
		return Regate{}, Usagef("item %q is %q: a re-gate does not re-open a terminal item", req.ItemID, state)
	}

	var (
		runItemID sql.NullString
		runState  string
	)
	if err := tx.QueryRow(`SELECT COALESCE(item_id, ''), state FROM runs WHERE run_id = ?`, req.RunID).Scan(&runItemID, &runState); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Regate{}, Usagef("the store holds no run %q", req.RunID)
		}
		return Regate{}, readFailure(err)
	}
	if !runItemID.Valid || runItemID.String != req.ItemID {
		if runItemID.Valid {
			return Regate{}, Usagef("run %q belongs to item %q, not %q", req.RunID, runItemID.String, req.ItemID)
		}
		return Regate{}, Usagef("run %q belongs to no item at all, not %q", req.RunID, req.ItemID)
	}
	if !terminalRunStates[runState] {
		return Regate{}, Usagef("run %q is %q: a re-gate names a finished run", req.RunID, runState)
	}

	judged, result, err := runGateResult(tx.Reader(), req.RunID)
	if err != nil {
		return Regate{}, err
	}
	if !judged {
		return Regate{}, Usagef("run %q has no gate.verdict; re-gate only applies to a candidate refused at the gate", req.RunID)
	}
	if !gateResultFailed(result) {
		return Regate{}, Usagef("run %q's gate.verdict is %q, not failing", req.RunID, result)
	}

	works, byRun, err := readPendingHistory(tx.Reader())
	if err != nil {
		return Regate{}, readFailure(err)
	}
	w := byRun[req.RunID]
	if w == nil || w.Candidate == nil || w.Candidate.HeadSHA == "" {
		return Regate{}, Usagef("run %q has no recorded candidate commit to re-gate", req.RunID)
	}
	if !w.Done {
		return Regate{}, Usagef("run %q is already pending examination", req.RunID)
	}
	if latestWork := works[req.ItemID]; latestWork != nil && latestWork != w {
		latestRun := ""
		if latestWork.Decision.RunRequest != nil {
			latestRun = latestWork.Decision.RunRequest.RunID
		}
		if !latestWork.Done {
			return Regate{}, Usagef("item %q has a live or pending run %q; wait for it to finish before re-gating %q", req.ItemID, latestRun, req.RunID)
		}
		if latestWork.Candidate != nil {
			return Regate{}, Usagef("run %q is not item %q's latest candidate run (latest is %q)", req.RunID, req.ItemID, latestRun)
		}
	}
	if w.BoundaryFailed {
		return Regate{}, Usagef("run %q has a boundary conviction; acquit it first", req.RunID)
	}
	faults, err := ReadItemFaults(tx.Reader())
	if err != nil {
		return Regate{}, readFailure(err)
	}
	triage := faults[req.ItemID]
	regateState := holdlifecycle.ClassifyFaultState(triage.Reason)
	if triage.ClearKind == "item" && triage.ClearItem != "" {
		regateState = holdlifecycle.StateInvestigating
	}
	regateIn := holdlifecycle.AuthorizeRegateInput{ItemID: req.ItemID, RunID: req.RunID, FaultReason: triage.Reason}
	var regateRes holdlifecycle.TransitionResult
	var regateErr error
	switch regateState {
	case holdlifecycle.StateUnheld:
		regateRes, regateErr = holdlifecycle.Step(ctx, holdlifecycle.StateUnheld, holdlifecycle.EventAuthorizeRegate, regateIn, holdlifecycle.DefaultHandlers{})
	case holdlifecycle.StateTriageFaultHeld:
		regateRes, regateErr = holdlifecycle.Step(ctx, holdlifecycle.StateTriageFaultHeld, holdlifecycle.EventAuthorizeRegate, regateIn, holdlifecycle.DefaultHandlers{})
	case holdlifecycle.StateInvestigating:
		regateRes, regateErr = holdlifecycle.Step(ctx, holdlifecycle.StateInvestigating, holdlifecycle.EventAuthorizeRegate, regateIn, holdlifecycle.DefaultHandlers{})
	default:
		regateErr = holdlifecycle.ErrUndeclaredTransition
	}
	if regateErr != nil {
		return Regate{}, Usagef("item %q is held by fault %d: %s; diagnose and clear or acquit first", triage.ItemID, triage.Seq, triage.Detail)
	}
	regateOut, _ := regateRes.Output.(holdlifecycle.AuthorizeRegateOutput)

	laneID := w.Decision.LaneID
	if w.LaneReleased {
		return Regate{}, Usagef("lane %q was released and no longer holds candidate head %s", laneID, w.Candidate.HeadSHA)
	}
	if laneID != "" {
		var laneState string
		var leasedRun *string
		err := tx.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = ?`, laneID).Scan(&laneState, &leasedRun)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Regate{}, readFailure(err)
		}
		if err == nil && (laneState != run.LaneStateIdle || leasedRun != nil) {
			return Regate{}, Usagef("lane %q is held (%s); stop its loop before re-gating", laneID, laneState)
		}
	}

	worktree := w.Candidate.Worktree
	if req.LaneRoot != "" && laneID != "" {
		worktree = filepath.Join(req.LaneRoot, laneID, WorktreeDir)
	}
	if worktree == "" {
		return Regate{}, Usagef("run %q has no lane worktree path", req.RunID)
	}
	var head string
	if _, statErr := os.Stat(worktree); errors.Is(statErr, os.ErrNotExist) {
		// A pooled-slot run has no per-item worktree; its candidate is kept at refs/tillr/runs/<run-id>.
		pinned, err := exec.CommandContext(ctx, "git", "-C", req.Root, "rev-parse", "--verify", "--quiet", drainmodel.PinRef(req.RunID)+"^{commit}").Output()
		if err != nil {
			return Regate{}, Usagef("lane %q worktree %s is absent and run %q has no preserved candidate at %s: %v", laneID, worktree, req.RunID, drainmodel.PinRef(req.RunID), err)
		}
		head = strings.TrimSpace(string(pinned))
		if head != w.Candidate.HeadSHA {
			return Regate{}, Usagef("lane %q no longer holds candidate head %s (pin %s names %s)", laneID, w.Candidate.HeadSHA, req.RunID, head)
		}
		if err := materializePinnedWorktree(ctx, req.Root, LaneBranch(req.LaneRoot, laneID), worktree, head); err != nil {
			return Regate{}, Usagef("lane %q worktree %s cannot be materialized from %s: %v", laneID, worktree, drainmodel.PinRef(req.RunID), err)
		}
	} else if out, ferr, handled := boundaryPkg.RevParseFast(worktree, "rev-parse", "HEAD"); handled {
		if ferr != nil {
			return Regate{}, Usagef("lane %q worktree %s cannot be read: %v", laneID, worktree, ferr)
		}
		head = strings.TrimSpace(out)
	} else {
		out, err := exec.CommandContext(ctx, "git", "-C", worktree, "rev-parse", "HEAD").Output()
		if err != nil {
			return Regate{}, Usagef("lane %q worktree %s cannot be read: %v", laneID, worktree, err)
		}
		head = strings.TrimSpace(string(out))
	}
	if head != w.Candidate.HeadSHA {
		return Regate{}, Usagef("lane %q no longer holds candidate head %s (HEAD is %s)", laneID, w.Candidate.HeadSHA, head)
	}

	handKind := int(handaction.For(req.By, handaction.Kind(req.HandAction), handaction.Answer))
	regate := Regate{
		ItemID:      req.ItemID,
		RunID:       req.RunID,
		LaneID:      laneID,
		HeadSHA:     w.Candidate.HeadSHA,
		RequestedBy: req.By,
		Reason:      req.Why,
		RequestedAt: at,
		HandAction:  handKind,
	}
	body, err := json.Marshal(regate)
	if err != nil {
		return Regate{}, Internalf("encoding the re-gate for %q: %v", req.ItemID, err)
	}
	runID := req.RunID
	if _, err := tx.Append(event.Event{
		Kind:       CandidateRegateKind,
		ObjectType: "run",
		ObjectID:   &runID,
		Payload:    body,
		At:         at,
	}); err != nil {
		return Regate{}, Internalf("recording the re-gate for %q: %v", req.ItemID, err)
	}

	if regateOut.ClearFault {
		if err := clearItemFault(tx, triage, at); err != nil {
			return Regate{}, Internalf("releasing %s hold for %q: %v", triage.Reason, req.ItemID, err)
		}
	}
	if state == lc.Blocked {
		if _, err := item.SetState(ctx, tx, req.ItemID, lc.Ready, at); err != nil {
			return Regate{}, Internalf("moving item %q back to the queue: %v", req.ItemID, err)
		}
	}
	return regate, nil
}

// materializePinnedWorktree recreates an absent lane worktree on the lane branch at the
// pinned candidate commit. It refuses a worktree path that already exists.
func materializePinnedWorktree(ctx context.Context, root, branch, worktree, sha string) error {
	if out, err := exec.CommandContext(ctx, "git", "-C", root, "worktree", "prune").CombinedOutput(); err != nil {
		return fmt.Errorf("pruning stale worktrees: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", root, "worktree", "add", "-B", branch, worktree, sha).CombinedOutput(); err != nil {
		return fmt.Errorf("adding worktree: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func itemHasLiveOSWorker(r *store.Reader, storePath, itemID string, loadLive func() (map[string]bool, error)) (bool, error) {
	if storePath == "" {
		return true, nil
	}
	live, err := loadLive()
	if err != nil {
		return false, err
	}
	rows, err := r.Query(
		`SELECT run_id, COALESCE(runner_pid, 0), COALESCE(runner_start, '')
		   FROM runs WHERE item_id = ? AND state NOT IN (?, ?, ?)`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	)
	if err != nil {
		return false, err
	}
	type activeRun struct {
		runID       string
		runnerPID   int
		runnerStart string
	}
	var active []activeRun
	for rows.Next() {
		var a activeRun
		if err := rows.Scan(&a.runID, &a.runnerPID, &a.runnerStart); err != nil {
			rows.Close()
			return false, err
		}
		active = append(active, a)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()

	for _, a := range active {
		ok, err := runHasLiveOSWorker(a.runID, a.runnerPID, a.runnerStart, loadLive)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}

	var hasNodeRuns int
	if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='node_runs'`).Scan(&hasNodeRuns); err != nil {
		return false, err
	}
	if hasNodeRuns > 0 {
		nRows, err := r.Query(`SELECT run_id FROM node_runs WHERE item_id = ? AND outcome = 'running'`, itemID)
		if err != nil {
			return false, err
		}
		for nRows.Next() {
			var runID string
			if err := nRows.Scan(&runID); err != nil {
				nRows.Close()
				return false, err
			}
			if live[runID] {
				nRows.Close()
				return true, nil
			}
		}
		if err := nRows.Err(); err != nil {
			nRows.Close()
			return false, err
		}
		nRows.Close()
	}
	return false, nil
}

func runHasLiveOSWorker(runID string, runnerPID int, runnerStart string, loadLive func() (map[string]bool, error)) (bool, error) {
	live, err := loadLive()
	if err != nil {
		return false, err
	}
	if live[runID] {
		return true, nil
	}
	if runnerPID > 0 && runnerStart != "" {
		return run.RunnerProcessLive(runnerPID, runnerStart)
	}
	return false, nil
}

func settleOrphanedRunForRetry(ctx context.Context, tx *store.Tx, itemID string, rec run.Record, startedAtMS int64, runnerPID int, runnerStart string, at time.Time) error {
	var alreadyOrph bool
	if err := tx.Reader().QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_id = ?)`,
		loopOrphanedKind, rec.RunID,
	).Scan(&alreadyOrph); err != nil {
		return err
	}
	_, err := selfheal.ReapDeadOrphanedRunsTx(ctx, tx, at, []selfheal.DeadOrphanedRun{{
		RunID:       rec.RunID,
		ItemID:      itemID,
		LaneID:      rec.LaneID,
		Backend:     rec.Backend,
		Seat:        rec.Seat,
		Workflow:    rec.Workflow,
		Node:        rec.Node,
		StartedAtMS: startedAtMS,
		RunnerPID:   runnerPID,
		RunnerStart: runnerStart,
		Evidence:    "superseded by retry with no live OS worker process",
		AlreadyOrph: alreadyOrph,
	}}, nil)
	return err
}

// runHeldOnOwner reports whether the latest obstacle hold recorded for itemID names runID
// and holds it on the owner (obstacle-owner).
func runHeldOnOwner(r *store.Reader, itemID, runID string) (bool, error) {
	var kind, held string
	err := r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.kind'),''), COALESCE(json_extract(payload,'$.run_id'),'') FROM events WHERE kind=? AND object_type='item' AND object_id=? ORDER BY seq DESC LIMIT 1`, obstacles.HeldKind, itemID).Scan(&kind, &held)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return held == runID && kind == "owner", nil
}
