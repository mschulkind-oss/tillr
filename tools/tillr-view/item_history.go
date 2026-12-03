package main

import (
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// itemRunView keeps termination separate from state: a finished run need not have
// exited normally. A null end cause or spend means the store did not record it.
type itemRunView struct {
	RunID        string   `json:"run_id"`
	LaneID       string   `json:"lane_id"`
	Backend      string   `json:"backend"`
	Seat         string   `json:"seat,omitempty"`
	Workflow     string   `json:"workflow,omitempty"`
	Node         string   `json:"node,omitempty"`
	State        string   `json:"state"`
	ExitCode     *int     `json:"exit_code"`
	StartedAtMS  int64    `json:"started_at_ms"`
	FinishedAtMS int64    `json:"finished_at_ms"`
	EndCause     *string  `json:"end_cause"`
	UsageTokens  *int64   `json:"usage_tokens"`
	CostUSD      *float64 `json:"cost_usd"`
}

func readItemRunHistory(r *store.Reader, runs []storeRun) ([]itemRunView, error) {
	dispatched, err := dispatchSeats(r)
	if err != nil {
		return nil, err
	}
	out := []itemRunView{}
	for _, run := range runs {
		var cause sql.NullString
		err := r.QueryRow(`SELECT end_cause FROM runs WHERE run_id = ?`, run.RunID).Scan(&cause)
		if err != nil && !isMissingColumn(err) && err != sql.ErrNoRows {
			return nil, err
		}
		var end *string
		if cause.Valid && cause.String != "" {
			v := cause.String
			end = &v
		}
		seat := run.Seat
		if seat == "" {
			seat = dispatched[run.RunID]
		}
		out = append(out, itemRunView{
			RunID:        run.RunID,
			LaneID:       run.LaneID,
			Backend:      run.Backend,
			Seat:         seat,
			Workflow:     run.Workflow,
			Node:         run.Node,
			State:        run.State,
			ExitCode:     run.ExitCode,
			StartedAtMS:  run.StartedAtMS,
			FinishedAtMS: run.FinishedAtMS,
			EndCause:     end,
			UsageTokens:  run.UsageTokens,
			CostUSD:      run.CostUSD,
		})
	}
	return out, nil
}

// ownerDecisionView reads the owner's ledger, not dispatches. Keep superseded and
// revoked entries: an audit needs the earlier ruling as well as the current one.
type ownerDecisionView struct {
	DecisionID  string `json:"decision_id"`
	Text        string `json:"text"`
	ScopeKind   string `json:"scope_kind"`
	ScopeRef    string `json:"scope_ref"`
	DecidedBy   string `json:"decided_by"`
	DecidedAtMS int64  `json:"decided_at_ms"`
	Status      string `json:"status"`
	Supersedes  string `json:"supersedes"`
	SessionID   string `json:"session_id"`
}

func readOwnerDecisions(r *store.Reader, itemID string) ([]ownerDecisionView, error) {
	out := []ownerDecisionView{}
	rows, err := r.Query(`SELECT decision_id, text, scope_kind, scope_ref, decided_by, decided_at, status, COALESCE(supersedes,''), session_id FROM decisions WHERE scope_kind = 'items' ORDER BY decided_at, decision_id`)
	if isMissingTable(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d ownerDecisionView
		if err := rows.Scan(&d.DecisionID, &d.Text, &d.ScopeKind, &d.ScopeRef, &d.DecidedBy, &d.DecidedAtMS, &d.Status, &d.Supersedes, &d.SessionID); err != nil {
			return nil, err
		}
		for _, id := range strings.Split(d.ScopeRef, ",") {
			if strings.TrimSpace(id) == itemID {
				out = append(out, d)
				break
			}
		}
	}
	return out, rows.Err()
}

// stateMoveView is a change observed in the event log. From is empty when the log
// supplies no earlier state; editing an item's definition without moving it is not
// a state move. The sequence identifies the source even when clocks tie.
type stateMoveView struct {
	EventSeq int64  `json:"event_seq"`
	Kind     string `json:"kind"`
	AtMS     int64  `json:"at_ms"`
	From     string `json:"from"`
	To       string `json:"to"`
	Action   string `json:"action"`
	Reason   string `json:"reason"`
	Actor    string `json:"actor"`
}

// storedWaitingOn reads waiting_on as the event log holds it: an object with a
// reason on item state writes, or a plain seat name on item.conflict and
// drain.dispatch-declined events. A seat name carries no reason.
type storedWaitingOn struct{ Reason string }

func (w *storedWaitingOn) UnmarshalJSON(b []byte) error {
	var obj struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		var seat string
		if json.Unmarshal(b, &seat) != nil {
			return err
		}
		return nil
	}
	w.Reason = obj.Reason
	return nil
}

func readStateMoves(r *store.Reader, itemID string) ([]stateMoveView, error) {
	rows, err := r.Query(`SELECT seq, ts, kind, payload, COALESCE(actor, '') FROM events WHERE object_type = 'item' AND object_id = ? ORDER BY seq`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []stateMoveView{}
	previous := ""
	for rows.Next() {
		var m stateMoveView
		var raw string
		if err := rows.Scan(&m.EventSeq, &m.AtMS, &m.Kind, &raw, &m.Actor); err != nil {
			return nil, err
		}
		var p struct {
			State           string          `json:"state"`
			Action          string          `json:"lifecycle_action"`
			LifecycleReason string          `json:"lifecycle_reason"`
			LifecycleBy     string          `json:"lifecycle_by"`
			Reason          string          `json:"reason"`
			Actor           string          `json:"actor"`
			WaitingOn       storedWaitingOn `json:"waiting_on"`
		}
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return nil, err
		}
		if p.State == "" {
			continue
		}
		if p.State == previous {
			continue
		}
		m.From, m.To, m.Action = previous, p.State, p.Action
		m.Reason = p.Reason
		if p.Actor != "" {
			m.Actor = p.Actor
		}
		if m.Reason == "" {
			m.Reason = p.WaitingOn.Reason
		}
		if p.Action != "" {
			m.Reason = p.LifecycleReason
			if p.LifecycleBy != "" {
				m.Actor = p.LifecycleBy
			}
		}
		out = append(out, m)
		previous = p.State
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].AtMS < out[j].AtMS })
	return out, rows.Err()
}

// candidateSizeView mirrors the counts and effective limits stored on drain.refusal.
type candidateSizeView struct {
	Files          int64 `json:"files"`
	AddedLines     int64 `json:"added_lines"`
	FileLimit      int64 `json:"file_limit"`
	AddedLineLimit int64 `json:"added_line_limit"`
}

type refusalFindingView struct {
	Criterion string `json:"criterion"`
	verdictFindingView
}

type earlierFindingFateView struct {
	CriterionID string   `json:"criterion_id,omitempty"`
	Finding     string   `json:"finding"`
	Paths       []string `json:"paths,omitempty"`
	Fate        string   `json:"fate"`
}

type verdictExaminedView struct {
	Whole           bool     `json:"whole"`
	UnexaminedPaths []string `json:"unexamined_paths,omitempty"`
}

type verdictComparisonView struct {
	PreviousRunID        string `json:"previous_run_id,omitempty"`
	AllEarlierFixed      bool   `json:"all_earlier_fixed"`
	NewFindingAtNewPlace bool   `json:"new_finding_at_new_place"`
	NewFindingAfterFix   bool   `json:"new_finding_after_fix"`
	FilesDelta           *int64 `json:"files_delta,omitempty"`
	AddedLinesDelta      *int64 `json:"added_lines_delta,omitempty"`
	RepairGrowing        bool   `json:"repair_growing"`
	HasUnexaminedPaths   bool   `json:"has_unexamined_paths"`
}

type splitSignalView struct {
	Signal         string `json:"signal"`
	Files          int64  `json:"files,omitempty"`
	AddedLines     int64  `json:"added_lines,omitempty"`
	FileLimit      int64  `json:"file_limit,omitempty"`
	AddedLineLimit int64  `json:"added_line_limit,omitempty"`
}

type splitCallView struct {
	CallID              int64             `json:"call_id"`
	Caller              string            `json:"caller"`
	RunID               string            `json:"run_id"`
	DonorRef            string            `json:"donor_ref,omitempty"`
	DonorSHA            string            `json:"donor_sha,omitempty"`
	BaseSHA             string            `json:"base_sha,omitempty"`
	Signals             []splitSignalView `json:"signals"`
	Status              string            `json:"status"`
	DesignRunID         string            `json:"design_run_id,omitempty"`
	NoSplitReason       string            `json:"no_split_reason,omitempty"`
	LastRejectionReason string            `json:"last_rejection_reason,omitempty"`
	CreatedAt           string            `json:"created_at,omitempty"`
	AnsweredAt          string            `json:"answered_at,omitempty"`
}

// verifyRefusalView is one planned verify refusal or other classified review refusal
// and the step that ran after it. NextStep is
// the workflow node (`work`, `plan`, `work/piece-one`) of the next run the drain started for
// the item, or that run's seat when it ran outside a workflow node. The Next fields are null
// until a later step has started: nothing ran next yet is not an empty step name. Replan is
// the drain's own marker that the findings said the plan was wrong.
type verifyRefusalView struct {
	EventSeq     int64   `json:"event_seq"`
	AtMS         int64   `json:"at_ms"`
	RunID        string  `json:"run_id"`
	Attempt      *int    `json:"attempt"`
	Detail       string  `json:"detail"`
	Replan       bool    `json:"replan"`
	NextRunID    *string `json:"next_run_id"`
	NextAttempt  *int    `json:"next_attempt"`
	NextStep     *string `json:"next_step"`
	NextSeat     *string `json:"next_seat"`
	NextEventSeq *int64  `json:"next_event_seq"`
	NextAtMS     *int64  `json:"next_at_ms"`
	// Nil means no reading was recorded, not that the candidate was empty.
	CandidateSize       *candidateSizeView       `json:"candidate_size,omitempty"`
	Findings            []refusalFindingView     `json:"findings,omitempty"`
	EarlierFindingFates []earlierFindingFateView `json:"earlier_finding_fates,omitempty"`
	Examined            *verdictExaminedView     `json:"examined,omitempty"`
	VerdictComparison   *verdictComparisonView   `json:"verdict_comparison,omitempty"`
	SplitCall           *splitCallView           `json:"split_call,omitempty"`
}

func readVerifyRefusals(r *store.Reader, itemID string) ([]verifyRefusalView, error) {
	out := []verifyRefusalView{}
	rows, err := r.Query(`SELECT seq, ts, COALESCE(object_id, ''), COALESCE(json_extract(payload, '$.detail'), ''), COALESCE(json_extract(payload, '$.replan'), 0), json_extract(payload, '$.candidate_size'), json_extract(payload, '$.step'), json_extract(payload, '$.verify_feedback.findings'), json_extract(payload, '$.verify_feedback.earlier_finding_fates'), json_extract(payload, '$.verify_feedback.examined'), json_extract(payload, '$.verdict_comparison')
 FROM events WHERE kind = 'drain.refusal' AND object_type = 'run' AND json_valid(payload)
 AND json_extract(payload, '$.item_id') = ?
 AND json_extract(payload, '$.step') IN ('verify-not-done', 'eval-failed', 'judge-blocked')
 ORDER BY seq`, itemID)
	if err != nil {
		return nil, err
	}
	refusals := []verifyRefusalView{}
	for rows.Next() {
		var x verifyRefusalView
		var replan int
		var step string
		var size, findings, fates, examined, comparison []byte
		if err := rows.Scan(&x.EventSeq, &x.AtMS, &x.RunID, &x.Detail, &replan, &size, &step, &findings, &fates, &examined, &comparison); err != nil {
			rows.Close()
			return nil, err
		}
		if size != nil {
			if err := json.Unmarshal(size, &x.CandidateSize); err != nil {
				rows.Close()
				return nil, err
			}
		}
		if findings != nil {
			var entries []struct {
				Criterion string               `json:"criterion"`
				Findings  []verdictFindingView `json:"findings"`
			}
			if err := json.Unmarshal(findings, &entries); err != nil {
				rows.Close()
				return nil, err
			}
			for _, entry := range entries {
				for _, finding := range entry.Findings {
					x.Findings = append(x.Findings, refusalFindingView{Criterion: entry.Criterion, verdictFindingView: finding})
				}
			}
		}
		if fates != nil {
			if err := json.Unmarshal(fates, &x.EarlierFindingFates); err != nil {
				rows.Close()
				return nil, err
			}
		}
		if examined != nil {
			if err := json.Unmarshal(examined, &x.Examined); err != nil {
				rows.Close()
				return nil, err
			}
		}
		if comparison != nil {
			if err := json.Unmarshal(comparison, &x.VerdictComparison); err != nil {
				rows.Close()
				return nil, err
			}
		}
		if step != "verify-not-done" && len(x.Findings) == 0 && len(x.EarlierFindingFates) == 0 && x.Examined == nil {
			continue
		}
		x.Replan = replan != 0
		refusals = append(refusals, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(refusals) == 0 {
		return out, err
	}
	nodes, err := nodeRunsByRun(r, itemID)
	if err != nil {
		return nil, err
	}
	type started struct {
		seq, atMS       int64
		runID, seat, id string
	}
	var starts []started
	srows, err := r.Query(`SELECT seq, ts, COALESCE(object_id, ''), payload FROM events
 WHERE kind IN ('drain.started', 'drain.node-advanced') AND object_type = 'run' AND json_valid(payload)
 AND json_extract(payload, '$.decision.item_id') = ? ORDER BY seq`, itemID)
	if err != nil {
		return nil, err
	}
	for srows.Next() {
		var s started
		var raw []byte
		if err := srows.Scan(&s.seq, &s.atMS, &s.runID, &raw); err != nil {
			srows.Close()
			return nil, err
		}
		var d struct {
			Decision struct {
				Seat      string     `json:"seat"`
				NodeIndex int        `json:"node_index"`
				Workflow  *itemGraph `json:"workflow"`
			} `json:"decision"`
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			srows.Close()
			return nil, err
		}
		s.seat = d.Decision.Seat
		if w := d.Decision.Workflow; w != nil && d.Decision.NodeIndex >= 0 && d.Decision.NodeIndex < len(w.Stages) {
			s.id = w.Stages[d.Decision.NodeIndex].ID
			if s.seat == "" {
				s.seat = w.Stages[d.Decision.NodeIndex].Seat
			}
		}
		starts = append(starts, s)
	}
	err = srows.Err()
	srows.Close()
	if err != nil {
		return nil, err
	}
	splitCalls, err := readSplitCallsByRun(r, itemID)
	if err != nil {
		return nil, err
	}
	var prevWithSize *verifyRefusalView
	for _, v := range refusals {
		if prevWithSize != nil && v.CandidateSize != nil {
			if v.VerdictComparison == nil {
				v.VerdictComparison = &verdictComparisonView{PreviousRunID: prevWithSize.RunID}
			}
			if v.VerdictComparison.PreviousRunID == "" {
				v.VerdictComparison.PreviousRunID = prevWithSize.RunID
			}
			if v.VerdictComparison.FilesDelta == nil {
				fd := v.CandidateSize.Files - prevWithSize.CandidateSize.Files
				v.VerdictComparison.FilesDelta = &fd
			}
			if v.VerdictComparison.AddedLinesDelta == nil {
				ad := v.CandidateSize.AddedLines - prevWithSize.CandidateSize.AddedLines
				v.VerdictComparison.AddedLinesDelta = &ad
			}
		}
		if v.CandidateSize != nil {
			cp := v
			prevWithSize = &cp
		}
		if sc, ok := splitCalls[v.RunID]; ok {
			call := sc
			v.SplitCall = &call
		}
		if n, ok := nodes[v.RunID]; ok {
			attempt := n.Attempt
			v.Attempt = &attempt
		}
		for _, s := range starts {
			if s.seq <= v.EventSeq || s.runID == v.RunID {
				continue
			}
			step := s.id
			if n, ok := nodes[s.runID]; ok {
				step = n.NodeID
				attempt := n.Attempt
				v.NextAttempt = &attempt
			}
			if step == "" {
				step = s.seat
			}
			run, seq, at := s.runID, s.seq, s.atMS
			v.NextRunID, v.NextEventSeq, v.NextAtMS = &run, &seq, &at
			if step != "" {
				v.NextStep = &step
			}
			if s.seat != "" {
				seat := s.seat
				v.NextSeat = &seat
			}
			break
		}
		out = append(out, v)
	}
	return out, nil
}

func readSplitCallsByRun(r *store.Reader, itemID string) (map[string]splitCallView, error) {
	out := map[string]splitCallView{}
	rows, err := r.Query(
		`SELECT call_id, caller, run_id, donor_ref, donor_sha, base_sha, signals, status, design_run_id, no_split_reason, last_rejection_reason, created_at, answered_at
		 FROM split_calls WHERE item_id = ? ORDER BY call_id ASC`,
		itemID,
	)
	if isMissingTable(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sc splitCallView
		var rawSignals []byte
		if err := rows.Scan(
			&sc.CallID, &sc.Caller, &sc.RunID, &sc.DonorRef, &sc.DonorSHA, &sc.BaseSHA,
			&rawSignals, &sc.Status, &sc.DesignRunID, &sc.NoSplitReason, &sc.LastRejectionReason,
			&sc.CreatedAt, &sc.AnsweredAt,
		); err != nil {
			return nil, err
		}
		if len(rawSignals) > 0 {
			if err := json.Unmarshal(rawSignals, &sc.Signals); err != nil {
				return nil, err
			}
		}
		if sc.Signals == nil {
			sc.Signals = []splitSignalView{}
		}
		if sc.RunID != "" {
			out[sc.RunID] = sc
		}
	}
	return out, rows.Err()
}

func nodeRunsByRun(r *store.Reader, itemID string) (map[string]laneNode, error) {
	nodes, err := laneNodes(r, itemID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]laneNode, len(nodes))
	for _, n := range nodes {
		out[n.RunID] = n
	}
	return out, nil
}

type readyStepHoldView struct {
	RunID          string   `json:"run_id,omitempty"`
	Node           string   `json:"node,omitempty"`
	Seat           string   `json:"seat,omitempty"`
	Reason         string   `json:"reason"`
	DeferredBy     string   `json:"deferred_by,omitempty"`
	ContendedPaths []string `json:"contended_paths,omitempty"`
	FirstHeldAt    int64    `json:"first_held_at"`
	HeldSince      string   `json:"held_since,omitempty"`
	Duration       string   `json:"duration,omitempty"`
	DurationMS     int64    `json:"duration_ms,omitempty"`
	LastPassID     string   `json:"last_pass_id,omitempty"`
}

type readyStepTransitionView struct {
	EventSeq       int64    `json:"event_seq"`
	AtMS           int64    `json:"at_ms"`
	RunID          string   `json:"run_id,omitempty"`
	Node           string   `json:"node,omitempty"`
	Seat           string   `json:"seat,omitempty"`
	Backend        string   `json:"backend,omitempty"`
	Reason         string   `json:"reason"`
	DeferredBy     string   `json:"deferred_by,omitempty"`
	ContendedPaths []string `json:"contended_paths,omitempty"`
	PassID         string   `json:"pass_id,omitempty"`
}

func decodeReadyStepContendedPaths(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return nil, nil
	}
	var paths []string
	if err := json.Unmarshal([]byte(trimmed), &paths); err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}
	return paths, nil
}

func buildReadyStepHoldView(runID, node, seat, reason, deferredBy, pathsJSON string, firstHeldAt int64, lastPassID string, now time.Time) (*readyStepHoldView, error) {
	paths, err := decodeReadyStepContendedPaths(pathsJSON)
	if err != nil {
		return nil, err
	}
	firstHeldTime := time.UnixMilli(firstHeldAt).UTC()
	dur := now.UTC().Sub(firstHeldTime)
	if dur < 0 {
		dur = 0
	}
	return &readyStepHoldView{
		RunID:          runID,
		Node:           node,
		Seat:           seat,
		Reason:         reason,
		DeferredBy:     deferredBy,
		ContendedPaths: paths,
		FirstHeldAt:    firstHeldAt,
		HeldSince:      firstHeldTime.Format(time.RFC3339),
		Duration:       dur.Round(time.Second).String(),
		DurationMS:     dur.Milliseconds(),
		LastPassID:     lastPassID,
	}, nil
}

func readReadyStepHold(r *store.Reader, itemID string, now time.Time) (*readyStepHoldView, error) {
	var runID, node, seat, reason, deferredBy, pathsJSON, lastPassID string
	var firstHeldAt int64
	err := r.QueryRow(
		`SELECT run_id, node, seat, reason, deferred_by, contended_paths_json, first_held_at, last_pass_id FROM ready_step_holds WHERE item_id = ?`,
		itemID,
	).Scan(&runID, &node, &seat, &reason, &deferredBy, &pathsJSON, &firstHeldAt, &lastPassID)
	if isMissingTable(err) || err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return buildReadyStepHoldView(runID, node, seat, reason, deferredBy, pathsJSON, firstHeldAt, lastPassID, now)
}

func readReadyStepHoldsForItems(r *store.Reader, itemIDs []string, now time.Time) (map[string]*readyStepHoldView, error) {
	out := map[string]*readyStepHoldView{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
	args := make([]any, len(itemIDs))
	for i, id := range itemIDs {
		args[i] = id
	}
	rows, err := r.Query(
		`SELECT item_id, run_id, node, seat, reason, deferred_by, contended_paths_json, first_held_at, last_pass_id FROM ready_step_holds WHERE item_id IN (`+placeholders+`)`,
		args...,
	)
	if isMissingTable(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var itemID, runID, node, seat, reason, deferredBy, pathsJSON, lastPassID string
		var firstHeldAt int64
		if err := rows.Scan(&itemID, &runID, &node, &seat, &reason, &deferredBy, &pathsJSON, &firstHeldAt, &lastPassID); err != nil {
			return nil, err
		}
		hold, err := buildReadyStepHoldView(runID, node, seat, reason, deferredBy, pathsJSON, firstHeldAt, lastPassID, now)
		if err != nil {
			return nil, err
		}
		out[itemID] = hold
	}
	return out, rows.Err()
}

func readReadyStepTransitions(r *store.Reader, itemID string) ([]readyStepTransitionView, error) {
	byItem, err := readReadyStepTransitionsForItems(r, []string{itemID}, 0)
	if err != nil {
		return nil, err
	}
	return byItem[itemID], nil
}

func readReadyStepTransitionsForItems(r *store.Reader, itemIDs []string, limitPerItem int) (map[string][]readyStepTransitionView, error) {
	out := map[string][]readyStepTransitionView{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
	args := make([]any, 0, len(itemIDs)+1)
	args = append(args, "drain.ready-step-held")
	for _, id := range itemIDs {
		args = append(args, id)
	}
	rows, err := r.Query(
		`SELECT seq, ts, object_id, payload FROM events WHERE kind = ? AND object_type = 'item' AND object_id IN (`+placeholders+`) ORDER BY seq`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq, ts int64
		var itemID, raw string
		if err := rows.Scan(&seq, &ts, &itemID, &raw); err != nil {
			return nil, err
		}
		var payload struct {
			RunID          string   `json:"run_id"`
			Node           string   `json:"node"`
			Seat           string   `json:"seat"`
			Backend        string   `json:"backend"`
			Reason         string   `json:"reason"`
			DeferredBy     string   `json:"deferred_by"`
			ContendedPaths []string `json:"contended_paths"`
			PassID         string   `json:"pass_id"`
		}
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return nil, err
		}
		out[itemID] = append(out[itemID], readyStepTransitionView{
			EventSeq:       seq,
			AtMS:           ts,
			RunID:          payload.RunID,
			Node:           payload.Node,
			Seat:           payload.Seat,
			Backend:        payload.Backend,
			Reason:         payload.Reason,
			DeferredBy:     payload.DeferredBy,
			ContendedPaths: payload.ContendedPaths,
			PassID:         payload.PassID,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if limitPerItem > 0 {
		for itemID, list := range out {
			if len(list) > limitPerItem {
				out[itemID] = list[len(list)-limitPerItem:]
			}
		}
	}
	return out, nil
}
