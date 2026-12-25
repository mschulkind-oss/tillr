package planner

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const judgeRequestKind = "drain.judge.request"

var pausedPendingWorkFn func(*store.Reader, *PendingWork) (bool, error)

// RegisterPausedPendingWork wires pausedPendingWork from drain until pass.go is extracted.
func RegisterPausedPendingWork(fn func(*store.Reader, *PendingWork) (bool, error)) {
	pausedPendingWorkFn = fn
}

type RawLaneRow struct {
	LaneID      string
	State       string
	RunID       sql.NullString
	LeasedUntil sql.NullInt64
}

func ReadRawLanes(r *store.Reader) ([]RawLaneRow, error) {
	rows, err := r.Query(`SELECT lane_id, state, run_id, leased_until FROM lanes ORDER BY lane_id`)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	var out []RawLaneRow
	for rows.Next() {
		var row RawLaneRow
		if err := rows.Scan(&row.LaneID, &row.State, &row.RunID, &row.LeasedUntil); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
	}
	return out, nil
}

func IsJudgeRunForItem(r *store.Reader, runID, itemID, laneID string) (bool, error) {
	if runID == "" || itemID == "" {
		return false, nil
	}
	var reqItem, reqLane sql.NullString
	err := r.QueryRow(
		`SELECT json_extract(payload,'$.item_id'), json_extract(payload,'$.request.lane_id')
		 FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`,
		judgeRequestKind, runID,
	).Scan(&reqItem, &reqLane)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !reqItem.Valid || reqItem.String != itemID {
		return false, nil
	}
	if laneID != "" && reqLane.Valid && reqLane.String != "" && reqLane.String != laneID {
		return false, nil
	}
	return true, nil
}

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
func CollectActiveOrdinaryAgents(r *store.Reader, at time.Time, works, byRun map[string]*PendingWork, expressByID map[string]bool, liveRuns map[string]bool) (map[string]string, error) {
	ordinary, _, err := CollectActiveAgentPools(r, at, works, byRun, expressByID, liveRuns)
	return ordinary, err
}

func CollectActiveAgentPools(r *store.Reader, at time.Time, works, byRun map[string]*PendingWork, expressByID map[string]bool, liveRuns map[string]bool) (map[string]string, map[string]string, error) {
	active := map[string]string{}
	mechanic := map[string]string{}
	mechanicItems, err := ReadMechanicItemIDs(r)
	if err != nil {
		return nil, nil, err
	}
	isMechanic := func(itemID string, work *PendingWork, seatOverride string) bool {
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
	rawLanes, err := ReadRawLanes(r)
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
		addFaultScope(itemID, WorkRunID(w))
	}
	for _, members := range roByLease {
		for _, m := range members {
			addFaultScope(m.ItemID, m.RunID)
		}
	}
	for _, row := range rawLanes {
		if row.State != drainmodel.LaneStateLeased {
			continue
		}
		runID := row.RunID.String
		if !drainmodel.IsPoolLaneName(row.LaneID) {
			addFaultScope(row.LaneID, runID)
		} else {
			addFaultScope("", runID)
		}
		if runID != "" {
			if w := LookupPendingWork(works, byRun, "", runID, row.LaneID); w != nil {
				addFaultScope(w.Decision.ItemID, runID)
			} else if itemID, qErr := RunItemID(r, runID); qErr == nil && itemID != "" {
				addFaultScope(itemID, runID)
			}
		}
	}
	faults, err := runhistory.ReadItemFaultsForItems(r, faultItemIDs, faultRunIDs)
	if err != nil {
		return nil, nil, err
	}
	settledItems, err := ReadSettledItemIDs(r, faultItemIDs)
	if err != nil {
		return nil, nil, err
	}

	// An item held settle-failed has no live agent to wait on: its stale run
	// must not keep a berth, the same as a settled item.
	for itemID, f := range faults {
		if f.Reason == runhistory.ReasonSettleFailed {
			settledItems[itemID] = true
		}
	}

	// A planner-recorded settle-failed hold (no runhistory.ItemFault record) has no live
	// agent to wait on either.
	settleHeld, err := ReadPlannerSettleFailedHoldsForItems(r, faultItemIDs)
	if err != nil {
		return nil, nil, err
	}
	for itemID := range settleHeld {
		settledItems[itemID] = true
	}

	nowMS := at.UnixMilli()
	leasedLanes := map[string]bool{}
	for _, row := range rawLanes {
		if row.State != drainmodel.LaneStateLeased {
			continue
		}
		if row.LeasedUntil.Valid && row.LeasedUntil.Int64 <= nowMS {
			continue
		}
		leasedLanes[row.LaneID] = true
		if row.LaneID == drainmodel.CodeAuditLane || drainmodel.IsExpressLane(row.LaneID) || strings.HasPrefix(row.LaneID, "desk-") || expressByID[row.LaneID] {
			continue
		}
		runID := row.RunID.String
		if unlaunched, err := unlaunchedStageFailedClaim(r, faults, runID); err != nil {
			return nil, nil, err
		} else if unlaunched {
			continue
		}
		if members := roByLease[runhistory.LeaseRunKey{LaneID: row.LaneID, GroupID: runID}]; len(members) > 0 {
			for _, m := range members {
				if expressByID[m.ItemID] || settledItems[m.ItemID] {
					continue
				}
				work := LookupPendingWork(works, byRun, m.ItemID, m.RunID, row.LaneID)
				if work != nil && IsCommandRunInWork(work, m.RunID) {
					continue
				}
				if noBerth, err := runHoldsNoPoolBerth(r, at, m.RunID, work, liveRuns); err != nil {
					return nil, nil, err
				} else if noBerth {
					continue
				}
				if held, err := EndedRunHeldOnFault(r, faults, m.ItemID, m.RunID, work); err != nil {
					return nil, nil, err
				} else if held {
					continue
				}
				if isMechanic(m.ItemID, work, "") {
					mechanic[m.RunID] = row.LaneID
				} else {
					active[m.RunID] = row.LaneID
				}
			}
			continue
		}
		work := LookupPendingWork(works, byRun, "", runID, row.LaneID)
		itemID := ""
		if work != nil {
			itemID = work.Decision.ItemID
			if expressByID[itemID] {
				continue
			}
			if IsCommandRunInWork(work, runID) {
				continue
			}
			if inGate, err := CandidateInGateNotAgent(r, work, itemID, runID, row.LaneID); err != nil {
				return nil, nil, err
			} else if inGate {
				continue
			}
		} else if !drainmodel.IsPoolLaneName(row.LaneID) {
			itemID = row.LaneID
		} else if runID != "" {
			if resolved, qErr := RunItemID(r, runID); qErr == nil && resolved != "" {
				itemID = resolved
			}
		}
		if itemID != "" && (expressByID[itemID] || settledItems[itemID]) {
			continue
		}
		if stale, err := staleDrainingHold(r, faults, itemID, runID, work); err != nil {
			return nil, nil, err
		} else if stale {
			continue
		}
		if noBerth, err := runHoldsNoPoolBerth(r, at, runID, work, liveRuns); err != nil {
			return nil, nil, err
		} else if noBerth {
			continue
		}
		if held, err := EndedRunHeldOnFault(r, faults, itemID, runID, work); err != nil {
			return nil, nil, err
		} else if held {
			continue
		}
		if isSyntheticWorkflowRestartRun(work, runID) {
			rec, err := runhistory.TerminalRecord(r, runID)
			if err != nil {
				return nil, nil, err
			}
			if rec != nil {
				continue
			}
		}
		key := runID
		if key == "" {
			key = "lane:" + row.LaneID
		}
		if isMechanic(itemID, work, "") {
			mechanic[key] = row.LaneID
		} else {
			active[key] = row.LaneID
		}
	}

	// Keep ordinary workflows continuing between two nodes in the count across
	// both the settle pass (before nodeAdvancedKind) and the ready pass (after
	// nodeAdvancedKind, before the next node's lease is claimed).
	var unleasedItemIDs []string
	for itemID, work := range works {
		if work == nil || work.Done || work.LaneReleased || work.LaneBusyByOther {
			continue
		}
		if expressByID[itemID] || settledItems[itemID] {
			continue
		}
		if lane := work.Decision.LaneID; lane != "" && !leasedLanes[lane] {
			unleasedItemIDs = append(unleasedItemIDs, itemID)
		}
	}
	heldReadyItems, err := ReadHeldReadyItemIDs(r, unleasedItemIDs)
	if err != nil {
		return nil, nil, err
	}
	condWaits := map[string][]item.ConditionWait{}
	if len(unleasedItemIDs) > 0 {
		condWaits, err = conditionhold.Load(r)
		if err != nil {
			return nil, nil, err
		}
	}

	for itemID, work := range works {
		if work == nil || work.Done || work.LaneReleased || work.LaneBusyByOther {
			continue
		}
		if work.Candidate != nil || work.BoundaryFailed {
			continue
		}
		if work.DirtyHold != nil || work.RedCapHold != nil || work.RepairHold != nil || work.GateStall != nil || work.RunLost != "" || work.DesignQuotaBackend != "" {
			continue
		}
		if expressByID[itemID] || settledItems[itemID] {
			continue
		}
		lane := work.Decision.LaneID
		if lane == "" || drainmodel.IsExpressLane(lane) || strings.HasPrefix(lane, "desk-") {
			continue
		}
		if !leasedLanes[lane] {
			if heldReadyItems[itemID] || len(condWaits[itemID]) > 0 {
				continue
			}
			paused, err := UnleasedWorkflowPausedByDispatchScope(r, work, liveRuns)
			if err != nil {
				return nil, nil, err
			}
			if paused {
				continue
			}
		}
		if _, held := faults[itemID]; held {
			if work.Ready && !leasedLanes[lane] {
				continue
			}
			if finished, err := WorkCurrentNodeTerminal(r, work); err != nil {
				return nil, nil, err
			} else if finished {
				continue
			}
		}
		if work.Decision.Workflow == nil {
			if drainmodel.IsPoolLaneName(lane) || leasedLanes[lane] {
				continue
			}
			paused, err := pausedPendingWorkFn(r, work)
			if err != nil {
				return nil, nil, err
			}
			if paused {
				continue
			}
			finished, err := WorkCurrentNodeHandedOff(r, work)
			if err != nil {
				return nil, nil, err
			}
			if !finished {
				continue
			}
			key := WorkRunID(work)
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
			if !leasedLanes[lane] {
				paused, err := pausedPendingWorkFn(r, work)
				if err != nil {
					return nil, nil, err
				}
				if paused {
					continue
				}
			}
			nodes := ParallelNodes(work.Decision)
			for _, node := range nodes {
				if node.RunRequest == nil || IsCommandDecision(node) {
					continue
				}
				if len(nodes) > 1 || !leasedLanes[lane] {
					rec, err := runhistory.TerminalRecord(r, node.RunRequest.RunID)
					if err != nil {
						return nil, nil, err
					}
					if rec != nil {
						continue
					}
				}
				if !leasedLanes[lane] {
					noBerth, err := runHoldsNoPoolBerth(r, at, node.RunRequest.RunID, work, liveRuns)
					if err != nil {
						return nil, nil, err
					}
					if noBerth {
						continue
					}
				}
				if isSyntheticWorkflowRestartRun(work, node.RunRequest.RunID) {
					running, err := runHasRunningRow(r, node.RunRequest.RunID)
					if err != nil {
						return nil, nil, err
					}
					if !running {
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
		paused, err := pausedPendingWorkFn(r, work)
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
		finished, err := WorkCurrentNodeHandedOff(r, work)
		if err != nil {
			return nil, nil, err
		}
		if !finished {
			continue
		}
		hasNext, err := WorkflowHasNextAgentStage(r, work.Decision)
		if err != nil {
			return nil, nil, err
		}
		if !hasNext && drainmodel.IsPoolLaneName(lane) {
			continue
		}
		if isSyntheticWorkflowRestartRun(work, WorkRunID(work)) {
			continue
		}
		key := WorkRunID(work)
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

// UnleasedWorkflowPausedByDispatchScope reports whether an unleased continuation
// keeps its checkout but holds no capacity. Scope holds are report-only, so the
// dispatch history alone cannot establish whether the continuation is paused.
func UnleasedWorkflowPausedByDispatchScope(r *store.Reader, work *PendingWork, liveRuns map[string]bool) (bool, error) {
	d := work.Decision
	if d.Workflow == nil || d.NodeIndex < 1 || d.LaneID == "" || work.Candidate != nil {
		return false, nil
	}
	if !work.Ready {
		if d.RunRequest == nil || !evaluatorNode(d) {
			return false, nil
		}
		// A finished evaluator can settle even while intake is paused.
		if rec, err := runhistory.TerminalRecord(r, d.RunRequest.RunID); err != nil || rec != nil {
			return false, err
		}
	}
	for _, node := range ParallelNodes(d) {
		if node.RunRequest == nil {
			continue
		}
		runID := node.RunRequest.RunID
		if liveRuns[runID] {
			return false, nil
		}
		if live, err := runHasProvablyLiveRunner(r, runID, work); err != nil || live {
			return false, err
		}
	}
	reason, err := HeldByDispatchScope(r, d.ItemID)
	return reason != "", err
}

// runHoldsNoPoolBerth reports whether a leased run must not count against an
// ordinary or express pool cap. A run that has already ended (exited, failed
// to start, timed out, or interrupted) has finished and holds no berth. A run
// whose item is condition-parked holds no berth either, whatever its worker's
// liveness: a parked item is waiting on an outside condition, not doing work,
// so its row never counts against the pool cap. A run still marked running and
// not parked keeps its berth while its recorded runner PID is live, or while
// liveRuns (the run IDs live processes carry, read by the caller) names it.
// Otherwise it gives up its berth when its runner is provably gone: a recorded
// PID with a start marker that is dead, or a row with no PID (or a positive PID
// without a start marker) whose PID no longer exists, in the same loop domain.
// A nil liveRuns means liveness is unknown: the berth is kept.
func runHoldsNoPoolBerth(r *store.Reader, at time.Time, runID string, work *PendingWork, liveRuns map[string]bool) (bool, error) {
	if runID == "" {
		return false, nil
	}
	var state string
	var runnerPID, startedAtMS int64
	var runnerStart sql.NullString
	err := r.QueryRow(`SELECT state, COALESCE(runner_pid, 0), runner_start, COALESCE(started_at, 0) FROM runs WHERE run_id = ?`, runID).Scan(&state, &runnerPID, &runnerStart, &startedAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch state {
	case run.StateExited, run.StateFailedToStart, run.StateTimedOut, run.StateInterrupted:
		return true, nil
	case run.StateRunning:
		parked, err := runItemConditionParked(r, runID)
		if err != nil {
			return false, err
		}
		if parked {
			return true, nil
		}
		if liveRuns[runID] {
			return false, nil
		}
		if runnerPID > 0 && runnerStart.String != "" {
			live, err := run.RunnerProcessLive(int(runnerPID), runnerStart.String)
			if err != nil {
				// Liveness is unknown: keep the berth rather than free a live worker's slot.
				return false, nil
			}
			if live {
				return false, nil
			}
		} else if liveRuns == nil || (runnerPID > 0 && pidExists(int(runnerPID))) {
			// Process liveness is unknown, or the recorded PID exists without a start
			// marker to verify its identity: keep the berth.
			return false, nil
		}
		// A PID-less row past spawn grace cannot still be a worker launch. Its
		// prior-domain owner must not pin a ghost berth indefinitely.
		if runnerPID <= 0 && startedAtMS > 0 && at.Sub(time.UnixMilli(startedAtMS)) >= procguard.NoPIDSpawnGrace {
			return true, nil
		}
		// No live worker backs this row.
		otherDomain, err := runOwnedByOtherDomain(r, runID, work)
		if err != nil {
			return false, err
		}
		return !otherDomain, nil
	}
	return false, nil
}

// runItemConditionParked reports whether the item a run belongs to is held by an
// active outside condition wait.
func runItemConditionParked(r *store.Reader, runID string) (bool, error) {
	var itemID string
	if err := r.QueryRow(`SELECT COALESCE(item_id, '') FROM runs WHERE run_id = ?`, runID).Scan(&itemID); err != nil {
		return false, err
	}
	if itemID == "" {
		return false, nil
	}
	waits, err := conditionhold.Load(r)
	if err != nil {
		return false, err
	}
	return len(waits[itemID]) > 0, nil
}

// pidExists reports whether a process with pid exists (EPERM means it exists but is not ours).
func pidExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func runHasProvablyLiveRunner(r *store.Reader, runID string, work *PendingWork) (bool, error) {
	if runID == "" {
		return false, nil
	}
	var state string
	var runnerPID int64
	var runnerStart sql.NullString
	err := r.QueryRow(`SELECT state, COALESCE(runner_pid, 0), runner_start FROM runs WHERE run_id = ?`, runID).Scan(&state, &runnerPID, &runnerStart)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if state != run.StateRunning || runnerPID <= 0 || runnerStart.String == "" {
		return false, nil
	}
	live, err := run.RunnerProcessLive(int(runnerPID), runnerStart.String)
	if err != nil {
		return false, nil
	}
	if live {
		return true, nil
	}
	return runOwnedByOtherDomain(r, runID, work)
}

func runOwnedByOtherDomain(r *store.Reader, runID string, work *PendingWork) (bool, error) {
	here, err := presence.CurrentOwner()
	if err != nil || here == nil {
		return false, nil
	}
	if work != nil {
		return presence.FromOtherDomain(work.Owner, here) || presence.FromOtherDomain(work.Examiner, here), nil
	}
	if r == nil || runID == "" {
		return false, nil
	}
	var rawOwner, rawExaminer sql.NullString
	err = r.QueryRow(
		`SELECT json_extract(payload,'$.loop_owner'), json_extract(payload,'$.examination_owner')
		 FROM events WHERE kind IN ('drain.started','drain.node-advanced','drain.graph-changed') AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`,
		runID,
	).Scan(&rawOwner, &rawExaminer)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, raw := range []sql.NullString{rawOwner, rawExaminer} {
		if !raw.Valid || raw.String == "" || raw.String == "null" {
			continue
		}
		var owner presence.Owner
		if json.Unmarshal([]byte(raw.String), &owner) == nil && presence.FromOtherDomain(&owner, here) {
			return true, nil
		}
	}
	return false, nil
}

func isSyntheticWorkflowRestartRun(work *PendingWork, runID string) bool {
	return work != nil && work.Decision.WorkflowRestart && strings.HasSuffix(runID, "-restart")
}

func runHasRunningRow(r *store.Reader, runID string) (bool, error) {
	if r == nil || runID == "" {
		return false, nil
	}
	var state string
	err := r.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, runID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return state == run.StateRunning, nil
}

func ReadMechanicItemIDs(r *store.Reader) (map[string]bool, error) {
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

func ReadSettledItemIDs(r *store.Reader, itemIDs []string) (map[string]bool, error) {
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
		rows, err := r.Query(`SELECT item_id FROM items WHERE item_id IN (`+placeholders+`) AND state IN ('closed', 'landed', 'resolved-elsewhere')`, args...)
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

// ReadHeldReadyItemIDs returns the subset of itemIDs whose unleased ready
// workflow node cannot dispatch on the next pass because the item is held
// behind the active milestone cutoff, is blocked on a non-design waiter (such
// as owner or another item), is blocked on the design waiter with an open owner
// question (an unoverridden recorded question wait), or has an unfinished
// blocked_by dependency edge, or is held by the latest intake-source-paused
// dispatch decision. A design-waiter block without a recorded question wait (and
// ahead of cutoff) is not held: the design seat must dispatch.
func ReadHeldReadyItemIDs(r *store.Reader, itemIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	below, cutoffActive, err := BelowMilestoneCutoffIDs(r)
	if err != nil {
		return nil, err
	}
	if cutoffActive {
		for _, id := range itemIDs {
			if below[id] {
				out[id] = true
			}
		}
	}
	var designBlocked []string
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
		ph := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")

		rows, err := r.Query(`SELECT item_id, state, COALESCE(waiting_on, '') FROM items WHERE item_id IN (`+ph+`)`, args...)
		if err != nil && !strings.Contains(err.Error(), "no such column") {
			return nil, err
		}
		if err == nil {
			for rows.Next() {
				var id, state, rawWait string
				if err := rows.Scan(&id, &state, &rawWait); err != nil {
					rows.Close()
					return nil, err
				}
				if state == drainmodel.StateBlocked && rawWait != "" {
					var wait item.WaitingOn
					if uErr := json.Unmarshal([]byte(rawWait), &wait); uErr == nil && wait.Waiter != "" {
						if wait.Waiter != "design" {
							out[id] = true
						} else {
							designBlocked = append(designBlocked, id)
						}
					}
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, err
			}
			rows.Close()
		}

		holdArgs := make([]any, 0, len(batch)+3)
		holdArgs = append(holdArgs, args...)
		holdArgs = append(holdArgs, drainmodel.ActionHold, drainmodel.ReasonIntakeSourcePaused, drainmodel.ReasonIntakeSourcePaused+": %")
		holdRows, err := r.Query(`SELECT d.item_id FROM dispatches d
			WHERE d.item_id IN (`+ph+`)
			AND d.action = ? AND (d.reason = ? OR d.reason LIKE ?)
			AND d.decision_id = (SELECT d2.decision_id FROM dispatches d2 WHERE d2.item_id = d.item_id ORDER BY d2.dispatched_at DESC, d2.decision_id DESC LIMIT 1)`, holdArgs...)
		if err != nil && !strings.Contains(err.Error(), "no such table:") {
			return nil, err
		}
		if err == nil {
			for holdRows.Next() {
				var id string
				if err := holdRows.Scan(&id); err != nil {
					holdRows.Close()
					return nil, err
				}
				out[id] = true
			}
			if err := holdRows.Err(); err != nil {
				holdRows.Close()
				return nil, err
			}
			holdRows.Close()
		}

		edgeArgs := make([]any, 0, len(batch)+1)
		edgeArgs = append(edgeArgs, args...)
		edgeArgs = append(edgeArgs, item.EdgeKindBlockedBy)
		edgeRows, err := r.Query(`SELECT DISTINCT e.item_id
			FROM item_edges e
			JOIN items t ON t.item_id = e.blocked_by
			WHERE e.item_id IN (`+ph+`)
			  AND COALESCE(NULLIF(e.kind, ''), 'blocked_by') = ?
			  AND t.state NOT IN ('closed', 'landed', 'resolved-elsewhere')`, edgeArgs...)
		if err != nil {
			return nil, err
		}
		for edgeRows.Next() {
			var id string
			if err := edgeRows.Scan(&id); err != nil {
				edgeRows.Close()
				return nil, err
			}
			out[id] = true
		}
		if err := edgeRows.Err(); err != nil {
			edgeRows.Close()
			return nil, err
		}
		edgeRows.Close()
	}
	if len(designBlocked) > 0 {
		waits, err := item.ReadQuestionWaits(r)
		if err != nil {
			return nil, err
		}
		for _, id := range designBlocked {
			if len(waits[id].Refs) > 0 {
				out[id] = true
			}
		}
	}
	return out, nil
}

// ReadPlannerSettleFailedHoldsForItems returns the subset of itemIDs whose latest
// dispatch decision is a hold with reason settle-failed, bare or followed by ": detail".
func ReadPlannerSettleFailedHoldsForItems(r *store.Reader, itemIDs []string) (map[string]bool, error) {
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
		args := make([]any, 0, len(batch)+3)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, drainmodel.ActionHold, runhistory.ReasonSettleFailed, runhistory.ReasonSettleFailed+": %")
		ph := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT d.item_id FROM dispatches d
			WHERE d.item_id IN (`+ph+`)
			  AND d.action = ? AND (d.reason = ? OR d.reason LIKE ?)
			  AND d.decision_id = (SELECT d2.decision_id FROM dispatches d2 WHERE d2.item_id = d.item_id ORDER BY d2.dispatched_at DESC, d2.decision_id DESC LIMIT 1)`, args...)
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
func ReadPlannerSettleFailedHolds(r *store.Reader) (map[string]bool, error) {
	rows, err := r.Query(`SELECT d.item_id FROM (
		SELECT DISTINCT item_id FROM dispatches
		WHERE action = ? AND (reason = ? OR reason LIKE ?)
	) c
	JOIN dispatches d ON d.decision_id = (
		SELECT d2.decision_id FROM dispatches d2 WHERE d2.item_id = c.item_id ORDER BY d2.dispatched_at DESC, d2.decision_id DESC LIMIT 1
	)
	WHERE d.action = ? AND (d.reason = ? OR d.reason LIKE ?)`,
		drainmodel.ActionHold, runhistory.ReasonSettleFailed, runhistory.ReasonSettleFailed+": %",
		drainmodel.ActionHold, runhistory.ReasonSettleFailed, runhistory.ReasonSettleFailed+": %",
	)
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

func RunItemID(r *store.Reader, runID string) (string, error) {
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

// staleDrainingHold reports whether a draining lane's item has no live worker to
// wait on: a stale-base hold, or an item blocked waiting on the owner. Such a lane
// keeps no ordinary berth unless its runner process is still provably live.
func staleDrainingHold(r *store.Reader, faults map[string]runhistory.ItemFault, itemID, runID string, work *PendingWork) (bool, error) {
	if itemID == "" {
		return false, nil
	}
	held := false
	if f, ok := faults[itemID]; ok && f.Reason == drainmodel.ReasonStaleBase {
		held = true
	} else {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, itemID).Scan(&state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, err
		}
		if state != drainmodel.StateBlocked {
			return false, nil
		}
		wait, _, err := item.ReadWaitingOn(r, itemID)
		if err != nil {
			return false, err
		}
		held = wait != nil && wait.Waiter == "owner"
	}
	if !held {
		return false, nil
	}
	live, err := runHasProvablyLiveRunner(r, runID, work)
	if err != nil {
		return false, err
	}
	return !live, nil
}

// unlaunchedStageFailedClaim reports whether a lease keyed by leaseID belongs to an unlaunched
// claim that a stage-failed fault names: the fault's run, or a reader of the read-only group
// the lease is keyed by, has no runs row, so it never launched and holds no pool berth
// (D-JL14, D-JL17, D-JL37). A stale lease for it is retracted by the drain's GC step.
func unlaunchedStageFailedClaim(r *store.Reader, faults map[string]runhistory.ItemFault, leaseID string) (bool, error) {
	if leaseID == "" {
		return false, nil
	}
	for _, f := range faults {
		if f.Reason != runhistory.ReasonStageFailed || f.RunID == "" {
			continue
		}
		if f.RunID != leaseID {
			var member bool
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM read_only_runs WHERE group_id=? AND run_id=?)`, leaseID, f.RunID).Scan(&member); err != nil {
				return false, err
			}
			if !member {
				continue
			}
		}
		var recorded bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE run_id=?)`, f.RunID).Scan(&recorded); err != nil {
			return false, err
		}
		if !recorded {
			return true, nil
		}
	}
	return false, nil
}

func EndedRunHeldOnFault(r *store.Reader, faults map[string]runhistory.ItemFault, itemID, runID string, work *PendingWork) (bool, error) {
	if len(faults) == 0 {
		return false, nil
	}
	if itemID == "" && work != nil {
		itemID = work.Decision.ItemID
	}
	if itemID == "" && runID != "" {
		var err error
		itemID, err = RunItemID(r, runID)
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
		rec, err := runhistory.TerminalRecord(r, runID)
		if err != nil {
			return false, err
		}
		if rec != nil {
			return true, nil
		}
	}
	if work != nil {
		return WorkCurrentNodeTerminal(r, work)
	}
	return false, nil
}

func LookupPendingWork(works, byRun map[string]*PendingWork, itemID, runID, laneID string) *PendingWork {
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
			if runID == "" || WorkMatchesRunID(w, runID) {
				return w
			}
		}
	}
	return nil
}

func WorkMatchesRunID(w *PendingWork, runID string) bool {
	if w == nil || runID == "" {
		return false
	}
	for _, node := range ParallelNodes(w.Decision) {
		if node.RunRequest != nil && (node.RunRequest.RunID == runID || node.RunRequest.ReadOnlyGroup == runID) {
			return true
		}
	}
	return false
}

func IsCommandDecision(d Decision) bool {
	return CommandStage(d) || (d.RunRequest != nil && d.RunRequest.Backend == "command")
}

func IsCommandRunInWork(work *PendingWork, runID string) bool {
	if work == nil {
		return false
	}
	if runID != "" {
		for _, node := range ParallelNodes(work.Decision) {
			if node.RunRequest != nil && node.RunRequest.RunID == runID {
				return IsCommandDecision(node)
			}
		}
	}
	return IsCommandDecision(work.Decision)
}

// candidateInGateNotAgent reports whether a leased lane belongs to a finished
// worker whose candidate is waiting for or running in its gate rather than an
// active agent judge or evaluator.
func CandidateInGateNotAgent(r *store.Reader, work *PendingWork, itemID, runID, laneID string) (bool, error) {
	if work == nil || work.Candidate == nil {
		return false, nil
	}
	if isJudge, err := IsJudgeRunForItem(r, runID, itemID, laneID); err != nil {
		return false, err
	} else if isJudge {
		return false, nil
	}
	if work.Candidate.Judge != nil && work.Candidate.Judge.Request.RunID == runID && work.Candidate.Judge.Request.Backend != "command" {
		return false, nil
	}
	if work.Candidate.Evaluator != nil && work.Candidate.Evaluator.RunID == runID && !IsCommandDecision(Decision{RunRequest: work.Candidate.Evaluator}) {
		return false, nil
	}
	return true, nil
}

func WorkCurrentNodeTerminal(r *store.Reader, work *PendingWork) (bool, error) {
	if work == nil {
		return false, nil
	}
	nodes := ParallelNodes(work.Decision)
	sawRequest := false
	for _, node := range nodes {
		if node.RunRequest == nil {
			continue
		}
		sawRequest = true
		rec, err := runhistory.TerminalRecord(r, node.RunRequest.RunID)
		if err != nil {
			return false, err
		}
		if rec == nil {
			return false, nil
		}
	}
	return sawRequest, nil
}

// WorkCurrentNodeHandedOff reports whether every current workflow node has a terminal
// record that ended without a timeout, interruption, failed start, or reclaimed lease,
// so an unleased item may still hand off to its next node. Such a node has no live
// handoff: holding a pool berth for it would starve dispatch.
func WorkCurrentNodeHandedOff(r *store.Reader, work *PendingWork) (bool, error) {
	if work == nil {
		return false, nil
	}
	sawRequest := false
	for _, node := range ParallelNodes(work.Decision) {
		if node.RunRequest == nil {
			continue
		}
		sawRequest = true
		rec, err := runhistory.TerminalRecord(r, node.RunRequest.RunID)
		if err != nil {
			return false, err
		}
		if rec == nil || endedWithoutHandoff(rec) {
			return false, nil
		}
	}
	return sawRequest, nil
}

// endedWithoutHandoff reports whether a terminal run record ended in a state that
// cannot be followed by the next workflow node.
func endedWithoutHandoff(rec *run.Record) bool {
	switch rec.State {
	case run.StateTimedOut, run.StateInterrupted, run.StateFailedToStart:
		return true
	}
	return rec.EndCause == run.EndLeaseReclaimed
}

func WorkflowHasOutgoingEdge(d Decision) bool {
	if d.Workflow == nil {
		return false
	}
	current := map[string]bool{}
	for _, node := range ParallelNodes(d) {
		if node.NodeIndex >= 0 && node.NodeIndex < len(d.Workflow.Stages) {
			current[d.Workflow.Stages[node.NodeIndex].ID] = true
		}
	}
	evalSlot := flowgraph.EvaluatorSlot(d.Workflow)
	for _, edge := range d.Workflow.Edges {
		if current[edge.From] && edge.To != evalSlot {
			return true
		}
	}
	return false
}

func WorkflowHasNextAgentStage(r *store.Reader, d Decision) (bool, error) {
	if d.Workflow == nil {
		return false, nil
	}
	evalSlot := flowgraph.EvaluatorSlot(d.Workflow)
	stageByID := make(map[string]workflow.WorkflowStage, len(d.Workflow.Stages))
	for _, s := range d.Workflow.Stages {
		stageByID[s.ID] = s
	}
	current := map[string]bool{}
	for _, node := range ParallelNodes(d) {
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
	outcomes, err := flowgraph.WorkflowOutcomes(r, d.ItemID, d.Attempt)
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

func ExpressByIDFromRows(items []ItemRow) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, row := range items {
		if row.Express {
			out[row.ItemID] = true
		}
	}
	return out
}

func ExpressByIDFromMap(items map[string]ItemRow) map[string]bool {
	out := make(map[string]bool, len(items))
	for id, row := range items {
		if row.Express {
			out[id] = true
		}
	}
	return out
}

func WorkRunID(w *PendingWork) string {
	if w == nil || w.Decision.RunRequest == nil {
		return ""
	}
	return w.Decision.RunRequest.RunID
}

func ExclusiveByIDFromRows(items []ItemRow) map[string]bool {
	out := make(map[string]bool)
	for _, row := range items {
		if row.Exclusive {
			out[row.ItemID] = true
		}
	}
	return out
}

func ReadExclusiveByID(r *store.Reader) (map[string]bool, error) {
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

func FilterExclusiveBlockers(list []ExclusiveBlocker, excludeItemID string) []string {
	if len(list) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, b := range list {
		if b.Label == "" {
			continue
		}
		if excludeItemID != "" && b.ItemID != "" && b.ItemID == excludeItemID {
			continue
		}
		if !seen[b.Label] {
			seen[b.Label] = true
			out = append(out, b.Label)
		}
	}
	sort.Strings(out)
	return out
}

func ExclusiveRunLabel(runID, itemID, fallbackPrefix, fallbackID string) string {
	if runID != "" {
		if itemID != "" && !strings.Contains(runID, itemID) {
			return runID + " (" + itemID + ")"
		}
		return runID
	}
	return fallbackPrefix + fallbackID
}

func LiveSessionEventCutoffMS(r *store.Reader) (int64, error) {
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

func CandidateHasFailedVerdict(r *store.Reader, runID string) (bool, error) {
	if runID == "" {
		return false, nil
	}
	var payload []byte
	err := r.QueryRow(
		`SELECT payload FROM events WHERE object_id = ? AND object_type = 'run' AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`,
		runID, storelog.GateVerdictKind, storelog.LegacyGateVerdictKind,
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
func CollectExclusiveState(r *store.Reader, at time.Time, works, byRun map[string]*PendingWork, exclusiveByID map[string]bool, tick Pass) ([]ExclusiveBlocker, []ExclusiveBlocker, error) {
	if len(exclusiveByID) == 0 {
		return nil, nil, nil
	}
	rawLanes, err := ReadRawLanes(r)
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
		addFaultScope(itemID, WorkRunID(w))
	}
	for _, members := range roByLease {
		for _, m := range members {
			addFaultScope(m.ItemID, m.RunID)
		}
	}
	for _, row := range rawLanes {
		if row.State != drainmodel.LaneStateLeased {
			continue
		}
		runID := row.RunID.String
		if !drainmodel.IsPoolLaneName(row.LaneID) {
			addFaultScope(row.LaneID, runID)
		} else {
			addFaultScope("", runID)
		}
		if runID != "" {
			if w := LookupPendingWork(works, byRun, "", runID, row.LaneID); w != nil {
				addFaultScope(w.Decision.ItemID, runID)
			} else if itemID, qErr := RunItemID(r, runID); qErr == nil && itemID != "" {
				addFaultScope(itemID, runID)
			}
		}
	}
	faults, err := runhistory.ReadItemFaultsForItems(r, faultItemIDs, faultRunIDs)
	if err != nil {
		return nil, nil, err
	}

	var activeExclusive, busyBlockers []ExclusiveBlocker
	nowMS := at.UnixMilli()
	leasedLanes := map[string]bool{}
	for _, row := range rawLanes {
		if row.State != drainmodel.LaneStateLeased {
			continue
		}
		if row.LeasedUntil.Valid && row.LeasedUntil.Int64 <= nowMS {
			continue
		}
		if row.LaneID == drainmodel.CodeAuditLane {
			continue
		}
		leasedLanes[row.LaneID] = true
		runID := row.RunID.String
		if unlaunched, err := unlaunchedStageFailedClaim(r, faults, runID); err != nil {
			return nil, nil, err
		} else if unlaunched {
			continue
		}
		if members := roByLease[runhistory.LeaseRunKey{LaneID: row.LaneID, GroupID: runID}]; len(members) > 0 {
			for _, m := range members {
				work := LookupPendingWork(works, byRun, m.ItemID, m.RunID, row.LaneID)
				if held, err := EndedRunHeldOnFault(r, faults, m.ItemID, m.RunID, work); err != nil {
					return nil, nil, err
				} else if held {
					continue
				}
				label := ExclusiveRunLabel(m.RunID, m.ItemID, "lane:", row.LaneID)
				busyBlockers = append(busyBlockers, ExclusiveBlocker{Label: label, ItemID: m.ItemID})
				if exclusiveByID[m.ItemID] {
					activeExclusive = append(activeExclusive, ExclusiveBlocker{Label: label, ItemID: m.ItemID})
				}
			}
			continue
		}
		work := LookupPendingWork(works, byRun, "", runID, row.LaneID)
		itemID := ""
		if work != nil {
			itemID = work.Decision.ItemID
		} else if runID != "" {
			if resolved, qErr := RunItemID(r, runID); qErr == nil && resolved != "" {
				itemID = resolved
			}
		}
		if itemID == "" && !drainmodel.IsPoolLaneName(row.LaneID) {
			itemID = row.LaneID
		}
		if held, err := EndedRunHeldOnFault(r, faults, itemID, runID, work); err != nil {
			return nil, nil, err
		} else if held {
			continue
		}
		label := ExclusiveRunLabel(runID, itemID, "lane:", row.LaneID)
		busyBlockers = append(busyBlockers, ExclusiveBlocker{Label: label, ItemID: itemID})
		if itemID != "" && exclusiveByID[itemID] {
			activeExclusive = append(activeExclusive, ExclusiveBlocker{Label: label, ItemID: itemID})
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
				runID = WorkRunID(work)
			}
			if runID != "" {
				gateRunsSeen[runID] = true
			}
			gateLabel := "gate:" + ExclusiveRunLabel(runID, itemID, "", itemID)
			busyBlockers = append(busyBlockers, ExclusiveBlocker{Label: gateLabel, ItemID: itemID})
			if exclusiveByID[itemID] {
				activeExclusive = append(activeExclusive, ExclusiveBlocker{Label: gateLabel, ItemID: itemID})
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
			if st == "closed" || st == drainmodel.StateLanded || st == "resolved-elsewhere" {
				continue
			}
		}
		if _, held := faults[itemID]; held {
			if work.Candidate != nil {
				continue
			}
			if finished, err := WorkCurrentNodeTerminal(r, work); err != nil {
				return nil, nil, err
			} else if finished {
				continue
			}
		}
		if work.Candidate != nil {
			if !work.Gated && !work.Examining && work.Examiner == nil {
				failed, err := CandidateHasFailedVerdict(r, work.Candidate.RunID)
				if err != nil {
					return nil, nil, err
				}
				if !failed {
					label := ExclusiveRunLabel(work.Candidate.RunID, itemID, "", itemID)
					activeExclusive = append(activeExclusive, ExclusiveBlocker{Label: label, ItemID: itemID})
				}
			}
			continue
		}
		if work.Ready {
			paused, err := pausedPendingWorkFn(r, work)
			if err != nil {
				return nil, nil, err
			}
			if !paused {
				label := ExclusiveRunLabel(WorkRunID(work), itemID, "", itemID)
				activeExclusive = append(activeExclusive, ExclusiveBlocker{Label: label, ItemID: itemID})
			}
			continue
		}
		if leasedLanes[work.Decision.LaneID] || work.LaneReleased || work.LaneBusyByOther || work.Orphaned {
			continue
		}
		paused, err := pausedPendingWorkFn(r, work)
		if err != nil {
			return nil, nil, err
		}
		if paused {
			continue
		}
		finished, err := WorkCurrentNodeTerminal(r, work)
		if err != nil {
			return nil, nil, err
		}
		if finished {
			label := ExclusiveRunLabel(WorkRunID(work), itemID, "", itemID)
			activeExclusive = append(activeExclusive, ExclusiveBlocker{Label: label, ItemID: itemID})
		}
	}

	cutoffMS, err := LiveSessionEventCutoffMS(r)
	if err != nil {
		return nil, nil, err
	}

	if err := AppendStoreGateBlockers(r, cutoffMS, byRun, exclusiveByID, gateRunsSeen, &activeExclusive, &busyBlockers); err != nil {
		return nil, nil, err
	}
	if tick.GatesInFlight > len(gateRunsSeen) {
		busyBlockers = append(busyBlockers, ExclusiveBlocker{Label: "gate", ItemID: ""})
	}

	if err := AppendStoreBaseReplayBlockers(r, cutoffMS, tick.BaseReplaysInFlight, &busyBlockers); err != nil {
		return nil, nil, err
	}
	if err := AppendStoreTrunkProofBlockers(r, cutoffMS, tick.TrunkProofInFlight, &busyBlockers); err != nil {
		return nil, nil, err
	}

	return activeExclusive, busyBlockers, nil
}

func AppendStoreGateBlockers(r *store.Reader, cutoffMS int64, byRun map[string]*PendingWork, exclusiveByID, gateRunsSeen map[string]bool, activeExclusive, busyBlockers *[]ExclusiveBlocker) error {
	rows, err := r.Query(
		`SELECT seq, ts, COALESCE(object_id, ''), payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 32`,
		storelog.GateStartedKind,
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
			`SELECT EXISTS(SELECT 1 FROM events WHERE object_id = ? AND seq > ? AND kind IN (?, ?, ?, ?))`,
			c.runID, c.seq, storelog.GateVerdictKind, storelog.LegacyGateVerdictKind, runhistory.ExaminationDoneKind, runhistory.ExaminationReleasedKind,
		).Scan(&ended)
		if err != nil {
			return err
		}
		if ended {
			continue
		}
		var gp storelog.GateStartedPayload
		_ = json.Unmarshal(c.payload, &gp)
		itemID := gp.ItemID
		if itemID == "" && byRun != nil && byRun[c.runID] != nil {
			itemID = byRun[c.runID].Decision.ItemID
		}
		if itemID == "" {
			itemID, _ = RunItemID(r, c.runID)
		}
		gateRunsSeen[c.runID] = true
		label := "gate:" + ExclusiveRunLabel(c.runID, itemID, "", c.runID)
		*busyBlockers = append(*busyBlockers, ExclusiveBlocker{Label: label, ItemID: itemID})
		if itemID != "" && exclusiveByID[itemID] {
			*activeExclusive = append(*activeExclusive, ExclusiveBlocker{Label: label, ItemID: itemID})
		}
	}
	return nil
}

func AppendStoreBaseReplayBlockers(r *store.Reader, cutoffMS int64, inFlight []ExclusiveBlocker, busyBlockers *[]ExclusiveBlocker) error {
	seen := map[string]bool{}
	for _, b := range inFlight {
		if b.Label != "" && !seen[b.Label] {
			seen[b.Label] = true
			*busyBlockers = append(*busyBlockers, b)
		}
	}
	var minIdleSeq int64
	var idleCreatedAt int64
	err := r.QueryRow(
		`SELECT seq, ts FROM events WHERE kind = ? AND json_valid(payload) AND COALESCE(json_extract(payload, '$.active_replays'), 0) = 0 ORDER BY seq DESC LIMIT 1`,
		storelog.BaseReplayEndedKind,
	).Scan(&minIdleSeq, &idleCreatedAt)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	rows, err := r.Query(
		`SELECT seq, ts, payload FROM events WHERE kind = ? AND seq > ? ORDER BY seq ASC`,
		storelog.BaseReplayStartedKind, minIdleSeq,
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
		var p storelog.BaseReplayStartedPayload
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
		`SELECT ts, payload FROM events WHERE kind = ? AND seq > ? ORDER BY seq ASC`,
		storelog.BaseReplayEndedKind, minIdleSeq,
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
		var p storelog.BaseReplayEndedPayload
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
			target = boundary.ShortSHA(k.baseSHA)
		}
		if target == "" {
			target = "active"
		}
		label := "base-replay:" + target
		if !seen[label] {
			seen[label] = true
			*busyBlockers = append(*busyBlockers, ExclusiveBlocker{Label: label, ItemID: e.itemID})
		}
	}
	return nil
}

func AppendStoreTrunkProofBlockers(r *store.Reader, cutoffMS int64, inFlightTip string, busyBlockers *[]ExclusiveBlocker) error {
	seen := map[string]bool{}
	add := func(tip string) {
		label := "trunk-proof"
		if tip != "" && tip != "running" {
			label = "trunk-proof:" + boundary.ShortSHA(tip)
		}
		if !seen[label] {
			seen[label] = true
			*busyBlockers = append(*busyBlockers, ExclusiveBlocker{Label: label, ItemID: ""})
		}
	}
	if inFlightTip != "" {
		add(inFlightTip)
	}
	var createdAt int64
	var raw []byte
	err := r.QueryRow(
		`SELECT ts, payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`,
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

func CollectActiveExclusiveItems(r *store.Reader, at time.Time, works, byRun map[string]*PendingWork, exclusiveByID map[string]bool, excludeItemID string) ([]string, error) {
	activeExcl, _, err := CollectExclusiveState(r, at, works, byRun, exclusiveByID, Pass{})
	if err != nil {
		return nil, err
	}
	return FilterExclusiveBlockers(activeExcl, excludeItemID), nil
}

func CollectExclusiveBusyBlockers(r *store.Reader, at time.Time, works, byRun map[string]*PendingWork, exclusiveByID map[string]bool, tick Pass, excludeItemID string) ([]string, error) {
	_, busy, err := CollectExclusiveState(r, at, works, byRun, exclusiveByID, tick)
	if err != nil {
		return nil, err
	}
	return FilterExclusiveBlockers(busy, excludeItemID), nil
}

// collectActiveExpressAgents returns the express agent runs in progress in item-worktree
// mode (run key to lane id): leased, unexpired item lanes of express items, and running/ready
// node runs of express items, less command runs and candidates that are in the gate rather than an agent.
func CollectActiveExpressAgents(r *store.Reader, at time.Time, works, byRun map[string]*PendingWork, expressByID map[string]bool, liveRuns map[string]bool) (map[string]string, error) {
	rawLanes, err := ReadRawLanes(r)
	if err != nil {
		return nil, err
	}
	roByLease, err := runhistory.ReadUnsettledReadOnlyRuns(r)
	if err != nil {
		return nil, err
	}
	var candidateIDs []string
	var faultRunIDs []string
	seen := map[string]bool{}
	seenRun := map[string]bool{}
	addCandidate := func(id, runID string) {
		if id != "" && expressByID[id] && !seen[id] {
			seen[id] = true
			candidateIDs = append(candidateIDs, id)
		}
		if runID != "" && !seenRun[runID] {
			seenRun[runID] = true
			faultRunIDs = append(faultRunIDs, runID)
		}
	}
	for _, row := range rawLanes {
		if row.State == drainmodel.LaneStateLeased {
			addCandidate(row.LaneID, row.RunID.String)
		}
	}
	for _, members := range roByLease {
		for _, m := range members {
			addCandidate(m.ItemID, m.RunID)
		}
	}
	for itemID, w := range works {
		addCandidate(itemID, WorkRunID(w))
	}
	faults, err := runhistory.ReadItemFaultsForItems(r, candidateIDs, faultRunIDs)
	if err != nil {
		return nil, err
	}
	settledItems, err := ReadSettledItemIDs(r, candidateIDs)
	if err != nil {
		return nil, err
	}
	for itemID, f := range faults {
		if f.Reason == runhistory.ReasonSettleFailed {
			settledItems[itemID] = true
		}
	}
	settleHeld, err := ReadPlannerSettleFailedHoldsForItems(r, candidateIDs)
	if err != nil {
		return nil, err
	}
	for itemID := range settleHeld {
		settledItems[itemID] = true
	}
	active := map[string]string{}
	nowMS := at.UnixMilli()
	leasedLanes := map[string]bool{}
	for _, row := range rawLanes {
		if row.State != drainmodel.LaneStateLeased {
			continue
		}
		if row.LeasedUntil.Valid && row.LeasedUntil.Int64 <= nowMS {
			continue
		}
		leasedLanes[row.LaneID] = true
		runID := row.RunID.String
		if unlaunched, err := unlaunchedStageFailedClaim(r, faults, runID); err != nil {
			return nil, err
		} else if unlaunched {
			continue
		}
		if members := roByLease[runhistory.LeaseRunKey{LaneID: row.LaneID, GroupID: runID}]; len(members) > 0 {
			hasExpressMember := false
			for _, m := range members {
				if !expressByID[m.ItemID] || settledItems[m.ItemID] {
					continue
				}
				work := LookupPendingWork(works, byRun, m.ItemID, m.RunID, row.LaneID)
				if work != nil && IsCommandRunInWork(work, m.RunID) {
					continue
				}
				if noBerth, err := runHoldsNoPoolBerth(r, at, m.RunID, work, liveRuns); err != nil {
					return nil, err
				} else if noBerth {
					continue
				}
				if held, err := EndedRunHeldOnFault(r, faults, m.ItemID, m.RunID, work); err != nil {
					return nil, err
				} else if held {
					continue
				}
				hasExpressMember = true
				active[m.RunID] = row.LaneID
			}
			if hasExpressMember {
				continue
			}
		}
		if !expressByID[row.LaneID] || settledItems[row.LaneID] {
			continue
		}
		work := LookupPendingWork(works, byRun, "", runID, row.LaneID)
		if work != nil {
			if IsCommandRunInWork(work, runID) {
				continue
			}
			if inGate, err := CandidateInGateNotAgent(r, work, row.LaneID, runID, row.LaneID); err != nil {
				return nil, err
			} else if inGate {
				continue
			}
		}
		if noBerth, err := runHoldsNoPoolBerth(r, at, runID, work, liveRuns); err != nil {
			return nil, err
		} else if noBerth {
			continue
		}
		if held, err := EndedRunHeldOnFault(r, faults, row.LaneID, runID, work); err != nil {
			return nil, err
		} else if held {
			continue
		}
		key := runID
		if key == "" {
			key = "lane:" + row.LaneID
		}
		active[key] = row.LaneID
	}
	var unleasedItemIDs []string
	for itemID, work := range works {
		if !expressByID[itemID] || settledItems[itemID] {
			continue
		}
		if work == nil || work.Done || work.LaneReleased || work.LaneBusyByOther {
			continue
		}
		if lane := work.Decision.LaneID; lane != "" && !leasedLanes[lane] {
			unleasedItemIDs = append(unleasedItemIDs, itemID)
		}
	}
	heldReadyItems, err := ReadHeldReadyItemIDs(r, unleasedItemIDs)
	if err != nil {
		return nil, err
	}
	condWaits := map[string][]item.ConditionWait{}
	if len(unleasedItemIDs) > 0 {
		condWaits, err = conditionhold.Load(r)
		if err != nil {
			return nil, err
		}
	}
	for itemID, work := range works {
		if !expressByID[itemID] || settledItems[itemID] {
			continue
		}
		if work == nil || work.Done || work.LaneReleased || work.LaneBusyByOther {
			continue
		}
		if work.Candidate != nil || work.BoundaryFailed {
			continue
		}
		if work.DirtyHold != nil || work.RedCapHold != nil || work.RepairHold != nil || work.GateStall != nil || work.RunLost != "" || work.DesignQuotaBackend != "" {
			continue
		}
		lane := work.Decision.LaneID
		if lane == "" || strings.HasPrefix(lane, "desk-") {
			continue
		}
		if !leasedLanes[lane] && (heldReadyItems[itemID] || len(condWaits[itemID]) > 0) {
			continue
		}
		if _, held := faults[itemID]; held {
			if work.Ready && !leasedLanes[lane] {
				continue
			}
			if finished, err := WorkCurrentNodeTerminal(r, work); err != nil {
				return nil, err
			} else if finished {
				continue
			}
		}
		if work.Ready {
			if !leasedLanes[lane] {
				paused, err := pausedPendingWorkFn(r, work)
				if err != nil {
					return nil, err
				}
				if paused {
					continue
				}
			}
			nodes := ParallelNodes(work.Decision)
			for _, node := range nodes {
				if node.RunRequest == nil || IsCommandDecision(node) {
					continue
				}
				if len(nodes) > 1 || !leasedLanes[lane] {
					rec, err := runhistory.TerminalRecord(r, node.RunRequest.RunID)
					if err != nil {
						return nil, err
					}
					if rec != nil {
						continue
					}
				}
				if !leasedLanes[lane] {
					noBerth, err := runHoldsNoPoolBerth(r, at, node.RunRequest.RunID, work, liveRuns)
					if err != nil {
						return nil, err
					}
					if noBerth {
						continue
					}
				}
				active[node.RunRequest.RunID] = lane
			}
			continue
		}
		if work.Decision.Workflow == nil || leasedLanes[lane] {
			continue
		}
		paused, err := pausedPendingWorkFn(r, work)
		if err != nil {
			return nil, err
		}
		if paused {
			continue
		}
		finished, err := WorkCurrentNodeHandedOff(r, work)
		if err != nil {
			return nil, err
		}
		if !finished {
			continue
		}
		hasNext, err := WorkflowHasNextAgentStage(r, work.Decision)
		if err != nil {
			return nil, err
		}
		if !hasNext && drainmodel.IsPoolLaneName(lane) {
			continue
		}
		if isSyntheticWorkflowRestartRun(work, WorkRunID(work)) {
			continue
		}
		key := WorkRunID(work)
		if key == "" {
			if hasNext {
				key = "continuing:" + itemID
			} else {
				key = "settling:" + itemID
			}
		}
		active[key] = lane
	}
	return active, nil
}

// activeRunWorkClaim is the work claim of an active run: its pending decision when one is known,
// otherwise the item's stored workflow selection.
func activeRunWorkClaim(r *store.Reader, works, byRun map[string]*PendingWork, itemID, runKey, laneID string, mechanic bool) (WorkClaim, error) {
	if work := LookupPendingWork(works, byRun, itemID, runKey, laneID); work != nil && (itemID == "" || work.Decision.ItemID == itemID) {
		return DecisionWorkClaim(work.Decision, itemID, mechanic), nil
	}
	return ItemWorkClaim(r, itemID, mechanic)
}

// ActiveRun describes one live or continuing agent run in the occupancy snapshot.
type ActiveRun struct {
	RunID   string
	LaneID  string
	ItemID  string
	Backend string
	Seat    string
	Pool    string
	Judge   bool
	// ReplacesRunID names an exited parent run whose backend and seat occupancy
	// this run takes over; the snapshot drops the parent while this run is active.
	ReplacesRunID string
	// WorkKeys are the work_caps keys this run counts under.
	WorkKeys []string
}

// OccupancySnapshot holds live agent occupancy grouped by pool, backend, and seat.
type OccupancySnapshot struct {
	Ordinary  map[string]string
	Mechanic  map[string]string
	Express   map[string]string
	ByBackend map[string]int
	BySeat    map[string]int
	Runs      map[string]ActiveRun
}

// CollectOccupancySnapshot builds the full concurrency occupancy snapshot across
// ordinary, mechanic, express, desk, and caller-supplied extra active runs (such as
// alert triage and post-gate review readers).
func CollectOccupancySnapshot(r *store.Reader, at time.Time, works, byRun map[string]*PendingWork, expressByID map[string]bool, includeExpress bool, extraActive []ActiveRun, liveRuns map[string]bool) (OccupancySnapshot, error) {
	ordinary, mechanic, err := CollectActiveAgentPools(r, at, works, byRun, expressByID, liveRuns)
	if err != nil {
		return OccupancySnapshot{}, err
	}
	var express map[string]string
	if includeExpress {
		express, err = CollectActiveExpressAgents(r, at, works, byRun, expressByID, liveRuns)
		if err != nil {
			return OccupancySnapshot{}, err
		}
	} else {
		express = map[string]string{}
	}
	snap := OccupancySnapshot{
		Ordinary:  ordinary,
		Mechanic:  mechanic,
		Express:   express,
		ByBackend: map[string]int{},
		BySeat:    map[string]int{},
		Runs:      map[string]ActiveRun{},
	}
	recordRun := func(runKey, laneID, pool string) error {
		if runKey == "" {
			return nil
		}
		if _, exists := snap.Runs[runKey]; exists {
			return nil
		}
		backend, seat, itemID, err := resolveActiveRunMeta(r, works, byRun, runKey, laneID)
		if err != nil {
			return err
		}
		judge, err := IsJudgeRunForItem(r, runKey, itemID, laneID)
		if err != nil {
			return err
		}
		claim, err := activeRunWorkClaim(r, works, byRun, itemID, runKey, laneID, pool == "mechanic")
		if err != nil {
			return err
		}
		snap.Runs[runKey] = ActiveRun{
			RunID:    runKey,
			LaneID:   laneID,
			ItemID:   itemID,
			Backend:  backend,
			Seat:     seat,
			Pool:     pool,
			Judge:    judge,
			WorkKeys: claim.Keys,
		}
		if backend != "" {
			snap.ByBackend[backend]++
		}
		if seat != "" {
			snap.BySeat[seat]++
		}
		return nil
	}
	for runKey, laneID := range ordinary {
		if err := recordRun(runKey, laneID, "ordinary"); err != nil {
			return OccupancySnapshot{}, err
		}
	}
	for runKey, laneID := range mechanic {
		if err := recordRun(runKey, laneID, "mechanic"); err != nil {
			return OccupancySnapshot{}, err
		}
	}
	for runKey, laneID := range express {
		if err := recordRun(runKey, laneID, "express"); err != nil {
			return OccupancySnapshot{}, err
		}
	}
	// Include live desk-* and non-item-worktree express-* leases in backend/seat totals.
	rawLanes, err := ReadRawLanes(r)
	if err != nil {
		return OccupancySnapshot{}, err
	}
	nowMS := at.UnixMilli()
	for _, row := range rawLanes {
		if row.State != drainmodel.LaneStateLeased {
			continue
		}
		if row.LeasedUntil.Valid && row.LeasedUntil.Int64 <= nowMS {
			continue
		}
		runID := row.RunID.String
		if runID == "" {
			runID = "lane:" + row.LaneID
		}
		if _, exists := snap.Runs[runID]; exists {
			continue
		}
		if !strings.HasPrefix(row.LaneID, "desk-") && !drainmodel.IsExpressLane(row.LaneID) {
			continue
		}
		if strings.HasPrefix(row.LaneID, "desk-") && row.RunID.String == "" {
			continue
		}
		work := LookupPendingWork(works, byRun, "", row.RunID.String, row.LaneID)
		if work != nil {
			if IsCommandRunInWork(work, row.RunID.String) {
				continue
			}
			if inGate, err := CandidateInGateNotAgent(r, work, work.Decision.ItemID, row.RunID.String, row.LaneID); err != nil {
				return OccupancySnapshot{}, err
			} else if inGate {
				continue
			}
		}
		if noBerth, err := runHoldsNoPoolBerth(r, at, row.RunID.String, work, liveRuns); err != nil {
			return OccupancySnapshot{}, err
		} else if noBerth {
			continue
		}
		pool := "desk"
		if drainmodel.IsExpressLane(row.LaneID) {
			pool = "express"
		}
		if err := recordRun(runID, row.LaneID, pool); err != nil {
			return OccupancySnapshot{}, err
		}
	}
	// Insert every extra run before any replacement is applied, so the result
	// does not depend on the order of extraActive.
	var inserted []ActiveRun
	for _, extra := range extraActive {
		if extra.RunID == "" {
			continue
		}
		if _, exists := snap.Runs[extra.RunID]; exists {
			continue
		}
		snap.Runs[extra.RunID] = extra
		inserted = append(inserted, extra)
		if extra.Backend != "" {
			snap.ByBackend[extra.Backend]++
		}
		if extra.Seat != "" {
			snap.BySeat[extra.Seat]++
		}
	}
	for _, extra := range inserted {
		if extra.ReplacesRunID == "" || extra.ReplacesRunID == extra.RunID {
			continue
		}
		parent, ok := snap.Runs[extra.ReplacesRunID]
		if !ok {
			continue
		}
		delete(snap.Runs, extra.ReplacesRunID)
		if parent.Backend != "" {
			snap.ByBackend[parent.Backend]--
		}
		if parent.Seat != "" {
			snap.BySeat[parent.Seat]--
		}
	}
	return snap, nil
}

func resolveActiveRunMeta(r *store.Reader, works, byRun map[string]*PendingWork, runKey, laneID string) (backend, seat, itemID string, err error) {
	if work := LookupPendingWork(works, byRun, "", runKey, laneID); work != nil {
		itemID = work.Decision.ItemID
		seat = work.Decision.Seat
		if work.Decision.RunRequest != nil && (work.Decision.RunRequest.RunID == runKey || runKey == "lane:"+laneID || strings.HasPrefix(runKey, "continuing:") || strings.HasPrefix(runKey, "settling:")) {
			backend = work.Decision.RunRequest.Backend
			if work.Decision.RunRequest.Seat != "" {
				seat = work.Decision.RunRequest.Seat
			}
		}
		if (backend == "" || seat == "") && work.Decision.Workflow != nil {
			for _, node := range ParallelNodes(work.Decision) {
				if node.RunRequest != nil && node.RunRequest.RunID == runKey {
					backend = node.RunRequest.Backend
					if node.RunRequest.Seat != "" {
						seat = node.RunRequest.Seat
					} else if node.Seat != "" {
						seat = node.Seat
					}
					break
				}
			}
		}
	}
	if (backend == "" || seat == "") && runKey != "" && !strings.HasPrefix(runKey, "lane:") && !strings.HasPrefix(runKey, "continuing:") && !strings.HasPrefix(runKey, "settling:") {
		var dbBackend, dbSeat, dbItem sql.NullString
		qErr := r.QueryRow(`SELECT backend, seat, item_id FROM runs WHERE run_id = ?`, runKey).Scan(&dbBackend, &dbSeat, &dbItem)
		if qErr != nil && qErr != sql.ErrNoRows {
			return "", "", "", qErr
		}
		if qErr == nil {
			if backend == "" {
				backend = dbBackend.String
			}
			if seat == "" {
				seat = dbSeat.String
			}
			if itemID == "" {
				itemID = dbItem.String
			}
		}
		if backend == "" || seat == "" {
			var evBackend, evSeat, evItem sql.NullString
			eErr := r.QueryRow(
				`SELECT json_extract(payload,'$.request.backend'), COALESCE(NULLIF(json_extract(payload,'$.request.seat'),''), json_extract(payload,'$.seat')), json_extract(payload,'$.item_id')
				 FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`,
				judgeRequestKind, runKey,
			).Scan(&evBackend, &evSeat, &evItem)
			if eErr != nil && eErr != sql.ErrNoRows {
				return "", "", "", eErr
			}
			if eErr == nil {
				if backend == "" {
					backend = evBackend.String
				}
				if seat == "" {
					seat = evSeat.String
				}
				if itemID == "" {
					itemID = evItem.String
				}
			}
		}
	}
	return backend, seat, itemID, nil
}

// unlaunchedStageFailedLanes answers the held lanes whose lease belongs to an unlaunched
// stage-failed claim (see unlaunchedStageFailedClaim). laneRuns maps each held lane to its
// leased run.
func unlaunchedStageFailedLanes(r *store.Reader, laneRuns map[string]string, works map[string]*PendingWork) (map[string]bool, error) {
	out := map[string]bool{}
	if len(laneRuns) == 0 {
		return out, nil
	}
	itemIDs, err := leasedLaneItemIDs(r, laneRuns, works)
	if err != nil {
		return nil, err
	}
	faults, err := runhistory.ReadItemFaultsForItems(r, itemIDs, nil)
	if err != nil {
		return nil, err
	}
	for lane, runID := range laneRuns {
		unlaunched, err := unlaunchedStageFailedClaim(r, faults, runID)
		if err != nil {
			return nil, err
		}
		if unlaunched {
			out[lane] = true
		}
	}
	return out, nil
}

// leasedLaneItemIDs names the items that the leased lanes' runs belong to: the item
// each lease run was recorded for, and the pending work bound to each leased lane. A
// stage-failed fault is recorded against its item, so reading faults for these items
// alone keeps the read proportional to the active lanes, not to finished history.
func leasedLaneItemIDs(r *store.Reader, laneRuns map[string]string, works map[string]*PendingWork) ([]string, error) {
	seen := map[string]bool{}
	var itemIDs []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			itemIDs = append(itemIDs, id)
		}
	}
	for lane, runID := range laneRuns {
		itemID, err := RunItemID(r, runID)
		if err != nil {
			return nil, err
		}
		add(itemID)
		for itemID, work := range works {
			if work != nil && work.Decision.LaneID == lane {
				add(itemID)
			}
		}
	}
	return itemIDs, nil
}

// documentDeskLanes names desks with a live agent or a new assignment in this pass.
// Held is deliberately not enough: a held desk can retain its lease for ownership after
// its run has ended. ActiveOrdinaryAgents excludes desks, so these are a separate pool cost.
func (p *planner) documentDeskLanes() map[string]bool {
	busy := map[string]bool{}
	for _, active := range p.activeRuns {
		if active.Pool == "desk" && desk.DocumentDesk(active.LaneID) && !p.unlaunchedLanes[active.LaneID] {
			busy[active.LaneID] = true
		}
	}
	for lane, assigned := range p.Assigned {
		if assigned && desk.DocumentDesk(lane) {
			busy[lane] = true
		}
	}
	return busy
}

// documentDeskCount counts only document desks that currently occupy a pool berth.
func (p *planner) documentDeskCount() int64 {
	return int64(len(p.documentDeskLanes()))
}
