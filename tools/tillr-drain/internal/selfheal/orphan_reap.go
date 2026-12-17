package selfheal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// noPIDSpawnGrace is how long a no-runner_pid run owned by this live loop may stay
// unrecorded before it counts as lost. A spawn that has not yet recorded its
// runner_pid or boundary is still starting, so it is never reaped inside this window.
const noPIDSpawnGrace = 2 * time.Minute

type laneReleasedPayload struct {
	LaneID string `json:"lane_id"`
	Cause  string `json:"cause"`
}

// DeadOrphanedRun describes a runs row still marked state='running' whose worker
// process and owning loop session are gone (no live OS process and not active in
// this loop), so startup and periodic reap passes can transition it cleanly out of
// running and free any stale lease instead of wedging the item in run-live.
type DeadOrphanedRun struct {
	RunID       string
	ItemID      string
	LaneID      string
	Backend     string
	Seat        string
	Workflow    string
	Node        string
	StartedAtMS int64
	RunnerPID   int
	RunnerStart string
	Evidence    string
	AlreadyOrph bool
}

// OrphanReapHost supplies loop-owned callbacks needed to gather dead orphaned runs.
type OrphanReapHost[T any] struct {
	StorePath         string
	SessionID         string
	ReadPendingViews  func(*store.Reader) ([]procguard.PendingWorkView[T], error)
	IsActive          func(runID string) bool
	IsTriageRunActive func(runID string) bool
	Locate            func(runID string) []string
}

func isTerminalOrphanMachineState(state string) bool {
	return slices.Contains(run.DeclaredRunMachine().Terminal, state)
}

// settledRunStateForMachine is the runs.state a row whose machine_state is already
// terminal is settled to. The machine state is not transitioned, because the run
// machine has no edge out of "succeeded" or "failed".
func settledRunStateForMachine(machineState string) string {
	switch machineState {
	case run.RunMachineInterrupted, run.RunMachineCancelled:
		return run.StateInterrupted
	default:
		return run.StateExited
	}
}

// GatherDeadOrphanedRuns scans runs still marked state='running' outside any write
// transaction and returns those whose worker PID/session is dead and that have no
// live OS process or in-memory loop worker.
func GatherDeadOrphanedRuns[T any](ctx context.Context, s *store.Store, at time.Time, ev procguard.ReapEvidence[T], host OrphanReapHost[T]) ([]DeadOrphanedRun, error) {
	if host.StorePath == "" {
		return nil, nil
	}
	here, err := procguard.CurrentLoopOwner()
	if err != nil {
		return nil, err
	}
	type candidateRow struct {
		runID        string
		itemID       string
		laneID       string
		backend      string
		seat         string
		workflow     string
		node         string
		machineState string
		startedAtMS  int64
		runnerPID    int
		runnerStart  string
		hasPID       bool
	}
	var rows []candidateRow
	var worksByRun map[string]procguard.PendingWorkView[T]
	var unbounded map[string]string
	orphanedNoResume := map[string]bool{}
	endedSessions := map[string]bool{}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		qRows, err := r.Query(`SELECT run_id, COALESCE(item_id,''), COALESCE(lane_id,''), COALESCE(backend,''), COALESCE(seat,''), COALESCE(workflow,''), COALESCE(node,''), COALESCE(machine_state,''), COALESCE(started_at,0), runner_pid, runner_start
			FROM runs WHERE state = ?`, run.StateRunning)
		if err != nil {
			return err
		}
		for qRows.Next() {
			var c candidateRow
			var pid sql.NullInt64
			var start sql.NullString
			if err := qRows.Scan(&c.runID, &c.itemID, &c.laneID, &c.backend, &c.seat, &c.workflow, &c.node, &c.machineState, &c.startedAtMS, &pid, &start); err != nil {
				qRows.Close()
				return err
			}
			if c.runID == "" {
				continue
			}
			if pid.Valid && pid.Int64 > 0 && start.Valid && start.String != "" {
				c.runnerPID = int(pid.Int64)
				c.runnerStart = start.String
				c.hasPID = true
			}
			rows = append(rows, c)
		}
		if err := qRows.Err(); err != nil {
			qRows.Close()
			return err
		}
		qRows.Close()
		if len(rows) == 0 {
			return nil
		}
		works, err := host.ReadPendingViews(r)
		if err != nil {
			return err
		}
		worksByRun = make(map[string]procguard.PendingWorkView[T], len(works))
		for _, w := range works {
			if w.RunID != "" {
				worksByRun[w.RunID] = w
			}
			for _, pid := range w.ParallelRunIDs {
				if pid != "" {
					worksByRun[pid] = w
				}
			}
		}
		unbounded, err = procguard.LeasesWithNoExpiry(r)
		if err != nil {
			return err
		}
		for _, c := range rows {
			var lastKind string
			if err := r.QueryRow(
				`SELECT kind FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`,
				c.runID, runhistory.LoopOrphanedKind, run.ResumeKind,
			).Scan(&lastKind); err == nil && lastKind == runhistory.LoopOrphanedKind {
				orphanedNoResume[c.runID] = true
			}
			if w, hasWork := worksByRun[c.runID]; hasWork && w.LoopID != "" && w.LoopID != host.SessionID {
				if _, seen := endedSessions[w.LoopID]; !seen {
					ended, err := procguard.DispatchSessionEnded(r, w.LoopID)
					if err != nil {
						return err
					}
					endedSessions[w.LoopID] = ended
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}

	// Lazily scan /proc once if GatherReapEvidence did not already populate Live/Faces.
	live := ev.Live
	faces := ev.Faces
	scannedProc := len(live) > 0 || len(faces) > 0
	ensureProcScan := func() error {
		if scannedProc {
			return nil
		}
		scannedProc = true
		var scanErr error
		live, faces, scanErr = procguard.LiveRunProcessIDs(host.StorePath)
		return scanErr
	}

	var out []DeadOrphanedRun
	for _, c := range rows {
		if (host.IsActive != nil && host.IsActive(c.runID)) || (host.IsTriageRunActive != nil && host.IsTriageRunActive(c.runID)) {
			continue
		}
		if ev.DetachedGates[c.runID] || ev.ReleaseFailed[c.runID] {
			continue
		}
		if err := ensureProcScan(); err != nil {
			return nil, err
		}
		if live[c.runID] || faces[c.runID] {
			continue
		}
		w, hasWork := worksByRun[c.runID]
		if hasWork && w.AwaitsPreservation {
			continue
		}

		var evidence string
		if c.hasPID {
			alive, err := run.RunnerProcessLive(c.runnerPID, c.runnerStart)
			if err != nil || alive {
				continue
			}
			if host.Locate != nil && !procguard.MissingRunStreams(host.Locate, c.runID) {
				// Streams exist; if a foreign domain is still actively writing, defer.
				if hasWork && procguard.FromOtherDomain(w.Owner, here) && procguard.ForeignRunLive(host.Locate, c.runID, w.Owner.Domain, here.Domain) {
					continue
				}
			}
			evidence = fmt.Sprintf("orphaned running row with dead worker pid=%d", c.runnerPID)
		} else {
			// No runner_pid/runner_start recorded: only reap when we have positive
			// evidence that the run is orphaned (already marked drain.orphaned,
			// owning loop/session is dead/ended, pending work already done, or
			// no pending work and no active unbounded lane lease).
			if hasWork {
				if w.Examining && w.Examiner != nil && !ev.OwnerDead(w.Examiner) {
					continue
				}
				ownerDead := false
				ownedByLoop := w.Owner != nil && *w.Owner == *here && w.LoopID == host.SessionID && !w.Done && !w.Orphaned && !orphanedNoResume[c.runID]
				if ownedByLoop && (c.startedAtMS <= 0 || at.Sub(time.UnixMilli(c.startedAtMS)) < noPIDSpawnGrace) {
					// Owned by this live loop session and still inside its spawn grace.
					continue
				}
				if w.Owner != nil {
					if ev.OwnerDead(w.Owner) {
						ownerDead = true
					} else if !procguard.FromOtherDomain(w.Owner, here) {
						if dead, err := procguard.OwnerDead(w.Owner, here); err == nil && dead {
							ownerDead = true
						}
					}
				}
				sessionEnded := w.LoopID != "" && w.LoopID != host.SessionID && (ev.Prior[c.runID] != "" || endedSessions[w.LoopID])
				switch {
				case orphanedNoResume[c.runID] || w.Orphaned:
					evidence = "orphaned running row (drain.orphaned recorded, no live worker)"
				case ownedByLoop:
					evidence = "orphaned running row (owned by this loop, no live worker or process past spawn grace)"
				case ownerDead:
					evidence = "orphaned running row (owning loop process is dead)"
				case sessionEnded:
					evidence = fmt.Sprintf("orphaned running row (owning session %s ended)", w.LoopID)
				case w.Done:
					evidence = "orphaned running row (pending work already settled)"
				default:
					continue
				}
			} else {
				switch {
				case orphanedNoResume[c.runID]:
					evidence = "orphaned running row (drain.orphaned recorded, no live worker)"
				case unbounded[c.runID] == "":
					evidence = "orphaned running row (no active loop owner, no unbounded lease, no live process)"
				default:
					// An unbounded lane lease with no pendingWork and no runner_pid
					// may belong to an external/manual holder; leave it alone.
					continue
				}
			}
		}

		out = append(out, DeadOrphanedRun{
			RunID:       c.runID,
			ItemID:      c.itemID,
			LaneID:      c.laneID,
			Backend:     c.backend,
			Seat:        c.seat,
			Workflow:    c.workflow,
			Node:        c.node,
			StartedAtMS: c.startedAtMS,
			RunnerPID:   c.runnerPID,
			RunnerStart: c.runnerStart,
			Evidence:    evidence,
			AlreadyOrph: orphanedNoResume[c.runID],
		})
	}
	return out, nil
}

// ReapDeadOrphanedRunsTx transitions confirmed dead orphaned runs out of state='running'
// (to timed_out / lease-reclaimed, machine_state='interrupted'), interrupts any open
// node_runs, settles open read_only_runs, releases stale lane leases, and records
// drain.orphaned so items are never permanently wedged in run-live across restarts.
func ReapDeadOrphanedRunsTx(ctx context.Context, tx *store.Tx, at time.Time, cands []DeadOrphanedRun, reportf func(string, ...any)) (int, error) {
	if len(cands) == 0 {
		return 0, nil
	}
	hasNodeRuns, err := runhistory.TableExists(tx.Reader(), "node_runs")
	if err != nil {
		return 0, err
	}
	hasReadOnly, err := runhistory.TableExists(tx.Reader(), "read_only_runs")
	if err != nil {
		return 0, err
	}
	reaped := 0
	for _, cand := range cands {
		var runState, machineState, laneID, backend, seat, workflow, node string
		var startedAtMS int64
		err := tx.QueryRow(
			`SELECT state, COALESCE(machine_state,''), COALESCE(lane_id,''), COALESCE(backend,''), COALESCE(seat,''), COALESCE(workflow,''), COALESCE(node,''), COALESCE(started_at,0)
			   FROM runs WHERE run_id = ?`,
			cand.RunID,
		).Scan(&runState, &machineState, &laneID, &backend, &seat, &workflow, &node, &startedAtMS)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && runState != run.StateRunning) {
			continue
		}
		if err != nil {
			return reaped, err
		}
		if laneID == "" {
			laneID = cand.LaneID
		}
		if backend == "" {
			backend = cand.Backend
		}
		terminalMachine := isTerminalOrphanMachineState(machineState)
		if terminalMachine {
			// The run already finished (for example a judge node that wrote its verdict),
			// so only its stale state='running' is settled; its machine state stays.
			if _, err := tx.Exec(`UPDATE runs SET state = ? WHERE run_id = ? AND state = ?`, settledRunStateForMachine(machineState), cand.RunID, run.StateRunning); err != nil {
				return reaped, err
			}
		} else if laneID != "" && backend != "" {
			startedAt := at.UTC()
			if startedAtMS > 0 {
				startedAt = time.UnixMilli(startedAtMS).UTC()
			}
			rec := run.Record{
				RunID:        cand.RunID,
				ItemID:       cand.ItemID,
				LaneID:       laneID,
				Backend:      backend,
				Seat:         seat,
				Workflow:     workflow,
				Node:         node,
				State:        run.StateTimedOut,
				EndCause:     run.EndLeaseReclaimed,
				StartedAt:    startedAt.Format(time.RFC3339),
				FinishedAt:   at.UTC().Format(time.RFC3339),
				ArtifactRefs: []run.ArtifactRef{},
			}
			body, mErr := json.Marshal(rec)
			if mErr != nil {
				return reaped, mErr
			}
			if _, aErr := run.Apply(ctx, tx, record.Envelope{
				RecordVersion: record.SupportedVersion,
				Kind:          run.RecordKind,
				ID:            "run-record-" + cand.RunID + "-reap",
				Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
				CreatedAt:     at.UTC(),
				Subject:       &record.Subject{Kind: "run", ID: cand.RunID},
				Payload:       body,
			}); aErr != nil {
				return reaped, aErr
			}
		} else {
			if err := run.TimeOutLeaseReclaimedRun(tx, cand.RunID, at); err != nil {
				return reaped, err
			}
		}
		if !terminalMachine && hasNodeRuns {
			if _, err := tx.Exec(`UPDATE node_runs SET outcome = 'interrupted' WHERE run_id = ? AND outcome = 'running'`, cand.RunID); err != nil {
				return reaped, err
			}
		}
		if hasReadOnly {
			if err := run.SettleReadOnlyRun(tx, cand.RunID); err != nil {
				return reaped, err
			}
		}
		leaseKeys := []string{cand.RunID}
		if hasReadOnly {
			var groupID string
			if gErr := tx.Reader().QueryRow(`SELECT COALESCE(group_id, '') FROM read_only_runs WHERE run_id = ? LIMIT 1`, cand.RunID).Scan(&groupID); gErr == nil && groupID != "" && groupID != cand.RunID {
				var unsettled int
				if uErr := tx.Reader().QueryRow(`SELECT COUNT(*) FROM read_only_runs WHERE group_id = ? AND settled = 0`, groupID).Scan(&unsettled); uErr != nil {
					return reaped, uErr
				}
				if unsettled == 0 {
					leaseKeys = append(leaseKeys, groupID)
				}
			} else if gErr != nil && !errors.Is(gErr, sql.ErrNoRows) {
				return reaped, gErr
			}
		}
		for _, leaseRunID := range leaseKeys {
			lRows, lErr := tx.Reader().Query(`SELECT lane_id FROM lanes WHERE run_id = ? AND state = ? ORDER BY lane_id`, leaseRunID, run.LaneStateLeased)
			if lErr != nil {
				return reaped, lErr
			}
			var leasedLanes []string
			for lRows.Next() {
				var lID string
				if sErr := lRows.Scan(&lID); sErr != nil {
					lRows.Close()
					return reaped, sErr
				}
				leasedLanes = append(leasedLanes, lID)
			}
			if lErr := lRows.Err(); lErr != nil {
				lRows.Close()
				return reaped, lErr
			}
			lRows.Close()
			for _, leasedLane := range leasedLanes {
				released, rErr := run.ReleaseLaneByRun(tx, leasedLane, leaseRunID, false, at)
				if rErr != nil {
					return reaped, rErr
				}
				if released {
					if aErr := runhistory.AppendEffect(tx, runhistory.LaneReleasedKind, leaseRunID, laneReleasedPayload{
						LaneID: leasedLane,
						Cause:  procguard.LaneReleaseReap,
					}, at); aErr != nil {
						return reaped, aErr
					}
				}
			}
		}
		if !terminalMachine && !cand.AlreadyOrph {
			if err := runhistory.AppendEffect(tx, runhistory.LoopOrphanedKind, cand.RunID, struct{}{}, at); err != nil {
				return reaped, err
			}
		}
		reaped++
		if reportf != nil {
			reportf("loop: reaped dead orphaned run %s (item %s, lane %s): %s\n", cand.RunID, cand.ItemID, laneID, cand.Evidence)
		}
	}
	return reaped, nil
}
