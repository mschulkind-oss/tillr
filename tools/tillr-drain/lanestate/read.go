// Package lanestate projects candidate lane reservations without registering
// drain's writable schema. Read-only faces may import it without changing fixtures
// or opening the store with migration authority.
package lanestate

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type State struct {
	Status string `json:"lane_status"`
	Reason string `json:"lane_reason,omitempty"`
}

// DirectoryPaths returns the lane-directory index owned by tillr-drain in
// deterministic order without exposing the table to read faces.
func DirectoryPaths(r *store.Reader) ([]string, error) {
	rows, err := r.Query(`SELECT path FROM lane_dirs ORDER BY lane_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

// HeldLane describes a lane still held by unfinished, unreleased work in the
// same pending reservation history readPassPlans consumes.
type HeldLane struct {
	LaneID string
	ItemID string
	RunID  string
	Reason string
}

// KeepReason is the shared worktree-dependency policy. A held repair that has
// already handed off its pending transition is not a candidate to release.
func KeepReason(hasCandidate, boundary bool, reason string) string {
	switch {
	case boundary || reason == "host-boundary-violation":
		return "boundary violation needs the original checkout for inspection"
	case reason == "candidate-record-mismatch":
		return "unrecorded lane HEAD needs inspection"
	case !hasCandidate:
		return "no recorded candidate to restore; settlement or continuation needs the original worktree and session"
	default:
		return ""
	}
}

// Match the UUID shape accepted by run's continuation contract without importing
// run (whose init registers writable schema in a read-only process).
var sessionIDShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type runReq struct {
	RunID   string `json:"run_id"`
	Backend string `json:"backend"`
}

type candidate struct{}
type pending struct {
	Decision struct {
		ItemID     string  `json:"item_id"`
		LaneID     string  `json:"lane_id"`
		RunRequest *runReq `json:"run_request"`
		Parallel   []struct {
			RunRequest *runReq `json:"run_request"`
		} `json:"parallel"`
	} `json:"decision"`
	Candidate      *candidate `json:"candidate"`
	LaneReleased   bool       `json:"lane_released"`
	LaneKeepReason string     `json:"lane_keep_reason"`
	BoundaryFailed bool       `json:"boundary_failed"`
	done           bool
	gated          bool
	seq            int64
}

func (w *pending) indexRuns(byRun map[string]*pending, primaryID string) {
	byRun[primaryID] = w
	if w.Decision.RunRequest != nil && w.Decision.RunRequest.RunID != "" {
		byRun[w.Decision.RunRequest.RunID] = w
	}
	for _, node := range w.Decision.Parallel {
		if node.RunRequest != nil && node.RunRequest.RunID != "" {
			byRun[node.RunRequest.RunID] = w
		}
	}
}

func (w *pending) findRun(runID string) *runReq {
	if w.Decision.RunRequest != nil && w.Decision.RunRequest.RunID == runID {
		return w.Decision.RunRequest
	}
	for _, node := range w.Decision.Parallel {
		if node.RunRequest != nil && node.RunRequest.RunID == runID {
			return node.RunRequest
		}
	}
	return w.Decision.RunRequest
}

var replayKinds = []string{
	"gate.verdict", "drain.gate-verdict",
	"land.landing",
	"run.resume",
	"drain.started",
	"drain.node-advanced",
	"drain.graph-changed",
	"drain.candidate-assigned",
	"drain.candidate",
	"drain.retirement",
	"drain.prepared-candidate",
	"drain.gated",
	"drain.judge-landed",
	"drain.candidate-release-started",
	"drain.candidate-lane",
	"drain.trunk-path-dirty",
	"drain.repair-held",
	"drain.gate-stall",
	"drain.red-cap",
	"boundary.check",
	faults.ClearedKind,
	"drain.examined",
}

func replay(r *store.Reader) (map[string]*pending, error) {
	events, err := r.EventsOfKind(0, replayKinds...)
	if err != nil {
		return nil, err
	}
	return replayEvents(events)
}

func replayForItems(r *store.Reader, itemIDs, runIDs []string) (map[string]*pending, error) {
	if len(itemIDs) == 0 && len(runIDs) == 0 {
		return map[string]*pending{}, nil
	}
	objectIDs := make([]string, 0, len(itemIDs)+len(runIDs))
	objectIDs = append(objectIDs, itemIDs...)
	objectIDs = append(objectIDs, runIDs...)
	events, err := r.EventsForObjects(0, objectIDs, replayKinds...)
	if err != nil {
		return nil, err
	}
	return replayEvents(events)
}

func replayEvents(events []event.Event) (map[string]*pending, error) {
	works, byRun := map[string]*pending{}, map[string]*pending{}
	judged, segments := map[string]bool{}, map[string]bool{}
	for _, e := range events {
		if e.ObjectID == nil {
			continue
		}
		id := *e.ObjectID
		switch e.Kind {
		case "gate.verdict", "drain.gate-verdict":
			if e.ObjectType == "run" {
				judged[id] = true
			}
		case "land.landing":
			var landing struct {
				RunID string `json:"run_id"`
			}
			if err := json.Unmarshal(e.Payload, &landing); err != nil {
				return nil, err
			}
			judged[landing.RunID] = true
		case "run.resume":
			var segment struct {
				RunID     string `json:"run_id"`
				ItemID    string `json:"item_id"`
				LaneID    string `json:"lane_id"`
				Backend   string `json:"backend"`
				SessionID string `json:"session_id"`
				ResumedAt string `json:"resumed_at"`
			}
			if err := json.Unmarshal(e.Payload, &segment); err != nil {
				return nil, err
			}
			key := fmt.Sprintf("%s@%d:%s", id, e.At.UnixMilli(), e.Payload)
			if segments[key] {
				continue
			}
			segments[key] = true
			w := byRun[id]
			if e.ObjectType != "run" || w == nil || judged[id] || w.gated {
				continue
			}
			req := w.findRun(id)
			if req == nil || segment.RunID != req.RunID || segment.ItemID != w.Decision.ItemID || segment.LaneID != w.Decision.LaneID || segment.Backend != req.Backend || !sessionIDShape.MatchString(segment.SessionID) || segment.ResumedAt == "" {
				continue
			}
			w.done, w.Candidate, w.LaneReleased, w.LaneKeepReason, w.seq = false, nil, false, "", e.Seq
		case "drain.started", "drain.node-advanced", "drain.graph-changed":
			var w pending
			if err := json.Unmarshal(e.Payload, &w); err != nil {
				return nil, err
			}
			w.seq = e.Seq
			works[w.Decision.ItemID] = &w
			w.indexRuns(byRun, id)
		case "drain.candidate-assigned":
			if w := byRun[id]; w != nil {
				// The payload omits a false lane_released: the assignment ends the
				// earlier release, so clear it before decoding, and the assigned lane
				// reads as occupied.
				w.LaneReleased, w.LaneKeepReason = false, ""
				if err := json.Unmarshal(e.Payload, w); err != nil {
					return nil, err
				}
				w.seq = e.Seq
				w.indexRuns(byRun, id)
			}
		case "drain.candidate", "drain.retirement", "drain.prepared-candidate", "drain.gated", "drain.judge-landed":
			if w := byRun[id]; w != nil {
				var c candidate
				if err := json.Unmarshal(e.Payload, &c); err != nil {
					return nil, err
				}
				w.Candidate = &c
				if e.Kind == "drain.gated" || e.Kind == "drain.judge-landed" {
					w.gated = true
				}
			}
		case "drain.candidate-release-started", "drain.candidate-lane":
			if w := byRun[id]; w != nil {
				var lane struct {
					Candidate candidate `json:"candidate"`
					Released  bool      `json:"released"`
					Reason    string    `json:"reason"`
				}
				if err := json.Unmarshal(e.Payload, &lane); err != nil {
					return nil, err
				}
				w.Candidate, w.LaneReleased, w.LaneKeepReason = &lane.Candidate, lane.Released, lane.Reason
			}
		case "drain.trunk-path-dirty", "drain.repair-held", "drain.gate-stall", "drain.red-cap":
			if w := byRun[id]; w != nil {
				var held struct {
					Candidate candidate `json:"candidate"`
				}
				if err := json.Unmarshal(e.Payload, &held); err != nil {
					return nil, err
				}
				w.Candidate = &held.Candidate
				if e.Kind == "drain.red-cap" {
					w.gated = true
				}
			}
		case "boundary.check":
			var check struct {
				Clean bool `json:"clean"`
				Runs  []struct {
					RunID string `json:"run_id"`
				} `json:"runs"`
			}
			if err := json.Unmarshal(e.Payload, &check); err != nil {
				return nil, err
			}
			if !check.Clean {
				for _, ref := range check.Runs {
					if w := byRun[ref.RunID]; w != nil {
						w.BoundaryFailed = true
					}
				}
			}
		case faults.ClearedKind:
			var hold faults.Hold
			if err := json.Unmarshal(e.Payload, &hold); err != nil {
				return nil, err
			}
			if hold.Reason == "host-boundary-violation" {
				if w := byRun[hold.RunID]; w != nil {
					w.BoundaryFailed = false
				}
			}
		case "drain.examined":
			if w := byRun[id]; w != nil {
				w.done = true
			}
		}
	}
	return works, nil
}

func keptReason(w *pending, holdReason string) string {
	reason := w.LaneKeepReason
	if reason == "" {
		reason = KeepReason(w.Candidate != nil, w.BoundaryFailed, holdReason)
		if reason == "" {
			reason = "candidate awaits pin verification and lane release"
		}
	}
	return reason
}

// Read replays the same reservation effects the planner consumes. It projects
// only capacity and explanations; it never decides readiness or opens a writer.
func Read(r *store.Reader) (map[string]State, error) {
	works, err := replay(r)
	if err != nil {
		return nil, err
	}
	holds, err := faults.Read(r)
	if err != nil {
		return nil, err
	}
	out := map[string]State{}
	for id, w := range works {
		if w.done {
			continue
		}
		s := State{Status: "kept", Reason: w.LaneKeepReason}
		if w.LaneReleased {
			s.Status, s.Reason = "released", ""
		} else {
			s.Reason = keptReason(w, holds[id].Reason)
		}
		out[id] = s
	}
	return out, nil
}

// ReadForItems replays reservation effects scoped to itemIDs via events_by_object.
func ReadForItems(r *store.Reader, itemIDs []string) (map[string]State, error) {
	if len(itemIDs) == 0 {
		return map[string]State{}, nil
	}
	runIDs, err := runIDsForItems(r, itemIDs)
	if err != nil {
		return nil, err
	}
	works, err := replayForItems(r, itemIDs, runIDs)
	if err != nil {
		return nil, err
	}
	holds, err := faults.ReadForItems(r, itemIDs, runIDs)
	if err != nil {
		return nil, err
	}
	out := map[string]State{}
	for id, w := range works {
		if w.done {
			continue
		}
		s := State{Status: "kept", Reason: w.LaneKeepReason}
		if w.LaneReleased {
			s.Status, s.Reason = "released", ""
		} else {
			s.Reason = keptReason(w, holds[id].Reason)
		}
		out[id] = s
	}
	return out, nil
}

func runIDsForItems(r *store.Reader, itemIDs []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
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
		rows, err := r.Query(`SELECT run_id FROM runs WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil && !strings.Contains(err.Error(), "no such table:") {
			return nil, err
		}
		if err == nil {
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return nil, err
				}
				add(id)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, err
			}
			rows.Close()
		}
		// Query per item with literal kind predicates and = ? so SQLite always matches
		// the partial expression indexes events_drain_started_item, events_node_advanced_item,
		// and events_graph_changed_item (IN (...) loses to kind indexes on un-ANALYZEd stores).
		for _, query := range []string{
			`SELECT object_id FROM events WHERE kind = 'drain.started' AND json_valid(payload) AND json_extract(payload,'$.decision.item_id') = ?`,
			`SELECT object_id FROM events WHERE kind = 'drain.node-advanced' AND json_valid(payload) AND json_extract(payload,'$.decision.item_id') = ?`,
			`SELECT object_id FROM events WHERE kind = 'drain.graph-changed' AND json_valid(payload) AND json_extract(payload,'$.decision.item_id') = ?`,
		} {
			for _, itemID := range batch {
				sRows, err := r.Query(query, itemID)
				if err != nil {
					return nil, err
				}
				for sRows.Next() {
					var id sql.NullString
					if err := sRows.Scan(&id); err != nil {
						sRows.Close()
						return nil, err
					}
					if id.Valid {
						add(id.String)
					}
				}
				if err := sRows.Err(); err != nil {
					sRows.Close()
					return nil, err
				}
				sRows.Close()
			}
		}
	}
	return out, nil
}

// the same pending reservation history readPassPlans consumes.
func HeldByLane(r *store.Reader) (map[string]HeldLane, error) {
	works, err := replay(r)
	if err != nil {
		return nil, err
	}
	holds, err := faults.Read(r)
	if err != nil {
		return nil, err
	}
	out := map[string]HeldLane{}
	bestSeq := map[string]int64{}
	for id, w := range works {
		lane := w.Decision.LaneID
		if w.done || w.LaneReleased || lane == "" {
			continue
		}
		runID := ""
		if w.Decision.RunRequest != nil {
			runID = w.Decision.RunRequest.RunID
		}
		if abandoned, err := AbandonedPendingWork(r, w.Decision.ItemID, runID, w.Candidate != nil, holds[id].Reason); err != nil {
			return nil, err
		} else if abandoned {
			continue
		}
		if prev, ok := out[lane]; ok && (w.seq < bestSeq[lane] || (w.seq == bestSeq[lane] && id > prev.ItemID)) {
			continue
		}
		bestSeq[lane] = w.seq
		out[lane] = HeldLane{
			LaneID: lane,
			ItemID: id,
			RunID:  runID,
			Reason: keptReason(w, holds[id].Reason),
		}
	}
	return out, nil
}

// staleBaseReason is the item fault reason for a candidate whose base is out of date.
const staleBaseReason = "stale-base"

// nonLandingSeats are run seats whose exit never leaves a candidate awaiting gate or land.
var nonLandingSeats = map[string]bool{"review": true, "plan": true, "design": true, "scout": true, "triage": true, "docs": true}

// settledRunEvents are store events that close a run's pending reservation.
var settledRunEvents = []string{"drain.refusal", "drain.settled", "drain.examined", "land.landing"}

// AbandonedPendingWork reports whether unfinished pending work for itemID, dispatched as
// runID, holds its lane for nothing. Such work is abandoned when its item is terminal, its
// run failed or timed out or was gate-failed, its candidate was refused as stale-base while
// no runner is live, its item is held in a state with no runnable work, its run exited with
// neither a candidate nor a matching run.finish, its run was superseded by a newer run for the
// same item, or its exited run was a non-landing seat or was already settled or refused. Any
// staged, running, or stopping run also holds its lane.
// hasCandidate describes the work's recorded candidate; faultReason is its item's active fault.
func AbandonedPendingWork(r *store.Reader, itemID, runID string, hasCandidate bool, faultReason string) (bool, error) {
	staleBase := faultReason == staleBaseReason
	var itemState string
	err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&itemState)
	if err != nil && err != sql.ErrNoRows && !strings.Contains(err.Error(), "no such table:") {
		return false, err
	}
	switch itemState {
	case "closed", "landed", "resolved-elsewhere", "abandoned", "deleted":
		return true, nil
	}
	if holdReason, err := latestDispatchHoldReason(r, itemID); err != nil {
		return false, err
	} else if nonRunnablePendingHold(holdReason) {
		faultReason = holdReason
	}
	conditionWaiting, err := activeConditionWait(r, itemID)
	if err != nil {
		return false, err
	}
	// An owner-blocked item, or one held for work moved to a wait or another seat, has
	// no runnable work on this pending lane: with no live run or examination it holds no lane.
	idle := itemState == "blocked" || conditionWaiting || nonRunnablePendingHold(faultReason)
	if runID == "" {
		return idle, nil
	}
	var runState, seat string
	var rowID int64
	err = r.QueryRow(`SELECT state, rowid, COALESCE(seat, '') FROM runs WHERE run_id = ?`, runID).Scan(&runState, &rowID, &seat)
	if err == sql.ErrNoRows || (err != nil && strings.Contains(err.Error(), "no such table:")) {
		return idle, nil
	}
	if err != nil {
		return false, err
	}
	switch runState {
	case "gate-failed", "failed-to-start", "timed-out", "interrupted", "failed", "canceled":
		return true, nil
	case "staged", "running", "stopping":
		return false, nil
	}
	if staleBase || idle {
		return true, nil
	}
	if runState != "exited" {
		return false, nil
	}
	if nonLandingSeats[seat] {
		return true, nil
	}
	var newer int
	err = r.QueryRow(`SELECT COUNT(*) FROM runs WHERE item_id = ? AND rowid > ?`, itemID, rowID).Scan(&newer)
	if err != nil && !strings.Contains(err.Error(), "no such table:") {
		return false, err
	}
	if newer > 0 {
		return true, nil
	}
	if settled, err := runSettled(r, runID); err != nil || settled || hasCandidate {
		return settled, err
	}
	// run.finish releases the worker lease before settlement can read the checkout.
	// Until then, a recorded exit (even a no-op) still needs that checkout.
	finished, err := hasExitedFinish(r, itemID, runID)
	return !finished, err
}

func hasExitedFinish(r *store.Reader, itemID, runID string) (bool, error) {
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind = 'run.finish' AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`, runID).Scan(&raw)
	if err == sql.ErrNoRows || (err != nil && strings.Contains(err.Error(), "no such table:")) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var finish struct {
		RunID  string `json:"run_id"`
		ItemID string `json:"item_id"`
		State  string `json:"state"`
	}
	return json.Unmarshal(raw, &finish) == nil && finish.RunID == runID && finish.ItemID == itemID && finish.State == "exited", nil
}

func nonRunnablePendingHold(reason string) bool {
	switch strings.TrimSpace(reason) {
	case "candidate-record-mismatch", "settle-failed", "backend-window",
		"intake-source-paused", "condition-wait", "condition-wait-probed", "condition-probe-failed",
		"conflict-design", "split-call-design", "rewrite-call-design", "left-undone-design",
		"triage-no-block", "verify-triage", "repeated-unfixed-criterion":
		return true
	default:
		return strings.HasPrefix(reason, "intake-source-paused: ") ||
			strings.HasPrefix(reason, "condition-wait: ") ||
			strings.HasPrefix(reason, "condition-wait-probed: ") ||
			strings.HasPrefix(reason, "condition-probe-failed: ")
	}
}

func activeConditionWait(r *store.Reader, itemID string) (bool, error) {
	var waiting bool
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM item_condition_waits WHERE item_id = ?)`, itemID).Scan(&waiting)
	if err != nil && strings.Contains(err.Error(), "no such table:") {
		return false, nil
	}
	return waiting, err
}

func latestDispatchHoldReason(r *store.Reader, itemID string) (string, error) {
	var action, reason string
	err := r.QueryRow(`SELECT action, reason FROM dispatches WHERE item_id = ? ORDER BY dispatched_at DESC, rowid DESC LIMIT 1`, itemID).Scan(&action, &reason)
	if err == sql.ErrNoRows || (err != nil && strings.Contains(err.Error(), "no such table:")) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if action != "hold" {
		return "", nil
	}
	return reason, nil
}

// runSettled reports whether store events already settled, refused, or landed runID.
func runSettled(r *store.Reader, runID string) (bool, error) {
	var settled int
	err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?, ?, ?)`,
		runID, settledRunEvents[0], settledRunEvents[1], settledRunEvents[2], settledRunEvents[3]).Scan(&settled)
	if err != nil && !strings.Contains(err.Error(), "no such table:") {
		return false, err
	}
	return settled > 0, nil
}
