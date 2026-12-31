package runhistory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// RetryKind is the record kind one operator authorization is written and read as. It is a
// record and not an event: the `retries` row is the store's copy, and registering the kind
// as appendable would claim a state transition this face does not assert.
const RetryKind = "drain.retry"

// RetryAckKind is the event a retry appends in the same transaction as its `retries` row
// insertion or replacement.
const RetryAckKind = "drain.retry.ack"

// DesignRetryKind is the event a retry appends when it names an item and the design run
// that ended without answering the item's conflict, now with the owner.
const DesignRetryKind = "drain.retry.design"

// StageRetryKind is the event a retry appends when it names an item and the unstarted
// run id held by an active stage-failed fault.
const StageRetryKind = "drain.retry.stage"

// RetryWithdrawKind is the event the drain appends when it withdraws a refused build
// authorization (design section 8.7). It names one recorded instance: the retry id and the
// authorization's requested_at, the version a replacement rewrites. It never carries an
// acknowledgment.
const RetryWithdrawKind = "drain.retry.withdraw"

// RetryFromNodeKind is the event a retry appends when --from-node <node-id> targets a
// specific workflow stage while preserving verified upstream node outputs and lane HEAD.
const RetryFromNodeKind = "drain.retry.from-node"

func init() {
	for _, kind := range []string{RetryAckKind, DesignRetryKind, StageRetryKind, RetryWithdrawKind, RetryFromNodeKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// The two outcomes a retry may acknowledge.
const (
	// RetryAckGateFailed acknowledges a judged run: the gate answered it, and the
	// operator is re-dispatching it anyway.
	RetryAckGateFailed = "gate-failed"
	// RetryAckUnjudged acknowledges a run a wall cut short: no judge saw it, and the
	// operator has inspected the tree and is re-dispatching it anyway.
	RetryAckUnjudged = "unjudged"
	// RetryAckCommandFixed acknowledges a command-preflight hold after the
	// operator repaired the prerequisite on trunk.
	RetryAckCommandFixed = "command-fixed"
)

type RetryAckPayload struct {
	Acknowledge string `json:"acknowledge"`
}

// RetryWithdrawPayload names one refused authorization instance and keeps its refusal text.
// RequestedAt is the instance's version in milliseconds: a replacement rewrites the row's
// requested_at, so a withdrawal naming the replaced instance no longer matches anything.
type RetryWithdrawPayload struct {
	RetryID         string `json:"retry_id"`
	ItemID          string `json:"item_id"`
	SupersedesRunID string `json:"supersedes_run_id"`
	RequestedAt     int64  `json:"requested_at"`
	Refusal         string `json:"refusal"`
}

// retryVersion is one recorded authorization instance: its retry id and requested_at in ms.
type retryVersion struct {
	retryID     string
	requestedAt int64
}

// Retry is one recorded authorization: the `drain.retry` payload and the `retries` row,
// field for field.
type Retry struct {
	RetryID         string    `json:"retry_id"`
	ItemID          string    `json:"item_id"`
	SupersedesRunID string    `json:"supersedes_run_id"`
	RequestedBy     string    `json:"requested_by"`
	Reason          string    `json:"reason"`
	RequestedAt     time.Time `json:"requested_at"`
	// ReraisesConflict is the conflict a design retry raised again, and "" for a build
	// retry. A design retry writes no `retries` row (DesignRetryKind).
	ReraisesConflict string `json:"reraises_conflict,omitempty"`
	// ClearsStageFault is the active stage-failed fault sequence a stage retry cleared,
	// and 0 for a build or design retry. A stage retry writes no `retries` row (StageRetryKind).
	ClearsStageFault int64 `json:"clears_stage_fault,omitempty"`
	// ClearedDetail is the detail of the stage fault a stage retry cleared, kept so a later
	// retry can tell that the same fault came back unchanged.
	ClearedDetail string `json:"cleared_detail,omitempty"`
}

// RetryFromNodePayload records a mid-DAG retry targeting a specific stage.
type RetryFromNodePayload struct {
	RetryID         string   `json:"retry_id"`
	ItemID          string   `json:"item_id"`
	SupersedesRunID string   `json:"supersedes_run_id"`
	FromNode        string   `json:"from_node"`
	SourceAttempt   int      `json:"source_attempt"`
	HeadSHA         string   `json:"head_sha,omitempty"`
	ReusedNodes     []string `json:"reused_nodes,omitempty"`
}

// RetryRequest is one operator's authorization to re-dispatch a run, before it is written.
type RetryRequest struct {
	StorePath   string
	Root        string
	ItemID      string
	RunID       string
	By          string
	Why         string
	At          time.Time
	Acknowledge string
	FromNode    string
	// ResetAttempts makes the generation reset explicit in the command. AuthorizeRetry
	// has always started a new generation; the flag is an operator-facing spelling for it.
	ResetAttempts bool
	// RaiseTokenCeiling raises this item's cumulative-token ceiling from the default.
	RaiseTokenCeiling int64
	// HandAction is the operator hand-action kind (1 to 7) the command states; zero
	// leaves the drain to infer it. It is recorded only when By is the operator.
	HandAction int
}

// RetryRow is one stored authorization as the planner reads it.
type RetryRow struct {
	RetryID         string
	SupersedesRunID string
	RequestedBy     string
	Reason          string
	RequestedAt     time.Time
	Acknowledge     string
}

// TerminalRunStates are run's terminal states, as the retry face reads them: a retry
// supersedes a finished run, never one still in flight.
var TerminalRunStates = map[string]bool{
	run.StateExited:        true,
	run.StateFailedToStart: true,
	run.StateTimedOut:      true,
}

// RetryID is one authorization's deterministic identity: the item and the run it supersedes.
func RetryID(itemID, runID string) string { return "retry-" + itemID + "-" + runID }

func AuthorizeStageRetry(tx *store.Tx, req RetryRequest, f ItemFault, at time.Time) (Retry, error) {
	if repeated, err := stageRetryRepeats(tx.Reader(), req.RunID, f.Detail); err != nil {
		return Retry{}, drainmodel.Internalf("reading earlier stage retries for %q: %v", req.ItemID, err)
	} else if repeated {
		return Retry{}, drainmodel.Usagef("run %q was already retried after this same stage failure, and staging failed the same way again: %s. A retry would fail identically and is not accepted. The cause is in the staged inputs, not the hold: change what the staging step names (or file the defect), then the loop stages it again", req.RunID, f.Detail)
	}
	if err := ClearItemFaultTx(tx, f, at); err != nil {
		return Retry{}, drainmodel.Internalf("releasing %s hold for %q: %v", f.Reason, req.ItemID, err)
	}
	retry := Retry{
		RetryID:          "retry-stage-" + req.ItemID + "-" + req.RunID,
		ItemID:           req.ItemID,
		SupersedesRunID:  req.RunID,
		RequestedBy:      req.By,
		Reason:           req.Why,
		RequestedAt:      at,
		ClearsStageFault: f.Seq,
		ClearedDetail:    f.Detail,
	}
	body, err := json.Marshal(retry)
	if err != nil {
		return Retry{}, drainmodel.Internalf("encoding the stage retry for %q: %v", req.ItemID, err)
	}
	id := req.RunID
	if _, err := tx.Append(event.Event{Kind: StageRetryKind, ObjectType: "run", ObjectID: &id, Payload: body, At: at}); err != nil {
		return Retry{}, drainmodel.Internalf("recording the stage retry for %q: %v", req.ItemID, err)
	}
	return retry, nil
}

// stageRetryRepeats reports whether an earlier stage retry of runID cleared a fault with this detail.
func stageRetryRepeats(r *store.Reader, runID, detail string) (bool, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind=? AND object_id=?`, StageRetryKind, runID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		var prior Retry
		if err := json.Unmarshal(raw, &prior); err != nil {
			return false, err
		}
		if prior.ClearedDetail != "" && prior.ClearedDetail == detail {
			return true, nil
		}
	}
	return false, rows.Err()
}

// RetryEnvelope wraps one authorization in design §5.1's envelope.
func RetryEnvelope(retry Retry) (record.Envelope, error) {
	body, err := json.Marshal(retry)
	if err != nil {
		return record.Envelope{}, drainmodel.Internalf("encoding the retry for %q: %v", retry.ItemID, err)
	}
	kind := RetryKind
	if retry.ReraisesConflict != "" {
		kind = DesignRetryKind
	} else if retry.ClearsStageFault != 0 {
		kind = StageRetryKind
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          kind,
		ID:            retry.RetryID,
		Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
		CreatedAt:     retry.RequestedAt,
		Subject:       &record.Subject{Kind: "item", ID: retry.ItemID},
		Payload:       body,
	}, nil
}

// ReadRetries answers every item's latest authorization, keyed by item id.
func ReadRetries(r *store.Reader) (map[string]RetryRow, error) {
	acks, err := ReadRetryAcks(r)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(
		`SELECT retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at
		   FROM retries ORDER BY requested_at, rowid`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table: retries") {
			return map[string]RetryRow{}, nil
		}
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	withdrawn, err := ReadRetryWithdrawals(r)
	if err != nil {
		return nil, err
	}
	retries := map[string]RetryRow{}
	for rows.Next() {
		var (
			itemID      string
			requestedAt int64
			row         RetryRow
		)
		if err := rows.Scan(&row.RetryID, &itemID, &row.SupersedesRunID, &row.RequestedBy, &row.Reason, &requestedAt); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		if withdrawn[retryVersion{row.RetryID, requestedAt}] {
			continue
		}
		row.RequestedAt = time.UnixMilli(requestedAt).UTC()
		row.Acknowledge = acks[row.RetryID]
		retries[itemID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
	}
	return retries, nil
}

// ReadRetryAcks answers every retry acknowledgment, keyed by the retry id it names.
func ReadRetryAcks(r *store.Reader) (map[string]string, error) {
	events, err := r.EventsOfKind(0, RetryAckKind)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	acks := map[string]string{}
	for _, e := range events {
		if e.Kind != RetryAckKind || e.ObjectType != "retry" || e.ObjectID == nil {
			continue
		}
		var payload RetryAckPayload
		if err := json.Unmarshal(e.Payload, &payload); err != nil || payload.Acknowledge == "" {
			continue
		}
		acks[*e.ObjectID] = payload.Acknowledge
	}
	return acks, nil
}

// ReadRetriesForItems reads the latest retry authorization for each named item.
func ReadRetriesForItems(r *store.Reader, itemIDs []string) (map[string]RetryRow, error) {
	retries := map[string]RetryRow{}
	if len(itemIDs) == 0 {
		return retries, nil
	}
	type rawRetry struct {
		itemID string
		row    RetryRow
	}
	var collected []rawRetry
	var retryIDs []string
	withdrawn, err := ReadRetryWithdrawals(r)
	if err != nil {
		return nil, err
	}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(
			`SELECT retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at
			   FROM retries WHERE item_id IN (`+placeholders+`) ORDER BY requested_at, rowid`, args...)
		if err != nil {
			if strings.Contains(err.Error(), "no such table: retries") {
				return retries, nil
			}
			return nil, storelog.ReadFailure(err)
		}
		for rows.Next() {
			var (
				itemID      string
				requestedAt int64
				row         RetryRow
			)
			if err := rows.Scan(&row.RetryID, &itemID, &row.SupersedesRunID, &row.RequestedBy, &row.Reason, &requestedAt); err != nil {
				rows.Close()
				return nil, storelog.ReadFailure(err)
			}
			if withdrawn[retryVersion{row.RetryID, requestedAt}] {
				continue
			}
			row.RequestedAt = time.UnixMilli(requestedAt).UTC()
			collected = append(collected, rawRetry{itemID: itemID, row: row})
			retryIDs = append(retryIDs, row.RetryID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rows.Close()
	}
	if len(collected) == 0 {
		return retries, nil
	}
	acks, err := ReadRetryAcksFor(r, retryIDs)
	if err != nil {
		return nil, err
	}
	for _, entry := range collected {
		entry.row.Acknowledge = acks[entry.row.RetryID]
		retries[entry.itemID] = entry.row
	}
	return retries, nil
}

// ReadRetryWithdrawals answers every recorded authorization instance the drain withdrew.
func ReadRetryWithdrawals(r *store.Reader) (map[retryVersion]bool, error) {
	events, err := r.EventsOfKind(0, RetryWithdrawKind)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	withdrawn := map[retryVersion]bool{}
	for _, e := range events {
		if e.Kind != RetryWithdrawKind || e.ObjectType != "retry" || e.ObjectID == nil {
			continue
		}
		var payload RetryWithdrawPayload
		if err := json.Unmarshal(e.Payload, &payload); err != nil || payload.RetryID != *e.ObjectID {
			continue
		}
		withdrawn[retryVersion{payload.RetryID, payload.RequestedAt}] = true
	}
	return withdrawn, nil
}

// WithdrawRefusedRetry appends the withdrawal of one refused authorization instance inside tx.
// It re-reads the row under the writer: when the instance was replaced (its requested_at or
// superseded run no longer match), was consumed, or is already withdrawn, it writes nothing
// and reports false.
func WithdrawRefusedRetry(tx *store.Tx, p RetryWithdrawPayload, at time.Time) (bool, error) {
	var requestedAt int64
	var supersedes string
	err := tx.QueryRow(
		`SELECT requested_at, supersedes_run_id FROM retries WHERE retry_id = ? AND item_id = ?`,
		p.RetryID, p.ItemID,
	).Scan(&requestedAt, &supersedes)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, storelog.ReadFailure(err)
	}
	if requestedAt != p.RequestedAt || supersedes != p.SupersedesRunID {
		return false, nil
	}
	withdrawn, err := ReadRetryWithdrawals(tx.Reader())
	if err != nil {
		return false, err
	}
	if withdrawn[retryVersion{p.RetryID, p.RequestedAt}] {
		return false, nil
	}
	body, err := json.Marshal(p)
	if err != nil {
		return false, drainmodel.Internalf("encoding the withdrawal of retry %q: %v", p.RetryID, err)
	}
	id := p.RetryID
	if _, err := tx.Append(event.Event{
		Kind: RetryWithdrawKind, ObjectType: "retry", ObjectID: &id, Payload: body, At: at,
	}); err != nil {
		return false, drainmodel.Internalf("recording the withdrawal of retry %q: %v", p.RetryID, err)
	}
	return true, nil
}

// ReadRetryFromNode returns all RetryFromNodePayload records for itemID keyed by retry_id.
func ReadRetryFromNode(r *store.Reader, itemID string) (map[string]RetryFromNodePayload, error) {
	out := map[string]RetryFromNodePayload{}
	if itemID == "" {
		return out, nil
	}
	events, err := r.EventsForObjects(0, []string{itemID}, RetryFromNodeKind)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	for _, ev := range events {
		var p RetryFromNodePayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return nil, drainmodel.Internalf("decoding %s event %d: %v", RetryFromNodeKind, ev.Seq, err)
		}
		if p.RetryID != "" {
			out[p.RetryID] = p
		}
	}
	return out, nil
}

// ReadRetryAcksFor answers retry acknowledgments for the named retry IDs.
func ReadRetryAcksFor(r *store.Reader, retryIDs []string) (map[string]string, error) {
	acks := map[string]string{}
	if len(retryIDs) == 0 {
		return acks, nil
	}
	events, err := r.EventsForObjects(0, retryIDs, RetryAckKind)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	for _, e := range events {
		if e.Kind != RetryAckKind || e.ObjectType != "retry" || e.ObjectID == nil {
			continue
		}
		var payload RetryAckPayload
		if err := json.Unmarshal(e.Payload, &payload); err != nil || payload.Acknowledge == "" {
			continue
		}
		acks[*e.ObjectID] = payload.Acknowledge
	}
	return acks, nil
}

// RunJudged answers whether the gate judged one run.
func RunJudged(r *store.Reader, runID string) (bool, error) {
	judged, _, err := RunGateResult(r, runID)
	return judged, err
}

// RunGateResult returns whether the gate recorded a verdict for runID and the latest
// verdict's result ("pass", "pass-inherited", "fail", "error", or "").
func RunGateResult(r *store.Reader, runID string) (bool, string, error) {
	var payload []byte
	err := r.QueryRow(
		`SELECT payload FROM events WHERE kind IN (?, ?) AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
		storelog.GateVerdictKind, storelog.LegacyGateVerdictKind, runID,
	).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", storelog.ReadFailure(err)
	}
	var v struct {
		Result string `json:"result"`
	}
	_ = json.Unmarshal(payload, &v)
	return true, v.Result, nil
}

func GateResultPassed(result string) bool {
	return drainmodel.ClassifyCheck(checkresult.Observation{
		Source: checkresult.ResultWord,
		Word:   result,
	}).Outcome == checkresult.Pass
}

func GateResultFailed(result string) bool {
	return drainmodel.ClassifyCheck(checkresult.Observation{
		Source: checkresult.ResultWord,
		Word:   result,
	}).Outcome == checkresult.Fail
}

func RunNeedsGateFailedAck(r *store.Reader, runID string) (judged, gateFailed bool, err error) {
	judged, result, err := RunGateResult(r, runID)
	if err != nil {
		return false, false, err
	}
	return judged, judged && GateResultFailed(result), nil
}
