package drain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/selfheal"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// ReclaimGhostWorker retires one leased worker only after the current process table
// proves it is dead. It is the explicit CLI escape hatch for a ghost berth; it never
// signals or kills a live process.
func ReclaimGhostWorker(ctx context.Context, storePath, runID string, at time.Time) (bool, error) {
	if runID == "" {
		return false, Usagef("workers reclaim requires <run-id>")
	}
	read, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return false, err
	}
	defer read.Close()

	var worker *Worker
	var cand selfheal.DeadOrphanedRun
	var alreadyOrphaned int
	if err := read.ReadTx(ctx, func(r *store.Reader) error {
		workers, err := Workers(r, storePath, filepath.Join(filepath.Dir(storePath), "loop"))
		if err != nil {
			return err
		}
		for i := range workers {
			if workers[i].Run == runID {
				copy := workers[i]
				worker = &copy
				break
			}
		}
		if worker == nil {
			return Usagef("workers reclaim %s: run is not a leased worker", runID)
		}
		if worker.Alive {
			return Usagef("workers reclaim %s: worker is still live; no changes made", runID)
		}
		cand.RunID = runID
		cand.LaneID = worker.Lane
		cand.ItemID = worker.Item
		err = r.QueryRow(`SELECT COALESCE(item_id,''), COALESCE(lane_id,''), COALESCE(backend,''), COALESCE(seat,''), COALESCE(workflow,''), COALESCE(node,''), COALESCE(started_at,0), COALESCE(runner_pid,0), COALESCE(runner_start,'') FROM runs WHERE run_id = ? AND state = ?`, runID, run.StateRunning).Scan(
			&cand.ItemID, &cand.LaneID, &cand.Backend, &cand.Seat, &cand.Workflow, &cand.Node, &cand.StartedAtMS, &cand.RunnerPID, &cand.RunnerStart,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return Usagef("workers reclaim %s: run is not marked running", runID)
		}
		if err != nil {
			return err
		}
		if cand.RunnerPID <= 0 && cand.StartedAtMS > 0 && at.Sub(time.UnixMilli(cand.StartedAtMS)) < procguard.NoPIDSpawnGrace {
			return Usagef("workers reclaim %s: worker may still be spawning (no PID); retry after %s", runID, procguard.NoPIDSpawnGrace)
		}
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?`, loopOrphanedKind, runID).Scan(&alreadyOrphaned)
	}); err != nil {
		return false, err
	}
	if err := read.Close(); err != nil {
		return false, err
	}

	write, err := store.Open(ctx, storePath, false)
	if err != nil {
		return false, err
	}
	defer write.Close()
	cand.AlreadyOrph = alreadyOrphaned > 0
	cand.Evidence = fmt.Sprintf("operator reclaimed worker with no live process (pid=%d)", cand.RunnerPID)
	var reaped int
	if err := write.WriteTx(ctx, func(tx *store.Tx) error {
		reaped, err = selfheal.ReapDeadOrphanedRunsTx(ctx, tx, at, []selfheal.DeadOrphanedRun{cand}, nil)
		return err
	}); err != nil {
		return false, err
	}
	return reaped == 1, nil
}
