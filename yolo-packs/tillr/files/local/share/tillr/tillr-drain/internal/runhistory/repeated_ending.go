package runhistory

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// IdenticalRepeatPrefix opens the text of a conflict an identical repeat raises for the
// design seat.
const IdenticalRepeatPrefix = "Identical repeat:"

// ConflictAfterRestartPrefix opens the text of the conflict a squash conflict of a fresh
// attempt raises for the operator after a conflict restart (D-JL12).
const ConflictAfterRestartPrefix = "Conflict after restart:"

// Default per-item retry circuit breaker ceilings per item generation (OQ-QB5).
const (
	DefaultCircuitBreakerMaxFailedAttempts       = 4
	DefaultCircuitBreakerMaxTokens         int64 = 15_000_000
)

// CircuitBreakerAttempt is one terminal run attempt of an item, in chronological order.
type CircuitBreakerAttempt struct {
	RunID      string
	StartedAt  int64 // Unix milliseconds UTC
	FinishedAt int64 // Unix milliseconds UTC
	EventSeq   int64
	Tokens     int64
	Failed     bool
}

// CircuitBreakerReset marks the latest generation boundary for an item: an explicit
// operator/whale retry or an item amendment/edit/reopen.
type CircuitBreakerReset struct {
	AtMS            int64
	EventSeq        int64
	SupersededRunID string
}

// CircuitBreakerState summarizes an item's current-generation retry budget.
type CircuitBreakerState struct {
	ItemID            string
	FailedAttempts    int
	CumulativeTokens  int64
	MaxFailedAttempts int
	MaxTokens         int64
	Tripped           bool
	TrippedBy         string // "attempts", "tokens", or "attempts+tokens"
	Reset             CircuitBreakerReset
}

// Reason returns the hold reason string when the circuit breaker has tripped, or "".
func (s CircuitBreakerState) Reason() string {
	if !s.Tripped {
		return ""
	}
	return fmt.Sprintf("%s: %d failed attempts, %d tokens in generation (ceiling: %d attempts / %d tokens)",
		drainmodel.ReasonRetryCircuitBreaker, s.FailedAttempts, s.CumulativeTokens, s.MaxFailedAttempts, s.MaxTokens)
}

// EvaluateCircuitBreaker computes whether itemID has tripped the per-item retry circuit
// breaker within its current generation. Attempts are expected in chronological order.
func EvaluateCircuitBreaker(itemID string, attempts []CircuitBreakerAttempt, reset CircuitBreakerReset, maxAttempts int, maxTokens int64) CircuitBreakerState {
	if maxAttempts <= 0 {
		maxAttempts = DefaultCircuitBreakerMaxFailedAttempts
	}
	if maxTokens <= 0 {
		maxTokens = DefaultCircuitBreakerMaxTokens
	}
	st := CircuitBreakerState{
		ItemID:            itemID,
		MaxFailedAttempts: maxAttempts,
		MaxTokens:         maxTokens,
		Reset:             reset,
	}
	supersededIdx := -1
	if reset.SupersededRunID != "" {
		for i, a := range attempts {
			if a.RunID == reset.SupersededRunID {
				supersededIdx = i
			}
		}
	}
	for i, a := range attempts {
		if supersededIdx >= 0 && i <= supersededIdx {
			continue
		}
		if reset.EventSeq > 0 && a.EventSeq > 0 && a.EventSeq <= reset.EventSeq {
			continue
		}
		if reset.AtMS > 0 {
			if a.StartedAt > 0 && a.StartedAt < reset.AtMS {
				continue
			}
			if a.StartedAt == 0 && a.FinishedAt > 0 && a.FinishedAt <= reset.AtMS {
				continue
			}
		}
		if a.Tokens > 0 {
			st.CumulativeTokens += a.Tokens
		}
		if a.Failed {
			st.FailedAttempts++
		}
	}
	byAttempts := st.FailedAttempts >= maxAttempts
	byTokens := st.CumulativeTokens >= maxTokens
	switch {
	case byAttempts && byTokens:
		st.Tripped = true
		st.TrippedBy = "attempts+tokens"
	case byAttempts:
		st.Tripped = true
		st.TrippedBy = "attempts"
	case byTokens:
		st.Tripped = true
		st.TrippedBy = "tokens"
	}
	return st
}

// ReadCircuitBreakerStatesForItems evaluates the per-item retry circuit breaker for each
// named item from the store's runs, refusals, gate verdicts, retries, and amendment events.
func ReadCircuitBreakerStatesForItems(r *store.Reader, itemIDs []string) (map[string]CircuitBreakerState, error) {
	out := map[string]CircuitBreakerState{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	hasRuns, err := TableExists(r, "runs")
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	if !hasRuns {
		return out, nil
	}
	haveCols := map[string]bool{}
	cols, err := r.Query(`SELECT name FROM pragma_table_info('runs')`)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	for cols.Next() {
		var name string
		if err := cols.Scan(&name); err != nil {
			cols.Close()
			return nil, storelog.ReadFailure(err)
		}
		haveCols[name] = true
	}
	cols.Close()
	if !haveCols["item_id"] || !haveCols["run_id"] {
		return out, nil
	}
	col := func(name, fallback string) string {
		if haveCols[name] {
			return name
		}
		return fallback
	}

	idsJSON, err := json.Marshal(itemIDs)
	if err != nil {
		return nil, err
	}

	// 1. Read terminal runs for the named items in chronological order.
	type rawRun struct {
		itemID     string
		runID      string
		state      string
		exitCode   sql.NullInt64
		startedAt  int64
		finishedAt int64
		eventSeq   int64
		tokens     sql.NullInt64
		endCause   sql.NullString
	}
	query := `SELECT item_id, run_id, ` + col("state", "''") + `, ` +
		col("exit_code", "NULL") + `, ` +
		col("started_at", "0") + `, ` +
		col("finished_at", "0") + `, ` +
		col("event_seq", "0") + `, ` +
		col("usage_tokens", "NULL") + `, ` +
		col("end_cause", "NULL") +
		` FROM runs WHERE item_id IN (SELECT value FROM json_each(?)) ORDER BY started_at, event_seq, run_id`
	rows, err := r.Query(query, string(idsJSON))
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	var allRuns []rawRun
	runIDs := make([]string, 0)
	for rows.Next() {
		var rr rawRun
		var startedRaw, finishedRaw any
		if err := rows.Scan(&rr.itemID, &rr.runID, &rr.state, &rr.exitCode, &startedRaw, &finishedRaw, &rr.eventSeq, &rr.tokens, &rr.endCause); err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		startedAt, err := parseTimestampMS(startedRaw)
		if err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		finishedAt, err := parseTimestampMS(finishedRaw)
		if err != nil {
			rows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rr.startedAt = startedAt
		rr.finishedAt = finishedAt
		if !TerminalRunStates[rr.state] {
			continue
		}
		allRuns = append(allRuns, rr)
		runIDs = append(runIDs, rr.runID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, storelog.ReadFailure(err)
	}
	rows.Close()
	if len(allRuns) == 0 {
		return out, nil
	}

	// 2. Read refusal and gate-verdict events for those runs to classify failed attempts.
	refusalStep := map[string]string{}
	gateFailed := map[string]bool{}
	hasEvents, err := TableExists(r, "events")
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	if hasEvents && len(runIDs) > 0 {
		runIDsJSON, err := json.Marshal(runIDs)
		if err != nil {
			return nil, err
		}
		evRows, err := r.Query(
			`SELECT kind, object_id, payload FROM events
			  WHERE object_id IN (SELECT value FROM json_each(?))
			    AND kind IN (?, ?, ?)
			  ORDER BY seq`,
			string(runIDsJSON), storelog.RefusalKind, storelog.GateVerdictKind, storelog.LegacyGateVerdictKind,
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for evRows.Next() {
			var kind, objID string
			var raw []byte
			if err := evRows.Scan(&kind, &objID, &raw); err != nil {
				evRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			switch kind {
			case storelog.RefusalKind:
				var p struct {
					Step string `json:"step"`
				}
				if json.Unmarshal(raw, &p) == nil && p.Step != "" {
					refusalStep[objID] = p.Step
				}
			case storelog.GateVerdictKind, storelog.LegacyGateVerdictKind:
				var p struct {
					Result  string `json:"result"`
					Verdict string `json:"verdict"`
				}
				if json.Unmarshal(raw, &p) == nil {
					res := p.Result
					if res == "" {
						res = p.Verdict
					}
					if res == "fail" {
						gateFailed[objID] = true
					}
				}
			}
		}
		if err := evRows.Err(); err != nil {
			evRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		evRows.Close()
	}

	// 3. Read latest generation reset per item (explicit retries or amendments).
	resets := map[string]CircuitBreakerReset{}
	updateReset := func(itemID string, cand CircuitBreakerReset) {
		cur := resets[itemID]
		if cand.AtMS > cur.AtMS || (cand.AtMS == cur.AtMS && cand.EventSeq > cur.EventSeq) {
			if cand.SupersededRunID == "" {
				cand.SupersededRunID = cur.SupersededRunID
			}
			resets[itemID] = cand
		} else if cand.AtMS == cur.AtMS && cand.SupersededRunID != "" && cur.SupersededRunID == "" {
			cur.SupersededRunID = cand.SupersededRunID
			resets[itemID] = cur
		}
	}

	if hasRetries, err := TableExists(r, "retries"); err == nil && hasRetries {
		rRows, err := r.Query(
			`SELECT item_id, supersedes_run_id, requested_at
			   FROM retries
			  WHERE item_id IN (SELECT value FROM json_each(?))
			  ORDER BY requested_at, rowid`,
			string(idsJSON),
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for rRows.Next() {
			var itemID, sup string
			var atRaw any
			if err := rRows.Scan(&itemID, &sup, &atRaw); err != nil {
				rRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			atMS, err := parseTimestampMS(atRaw)
			if err != nil {
				rRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			updateReset(itemID, CircuitBreakerReset{AtMS: atMS, SupersededRunID: sup})
		}
		if err := rRows.Err(); err != nil {
			rRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		rRows.Close()
	}

	if hasAmends, err := TableExists(r, "request_amendments"); err == nil && hasAmends {
		aRows, err := r.Query(
			`SELECT item_id, created_at
			   FROM request_amendments
			  WHERE item_id IN (SELECT value FROM json_each(?))
			  ORDER BY created_at`,
			string(idsJSON),
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for aRows.Next() {
			var itemID string
			var atRaw any
			if err := aRows.Scan(&itemID, &atRaw); err != nil {
				aRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			atMS, err := parseTimestampMS(atRaw)
			if err != nil {
				aRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			updateReset(itemID, CircuitBreakerReset{AtMS: atMS})
		}
		if err := aRows.Err(); err != nil {
			aRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		aRows.Close()
	}

	if hasEvents {
		const (
			itemRequestAmendedKind = "item.request-amended"
			itemEditedKind         = "item.edited"
		)
		eRows, err := r.Query(
			`SELECT seq, object_id, ts FROM events
			  WHERE object_id IN (SELECT value FROM json_each(?))
			    AND kind IN (?, ?, ?)
			  ORDER BY seq`,
			string(idsJSON), itemRequestAmendedKind, itemEditedKind, item.VerdictsWithdrawnKind,
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for eRows.Next() {
			var seq int64
			var itemID string
			var atRaw any
			if err := eRows.Scan(&seq, &itemID, &atRaw); err != nil {
				eRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			atMS, err := parseTimestampMS(atRaw)
			if err != nil {
				eRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			updateReset(itemID, CircuitBreakerReset{AtMS: atMS, EventSeq: seq})
		}
		if err := eRows.Err(); err != nil {
			eRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		eRows.Close()

		// Design and stage retries carry item_id in their JSON payload.
		dRows, err := r.Query(
			`SELECT seq, ts, payload FROM events
			  WHERE kind IN (?, ?)
			    AND json_extract(payload, '$.item_id') IN (SELECT value FROM json_each(?))
			  ORDER BY seq`,
			DesignRetryKind, StageRetryKind, string(idsJSON),
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for dRows.Next() {
			var seq int64
			var atRaw any
			var raw []byte
			if err := dRows.Scan(&seq, &atRaw, &raw); err != nil {
				dRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			atMS, err := parseTimestampMS(atRaw)
			if err != nil {
				dRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			var p struct {
				ItemID          string `json:"item_id"`
				SupersedesRunID string `json:"supersedes_run_id"`
			}
			if json.Unmarshal(raw, &p) == nil && p.ItemID != "" {
				updateReset(p.ItemID, CircuitBreakerReset{AtMS: atMS, EventSeq: seq, SupersededRunID: p.SupersedesRunID})
			}
		}
		if err := dRows.Err(); err != nil {
			dRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		dRows.Close()
	}

	// 4. Assemble attempts per item and evaluate.
	byItem := map[string][]CircuitBreakerAttempt{}
	for _, rr := range allRuns {
		step := refusalStep[rr.runID]
		failed := false
		switch {
		case step == "trunk-already-red":
			// Acquitted because trunk was already red; do not charge the item's attempt budget.
			failed = false
		case strings.TrimSpace(rr.endCause.String) == run.EndSignal ||
			strings.TrimSpace(rr.endCause.String) == run.EndLeaseReclaimed ||
			strings.TrimSpace(rr.endCause.String) == run.EndRestart ||
			(strings.TrimSpace(rr.endCause.String) == "" && rr.exitCode.Valid && (rr.exitCode.Int64 == 130 || rr.exitCode.Int64 == 143)):
			// Interrupted by signal, restart, or lease reclaim; do not charge the item's failure budget.
			failed = false
		case step != "":
			failed = true
		case gateFailed[rr.runID]:
			failed = true
		case rr.state == run.StateTimedOut || rr.state == run.StateFailedToStart:
			failed = true
		case rr.exitCode.Valid && rr.exitCode.Int64 != 0:
			failed = true
		case strings.TrimSpace(rr.endCause.String) == run.EndBudgetExhausted ||
			strings.TrimSpace(rr.endCause.String) == run.EndTimeLimit ||
			strings.TrimSpace(rr.endCause.String) == run.EndStreamSilence ||
			strings.TrimSpace(rr.endCause.String) == run.EndProviderError ||
			strings.TrimSpace(rr.endCause.String) == run.EndAdapterFault ||
			strings.TrimSpace(rr.endCause.String) == run.EndRepeatingCall:
			failed = true
		}
		var tokens int64
		if rr.tokens.Valid {
			tokens = rr.tokens.Int64
		}
		byItem[rr.itemID] = append(byItem[rr.itemID], CircuitBreakerAttempt{
			RunID:      rr.runID,
			StartedAt:  rr.startedAt,
			FinishedAt: rr.finishedAt,
			EventSeq:   rr.eventSeq,
			Tokens:     tokens,
			Failed:     failed,
		})
	}
	for _, id := range itemIDs {
		if len(byItem[id]) == 0 {
			continue
		}
		out[id] = EvaluateCircuitBreaker(id, byItem[id], resets[id], DefaultCircuitBreakerMaxFailedAttempts, DefaultCircuitBreakerMaxTokens)
	}
	return out, nil
}

// parseTimestampMS normalizes SQLite timestamp values stored either as Unix millisecond
// integers or as RFC3339Nano/RFC3339 text (such as request_amendments.created_at) into
// Unix milliseconds UTC.
func parseTimestampMS(raw any) (int64, error) {
	switch v := raw.(type) {
	case nil:
		return 0, nil
	case int64:
		return v, nil
	case float64:
		return int64(v), nil
	case time.Time:
		return v.UnixMilli(), nil
	case []byte:
		return parseTimestampStringMS(string(v))
	case string:
		return parseTimestampStringMS(v)
	default:
		return 0, fmt.Errorf("parse timestamp: unsupported type %T", raw)
	}
}

func parseTimestampStringMS(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli(), nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	return 0, fmt.Errorf("parse timestamp %q: invalid format", s)
}
