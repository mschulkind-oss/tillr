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
	itemSchema "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// IdenticalRepeatPrefix opens the text of a conflict an identical repeat raises for the
// design seat.
const IdenticalRepeatPrefix = "Identical repeat:"

const backendQuotaRefusedKind = "drain.backend-quota-refused"

// CircuitBreakerCeilingKind records an explicit per-item token ceiling raise.
const CircuitBreakerCeilingKind = "drain.retry-token-ceiling"

// staleBaseRecordedKind is the drain.stale-base finding lanepool.StaleBaseKind records for
// a run staged on a base that lacked the commit its item was ready on.
const staleBaseRecordedKind = "drain.stale-base"

func init() {
	for _, kind := range []string{staleBaseRecordedKind, CircuitBreakerCeilingKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// ConflictAfterRestartPrefix opens the text of the conflict a squash conflict of a fresh
// attempt raises for the operator after a conflict restart (D-JL12).
const ConflictAfterRestartPrefix = "Conflict after restart:"

// Default per-item retry circuit breaker ceilings per item generation (OQ-QB5).
const (
	DefaultCircuitBreakerMaxFailedAttempts = 4
	DefaultCircuitBreakerMaxTotalAttempts  = 5
	DefaultCircuitBreakerMaxPingPongCycles = 2
	// DefaultCircuitBreakerMaxDesignChurnBounces is the build<->design bounce count at which an
	// item without a landing is held instead of re-dispatched.
	DefaultCircuitBreakerMaxDesignChurnBounces       = 3
	DefaultCircuitBreakerMaxTokens             int64 = 15_000_000
)

// BreakerRefusal is a recorded run refusal and the names a mechanic finding can match.
type BreakerRefusal struct {
	Seq         int64
	RunID       string
	WriterRunID string   `json:"writer_run_id"`
	Step        string   `json:"step"`
	BaseSHA     string   `json:"base_sha"`
	HeadSHA     string   `json:"head_sha"`
	Restart     bool     `json:"restart"`
	Criteria    []string `json:"unmet_criteria"`
	Checks      []string `json:"failing_checks"`

	JudgeOrReview bool `json:"-"`
}

// CircuitBreakerAttempt is one terminal run attempt of an item, in chronological order.
type CircuitBreakerAttempt struct {
	Refusals   []BreakerRefusal
	RunID      string
	Attempt    int
	Seat       string
	StartedAt  int64 // Unix milliseconds UTC
	FinishedAt int64 // Unix milliseconds UTC
	EventSeq   int64
	Tokens     int64
	Failed     bool
	Acquitted  bool
	// Progress marks a successful review/check verdict that resolves the current attempt's
	// non-convergence streak. It is distinct from an infrastructure acquittal.
	Progress bool
	// RefusalCount is the number of structured unmet criteria or failing checks carried by
	// this attempt. Comparable counts let the breaker distinguish polish from churn.
	RefusalCount      int
	RefusalCountKnown bool
	// NoSplitAnswer marks a design run that answered a verifier split-call with
	// no-split. It is not a design/review ping-pong step.
	NoSplitAnswer bool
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
	Refusals       []BreakerRefusal `json:"-"`
	ItemID         string
	FailedAttempts int
	TotalAttempts  int
	PingPongCycles int
	// DesignChurnBounces counts build<->design seat changes in the generation, ignoring other seats.
	DesignChurnBounces int
	CumulativeTokens   int64
	MaxFailedAttempts  int
	MaxTotalAttempts   int
	MaxPingPongCycles  int
	// MaxDesignChurnBounces is the bounce count that trips design-churn.
	MaxDesignChurnBounces int
	MaxTokens             int64
	Tripped               bool
	TrippedBy             string // combination of "attempts", "non-converging", "ping-pong", "design-churn", "tokens"
	// Converging is true when the last two comparable failed builder attempts carried a
	// strictly decreasing structured refusal count.
	Converging bool
	// EscalatedBuildAttempts counts failed attempts already run on the stronger tricky seat.
	EscalatedBuildAttempts int
	// AttemptEscalationPending means only the ordinary attempt ceiling was deferred so a
	// converging builder can receive a bounded stronger-seat polish pass.
	AttemptEscalationPending bool
	Reset                    CircuitBreakerReset
}

// Reason returns the hold reason string when the circuit breaker has tripped, or "".
func (s CircuitBreakerState) Reason() string {
	if !s.Tripped {
		return ""
	}
	var details []string
	if s.CumulativeTokens >= s.MaxTokens && s.MaxTokens > 0 {
		// The token ceiling holds an item whatever its failure count, so name it: the counts
		// alone read as a breaker that tripped on "0 failed attempts".
		details = append(details, "token ceiling reached")
	}
	if s.PingPongCycles >= s.MaxPingPongCycles && s.MaxPingPongCycles > 0 {
		details = append(details, fmt.Sprintf("%d design/review ping-pong cycles without progress (ceiling: %d)", s.PingPongCycles, s.MaxPingPongCycles))
	}
	if s.DesignChurnBounces >= s.MaxDesignChurnBounces && s.MaxDesignChurnBounces > 0 {
		details = append(details, fmt.Sprintf("design-churn: %d build<->design bounces without landing (ceiling: %d)", s.DesignChurnBounces, s.MaxDesignChurnBounces))
	}
	if s.TotalAttempts >= s.MaxTotalAttempts && s.MaxTotalAttempts > 0 && s.FailedAttempts < s.MaxFailedAttempts {
		details = append(details, fmt.Sprintf("%d non-converging attempts in generation (ceiling: %d)", s.TotalAttempts, s.MaxTotalAttempts))
	}
	if len(details) > 0 && s.FailedAttempts < s.MaxFailedAttempts && s.CumulativeTokens < s.MaxTokens {
		return fmt.Sprintf("%s: %s", drainmodel.ReasonRetryCircuitBreaker, strings.Join(details, "; "))
	}
	base := fmt.Sprintf("%d failed attempts, %d tokens in generation (ceiling: %d attempts / %d tokens)",
		s.FailedAttempts, s.CumulativeTokens, s.MaxFailedAttempts, s.MaxTokens)
	if len(details) > 0 {
		return fmt.Sprintf("%s: %s; %s", drainmodel.ReasonRetryCircuitBreaker, strings.Join(details, "; "), base)
	}
	return fmt.Sprintf("%s: %s", drainmodel.ReasonRetryCircuitBreaker, base)
}

// AttemptCeilingReason returns the hold text for an attempt ceiling that was deferred in
// hope of a stronger builder. It is used when policy cannot perform that escalation.
func (s CircuitBreakerState) AttemptCeilingReason() string {
	copy := s
	copy.Tripped = true
	return copy.Reason()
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
	maxTotalAttempts := DefaultCircuitBreakerMaxTotalAttempts
	if maxAttempts > maxTotalAttempts {
		maxTotalAttempts = maxAttempts
	}
	maxPingPongCycles := DefaultCircuitBreakerMaxPingPongCycles
	st := CircuitBreakerState{
		ItemID:                itemID,
		MaxFailedAttempts:     maxAttempts,
		MaxTotalAttempts:      maxTotalAttempts,
		MaxPingPongCycles:     maxPingPongCycles,
		MaxDesignChurnBounces: DefaultCircuitBreakerMaxDesignChurnBounces,
		MaxTokens:             maxTokens,
		Reset:                 reset,
	}
	supersededIdx := -1
	if reset.SupersededRunID != "" {
		for i, a := range attempts {
			if a.RunID == reset.SupersededRunID {
				supersededIdx = i
			}
		}
	}
	seenAttempts := map[int]bool{}
	convergedAttempts := map[int]bool{}
	unnumberedAttempts := 0
	var lastPingPongSeat string
	var pingPongAlternations int
	var lastChurnSeat string
	var convergence []CircuitBreakerAttempt
	var escalatedAttempts = map[int]bool{}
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
		if a.Progress {
			clear(seenAttempts)
			convergence = convergence[:0]
			clear(escalatedAttempts)
			unnumberedAttempts = 0
			if a.Attempt > 0 {
				convergedAttempts[a.Attempt] = true
			}
			lastPingPongSeat = ""
			pingPongAlternations = 0
			lastChurnSeat = ""
			st.DesignChurnBounces = 0
			continue
		}
		if a.Attempt > 0 && convergedAttempts[a.Attempt] {
			continue
		}
		if a.Acquitted {
			lastChurnSeat = ""
			st.DesignChurnBounces = 0
			continue
		}
		if a.Tokens > 0 {
			st.CumulativeTokens += a.Tokens
		}
		if strings.EqualFold(strings.TrimSpace(a.Seat), item.SeatMechanic) {
			// Read-only mechanic diagnosis counts toward item token spend, but is not a
			// worker attempt, refusal source, or churn/ping-pong step.
			continue
		}
		st.Refusals = append(st.Refusals, a.Refusals...)
		if a.Failed {
			st.FailedAttempts++
		}
		// A split-call no-split answer is auxiliary decision work, not a build attempt.
		// Keep every other breaker dimension (including review ping-pong) while leaving
		// the pre-split attempt slot available to the build pass that follows it.
		if !a.NoSplitAnswer {
			if a.Attempt > 0 {
				seenAttempts[a.Attempt] = true
			} else {
				unnumberedAttempts++
			}
		}
		seat := strings.ToLower(strings.TrimSpace(a.Seat))
		if a.Failed && a.RefusalCountKnown && (seat == "build" || seat == "tricky" || seat == "work") {
			if len(convergence) > 0 && a.Attempt > 0 && convergence[len(convergence)-1].Attempt == a.Attempt {
				convergence[len(convergence)-1] = a
			} else {
				convergence = append(convergence, a)
			}
		}
		if a.Failed && seat == "tricky" {
			if a.Attempt > 0 {
				escalatedAttempts[a.Attempt] = true
			} else {
				escalatedAttempts[-len(escalatedAttempts)-1] = true
			}
		}
		// A no-split design run is auxiliary and excluded from the active build<->design streak.
		// Any other seat, or real progress, breaks consecutiveness; an applied pass must not
		// combine with later bounces into a synthetic loop.
		if (seat == "build" || seat == "design") && !a.NoSplitAnswer {
			if lastChurnSeat != "" && seat != lastChurnSeat {
				st.DesignChurnBounces++
			}
			lastChurnSeat = seat
		} else if seat != "" && !a.NoSplitAnswer {
			lastChurnSeat = ""
			st.DesignChurnBounces = 0
		}
		switch seat {
		case "design", "review":
			if lastPingPongSeat != "" && seat != lastPingPongSeat {
				pingPongAlternations++
			}
			lastPingPongSeat = seat
		case "":
			// Unknown seat does not break an active ping-pong streak.
		default:
			// Forward progress to another seat resets the ping-pong streak.
			lastPingPongSeat = ""
			pingPongAlternations = 0
		}
	}
	st.TotalAttempts = len(seenAttempts) + unnumberedAttempts
	if pingPongAlternations > 0 {
		st.PingPongCycles = (pingPongAlternations + 1) / 2
	}
	if len(convergence) >= 2 {
		previous, latest := convergence[len(convergence)-2], convergence[len(convergence)-1]
		st.Converging = previous.RefusalCount > latest.RefusalCount
	}
	st.EscalatedBuildAttempts = len(escalatedAttempts)
	byAttempts := st.FailedAttempts >= maxAttempts
	byTotal := st.TotalAttempts >= maxTotalAttempts
	byPingPong := st.PingPongCycles >= maxPingPongCycles
	byTokens := st.CumulativeTokens >= maxTokens
	byDesignChurn := st.DesignChurnBounces >= st.MaxDesignChurnBounces
	if st.Converging && st.EscalatedBuildAttempts < 2 && (byAttempts || byTotal) && !byTokens && !byPingPong && !byDesignChurn {
		st.AttemptEscalationPending = true
		byAttempts = false
		byTotal = false
	}
	var reasons []string
	if byAttempts {
		reasons = append(reasons, "attempts")
	} else if byTotal {
		reasons = append(reasons, "non-converging")
	}
	if byPingPong {
		reasons = append(reasons, "ping-pong")
	}
	if byDesignChurn {
		reasons = append(reasons, "design-churn")
	}
	if byTokens {
		reasons = append(reasons, "tokens")
	}
	if len(reasons) > 0 {
		st.Tripped = true
		st.TrippedBy = strings.Join(reasons, "+")
	}
	return st
}

// hasGateNoVerdictCause reports whether a gate refusal's causes include gate:no-verdict.
func hasGateNoVerdictCause(causes []storelog.RefusalCause) bool {
	for _, c := range causes {
		if c.Cause == "gate:no-verdict" {
			return true
		}
	}
	return false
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
		node       sql.NullString
		seat       sql.NullString
	}
	query := `SELECT item_id, run_id, ` + col("state", "''") + `, ` +
		col("exit_code", "NULL") + `, ` +
		col("started_at", "0") + `, ` +
		col("finished_at", "0") + `, ` +
		col("event_seq", "0") + `, ` +
		col("usage_tokens", "NULL") + `, ` +
		col("end_cause", "NULL") + `, ` +
		col("node", "''") + `, ` +
		col("seat", "''") +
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
		if err := rows.Scan(&rr.itemID, &rr.runID, &rr.state, &rr.exitCode, &startedRaw, &finishedRaw, &rr.eventSeq, &rr.tokens, &rr.endCause, &rr.node, &rr.seat); err != nil {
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

	// 2. Read refusal and gate-verdict events for those runs to classify failed attempts.
	refusalStep := map[string]string{}
	refusals := map[string][]BreakerRefusal{}
	refusalCount := map[string]int{}
	refusalCountKnown := map[string]bool{}
	gateFailed := map[string]bool{}
	gatePassed := map[string]bool{}
	gateNoVerdictRefusal := map[string]bool{}
	staleBaseRun := map[string]bool{}
	obstacleSchemaRefusal := map[string]bool{}
	endingCallFailed := map[string]bool{}
	quotaRefusedSeq := map[string]int64{}
	finishSeq := map[string]int64{}
	judgeRequested := map[string]bool{}
	postGateReader := map[string]bool{}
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
			`SELECT seq, kind, object_id, payload FROM events
			  WHERE object_id IN (SELECT value FROM json_each(?))
			    AND kind IN (?, ?, ?, ?, ?, ?, ?, ?)
			  ORDER BY seq`,
			string(runIDsJSON), storelog.RefusalKind, storelog.GateVerdictKind, storelog.LegacyGateVerdictKind,
			run.FinishKind, backendQuotaRefusedKind, "drain.judge.request", staleBaseRecordedKind, run.EndingCallFailedKind,
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for evRows.Next() {
			var seq int64
			var kind, objID string
			var raw []byte
			if err := evRows.Scan(&seq, &kind, &objID, &raw); err != nil {
				evRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			switch kind {
			case "drain.judge.request":
				judgeRequested[objID] = true
				var p struct {
					PostGateReader string `json:"post_gate_reader"`
				}
				if json.Unmarshal(raw, &p) == nil && strings.TrimSpace(p.PostGateReader) != "" {
					postGateReader[objID] = true
				}
			case run.EndingCallFailedKind:
				endingCallFailed[objID] = true
			case backendQuotaRefusedKind:
				quotaRefusedSeq[objID] = seq
			case run.FinishKind:
				finishSeq[objID] = seq
			case storelog.RefusalKind:
				var refusal BreakerRefusal
				if json.Unmarshal(raw, &refusal) == nil && refusal.Step != "" {
					refusal.Seq, refusal.RunID = seq, objID
					refusals[objID] = append(refusals[objID], refusal)
				}
				var p struct {
					Step           string                  `json:"step"`
					RefusalCauses  []storelog.RefusalCause `json:"refusal_causes"`
					FailingChecks  []string                `json:"failing_checks"`
					VerifyFeedback *struct {
						Findings []json.RawMessage `json:"findings"`
					} `json:"verify_feedback"`
				}
				if json.Unmarshal(raw, &p) == nil && p.Step != "" {
					refusalStep[objID] = p.Step
					for _, cause := range p.RefusalCauses {
						if cause.Cause == "obstacle-schema" {
							obstacleSchemaRefusal[objID] = true
						}
					}
					if p.VerifyFeedback != nil {
						refusalCount[objID] = len(p.VerifyFeedback.Findings)
						refusalCountKnown[objID] = true
					} else if len(p.FailingChecks) > 0 {
						refusalCount[objID] = len(p.FailingChecks)
						refusalCountKnown[objID] = true
					}
					if p.Step == RefusalGate && hasGateNoVerdictCause(p.RefusalCauses) {
						gateNoVerdictRefusal[objID] = true
					}
				}
			case staleBaseRecordedKind:
				staleBaseRun[objID] = true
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
					if res == "pass" {
						gatePassed[objID] = true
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

	// A token-ceiling raise remains in force for later generations until another
	// explicit raise supersedes it. Ordinary retries still reset the attempt count.
	tokenCeilings := map[string]int64{}
	if hasEvents {
		ceilingRows, err := r.Query(
			`SELECT object_id, payload FROM events
			  WHERE kind = ? AND object_id IN (SELECT value FROM json_each(?))
			  ORDER BY seq`,
			CircuitBreakerCeilingKind, string(idsJSON),
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for ceilingRows.Next() {
			var itemID string
			var raw []byte
			if err := ceilingRows.Scan(&itemID, &raw); err != nil {
				ceilingRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			var p struct {
				MaxTokens int64 `json:"max_tokens"`
			}
			if json.Unmarshal(raw, &p) == nil && p.MaxTokens > 0 {
				tokenCeilings[itemID] = p.MaxTokens
			}
		}
		if err := ceilingRows.Err(); err != nil {
			ceilingRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		ceilingRows.Close()
	}

	resets, err := readCircuitBreakerResets(r, itemIDs, idsJSON, hasEvents)
	if err != nil {
		return nil, err
	}

	// 2b. Read node_runs and seat_dispatches metadata for attempt numbers and seats.
	type nodeRunMeta struct {
		attempt int
		seat    string
		nodeID  string
		outcome string
	}
	nodeMeta := map[string]nodeRunMeta{}
	if hasNodeRuns, err := TableExists(r, "node_runs"); err == nil && hasNodeRuns && len(runIDs) > 0 {
		runIDsJSON, err := json.Marshal(runIDs)
		if err != nil {
			return nil, err
		}
		nRows, err := r.Query(
			`SELECT run_id, attempt, COALESCE(seat, ''), COALESCE(node_id, ''), COALESCE(outcome, '')
			   FROM node_runs
			  WHERE run_id IN (SELECT value FROM json_each(?))`,
			string(runIDsJSON),
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for nRows.Next() {
			var rid string
			var m nodeRunMeta
			if err := nRows.Scan(&rid, &m.attempt, &m.seat, &m.nodeID, &m.outcome); err != nil {
				nRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			nodeMeta[rid] = m
		}
		if err := nRows.Err(); err != nil {
			nRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		nRows.Close()
	}

	dispatchSeat := map[string]string{}
	if hasSeatDispatches, err := TableExists(r, "seat_dispatches"); err == nil && hasSeatDispatches && len(runIDs) > 0 {
		runIDsJSON, err := json.Marshal(runIDs)
		if err != nil {
			return nil, err
		}
		sRows, err := r.Query(
			`SELECT run_id, COALESCE(seat, '')
			   FROM seat_dispatches
			  WHERE run_id IN (SELECT value FROM json_each(?))`,
			string(runIDsJSON),
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for sRows.Next() {
			var rid, seat string
			if err := sRows.Scan(&rid, &seat); err != nil {
				sRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			if seat != "" {
				dispatchSeat[rid] = seat
			}
		}
		if err := sRows.Err(); err != nil {
			sRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		sRows.Close()
	}

	// Quota refusals are acquitted only when the latest quota event is newer than the
	// latest finish. A resumed run can keep its run ID and later fail for its own reason.

	// Design runs that answered a split-call with no-split are not ping-pong steps.
	noSplitRuns := map[string]bool{}
	if hasSplitCalls, err := TableExists(r, "split_calls"); err == nil && hasSplitCalls && len(runIDs) > 0 {
		runIDsJSON, err := json.Marshal(runIDs)
		if err != nil {
			return nil, err
		}
		scRows, err := r.Query(
			`SELECT design_run_id FROM split_calls
			  WHERE status = ? AND design_run_id IN (SELECT value FROM json_each(?))`,
			item.SplitCallStatusNoSplit, string(runIDsJSON),
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for scRows.Next() {
			var rid string
			if err := scRows.Scan(&rid); err != nil {
				scRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			noSplitRuns[rid] = true
		}
		if err := scRows.Err(); err != nil {
			scRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		scRows.Close()
	}

	// 4. Assemble attempts per item and evaluate.
	byItem := map[string][]CircuitBreakerAttempt{}
	for _, rr := range allRuns {
		step := refusalStep[rr.runID]
		failed := false
		// A terminal provider failure alone is not an item try. A candidate
		// verdict that was committed before the stream failed still speaks.
		endCause := strings.TrimSpace(rr.endCause.String)
		providerFailed := endCause == run.EndProviderError || endCause == run.EndStreamSilence
		candidateRefused := gateFailed[rr.runID] || step == ReasonEvalFailed || step == RefusalVerifyNotDone
		acquitted := quotaRefusedSeq[rr.runID] > finishSeq[rr.runID] || (providerFailed && !candidateRefused)
		nm := nodeMeta[rr.runID]
		runNodeID := strings.ToLower(strings.TrimSpace(rr.node.String))
		nodeRunID := strings.ToLower(strings.TrimSpace(nm.nodeID))
		isPostGate := strings.HasPrefix(runNodeID, "post-gate-") ||
			strings.HasPrefix(nodeRunID, "post-gate-") || postGateReader[rr.runID]
		isJudge := judgeRequested[rr.runID] || runNodeID == "judge" || nodeRunID == "judge" ||
			strings.HasPrefix(runNodeID, "judge-") || strings.HasPrefix(nodeRunID, "judge-") ||
			strings.Contains(runNodeID, "judge-reader") || strings.Contains(nodeRunID, "judge-reader") ||
			strings.EqualFold(strings.TrimSpace(rr.seat.String), "judge") ||
			strings.EqualFold(strings.TrimSpace(nm.seat), "judge")
		isReview := strings.EqualFold(strings.TrimSpace(dispatchSeat[rr.runID]), "review") ||
			strings.EqualFold(strings.TrimSpace(rr.seat.String), "review") ||
			strings.EqualFold(strings.TrimSpace(nm.seat), "review")
		infraRefusal := step == "" || step == drainmodel.ReasonJudgeUnreadable || step == RefusalVerifyNoVerdict
		if step == drainmodel.ReasonObstacleTooling && isReview {
			acquitted = true
		}
		if step == RefusalNoOp && (obstacleSchemaRefusal[rr.runID] || endingCallFailed[rr.runID]) {
			// A schema refusal can be corrected in-session. When a run exits without a valid
			// ending anyway, the next attempt is a protocol repair, not a failed candidate.
			acquitted = true
		}
		if step == RefusalLeftUndoneInvalid || step == RefusalLeftUndoneNotRequest {
			// LEFT-UNDONE targeting is rejected before the candidate reaches gate or judge.
			// It is a correctable ending-call/protocol error, not a failed work attempt.
			acquitted = true
		}
		if step == drainmodel.ReasonJudgeUnreadable || step == RefusalVerifyNoVerdict {
			acquitted = true
		}
		if isPostGate || (isJudge && infraRefusal) {
			acquitted = true
		}
		// A gate that reached no verdict on a stale base, whose gate verdict passed, is
		// acquitted: the base lacked what made the item ready, not the candidate.
		if gateNoVerdictRefusal[rr.runID] && gatePassed[rr.runID] && staleBaseRun[rr.runID] {
			acquitted = true
		}
		switch {
		case acquitted:
			// Quota, judge-unreadable, verify-no-verdict, infrastructure judge runs, and post-gate readers are acquitted before this switch.
			failed = false
		case step == "trunk-already-red":
			// Acquitted because trunk was already red; do not charge the item's attempt budget.
			failed = false
			acquitted = true
		case step == RefusalConflict:
			// Mechanical merge conflicts against a moving trunk are not failed build attempts;
			// exclude them from the retry-circuit-breaker attempt counter (TILLR-363).
			failed = false
			acquitted = true
		case strings.TrimSpace(rr.endCause.String) == run.EndSignal ||
			strings.TrimSpace(rr.endCause.String) == run.EndLeaseReclaimed ||
			strings.TrimSpace(rr.endCause.String) == run.EndRestart ||
			(strings.TrimSpace(rr.endCause.String) == "" && rr.exitCode.Valid && (rr.exitCode.Int64 == 130 || rr.exitCode.Int64 == 143)):
			// Interrupted by signal, restart, or lease reclaim; do not charge the item's failure budget.
			failed = false
			acquitted = true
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
			strings.TrimSpace(rr.endCause.String) == run.EndAdapterFault ||
			strings.TrimSpace(rr.endCause.String) == run.EndRepeatingCall:
			failed = true
		}
		var tokens int64
		if rr.tokens.Valid {
			tokens = rr.tokens.Int64
		}
		attemptNum := nm.attempt
		if attemptNum <= 0 {
			attemptNum = drainmodel.AttemptFromRunID(rr.itemID, rr.runID)
		}
		seat := dispatchSeat[rr.runID]
		if seat == "" {
			seat = nm.seat
		}
		if seat == "" {
			seat = rr.seat.String
		}
		if seat == "" {
			seat = nm.nodeID
		}
		if seat == "" {
			seat = rr.node.String
		}
		progress := nm.outcome == "passed" && strings.ToLower(strings.TrimSpace(nm.nodeID)) == "check" &&
			strings.EqualFold(strings.TrimSpace(seat), "review")
		runRefusals := refusals[rr.runID]
		for i := range runRefusals {
			runRefusals[i].JudgeOrReview = isJudge || isReview
		}
		byItem[rr.itemID] = append(byItem[rr.itemID], CircuitBreakerAttempt{
			RunID:             rr.runID,
			Refusals:          runRefusals,
			Attempt:           attemptNum,
			Seat:              seat,
			StartedAt:         rr.startedAt,
			FinishedAt:        rr.finishedAt,
			EventSeq:          rr.eventSeq,
			Tokens:            tokens,
			Failed:            failed,
			RefusalCount:      refusalCount[rr.runID],
			RefusalCountKnown: refusalCountKnown[rr.runID],
			Acquitted:         acquitted,
			Progress:          progress,
			NoSplitAnswer:     noSplitRuns[rr.runID],
		})
	}
	for _, id := range itemIDs {
		if len(byItem[id]) == 0 && resets[id] == (CircuitBreakerReset{}) {
			continue
		}
		maxTokens := tokenCeilings[id]
		if maxTokens <= 0 {
			maxTokens = DefaultCircuitBreakerMaxTokens
		}
		out[id] = EvaluateCircuitBreaker(id, byItem[id], resets[id], DefaultCircuitBreakerMaxFailedAttempts, maxTokens)
	}
	return out, nil
}

// ReadCircuitBreakerResetsForItems reads durable generation boundaries independently
// of run history: a stage retry or an amendment can precede the first run.
func ReadCircuitBreakerResetsForItems(r *store.Reader, ids []string) (map[string]CircuitBreakerReset, error) {
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	hasEvents, err := TableExists(r, "events")
	if err != nil {
		return nil, err
	}
	return readCircuitBreakerResets(r, ids, idsJSON, hasEvents)
}

func readCircuitBreakerResets(r *store.Reader, itemIDs []string, idsJSON []byte, hasEvents bool) (map[string]CircuitBreakerReset, error) {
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
			`SELECT seq, object_id, ts, kind, payload FROM events
			  WHERE object_id IN (SELECT value FROM json_each(?))
			    AND kind IN (?, ?, ?, ?)
			  ORDER BY seq`,
			string(idsJSON), itemRequestAmendedKind, itemEditedKind, item.VerdictsWithdrawnKind, RunRecoveryGrantKind,
		)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for eRows.Next() {
			var seq int64
			var itemID, kind string
			var atRaw any
			var payload []byte
			if err := eRows.Scan(&seq, &itemID, &atRaw, &kind, &payload); err != nil {
				eRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			atMS, err := parseTimestampMS(atRaw)
			if err != nil {
				eRows.Close()
				return nil, storelog.ReadFailure(err)
			}
			reset := CircuitBreakerReset{AtMS: atMS, EventSeq: seq}
			if kind == RunRecoveryGrantKind {
				var grant RunRecoveryGrant
				if json.Unmarshal(payload, &grant) == nil {
					reset.SupersededRunID = grant.RunID
				}
			}
			updateReset(itemID, reset)
		}
		if err := eRows.Err(); err != nil {
			eRows.Close()
			return nil, storelog.ReadFailure(err)
		}
		eRows.Close()

		// A sync-plan split can narrow or otherwise replace the definition of an existing
		// sync item without writing an explicit amendment event. Compare item snapshots so
		// those definition changes reset the breaker, while rank/state-only sync updates do
		// not erase the existing generation.
		changes, err := itemSchema.ReadDefinitionChanges(r, itemIDs)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for id, change := range changes {
			updateReset(id, CircuitBreakerReset{AtMS: change.AtMS, EventSeq: change.Seq})
		}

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

	return resets, nil
}

// ParseTimestampMS normalizes SQLite timestamp values stored either as Unix millisecond
// integers or as RFC3339Nano/RFC3339 text into Unix milliseconds UTC.
func ParseTimestampMS(raw any) (int64, error) {
	return parseTimestampMS(raw)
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
