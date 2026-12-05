package diagnosis

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Event kinds this package appends; the names are the contract's
// drain.failure-observed and drain.diagnosis-ticket-opened.
const (
	failureObservedKind       = "drain.failure-observed"
	diagnosisTicketOpenedKind = "drain.diagnosis-ticket-opened"
)

// FailureRecord is one failed run as the drain saw it when it held the item.
type FailureRecord struct {
	RunID          string
	ItemID         string
	DrainSessionID string
	Stage          string
	// ErrorLines are the quoted, normalized error lines of the failed run.
	ErrorLines []string
	ExitCode   int
	DurationMS int64
	Candidate  bool
	InputsHash string
	// ClearingCondition is the failure-stated checkable condition in the form
	// ParseCondition reads; an unstated one leaves the ticket's condition empty.
	ClearingCondition string
}

// RecordFailureTx records one observation per run id (a repeat is a no-op) and
// finds or opens the open ticket for the failure's fingerprint. It returns the
// fingerprint, or "" when the run was already recorded or has no stage.
func RecordFailureTx(tx *store.Tx, f FailureRecord, now time.Time) (string, error) {
	if f.RunID == "" || f.ItemID == "" || f.Stage == "" {
		return "", nil
	}
	var seen int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM failure_observations WHERE run_id = ?`, f.RunID).Scan(&seen); err != nil {
		return "", err
	}
	if seen > 0 {
		return "", nil
	}
	fp := Fingerprint(f.Stage, f.ErrorLines)
	lines, _ := json.Marshal(f.ErrorLines)
	cand := 0
	if f.Candidate {
		cand = 1
	}
	if _, err := tx.Exec(
		`INSERT INTO failure_observations(run_id, item_id, drain_session_id, failing_stage, quoted_error_lines, exit_code, duration_ms, candidate_produced, inputs_hash, fingerprint, tier, recorded_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?)`,
		f.RunID, f.ItemID, f.DrainSessionID, f.Stage, string(lines), f.ExitCode, f.DurationMS, cand, f.InputsHash, fp, now.Unix(),
	); err != nil {
		return "", err
	}
	if err := appendEvent(tx, failureObservedKind, "item", f.ItemID, map[string]any{
		"run_id": f.RunID, "item_id": f.ItemID, "fingerprint": fp, "stage": f.Stage, "inputs_hash": f.InputsHash,
	}, now); err != nil {
		return "", err
	}
	var open int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM diagnosis_tickets WHERE fingerprint = ? AND status = ?`, fp, TicketStatusOpen).Scan(&open); err != nil {
		return "", err
	}
	if open > 0 {
		return fp, nil
	}
	cond := ""
	if ParseCondition(f.ClearingCondition).Kind != ConditionUnstated {
		cond = strings.TrimSpace(f.ClearingCondition)
	}
	if _, err := tx.Exec(
		`INSERT INTO diagnosis_tickets(fingerprint, status, clearing_condition, inputs_hash, opened_at, updated_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(fingerprint) DO UPDATE SET status = excluded.status, clearing_condition = excluded.clearing_condition, inputs_hash = excluded.inputs_hash, opened_at = excluded.opened_at, updated_at = excluded.updated_at, closed_at = NULL`,
		fp, TicketStatusOpen, cond, f.InputsHash, now.Unix(), now.Unix(),
	); err != nil {
		return "", err
	}
	return fp, appendEvent(tx, diagnosisTicketOpenedKind, "item", f.ItemID, map[string]any{
		"fingerprint": fp, "item_id": f.ItemID, "clearing_condition": cond,
	}, now)
}

func appendEvent(tx *store.Tx, kind, objectType, id string, value any, at time.Time) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: kind, ObjectType: objectType, ObjectID: &id, Payload: body, At: at})
	return err
}
