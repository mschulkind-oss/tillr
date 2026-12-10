package selfheal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// DefaultStageTimeout bounds a single lane stage operation so a wedged git,
// worktree, or flock call cannot hang a goroutine and leak a lane indefinitely.
const DefaultStageTimeout = 5 * time.Minute

// WedgedStageRun describes a claimed run stuck in step="stage" (pipeline.jsonl
// has an open stage observation with finished_at_ms=null) past its stage timeout
// or lane lease expiry with no live tillr-run process.
type WedgedStageRun[T any] struct {
	RunID       string
	ItemID      string
	LaneID      string
	Raw         T
	HasWork     bool
	StartedAtMS int64
	Evidence    string
}

// StageReapHost supplies loop-owned callbacks needed to gather wedged step=stage runs.
type StageReapHost[T any] struct {
	Root              string
	StorePath         string
	StageTimeout      time.Duration
	ReadPendingViews  func(*store.Reader) ([]procguard.PendingWorkView[T], error)
	IsActive          func(runID string) bool
	IsTriageRunActive func(runID string) bool
}

// GatherWedgedStageRuns scans unfinished claims and leased lanes outside any
// write transaction and returns those stuck in step="stage" past stageTimeout
// or lane lease expiry with no live runner process.
func GatherWedgedStageRuns[T any](ctx context.Context, s *store.Store, at time.Time, ev procguard.ReapEvidence[T], host StageReapHost[T]) ([]WedgedStageRun[T], error) {
	if host.Root == "" || host.StorePath == "" {
		return nil, nil
	}
	timeout := host.StageTimeout
	if timeout <= 0 {
		timeout = DefaultStageTimeout
	}

	type stageCandidate struct {
		runID          string
		itemID         string
		laneID         string
		raw            T
		hasWork        bool
		leasedUntilMS  int64
		hasLeaseExpiry bool
		runnerPID      int
		runnerStart    string
		hasPID         bool
	}

	var cands []stageCandidate
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		type leaseInfo struct {
			laneID    string
			untilMS   int64
			hasExpiry bool
		}
		leasesByRun := map[string]leaseInfo{}
		lRows, err := r.Query(`SELECT lane_id, COALESCE(run_id, ''), leased_until FROM lanes WHERE state = ?`, run.LaneStateLeased)
		if err != nil {
			return err
		}
		for lRows.Next() {
			var laneID, runID string
			var leasedUntil sql.NullInt64
			if err := lRows.Scan(&laneID, &runID, &leasedUntil); err != nil {
				lRows.Close()
				return err
			}
			if runID == "" {
				continue
			}
			leasesByRun[runID] = leaseInfo{
				laneID:    laneID,
				untilMS:   leasedUntil.Int64,
				hasExpiry: leasedUntil.Valid,
			}
		}
		if err := lRows.Err(); err != nil {
			lRows.Close()
			return err
		}
		lRows.Close()

		seen := map[string]bool{}
		if host.ReadPendingViews != nil {
			works, err := host.ReadPendingViews(r)
			if err != nil {
				return err
			}
			for _, w := range works {
				if w.RunID == "" || w.Done || w.Ready || w.Examining || w.LaneReleased || w.AwaitsPreservation {
					continue
				}
				seen[w.RunID] = true
				li := leasesByRun[w.RunID]
				laneID := w.LaneID
				if laneID == "" {
					laneID = li.laneID
				}
				cands = append(cands, stageCandidate{
					runID:          w.RunID,
					itemID:         w.ItemID,
					laneID:         laneID,
					raw:            w.Raw,
					hasWork:        true,
					leasedUntilMS:  li.untilMS,
					hasLeaseExpiry: li.hasExpiry,
				})
			}
		}
		for runID, li := range leasesByRun {
			if seen[runID] {
				continue
			}
			cands = append(cands, stageCandidate{
				runID:          runID,
				laneID:         li.laneID,
				leasedUntilMS:  li.untilMS,
				hasLeaseExpiry: li.hasExpiry,
			})
		}
		if len(cands) == 0 {
			return nil
		}

		filtered := cands[:0]
		for _, c := range cands {
			var state string
			var pid sql.NullInt64
			var start sql.NullString
			err := r.QueryRow(`SELECT state, runner_pid, runner_start FROM runs WHERE run_id = ?`, c.runID).Scan(&state, &pid, &start)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil {
				if state != run.StateRunning {
					continue
				}
				if pid.Valid && pid.Int64 > 0 && start.Valid && start.String != "" {
					c.runnerPID = int(pid.Int64)
					c.runnerStart = start.String
					c.hasPID = true
				}
			}
			filtered = append(filtered, c)
		}
		cands = filtered
		return nil
	}); err != nil {
		return nil, err
	}
	if len(cands) == 0 {
		return nil, nil
	}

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

	atMS := at.UTC().UnixMilli()
	var out []WedgedStageRun[T]
	for _, c := range cands {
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
		if c.hasPID {
			alive, err := run.RunnerProcessLive(c.runnerPID, c.runnerStart)
			if err != nil || alive {
				continue
			}
		}
		obs, open, err := storelog.LastOpenPipelineStep(host.Root, c.runID, "stage")
		if err != nil {
			return nil, err
		}
		if !open {
			continue
		}
		elapsedMS := atMS - obs.StartedAtMS
		pastStageTimeout := obs.StartedAtMS > 0 && elapsedMS >= timeout.Milliseconds()
		leaseExpired := c.hasLeaseExpiry && c.leasedUntilMS <= atMS
		if !pastStageTimeout && !leaseExpired {
			continue
		}
		var evidence string
		switch {
		case pastStageTimeout && leaseExpired:
			evidence = fmt.Sprintf("wedged in step=stage for %s (stage timeout %s, lease expired) with no live worker",
				(time.Duration(elapsedMS) * time.Millisecond).Truncate(time.Millisecond), timeout)
		case pastStageTimeout:
			evidence = fmt.Sprintf("wedged in step=stage for %s (stage timeout %s) with no live worker",
				(time.Duration(elapsedMS) * time.Millisecond).Truncate(time.Millisecond), timeout)
		default:
			evidence = "wedged in step=stage past lane lease expiry with no live worker"
		}
		out = append(out, WedgedStageRun[T]{
			RunID:       c.runID,
			ItemID:      c.itemID,
			LaneID:      c.laneID,
			Raw:         c.raw,
			HasWork:     c.hasWork,
			StartedAtMS: obs.StartedAtMS,
			Evidence:    evidence,
		})
	}
	return out, nil
}

// ReapWedgedStageRunsTx retracts wedged step=stage claims, times out any running
// row, and releases stale lane leases inside the caller's write transaction so
// items return cleanly to in-queue instead of leaking lanes indefinitely.
func ReapWedgedStageRunsTx[T any](ctx context.Context, tx *store.Tx, at time.Time, cands []WedgedStageRun[T], retract func(tx *store.Tx, raw T, at time.Time) error, reportf func(string, ...any)) ([]WedgedStageRun[T], error) {
	if len(cands) == 0 {
		return nil, nil
	}
	hasNodeRuns, err := runhistory.TableExists(tx.Reader(), "node_runs")
	if err != nil {
		return nil, err
	}
	var reaped []WedgedStageRun[T]
	for _, cand := range cands {
		var runState string
		hadRunningRow := false
		err := tx.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, cand.RunID).Scan(&runState)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return reaped, err
		}
		if err == nil {
			if runState != run.StateRunning {
				continue
			}
			hadRunningRow = true
		}

		var hasDispatch, hasLeasedLane int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE run_id = ?`, cand.RunID).Scan(&hasDispatch); err != nil {
			return reaped, err
		}
		if err := tx.QueryRow(`SELECT COUNT(*) FROM lanes WHERE run_id = ? AND state = ?`, cand.RunID, run.LaneStateLeased).Scan(&hasLeasedLane); err != nil {
			return reaped, err
		}
		if hasDispatch == 0 && hasLeasedLane == 0 && !hadRunningRow {
			continue
		}

		if hadRunningRow {
			if err := run.TimeOutLeaseReclaimedRun(tx, cand.RunID, at); err != nil {
				return reaped, err
			}
		}
		if cand.HasWork && retract != nil {
			if err := retract(tx, cand.Raw, at); err != nil {
				return reaped, err
			}
		} else if hasNodeRuns {
			if hadRunningRow {
				if _, err := tx.Exec(`UPDATE node_runs SET outcome = 'interrupted' WHERE run_id = ? AND outcome = 'running'`, cand.RunID); err != nil {
					return reaped, err
				}
			} else {
				if _, err := tx.Exec(`DELETE FROM node_runs WHERE run_id = ? AND outcome = 'running'`, cand.RunID); err != nil {
					return reaped, err
				}
			}
		}

		lRows, lErr := tx.Reader().Query(`SELECT lane_id FROM lanes WHERE run_id = ? AND state = ? ORDER BY lane_id`, cand.RunID, run.LaneStateLeased)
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
			released, rErr := run.ReleaseLaneByRun(tx, leasedLane, cand.RunID, false, at)
			if rErr != nil {
				return reaped, rErr
			}
			if released {
				if aErr := runhistory.AppendEffect(tx, runhistory.LaneReleasedKind, cand.RunID, laneReleasedPayload{
					LaneID: leasedLane,
					Cause:  procguard.LaneReleaseReap,
				}, at); aErr != nil {
					return reaped, aErr
				}
			}
		}

		reaped = append(reaped, cand)
		if reportf != nil {
			reportf("loop: reaped wedged stage run %s (item %s, lane %s): %s\n", cand.RunID, cand.ItemID, cand.LaneID, cand.Evidence)
		}
	}
	return reaped, nil
}

// CloseReapedStagePipelines closes open step="stage" entries in pipeline.jsonl
// for reaped wedged stage runs with finished_at_ms, outcome="timed_out", and error.
func CloseReapedStagePipelines[T any](root string, cands []WedgedStageRun[T]) error {
	for _, cand := range cands {
		if err := storelog.PipelineCloseStep(root, cand.RunID, "stage", "timed_out", cand.Evidence); err != nil {
			return err
		}
	}
	return nil
}
