package drain

import (
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// collectActiveOrdinaryAgents returns the set of ordinary agent runs currently
// in progress, mapped from run key to lane id.
//
// Ordinary agent runs exclude:
//   - express items (item.Express == true) and express-* lanes,
//   - desk-* lanes (comment desks and desk-trunk-fixer),
//   - command stages (stage.Kind == "command" or Backend == "command").
//
// Parallel read-only agent members sharing one lane lease count individually
// (one entry per unsettled agent member in read_only_runs). An ordinary
// workflow continuing between two nodes keeps its place in the count across the
// settle pass and the ready-for-next-node pass so another item cannot take its
// slot during the handoff.
func collectActiveOrdinaryAgents(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, expressByID map[string]bool) (map[string]string, error) {
	ordinary, _, err := collectActiveAgentPools(r, at, works, byRun, expressByID)
	return ordinary, err
}

func collectActiveAgentPools(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, expressByID map[string]bool) (map[string]string, map[string]string, error) {
	active := map[string]string{}
	mechanic := map[string]string{}
	mechanicItems, err := readMechanicItemIDs(r)
	if err != nil {
		return nil, nil, err
	}
	isMechanic := func(itemID string, work *pendingWork, seatOverride string) bool {
		if seatOverride == item.SeatMechanic {
			return true
		}
		if work != nil {
			if work.Decision.Seat == item.SeatMechanic {
				return true
			}
			if work.Decision.RunRequest != nil && work.Decision.RunRequest.Seat == item.SeatMechanic {
				return true
			}
		}
		return itemID != "" && mechanicItems[itemID]
	}
	rawLanes, err := readRawLanes(r)
	if err != nil {
		return nil, nil, err
	}
	roByLease, err := runhistory.ReadUnsettledReadOnlyRuns(r)
	if err != nil {
		return nil, nil, err
	}
	faultItemIDs := make([]string, 0, len(works)+len(rawLanes))
	faultRunIDs := make([]string, 0, len(works)+len(rawLanes))
	seenFaultItem := map[string]bool{}
	seenFaultRun := map[string]bool{}
	addFaultScope := func(itemID, runID string) {
		if itemID != "" && !seenFaultItem[itemID] {
			seenFaultItem[itemID] = true
			faultItemIDs = append(faultItemIDs, itemID)
		}
		if runID != "" && !seenFaultRun[runID] {
			seenFaultRun[runID] = true
			faultRunIDs = append(faultRunIDs, runID)
		}
	}
	for itemID, w := range works {
		addFaultScope(itemID, workRunID(w))
	}
	for _, members := range roByLease {
		for _, m := range members {
			addFaultScope(m.ItemID, m.RunID)
		}
	}
	for _, row := range rawLanes {
		if row.state != LaneStateLeased {
			continue
		}
		runID := row.runID.String
		if !isPoolLaneName(row.laneID) {
			addFaultScope(row.laneID, runID)
		} else {
			addFaultScope("", runID)
		}
		if runID != "" {
			if w := lookupPendingWork(works, byRun, "", runID, row.laneID); w != nil {
				addFaultScope(w.Decision.ItemID, runID)
			} else if itemID, qErr := runItemID(r, runID); qErr == nil && itemID != "" {
				addFaultScope(itemID, runID)
			}
		}
	}
	faults, err := ReadItemFaultsForItems(r, faultItemIDs, faultRunIDs)
	if err != nil {
		return nil, nil, err
	}
	blockedOrSettledItems, err := readBlockedOrSettledItemIDs(r, faultItemIDs)
	if err != nil {
		return nil, nil, err
	}

	// An item held settle-failed has no live agent to wait on: its stale run
	// must not keep a berth, the same as a blocked or settled item.
	for itemID, f := range faults {
		if f.Reason == ReasonSettleFailed {
			blockedOrSettledItems[itemID] = true
		}
	}

	// A planner-recorded settle-failed hold (no ItemFault record) has no live
	// agent to wait on either.
	settleHeld, err := readPlannerSettleFailedHolds(r)
	if err != nil {
		return nil, nil, err
	}
	for itemID := range settleHeld {
		blockedOrSettledItems[itemID] = true
	}

	nowMS := at.UnixMilli()
	leasedLanes := map[string]bool{}
	for _, row := range rawLanes {
		if row.state != LaneStateLeased {
			continue
		}
		if row.leasedUntil.Valid && row.leasedUntil.Int64 <= nowMS {
			continue
		}
		leasedLanes[row.laneID] = true
		if isExpressLane(row.laneID) || strings.HasPrefix(row.laneID, "desk-") || expressByID[row.laneID] {
			continue
		}
		runID := row.runID.String
		if members := roByLease[runhistory.LeaseRunKey{LaneID: row.laneID, GroupID: runID}]; len(members) > 0 {
			for _, m := range members {
				if expressByID[m.ItemID] || blockedOrSettledItems[m.ItemID] {
					continue
				}
				work := lookupPendingWork(works, byRun, m.ItemID, m.RunID, row.laneID)
				if work != nil && isCommandRunInWork(work, m.RunID) {
					continue
				}
				if held, err := endedRunHeldOnFault(r, faults, m.ItemID, m.RunID, work); err != nil {
					return nil, nil, err
				} else if held {
					continue
				}
				if isMechanic(m.ItemID, work, "") {
					mechanic[m.RunID] = row.laneID
				} else {
					active[m.RunID] = row.laneID
				}
			}
			continue
		}
		work := lookupPendingWork(works, byRun, "", runID, row.laneID)
		itemID := ""
		if work != nil {
			itemID = work.Decision.ItemID
			if expressByID[itemID] {
				continue
			}
			if isCommandRunInWork(work, runID) {
				continue
			}
			if inGate, err := candidateInGateNotAgent(r, work, itemID, runID, row.laneID); err != nil {
				return nil, nil, err
			} else if inGate {
				continue
			}
		} else if !isPoolLaneName(row.laneID) {
			itemID = row.laneID
		} else if runID != "" {
			if resolved, qErr := runItemID(r, runID); qErr == nil && resolved != "" {
				itemID = resolved
			}
		}
		if itemID != "" && blockedOrSettledItems[itemID] {
			continue
		}
		if held, err := endedRunHeldOnFault(r, faults, itemID, runID, work); err != nil {
			return nil, nil, err
		} else if held {
			continue
		}
		key := runID
		if key == "" {
			key = "lane:" + row.laneID
		}
		if isMechanic(itemID, work, "") {
			mechanic[key] = row.laneID
		} else {
			active[key] = row.laneID
		}
	}

	// Keep ordinary workflows continuing between two nodes in the count across
	// both the settle pass (before nodeAdvancedKind) and the ready pass (after
	// nodeAdvancedKind, before the next node's lease is claimed).
	for itemID, work := range works {
		if work == nil || work.Done || work.LaneReleased || work.LaneBusyByOther {
			continue
		}
		if work.Candidate != nil || work.BoundaryFailed {
			continue
		}
		if work.DirtyHold != nil || work.RedCapHold != nil || work.RepairHold != nil || work.GateStall != nil {
			continue
		}
		if _, held := faults[itemID]; held {
			if finished, err := workCurrentNodeTerminal(r, work); err != nil {
				return nil, nil, err
			} else if finished {
				continue
			}
		}
		if expressByID[itemID] || blockedOrSettledItems[itemID] {
			continue
		}
		lane := work.Decision.LaneID
		if lane == "" || isExpressLane(lane) || strings.HasPrefix(lane, "desk-") {
			continue
		}
		if work.Decision.Workflow == nil {
			if isPoolLaneName(lane) || leasedLanes[lane] {
				continue
			}
			paused, err := pausedPendingWork(r, work)
			if err != nil {
				return nil, nil, err
			}
			if paused {
				continue
			}
			finished, err := workCurrentNodeTerminal(r, work)
			if err != nil {
				return nil, nil, err
			}
			if !finished {
				continue
			}
			key := workRunID(work)
			if key == "" {
				key = "settling:" + itemID
			}
			if isMechanic(itemID, work, "") {
				mechanic[key] = lane
			} else {
				active[key] = lane
			}
			continue
		}
		if work.Ready {
			nodes := parallelNodes(work.Decision)
			for _, node := range nodes {
				if node.RunRequest == nil || isCommandDecision(node) {
					continue
				}
				if len(nodes) > 1 {
					rec, err := terminalRecord(r, node.RunRequest.RunID)
					if err != nil {
						return nil, nil, err
					}
					if rec != nil {
						continue
					}
				}
				if isMechanic(itemID, work, node.Seat) {
					mechanic[node.RunRequest.RunID] = lane
				} else {
					active[node.RunRequest.RunID] = lane
				}
			}
			continue
		}
		if leasedLanes[lane] {
			continue
		}
		paused, err := pausedPendingWork(r, work)
		if err != nil {
			return nil, nil, err
		}
		if paused {
			continue
		}
		// Only hold a slot on the settle pass when the current node actually
		// finished (has a terminal record) and either the workflow has a
		// subsequent ordinary agent node to run or this is an unsettled
		// item-directory run (including implicit single-worker@v1) whose
		// settlement has not yet recorded its outcome or backend window. An
		// expired lease without a terminal record does not hold a slot.
		finished, err := workCurrentNodeTerminal(r, work)
		if err != nil {
			return nil, nil, err
		}
		if !finished {
			continue
		}
		hasNext, err := workflowHasNextAgentStage(r, work.Decision)
		if err != nil {
			return nil, nil, err
		}
		if !hasNext && isPoolLaneName(lane) {
			continue
		}
		key := workRunID(work)
		if key == "" {
			if hasNext {
				key = "continuing:" + itemID
			} else {
				key = "settling:" + itemID
			}
		}
		if isMechanic(itemID, work, "") {
			mechanic[key] = lane
		} else {
			active[key] = lane
		}
	}

	return active, mechanic, nil
}

func readMechanicItemIDs(r *store.Reader) (map[string]bool, error) {
	rows, err := r.Query(`SELECT item_id FROM items WHERE seat = ?`, item.SeatMechanic)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func readBlockedOrSettledItemIDs(r *store.Reader, itemIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(itemIDs) == 0 {
		return out, nil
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
		rows, err := r.Query(`SELECT item_id FROM items WHERE item_id IN (`+placeholders+`) AND state IN ('blocked', 'closed', 'landed', 'resolved-elsewhere')`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// readPlannerSettleFailedHolds returns items whose latest dispatch decision is
// a hold with reason settle-failed, bare or followed by ": detail".
func readPlannerSettleFailedHolds(r *store.Reader) (map[string]bool, error) {
	rows, err := r.Query(`SELECT d.item_id, d.action, d.reason FROM dispatches d
		WHERE d.decision_id = (SELECT d2.decision_id FROM dispatches d2 WHERE d2.item_id = d.item_id ORDER BY d2.dispatched_at DESC, d2.decision_id DESC LIMIT 1)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id, action, reason string
		if err := rows.Scan(&id, &action, &reason); err != nil {
			return nil, err
		}
		if action == ActionHold && (reason == ReasonSettleFailed || strings.HasPrefix(reason, ReasonSettleFailed+": ")) {
			out[id] = true
		}
	}
	return out, rows.Err()
}

func runItemID(r *store.Reader, runID string) (string, error) {
	if runID == "" {
		return "", nil
	}
	var itemID sql.NullString
	err := r.QueryRow(`SELECT item_id FROM runs WHERE run_id = ?`, runID).Scan(&itemID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return itemID.String, err
}

func endedRunHeldOnFault(r *store.Reader, faults map[string]ItemFault, itemID, runID string, work *pendingWork) (bool, error) {
	if len(faults) == 0 {
		return false, nil
	}
	if itemID == "" && work != nil {
		itemID = work.Decision.ItemID
	}
	if itemID == "" && runID != "" {
		var err error
		itemID, err = runItemID(r, runID)
		if err != nil {
			return false, err
		}
	}
	if itemID == "" {
		return false, nil
	}
	if _, held := faults[itemID]; !held {
		return false, nil
	}
	if runID != "" {
		rec, err := terminalRecord(r, runID)
		if err != nil {
			return false, err
		}
		if rec != nil {
			return true, nil
		}
	}
	if work != nil {
		return workCurrentNodeTerminal(r, work)
	}
	return false, nil
}

func lookupPendingWork(works, byRun map[string]*pendingWork, itemID, runID, laneID string) *pendingWork {
	if runID != "" && byRun != nil {
		if w := byRun[runID]; w != nil {
			return w
		}
	}
	if itemID != "" && works != nil {
		if w := works[itemID]; w != nil {
			return w
		}
	}
	if works != nil && laneID != "" {
		for _, w := range works {
			if w == nil || w.Done || w.LaneReleased || w.Decision.LaneID != laneID {
				continue
			}
			if runID == "" || workMatchesRunID(w, runID) {
				return w
			}
		}
	}
	return nil
}

func workMatchesRunID(w *pendingWork, runID string) bool {
	if w == nil || runID == "" {
		return false
	}
	for _, node := range parallelNodes(w.Decision) {
		if node.RunRequest != nil && (node.RunRequest.RunID == runID || node.RunRequest.ReadOnlyGroup == runID) {
			return true
		}
	}
	return false
}

func isCommandDecision(d Decision) bool {
	return commandStage(d) || (d.RunRequest != nil && d.RunRequest.Backend == "command")
}

func isCommandRunInWork(work *pendingWork, runID string) bool {
	if work == nil {
		return false
	}
	if runID != "" {
		for _, node := range parallelNodes(work.Decision) {
			if node.RunRequest != nil && node.RunRequest.RunID == runID {
				return isCommandDecision(node)
			}
		}
	}
	return isCommandDecision(work.Decision)
}

// candidateInGateNotAgent reports whether a leased lane belongs to a finished
// worker whose candidate is waiting for or running in its gate rather than an
// active agent judge or evaluator.
func candidateInGateNotAgent(r *store.Reader, work *pendingWork, itemID, runID, laneID string) (bool, error) {
	if work == nil || work.Candidate == nil {
		return false, nil
	}
	if isJudge, err := isJudgeRunForItem(r, runID, itemID, laneID); err != nil {
		return false, err
	} else if isJudge {
		return false, nil
	}
	if work.Candidate.Judge != nil && work.Candidate.Judge.Request.RunID == runID && work.Candidate.Judge.Request.Backend != "command" {
		return false, nil
	}
	if work.Candidate.Evaluator != nil && work.Candidate.Evaluator.RunID == runID && !isCommandDecision(Decision{RunRequest: work.Candidate.Evaluator}) {
		return false, nil
	}
	return true, nil
}

func workCurrentNodeTerminal(r *store.Reader, work *pendingWork) (bool, error) {
	if work == nil {
		return false, nil
	}
	nodes := parallelNodes(work.Decision)
	sawRequest := false
	for _, node := range nodes {
		if node.RunRequest == nil {
			continue
		}
		sawRequest = true
		rec, err := terminalRecord(r, node.RunRequest.RunID)
		if err != nil {
			return false, err
		}
		if rec == nil {
			return false, nil
		}
	}
	return sawRequest, nil
}

func workflowHasOutgoingEdge(d Decision) bool {
	if d.Workflow == nil {
		return false
	}
	current := map[string]bool{}
	for _, node := range parallelNodes(d) {
		if node.NodeIndex >= 0 && node.NodeIndex < len(d.Workflow.Stages) {
			current[d.Workflow.Stages[node.NodeIndex].ID] = true
		}
	}
	evalSlot := evaluatorSlot(d.Workflow)
	for _, edge := range d.Workflow.Edges {
		if current[edge.From] && edge.To != evalSlot {
			return true
		}
	}
	return false
}

func workflowHasNextAgentStage(r *store.Reader, d Decision) (bool, error) {
	if d.Workflow == nil {
		return false, nil
	}
	evalSlot := evaluatorSlot(d.Workflow)
	stageByID := make(map[string]WorkflowStage, len(d.Workflow.Stages))
	for _, s := range d.Workflow.Stages {
		stageByID[s.ID] = s
	}
	current := map[string]bool{}
	for _, node := range parallelNodes(d) {
		if node.NodeIndex >= 0 && node.NodeIndex < len(d.Workflow.Stages) {
			current[d.Workflow.Stages[node.NodeIndex].ID] = true
		}
	}
	for _, edge := range d.Workflow.Edges {
		if !current[edge.From] || edge.To == evalSlot {
			continue
		}
		if s, ok := stageByID[edge.To]; ok && s.Kind != "command" {
			return true, nil
		}
	}
	if len(d.Workflow.Stages) <= 1 {
		return false, nil
	}
	outcomes, err := workflowOutcomes(r, d.ItemID, d.Attempt)
	if err != nil {
		return false, err
	}
	for _, s := range d.Workflow.Stages {
		if current[s.ID] || s.ID == evalSlot || s.Kind == "command" {
			continue
		}
		if outcomes[s.ID] == "" {
			return true, nil
		}
	}
	return false, nil
}

func expressByIDFromRows(items []itemRow) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, row := range items {
		if row.Express {
			out[row.ItemID] = true
		}
	}
	return out
}

func expressByIDFromMap(items map[string]itemRow) map[string]bool {
	out := make(map[string]bool, len(items))
	for id, row := range items {
		if row.Express {
			out[id] = true
		}
	}
	return out
}

func workRunID(w *pendingWork) string {
	if w == nil || w.Decision.RunRequest == nil {
		return ""
	}
	return w.Decision.RunRequest.RunID
}

type exclusiveBlocker struct {
	label  string
	itemID string
}

func exclusiveByIDFromRows(items []itemRow) map[string]bool {
	out := make(map[string]bool)
	for _, row := range items {
		if row.Exclusive {
			out[row.ItemID] = true
		}
	}
	return out
}

func readExclusiveByID(r *store.Reader) (map[string]bool, error) {
	var hasExclusive bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name='exclusive')`).Scan(&hasExclusive); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	if !hasExclusive {
		return out, nil
	}
	rows, err := r.Query(`SELECT item_id FROM items WHERE COALESCE(exclusive, 0) != 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func filterExclusiveBlockers(list []exclusiveBlocker, excludeItemID string) []string {
	if len(list) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, b := range list {
		if b.label == "" {
			continue
		}
		if excludeItemID != "" && b.itemID != "" && b.itemID == excludeItemID {
			continue
		}
		if !seen[b.label] {
			seen[b.label] = true
			out = append(out, b.label)
		}
	}
	sort.Strings(out)
	return out
}

func exclusiveRunLabel(runID, itemID, fallbackPrefix, fallbackID string) string {
	if runID != "" {
		if itemID != "" && !strings.Contains(runID, itemID) {
			return runID + " (" + itemID + ")"
		}
		return runID
	}
	return fallbackPrefix + fallbackID
}

func liveSessionEventCutoffMS(r *store.Reader) (int64, error) {
	var count int
	var minOpenStart, maxEnded int64
	err := r.QueryRow(`SELECT COUNT(*), COALESCE(MIN(CASE WHEN ended_at IS NULL THEN started_at END), -1), COALESCE(MAX(ended_at), 0) FROM drain_sessions`).Scan(&count, &minOpenStart, &maxEnded)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "no such table") || strings.Contains(msg, "no such column") {
			return 0, nil
		}
		return 0, err
	}
	if count == 0 {
		return 0, nil
	}
	if minOpenStart >= 0 {
		return minOpenStart, nil
	}
	return maxEnded + 1, nil
}

func candidateHasFailedVerdict(r *store.Reader, runID string) (bool, error) {
	if runID == "" {
		return false, nil
	}
	var payload []byte
	err := r.QueryRow(
		`SELECT payload FROM events INDEXED BY events_by_object WHERE object_id = ? AND object_type = 'run' AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`,
		runID, GateVerdictKind, LegacyGateVerdictKind,
	).Scan(&payload)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var verdict struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal(payload, &verdict); err != nil {
		return false, nil
	}
	return verdict.Result != "" && verdict.Result != "passed" && verdict.Result != "green", nil
}

// collectExclusiveState derives active exclusive items and all running work
// blockers from the drain's own store and pass records (never machine load).
// When exclusiveByID is empty, it returns immediately without querying the store.
func collectExclusiveState(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, exclusiveByID map[string]bool, tick Pass) ([]exclusiveBlocker, []exclusiveBlocker, error) {
	if len(exclusiveByID) == 0 {
		return nil, nil, nil
	}
	rawLanes, err := readRawLanes(r)
	if err != nil {
		return nil, nil, err
	}
	roByLease, err := runhistory.ReadUnsettledReadOnlyRuns(r)
	if err != nil {
		return nil, nil, err
	}
	faultItemIDs := make([]string, 0, len(works)+len(rawLanes))
	faultRunIDs := make([]string, 0, len(works)+len(rawLanes))
	seenFaultItem := map[string]bool{}
	seenFaultRun := map[string]bool{}
	addFaultScope := func(itemID, runID string) {
		if itemID != "" && !seenFaultItem[itemID] {
			seenFaultItem[itemID] = true
			faultItemIDs = append(faultItemIDs, itemID)
		}
		if runID != "" && !seenFaultRun[runID] {
			seenFaultRun[runID] = true
			faultRunIDs = append(faultRunIDs, runID)
		}
	}
	for itemID, w := range works {
		addFaultScope(itemID, workRunID(w))
	}
	for _, members := range roByLease {
		for _, m := range members {
			addFaultScope(m.ItemID, m.RunID)
		}
	}
	for _, row := range rawLanes {
		if row.state != LaneStateLeased {
			continue
		}
		runID := row.runID.String
		if !isPoolLaneName(row.laneID) {
			addFaultScope(row.laneID, runID)
		} else {
			addFaultScope("", runID)
		}
		if runID != "" {
			if w := lookupPendingWork(works, byRun, "", runID, row.laneID); w != nil {
				addFaultScope(w.Decision.ItemID, runID)
			} else if itemID, qErr := runItemID(r, runID); qErr == nil && itemID != "" {
				addFaultScope(itemID, runID)
			}
		}
	}
	faults, err := ReadItemFaultsForItems(r, faultItemIDs, faultRunIDs)
	if err != nil {
		return nil, nil, err
	}

	var activeExclusive, busyBlockers []exclusiveBlocker
	nowMS := at.UnixMilli()
	leasedLanes := map[string]bool{}
	for _, row := range rawLanes {
		if row.state != LaneStateLeased {
			continue
		}
		if row.leasedUntil.Valid && row.leasedUntil.Int64 <= nowMS {
			continue
		}
		leasedLanes[row.laneID] = true
		runID := row.runID.String
		if members := roByLease[runhistory.LeaseRunKey{LaneID: row.laneID, GroupID: runID}]; len(members) > 0 {
			for _, m := range members {
				work := lookupPendingWork(works, byRun, m.ItemID, m.RunID, row.laneID)
				if held, err := endedRunHeldOnFault(r, faults, m.ItemID, m.RunID, work); err != nil {
					return nil, nil, err
				} else if held {
					continue
				}
				label := exclusiveRunLabel(m.RunID, m.ItemID, "lane:", row.laneID)
				busyBlockers = append(busyBlockers, exclusiveBlocker{label: label, itemID: m.ItemID})
				if exclusiveByID[m.ItemID] {
					activeExclusive = append(activeExclusive, exclusiveBlocker{label: label, itemID: m.ItemID})
				}
			}
			continue
		}
		work := lookupPendingWork(works, byRun, "", runID, row.laneID)
		itemID := ""
		if work != nil {
			itemID = work.Decision.ItemID
		} else if runID != "" {
			if resolved, qErr := runItemID(r, runID); qErr == nil && resolved != "" {
				itemID = resolved
			}
		}
		if itemID == "" && !isPoolLaneName(row.laneID) {
			itemID = row.laneID
		}
		if held, err := endedRunHeldOnFault(r, faults, itemID, runID, work); err != nil {
			return nil, nil, err
		} else if held {
			continue
		}
		label := exclusiveRunLabel(runID, itemID, "lane:", row.laneID)
		busyBlockers = append(busyBlockers, exclusiveBlocker{label: label, itemID: itemID})
		if itemID != "" && exclusiveByID[itemID] {
			activeExclusive = append(activeExclusive, exclusiveBlocker{label: label, itemID: itemID})
		}
	}

	gateRunsSeen := map[string]bool{}
	for itemID, work := range works {
		if work == nil || work.Done {
			continue
		}
		if work.Candidate != nil && (work.Examining || work.Examiner != nil) {
			runID := work.Candidate.RunID
			if runID == "" {
				runID = workRunID(work)
			}
			if runID != "" {
				gateRunsSeen[runID] = true
			}
			gateLabel := "gate:" + exclusiveRunLabel(runID, itemID, "", itemID)
			busyBlockers = append(busyBlockers, exclusiveBlocker{label: gateLabel, itemID: itemID})
			if exclusiveByID[itemID] {
				activeExclusive = append(activeExclusive, exclusiveBlocker{label: gateLabel, itemID: itemID})
			}
		}
		if !exclusiveByID[itemID] {
			continue
		}
		if work.JudgeLanded || work.BoundaryFailed || work.DirtyHold != nil || work.RedCapHold != nil || work.RepairHold != nil || work.GateStall != nil || work.RunLost != "" || work.DesignQuotaBackend != "" {
			continue
		}
		var st string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&st); err == nil {
			if st == "closed" || st == StateLanded || st == "resolved-elsewhere" {
				continue
			}
		}
		if _, held := faults[itemID]; held {
			if work.Candidate != nil {
				continue
			}
			if finished, err := workCurrentNodeTerminal(r, work); err != nil {
				return nil, nil, err
			} else if finished {
				continue
			}
		}
		if work.Candidate != nil {
			if !work.Gated && !work.Examining && work.Examiner == nil {
				failed, err := candidateHasFailedVerdict(r, work.Candidate.RunID)
				if err != nil {
					return nil, nil, err
				}
				if !failed {
					label := exclusiveRunLabel(work.Candidate.RunID, itemID, "", itemID)
					activeExclusive = append(activeExclusive, exclusiveBlocker{label: label, itemID: itemID})
				}
			}
			continue
		}
		if work.Ready {
			paused, err := pausedPendingWork(r, work)
			if err != nil {
				return nil, nil, err
			}
			if !paused {
				label := exclusiveRunLabel(workRunID(work), itemID, "", itemID)
				activeExclusive = append(activeExclusive, exclusiveBlocker{label: label, itemID: itemID})
			}
			continue
		}
		if leasedLanes[work.Decision.LaneID] || work.LaneReleased || work.LaneBusyByOther || work.Orphaned {
			continue
		}
		paused, err := pausedPendingWork(r, work)
		if err != nil {
			return nil, nil, err
		}
		if paused {
			continue
		}
		finished, err := workCurrentNodeTerminal(r, work)
		if err != nil {
			return nil, nil, err
		}
		if finished {
			label := exclusiveRunLabel(workRunID(work), itemID, "", itemID)
			activeExclusive = append(activeExclusive, exclusiveBlocker{label: label, itemID: itemID})
		}
	}

	cutoffMS, err := liveSessionEventCutoffMS(r)
	if err != nil {
		return nil, nil, err
	}

	if err := appendStoreGateBlockers(r, cutoffMS, byRun, exclusiveByID, gateRunsSeen, &activeExclusive, &busyBlockers); err != nil {
		return nil, nil, err
	}
	if tick.GatesInFlight > len(gateRunsSeen) {
		busyBlockers = append(busyBlockers, exclusiveBlocker{label: "gate", itemID: ""})
	}

	if err := appendStoreBaseReplayBlockers(r, cutoffMS, tick.baseReplaysInFlight, &busyBlockers); err != nil {
		return nil, nil, err
	}
	if err := appendStoreTrunkProofBlockers(r, cutoffMS, tick.trunkProofInFlight, &busyBlockers); err != nil {
		return nil, nil, err
	}

	return activeExclusive, busyBlockers, nil
}

func appendStoreGateBlockers(r *store.Reader, cutoffMS int64, byRun map[string]*pendingWork, exclusiveByID, gateRunsSeen map[string]bool, activeExclusive, busyBlockers *[]exclusiveBlocker) error {
	rows, err := r.Query(
		`SELECT seq, ts, COALESCE(object_id, ''), payload FROM events INDEXED BY events_by_kind WHERE kind = ? ORDER BY seq DESC LIMIT 32`,
		GateStartedKind,
	)
	if err != nil {
		return err
	}
	type startedGate struct {
		seq     int64
		runID   string
		payload []byte
	}
	var candidates []startedGate
	for rows.Next() {
		var seq, createdAt int64
		var objID string
		var payload []byte
		if err := rows.Scan(&seq, &createdAt, &objID, &payload); err != nil {
			rows.Close()
			return err
		}
		if createdAt < cutoffMS {
			break
		}
		if objID != "" && !gateRunsSeen[objID] {
			candidates = append(candidates, startedGate{seq: seq, runID: objID, payload: append([]byte(nil), payload...)})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, c := range candidates {
		if gateRunsSeen[c.runID] {
			continue
		}
		var ended bool
		err := r.QueryRow(
			`SELECT EXISTS(SELECT 1 FROM events INDEXED BY events_by_object WHERE object_id = ? AND seq > ? AND kind IN (?, ?, ?, ?))`,
			c.runID, c.seq, GateVerdictKind, LegacyGateVerdictKind, examinationDoneKind, examinationReleasedKind,
		).Scan(&ended)
		if err != nil {
			return err
		}
		if ended {
			continue
		}
		var gp gateStartedPayload
		_ = json.Unmarshal(c.payload, &gp)
		itemID := gp.ItemID
		if itemID == "" && byRun != nil && byRun[c.runID] != nil {
			itemID = byRun[c.runID].Decision.ItemID
		}
		if itemID == "" {
			itemID, _ = runItemID(r, c.runID)
		}
		gateRunsSeen[c.runID] = true
		label := "gate:" + exclusiveRunLabel(c.runID, itemID, "", c.runID)
		*busyBlockers = append(*busyBlockers, exclusiveBlocker{label: label, itemID: itemID})
		if itemID != "" && exclusiveByID[itemID] {
			*activeExclusive = append(*activeExclusive, exclusiveBlocker{label: label, itemID: itemID})
		}
	}
	return nil
}

func appendStoreBaseReplayBlockers(r *store.Reader, cutoffMS int64, inFlight []exclusiveBlocker, busyBlockers *[]exclusiveBlocker) error {
	seen := map[string]bool{}
	for _, b := range inFlight {
		if b.label != "" && !seen[b.label] {
			seen[b.label] = true
			*busyBlockers = append(*busyBlockers, b)
		}
	}
	var minIdleSeq int64
	var idleCreatedAt int64
	err := r.QueryRow(
		`SELECT seq, ts FROM events INDEXED BY events_by_kind WHERE kind = ? AND json_valid(payload) AND COALESCE(json_extract(payload, '$.active_replays'), 0) = 0 ORDER BY seq DESC LIMIT 1`,
		BaseReplayEndedKind,
	).Scan(&minIdleSeq, &idleCreatedAt)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	rows, err := r.Query(
		`SELECT seq, ts, payload FROM events INDEXED BY events_by_kind WHERE kind = ? AND seq > ? ORDER BY seq ASC`,
		BaseReplayStartedKind, minIdleSeq,
	)
	if err != nil {
		return err
	}
	type replayKey struct {
		runID   string
		baseSHA string
	}
	type replayEntry struct {
		count  int
		itemID string
	}
	open := map[replayKey]*replayEntry{}
	var order []replayKey
	for rows.Next() {
		var seq, createdAt int64
		var raw []byte
		if err := rows.Scan(&seq, &createdAt, &raw); err != nil {
			rows.Close()
			return err
		}
		if createdAt < cutoffMS {
			continue
		}
		var p BaseReplayStartedPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			continue
		}
		k := replayKey{runID: p.RunID, baseSHA: p.BaseSHA}
		e := open[k]
		if e == nil {
			e = &replayEntry{itemID: p.ItemID}
			open[k] = e
			order = append(order, k)
		}
		e.count++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(open) == 0 {
		return nil
	}
	endRows, err := r.Query(
		`SELECT ts, payload FROM events INDEXED BY events_by_kind WHERE kind = ? AND seq > ? ORDER BY seq ASC`,
		BaseReplayEndedKind, minIdleSeq,
	)
	if err != nil {
		return err
	}
	defer endRows.Close()
	for endRows.Next() {
		var createdAt int64
		var raw []byte
		if err := endRows.Scan(&createdAt, &raw); err != nil {
			return err
		}
		if createdAt < cutoffMS {
			continue
		}
		var p BaseReplayEndedPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			continue
		}
		if e := open[replayKey{runID: p.RunID, baseSHA: p.BaseSHA}]; e != nil && e.count > 0 {
			e.count--
		}
	}
	if err := endRows.Err(); err != nil {
		return err
	}
	for _, k := range order {
		e := open[k]
		if e == nil || e.count <= 0 {
			continue
		}
		target := k.runID
		if target == "" {
			target = shortSHA(k.baseSHA)
		}
		if target == "" {
			target = "active"
		}
		label := "base-replay:" + target
		if !seen[label] {
			seen[label] = true
			*busyBlockers = append(*busyBlockers, exclusiveBlocker{label: label, itemID: e.itemID})
		}
	}
	return nil
}

func appendStoreTrunkProofBlockers(r *store.Reader, cutoffMS int64, inFlightTip string, busyBlockers *[]exclusiveBlocker) error {
	seen := map[string]bool{}
	add := func(tip string) {
		label := "trunk-proof"
		if tip != "" && tip != "running" {
			label = "trunk-proof:" + shortSHA(tip)
		}
		if !seen[label] {
			seen[label] = true
			*busyBlockers = append(*busyBlockers, exclusiveBlocker{label: label, itemID: ""})
		}
	}
	if inFlightTip != "" {
		add(inFlightTip)
	}
	var createdAt int64
	var raw []byte
	err := r.QueryRow(
		`SELECT ts, payload FROM events INDEXED BY events_by_kind WHERE kind = ? ORDER BY seq DESC LIMIT 1`,
		heavyrun.HeavyProgressKind,
	).Scan(&createdAt, &raw)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if createdAt < cutoffMS {
		return nil
	}
	var fact heavyrun.HeavyProgressFact
	if err := json.Unmarshal(raw, &fact); err != nil {
		return nil
	}
	if fact.Phase != "" && fact.Phase != "ended" {
		add(fact.TipSHA)
	}
	return nil
}

func collectActiveExclusiveItems(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, exclusiveByID map[string]bool, excludeItemID string) ([]string, error) {
	activeExcl, _, err := collectExclusiveState(r, at, works, byRun, exclusiveByID, Pass{})
	if err != nil {
		return nil, err
	}
	return filterExclusiveBlockers(activeExcl, excludeItemID), nil
}

func collectExclusiveBusyBlockers(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, exclusiveByID map[string]bool, tick Pass, excludeItemID string) ([]string, error) {
	_, busy, err := collectExclusiveState(r, at, works, byRun, exclusiveByID, tick)
	if err != nil {
		return nil, err
	}
	return filterExclusiveBlockers(busy, excludeItemID), nil
}

// collectActiveExpressAgents returns the express agent runs in progress in item-worktree
// mode (run key to lane id): leased, unexpired item lanes of express items, less command
// runs and candidates that are in the gate rather than an agent.
func collectActiveExpressAgents(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, expressByID map[string]bool) (map[string]string, error) {
	rawLanes, err := readRawLanes(r)
	if err != nil {
		return nil, err
	}
	var candidateIDs []string
	seen := map[string]bool{}
	for _, row := range rawLanes {
		if row.state == LaneStateLeased && expressByID[row.laneID] && !seen[row.laneID] {
			seen[row.laneID] = true
			candidateIDs = append(candidateIDs, row.laneID)
		}
	}
	blockedOrSettledItems, err := readBlockedOrSettledItemIDs(r, candidateIDs)
	if err != nil {
		return nil, err
	}
	active := map[string]string{}
	nowMS := at.UnixMilli()
	for _, row := range rawLanes {
		if row.state != LaneStateLeased || !expressByID[row.laneID] || blockedOrSettledItems[row.laneID] {
			continue
		}
		if row.leasedUntil.Valid && row.leasedUntil.Int64 <= nowMS {
			continue
		}
		runID := row.runID.String
		if work := lookupPendingWork(works, byRun, "", runID, row.laneID); work != nil {
			if isCommandRunInWork(work, runID) {
				continue
			}
			if inGate, err := candidateInGateNotAgent(r, work, row.laneID, runID, row.laneID); err != nil {
				return nil, err
			} else if inGate {
				continue
			}
		}
		key := runID
		if key == "" {
			key = "lane:" + row.laneID
		}
		active[key] = row.laneID
	}
	return active, nil
}
