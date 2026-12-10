// Architecture and invariants: docs/reference/tillr-drain-successor.md
package planner

import (
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/diagnosis"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/holdalert"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/ticketbridge"
	"github.com/mschulkind-oss/tillr/store"
)

var runLinkMissingHoldFn func(*store.Reader, string, string) (string, string, string, error)

// RegisterRunLinkMissingHold wires runLinkMissingHold from drain until retry_brief.go is extracted.
func RegisterRunLinkMissingHold(fn func(*store.Reader, string, string) (string, string, string, error)) {
	runLinkMissingHoldFn = fn
}

// RecordPassDecision inserts an immutable decision in the tick's transaction. A replay
// of the same payload is a no-op; its first recording time stays intact. Reusing an
// identity for different columns is an error, never permission to overwrite history.
func RecordPassDecision(tx *store.Tx, decision Decision, at time.Time) error {
	columns := decisionColumns(decision)
	if columns.deferredBy == nil && decision.Action == drainmodel.ActionHold && strings.HasPrefix(decision.Reason, drainmodel.ReasonRunLinkMissing) && runLinkMissingHoldFn != nil {
		_, _, moverAction, err := runLinkMissingHoldFn(tx.Reader(), decision.ItemID, decision.SupersedesRunID)
		if err != nil {
			return err
		}
		if moverAction != "" {
			columns.deferredBy = moverAction
		}
	}
	inserted, err := storelog.InsertDispatchRow(tx, storelog.DispatchRow{
		DecisionID: decision.DecisionID,
		ItemID:     decision.ItemID,
		LaneID:     columns.laneID,
		RunID:      columns.runID,
		Action:     decision.Action,
		Reason:     decision.Reason,
		DeferredBy: columns.deferredBy,
		Seat:       columns.seat,
		PassID:     decision.PassID,
		Backend:    columns.backend,
	}, at)
	if err != nil || !inserted {
		return err
	}
	if err := holdalert.Observe(tx, decision.ItemID, decision.Action, decision.Reason, at); err != nil {
		return err
	}
	if decision.Action == drainmodel.ActionHold && decision.Reason == drainmodel.ReasonQuestionOpen {
		qKey := decision.QuestionID
		if len(decision.QuestionRefs) > 0 {
			qKey = strings.Join(decision.QuestionRefs, ",")
		}
		qText := "Blocking open question"
		if qKey != "" {
			qText = fmt.Sprintf("Blocking open question: %s", qKey)
		}
		if err := ticketbridge.EnqueueNeedsInfo(tx, decision.ItemID, qText, "question:"+qKey, at); err != nil {
			return err
		}
	}
	if decision.Action == drainmodel.ActionHold && decision.Cause != nil {
		if err := holdcause.Record(tx, decision.DecisionID, *decision.Cause, at); err != nil {
			return err
		}
		c := decision.Cause
		if _, err := diagnosis.RecordFailureTx(tx, diagnosis.FailureRecord{
			RunID:          c.RunID,
			ItemID:         decision.ItemID,
			DrainSessionID: decision.DiagnosisSession,
			Stage:          c.Stage,
			ErrorLines:     []string{c.Error},
			ExitCode:       1,
			InputsHash:     decision.DiagnosisInputsHash,
		}, at); err != nil {
			return err
		}
	}
	if decision.Action == drainmodel.ActionHold && decision.DiagnosisProbeFailure != nil {
		if _, err := diagnosis.RecordProbeFailureTx(tx, decision.ItemID, decision.DiagnosisSession, *decision.DiagnosisProbeFailure, at); err != nil {
			return err
		}
	}
	if decision.Action == drainmodel.ActionDispatch || decision.Action == drainmodel.ActionRetry {
		for _, node := range ParallelNodes(decision) {
			if err := RecordSeatDispatch(tx, node); err != nil {
				return err
			}
		}
	}
	// Every dispatch fact names its build: a decision with no Inputs (a design-seat or
	// owner-question dispatch) records the planning build alone.
	inputs := decision.Inputs
	if inputs == nil && decision.DispatchBuild != "" {
		inputs = &runhistory.RunInputs{TillrBuild: decision.DispatchBuild}
	}
	if inputs != nil && decision.RunRequest != nil && (decision.Action == drainmodel.ActionDispatch || decision.Action == drainmodel.ActionRetry) {
		for _, node := range ParallelNodes(decision) {
			node.Inputs = inputs
			compactNode, err := CompactDecisionForStore(tx, node)
			if err != nil {
				return err
			}
			if err := runhistory.AppendEffect(tx, runhistory.InputRecordedKind, node.RunRequest.RunID, compactNode, at); err != nil {
				return err
			}
		}
	}
	return nil
}

// dispatchColumns is one decision's nullable columns as SQL arguments: a hold has no lane
// and no run, only a fence deferral names the item it waits behind, and only a seat item
// names a seat. They are nullable together so a row is a complete account of the decision
// whether it dispatched anything or not.
type dispatchColumns struct {
	laneID, runID, deferredBy, seat, backend any
}

// decisionColumns answers the row's nullable columns: a hold has no lane and no run, only a
// fence deferral names the item it waits behind, and only an item that asked for a seat
// carries one. The seat is recorded on the row and not only in the decision payload because
// the row is the store's durable account of the dispatch, and it is what explains the
// backend the run reached without the policy that was live at dispatch time.
func decisionColumns(decision Decision) dispatchColumns {
	var columns dispatchColumns
	if decision.LaneID != "" {
		columns.laneID = decision.LaneID
	}
	if decision.RunRequest != nil {
		columns.runID = decision.RunRequest.RunID
		if decision.RunRequest.Backend != "" {
			columns.backend = decision.RunRequest.Backend
		}
	}
	if decision.DeferredBy != "" {
		columns.deferredBy = decision.DeferredBy
	}
	if decision.Seat != "" {
		columns.seat = decision.Seat
	}
	return columns
}

// RecordDecision writes one decision's row inside the tick's transaction.
func RecordDecision(tx *store.Tx, decision Decision, at time.Time) error {
	if decision.Action == drainmodel.ActionHold {
		return RecordPassDecision(tx, decision, at)
	}
	if err := storelog.EnsureDispatchUnrecorded(tx, decision.DecisionID, decision.ItemID); err != nil {
		return err
	}
	return RecordPassDecision(tx, decision, at)
}
