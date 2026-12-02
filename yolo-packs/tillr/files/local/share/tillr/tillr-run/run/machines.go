package run

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// Lane retention states for the declared Lane machine.
const (
	LaneRetentionFree               = "free"
	LaneRetentionLeased             = "leased"
	LaneRetentionRetainingCandidate = "retaining-candidate"
	LaneRetentionExamining          = "examining"
	LaneRetentionPreserved          = "preserved"
	LaneRetentionReclaiming         = "reclaiming"
)

// Run machine states for the declared Run machine.
const (
	RunMachineStaged      = "staged"
	RunMachineRunning     = "running"
	RunMachineStopping    = "stopping"
	RunMachineSucceeded   = "succeeded"
	RunMachineFailed      = "failed"
	RunMachineInterrupted = "interrupted"
	RunMachineCancelled   = "cancelled"
)

// DeclaredLaneMachine returns the state machine governing worktree-lease
// ownership and retention on the lanes table.
func DeclaredLaneMachine() statemachine.Declaration {
	return statemachine.Declaration{
		Table:            "lanes",
		IDColumn:         "lane_id",
		StateColumn:      "retention_state",
		GenerationColumn: "lease_epoch",
		States: []string{
			LaneRetentionFree,
			LaneRetentionLeased,
			LaneRetentionRetainingCandidate,
			LaneRetentionExamining,
			LaneRetentionPreserved,
			LaneRetentionReclaiming,
		},
		Initial:     []string{LaneRetentionFree, LaneRetentionLeased},
		Reclaimable: []string{LaneRetentionFree},
		Edges: []statemachine.Edge{
			{From: LaneRetentionFree, To: LaneRetentionLeased},
			{From: LaneRetentionFree, To: LaneRetentionReclaiming},
			{From: LaneRetentionReclaiming, To: LaneRetentionFree},
			{From: LaneRetentionLeased, To: LaneRetentionFree},
			{From: LaneRetentionLeased, To: LaneRetentionRetainingCandidate},
			{From: LaneRetentionLeased, To: LaneRetentionExamining},
			{From: LaneRetentionLeased, To: LaneRetentionPreserved},
			{From: LaneRetentionRetainingCandidate, To: LaneRetentionFree},
			{From: LaneRetentionRetainingCandidate, To: LaneRetentionExamining},
			{From: LaneRetentionRetainingCandidate, To: LaneRetentionPreserved},
			{From: LaneRetentionRetainingCandidate, To: LaneRetentionLeased},
			{From: LaneRetentionExamining, To: LaneRetentionFree},
			{From: LaneRetentionExamining, To: LaneRetentionRetainingCandidate},
			{From: LaneRetentionExamining, To: LaneRetentionPreserved},
			{From: LaneRetentionExamining, To: LaneRetentionLeased},
			{From: LaneRetentionPreserved, To: LaneRetentionFree},
			{From: LaneRetentionPreserved, To: LaneRetentionExamining},
			{From: LaneRetentionPreserved, To: LaneRetentionLeased},
		},
	}
}

// DeclaredRunMachine returns the state machine governing run lifecycle on the
// runs table.
func DeclaredRunMachine() statemachine.Declaration {
	return statemachine.Declaration{
		Table:            "runs",
		IDColumn:         "run_id",
		StateColumn:      "machine_state",
		GenerationColumn: "generation",
		States: []string{
			RunMachineStaged,
			RunMachineRunning,
			RunMachineStopping,
			RunMachineSucceeded,
			RunMachineFailed,
			RunMachineInterrupted,
			RunMachineCancelled,
		},
		Initial:  []string{RunMachineStaged, RunMachineRunning},
		Terminal: []string{RunMachineSucceeded, RunMachineFailed, RunMachineInterrupted, RunMachineCancelled},
		Edges: []statemachine.Edge{
			{From: RunMachineStaged, To: RunMachineRunning},
			{From: RunMachineStaged, To: RunMachineSucceeded},
			{From: RunMachineStaged, To: RunMachineFailed},
			{From: RunMachineStaged, To: RunMachineInterrupted},
			{From: RunMachineStaged, To: RunMachineCancelled},
			{From: RunMachineRunning, To: RunMachineStopping},
			{From: RunMachineRunning, To: RunMachineSucceeded},
			{From: RunMachineRunning, To: RunMachineFailed},
			{From: RunMachineRunning, To: RunMachineInterrupted},
			{From: RunMachineRunning, To: RunMachineCancelled},
			{From: RunMachineStopping, To: RunMachineSucceeded},
			{From: RunMachineStopping, To: RunMachineFailed},
			{From: RunMachineStopping, To: RunMachineInterrupted},
			{From: RunMachineStopping, To: RunMachineCancelled},
			{From: RunMachineInterrupted, To: RunMachineRunning},
			{From: RunMachineFailed, To: RunMachineRunning},
		},
	}
}

// RunMachineStateForRecord maps a run.Record state and exit code onto the
// declared Run machine vocabulary.
func RunMachineStateForRecord(state string, exitCode *int) string {
	switch state {
	case StateRunning:
		return RunMachineRunning
	case StatePaused, StateInterrupted, StateTimedOut:
		return RunMachineInterrupted
	case StateFailedToStart:
		return RunMachineFailed
	case StateExited:
		if exitCode != nil && *exitCode == 0 {
			return RunMachineSucceeded
		}
		return RunMachineFailed
	default:
		return RunMachineFailed
	}
}

func effectiveLaneRetentionState(legacyState, retentionState string) string {
	if legacyState == LaneStateLeased && retentionState == LaneRetentionFree {
		return LaneRetentionLeased
	}
	if retentionState == "" {
		if legacyState == LaneStateLeased {
			return LaneRetentionLeased
		}
		return LaneRetentionFree
	}
	return retentionState
}

// EnsureLaneFree inserts a lane row in free state if it does not yet exist.
func EnsureLaneFree(tx *store.Tx, laneID string) error {
	_, err := tx.Exec(
		`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch) VALUES (?, ?, ?, 0) ON CONFLICT(lane_id) DO NOTHING`,
		laneID, LaneStateIdle, LaneRetentionFree,
	)
	return err
}

// ReadLaneEpoch reads a lane's current retention state, lease epoch, run ID, and
// lease expiry.
func ReadLaneEpoch(r *store.Reader, laneID string) (retentionState string, epoch int64, runID *string, leasedUntil *int64, found bool, err error) {
	var (
		legacyState string
		retState    string
		run         sql.NullString
		until       sql.NullInt64
	)
	err = r.QueryRow(
		`SELECT state, retention_state, lease_epoch, run_id, leased_until FROM lanes WHERE lane_id = ?`,
		laneID,
	).Scan(&legacyState, &retState, &epoch, &run, &until)
	if err == sql.ErrNoRows {
		return "", 0, nil, nil, false, nil
	}
	if err != nil {
		return "", 0, nil, nil, false, readFailure(err)
	}
	return effectiveLaneRetentionState(legacyState, retState), epoch, nullableString(run), nullableInt(until), true, nil
}

// TransitionLane atomically transitions a lane row under (lane_id, from, expectedEpoch)
// using DeclaredLaneMachine and updates legacy state, run_id, and leased_until.
func TransitionLane(tx *store.Tx, laneID, from, to string, expectedEpoch int64, runID *string, leasedUntil *int64, at time.Time) (int64, error) {
	if from == LaneRetentionLeased {
		if _, err := tx.Exec(
			`UPDATE lanes SET retention_state = ? WHERE lane_id = ? AND state = ? AND retention_state = ?`,
			LaneRetentionLeased, laneID, LaneStateLeased, LaneRetentionFree,
		); err != nil {
			return 0, Internalf("normalizing lane %q: %v", laneID, err)
		}
	}
	if err := statemachine.TransitionTx(tx, DeclaredLaneMachine(), statemachine.Request{
		ID:          laneID,
		From:        from,
		To:          to,
		ExpectedGen: expectedEpoch,
		At:          at,
	}); err != nil {
		return 0, err
	}
	legacyState := LaneStateIdle
	if to == LaneRetentionLeased {
		legacyState = LaneStateLeased
	}
	var nextRunID *string
	var nextUntil *int64
	if to == LaneRetentionLeased {
		nextRunID = runID
		nextUntil = leasedUntil
	} else if to == LaneRetentionRetainingCandidate || to == LaneRetentionExamining || to == LaneRetentionPreserved {
		nextRunID = runID
	}
	if _, err := tx.Exec(
		`UPDATE lanes SET state = ?, run_id = ?, leased_until = ? WHERE lane_id = ?`,
		legacyState, nextRunID, nextUntil, laneID,
	); err != nil {
		return 0, Internalf("updating lane %q fields: %v", laneID, err)
	}
	return expectedEpoch + 1, nil
}

// TransitionLaneChecked executes TransitionLane inside a write transaction and,
// on *statemachine.RefusalError, records statemachine.transition.refused before
// returning the refusal error.
func TransitionLaneChecked(ctx context.Context, s *store.Store, laneID, from, to string, expectedEpoch int64, runID *string, leasedUntil *int64, at time.Time) (int64, error) {
	var nextEpoch int64
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var txErr error
		nextEpoch, txErr = TransitionLane(tx, laneID, from, to, expectedEpoch, runID, leasedUntil, at)
		return txErr
	})
	if err != nil {
		return 0, recordRefusalIfAny(ctx, s, err, at)
	}
	return nextEpoch, nil
}

// LeaseLane transitions a lane into leased for runID (or refreshes leased_until
// if already leased to runID), incrementing lease_epoch on every non-idempotent
// transition into leased.
func LeaseLane(tx *store.Tx, laneID, runID string, leasedUntil *int64, at time.Time) (int64, error) {
	if err := EnsureLaneFree(tx, laneID); err != nil {
		return 0, Internalf("ensuring lane %q: %v", laneID, err)
	}
	retState, epoch, curRunID, _, found, err := ReadLaneEpoch(tx.Reader(), laneID)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, Internalf("lane %q vanished after insert", laneID)
	}
	if retState == LaneRetentionLeased {
		if curRunID != nil && *curRunID == runID {
			if _, err := tx.Exec(
				`UPDATE lanes SET leased_until = ?, retention_state = ? WHERE lane_id = ? AND lease_epoch = ?`,
				leasedUntil, LaneRetentionLeased, laneID, epoch,
			); err != nil {
				return 0, Internalf("refreshing lane %q lease: %v", laneID, err)
			}
			return epoch, nil
		}
		// Lane was held by another run (e.g. un-released prior attempt or retention handoff):
		// release through free and re-lease so lease_epoch advances monotonically.
		var err error
		epoch, err = TransitionLane(tx, laneID, LaneRetentionLeased, LaneRetentionFree, epoch, nil, nil, at)
		if err != nil {
			return 0, err
		}
		return TransitionLane(tx, laneID, LaneRetentionFree, LaneRetentionLeased, epoch, &runID, leasedUntil, at)
	}
	return TransitionLane(tx, laneID, retState, LaneRetentionLeased, epoch, &runID, leasedUntil, at)
}

// ReleaseLaneByRun releases a lane to free if it is currently held by runID
// (and, when requireNoExpiry is true, has leased_until IS NULL).
func ReleaseLaneByRun(tx *store.Tx, laneID, runID string, requireNoExpiry bool, at time.Time) (bool, error) {
	retState, epoch, curRunID, curUntil, found, err := ReadLaneEpoch(tx.Reader(), laneID)
	if err != nil {
		return false, err
	}
	if !found || retState == LaneRetentionFree {
		return false, nil
	}
	if curRunID == nil || *curRunID != runID {
		return false, nil
	}
	if requireNoExpiry && curUntil != nil {
		return false, nil
	}
	if _, err := TransitionLane(tx, laneID, retState, LaneRetentionFree, epoch, nil, nil, at); err != nil {
		return false, err
	}
	return true, nil
}

// ReleaseLaneAnyRun releases a lane to free if its current run_id is in runIDs
// (or, if runIDs is empty, regardless of run_id). When allowNilRun is true, a
// row with run_id IS NULL is also released if not already free.
func ReleaseLaneAnyRun(tx *store.Tx, laneID string, runIDs []string, allowNilRun, requireLeased bool, at time.Time) (bool, error) {
	retState, epoch, curRunID, _, found, err := ReadLaneEpoch(tx.Reader(), laneID)
	if err != nil {
		return false, err
	}
	if !found || retState == LaneRetentionFree {
		return false, nil
	}
	if requireLeased && retState != LaneRetentionLeased {
		return false, nil
	}
	if len(runIDs) > 0 {
		matched := false
		if curRunID == nil {
			matched = allowNilRun
		} else {
			matched = slices.Contains(runIDs, *curRunID)
		}
		if !matched {
			return false, nil
		}
	}
	if _, err := TransitionLane(tx, laneID, retState, LaneRetentionFree, epoch, nil, nil, at); err != nil {
		return false, err
	}
	return true, nil
}

// ReleaseAllLanesForRun releases every leased lane currently held by runID.
func ReleaseAllLanesForRun(tx *store.Tx, runID string, at time.Time) error {
	rows, err := tx.Reader().Query(`SELECT lane_id FROM lanes WHERE run_id = ? AND state = ? ORDER BY lane_id`, runID, LaneStateLeased)
	if err != nil {
		return readFailure(err)
	}
	var laneIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return readFailure(err)
		}
		laneIDs = append(laneIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return readFailure(err)
	}
	rows.Close()
	for _, laneID := range laneIDs {
		if _, err := ReleaseLaneByRun(tx, laneID, runID, false, at); err != nil {
			return err
		}
	}
	return nil
}

// ExpireLaneLease sets leased_until on a lane currently leased to runID so that
// ReapExpiredLeases can reap it under the current lease_epoch.
func ExpireLaneLease(tx *store.Tx, laneID, runID string, at time.Time) (bool, error) {
	retState, epoch, curRunID, _, found, err := ReadLaneEpoch(tx.Reader(), laneID)
	if err != nil {
		return false, err
	}
	if !found || retState != LaneRetentionLeased || curRunID == nil || *curRunID != runID {
		return false, nil
	}
	res, err := tx.Exec(
		`UPDATE lanes SET leased_until = ? WHERE lane_id = ? AND run_id = ? AND state = ? AND lease_epoch = ?`,
		at.UnixMilli(), laneID, runID, LaneStateLeased, epoch,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReclaimIdleLane transitions an idle ended-item lane row through
// free -> reclaiming -> free before deleting it (D-VO18).
func ReclaimIdleLane(tx *store.Tx, laneID string, at time.Time) (bool, error) {
	retState, epoch, _, _, found, err := ReadLaneEpoch(tx.Reader(), laneID)
	if err != nil {
		return false, err
	}
	if !found || retState != LaneRetentionFree {
		return false, nil
	}
	epoch, err = TransitionLane(tx, laneID, LaneRetentionFree, LaneRetentionReclaiming, epoch, nil, nil, at)
	if err != nil {
		return false, err
	}
	epoch, err = TransitionLane(tx, laneID, LaneRetentionReclaiming, LaneRetentionFree, epoch, nil, nil, at)
	if err != nil {
		return false, err
	}
	res, err := tx.Exec(`DELETE FROM lanes WHERE lane_id = ? AND retention_state = ? AND lease_epoch = ?`, laneID, LaneRetentionFree, epoch)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TransitionRun atomically transitions a run row under (run_id, from, expectedGen)
// using DeclaredRunMachine.
func TransitionRun(tx *store.Tx, runID, from, to string, expectedGen int64, at time.Time) (int64, error) {
	if err := statemachine.TransitionTx(tx, DeclaredRunMachine(), statemachine.Request{
		ID:          runID,
		From:        from,
		To:          to,
		ExpectedGen: expectedGen,
		At:          at,
	}); err != nil {
		return 0, err
	}
	return expectedGen + 1, nil
}

// ResumeRunIfNeeded transitions an interrupted or failed run back to running
// when a continuation/resume re-claims its lease.
func ResumeRunIfNeeded(tx *store.Tx, runID string, at time.Time) error {
	var state string
	var gen int64
	err := tx.Reader().QueryRow(`SELECT machine_state, generation FROM runs WHERE run_id = ?`, runID).Scan(&state, &gen)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return readFailure(err)
	}
	if state != RunMachineInterrupted && state != RunMachineFailed {
		return nil
	}
	if _, err := TransitionRun(tx, runID, state, RunMachineRunning, gen, at); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE runs SET state = ? WHERE run_id = ?`, StateRunning, runID)
	return err
}

// StageRunAndLease atomically stages/starts a Run (staged -> running) and leases
// its Lane (free -> leased), binding the run's lease_epoch to the lane's new
// lease_epoch in a single transaction.
func StageRunAndLease(ctx context.Context, tx *store.Tx, req Request, laneID string, startedAt time.Time) (leaseEpoch int64, runGen int64, err error) {
	if _, err := ClaimLease(ctx, tx, req, laneID, startedAt); err != nil {
		return 0, 0, err
	}
	_, leaseEpoch, _, _, found, err := ReadLaneEpoch(tx.Reader(), laneID)
	if err != nil {
		return 0, 0, err
	}
	if !found {
		return 0, 0, Internalf("lane %q missing after ClaimLease", laneID)
	}
	var existingState string
	var existingGen int64
	scanErr := tx.Reader().QueryRow(`SELECT machine_state, generation FROM runs WHERE run_id = ?`, req.RunID).Scan(&existingState, &existingGen)
	if scanErr != nil && scanErr != sql.ErrNoRows {
		return 0, 0, readFailure(scanErr)
	}
	if scanErr == sql.ErrNoRows {
		if _, err := tx.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, workflow, node, state, machine_state, generation, lease_epoch, started_at, finished_at, artifact_refs)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, 0, '[]')`,
			req.RunID, nullableText(req.ItemID), laneID, req.Backend, nullableText(req.Seat), nullableText(req.Workflow), nullableText(req.effectiveNode()),
			StateRunning, RunMachineStaged, leaseEpoch, startedAt.UnixMilli(),
		); err != nil {
			return 0, 0, Internalf("staging run %q: %v", req.RunID, err)
		}
		existingState = RunMachineStaged
		existingGen = 0
	}
	runGen, err = TransitionRun(tx, req.RunID, existingState, RunMachineRunning, existingGen, startedAt)
	if err != nil {
		return 0, 0, err
	}
	if _, err := tx.Exec(
		`UPDATE runs SET state = ?, lane_id = ?, lease_epoch = ? WHERE run_id = ?`,
		StateRunning, laneID, leaseEpoch, req.RunID,
	); err != nil {
		return 0, 0, Internalf("updating run %q lease_epoch: %v", req.RunID, err)
	}
	return leaseEpoch, runGen, nil
}

// SettleRequest describes an atomic Run + Lane settlement under epoch guards.
type SettleRequest struct {
	RunID              string
	FromRunState       string
	ToRunState         string
	ExpectedRunGen     int64
	LegacyRunState     string
	EndCause           string
	ExitCode           *int
	LaneID             string
	FromLaneState      string
	ToLaneState        string
	ExpectedLeaseEpoch int64
	RetainRunID        bool
	At                 time.Time
}

// SettleRunAndLane atomically settles both the Run and its Lane in one
// transaction, checking (run_id, FromRunState, ExpectedRunGen) and
// (lane_id, FromLaneState, ExpectedLeaseEpoch). Any mismatch returns
// *statemachine.RefusalError so the caller's transaction rolls back untouched.
func SettleRunAndLane(tx *store.Tx, req SettleRequest) (int64, error) {
	if _, err := TransitionRun(tx, req.RunID, req.FromRunState, req.ToRunState, req.ExpectedRunGen, req.At); err != nil {
		return 0, err
	}
	legacyRunState := req.LegacyRunState
	if legacyRunState == "" {
		switch req.ToRunState {
		case RunMachineSucceeded:
			legacyRunState = StateExited
		case RunMachineFailed:
			legacyRunState = StateFailedToStart
		case RunMachineInterrupted, RunMachineCancelled:
			legacyRunState = StateInterrupted
		default:
			legacyRunState = StateInterrupted
		}
	}
	if _, err := tx.Exec(
		`UPDATE runs SET state = ?, end_cause = COALESCE(?, end_cause), exit_code = COALESCE(?, exit_code), finished_at = ? WHERE run_id = ?`,
		legacyRunState, nullableText(req.EndCause), exitCodeArg(req.ExitCode), req.At.UTC().UnixMilli(), req.RunID,
	); err != nil {
		return 0, Internalf("settling run %q: %v", req.RunID, err)
	}
	var nextRunID *string
	if req.RetainRunID {
		id := req.RunID
		nextRunID = &id
	}
	return TransitionLane(tx, req.LaneID, req.FromLaneState, req.ToLaneState, req.ExpectedLeaseEpoch, nextRunID, nil, req.At)
}

// SettleRunAndLaneTx runs SettleRunAndLane in a write transaction and, on
// *statemachine.RefusalError, records statemachine.transition.refused before
// returning the refusal error.
func SettleRunAndLaneTx(ctx context.Context, s *store.Store, req SettleRequest) (int64, error) {
	var nextEpoch int64
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var txErr error
		nextEpoch, txErr = SettleRunAndLane(tx, req)
		return txErr
	})
	if err != nil {
		return 0, recordRefusalIfAny(ctx, s, err, req.At)
	}
	return nextEpoch, nil
}

func recordRefusalIfAny(ctx context.Context, s *store.Store, err error, at time.Time) error {
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		return err
	}
	id := refusal.Req.ID
	payload, _ := json.Marshal(map[string]any{
		"table": refusal.Table, "from": refusal.Req.From, "to": refusal.Req.To,
		"expected_generation": refusal.Req.ExpectedGen, "reason": refusal.Reason,
	})
	diag := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, appErr := tx.Append(event.Event{
			Kind:       statemachine.RefusedKind,
			ObjectType: refusal.Table,
			ObjectID:   &id,
			Payload:    payload,
			At:         at,
		})
		return appErr
	})
	if diag != nil {
		return errors.Join(refusal, fmt.Errorf("statemachine: recording the refusal: %w", diag))
	}
	return refusal
}
