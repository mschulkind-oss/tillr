package run

import (
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// This file is the only writer of the runner's tables on behalf of other utilities. The
// drain settles, supersedes and holds runs, and each of its statements on runs, lanes,
// read_only_runs and quota_pauses is one function here, listed in
// tools/tillr-run/contract/provides and pinned by TestRunTableWriteFunctionsContract.

// SettleReadOnlyRunsForItem marks every unsettled read-only run of an item settled.
func SettleReadOnlyRunsForItem(tx *store.Tx, itemID string) error {
	_, err := tx.Exec(`UPDATE read_only_runs SET settled=1 WHERE item_id=? AND settled=0`, itemID)
	return err
}

// SettleReadOnlyRun marks one read-only run settled. A run that is already settled stays so.
func SettleReadOnlyRun(tx *store.Tx, runID string) error {
	_, err := tx.Exec(`UPDATE read_only_runs SET settled=1 WHERE run_id=?`, runID)
	return err
}

// DeleteUnstartedReadOnlyRun removes a read-only run's group membership when no run exists
// behind it, the claim a canceled staging leaves.
func DeleteUnstartedReadOnlyRun(tx *store.Tx, runID string) error {
	_, err := tx.Exec(`DELETE FROM read_only_runs WHERE run_id=? AND NOT EXISTS(SELECT 1 FROM runs WHERE run_id=?)`, runID, runID)
	return err
}

// DeleteQuotaPauseForRun clears a run's quota pause.
func DeleteQuotaPauseForRun(tx *store.Tx, runID string) error {
	_, err := tx.Exec(`DELETE FROM quota_pauses WHERE run_id=?`, runID)
	return err
}

// DeleteQuotaPausesForItem clears every quota pause an item holds.
func DeleteQuotaPausesForItem(tx *store.Tx, itemID string) error {
	_, err := tx.Exec(`DELETE FROM quota_pauses WHERE item_id=?`, itemID)
	return err
}

// RequestQuotaPause records a requested pause for a run and says whether it was new.
func RequestQuotaPause(tx *store.Tx, runID, itemID, laneID, backend string, at time.Time) (bool, error) {
	res, err := tx.Exec(`INSERT INTO quota_pauses(run_id,item_id,lane_id,backend,state,paused_at) VALUES(?,?,?,?,'requested',?) ON CONFLICT(run_id) DO NOTHING`, runID, itemID, laneID, backend, at.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// HoldQuotaPause records a pause for a run as waiting, creating it when none exists.
func HoldQuotaPause(tx *store.Tx, runID, itemID, laneID, backend string, at time.Time) error {
	_, err := tx.Exec(`INSERT INTO quota_pauses(run_id,item_id,lane_id,backend,state,paused_at) VALUES(?,?,?,?,'waiting',?) ON CONFLICT(run_id) DO UPDATE SET state='waiting'`, runID, itemID, laneID, backend, at.UnixMilli())
	return err
}

// TimeOutLeaseReclaimedRun ends a run still in the running state as timed out by a lease
// reclaim, and leaves a run in any other state alone.
func TimeOutLeaseReclaimedRun(tx *store.Tx, runID string, at time.Time) error {
	_, err := tx.Exec(`UPDATE runs SET state=?, end_cause=?, finished_at=? WHERE run_id=? AND state=?`,
		StateTimedOut, EndLeaseReclaimed, at.UTC().UnixMilli(), runID, StateRunning)
	return err
}
