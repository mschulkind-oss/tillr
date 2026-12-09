package fixerloop

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// ResolveCommit answers the full sha a fixer id's short sha names, or "" when the
// repository holds no such commit.
func ResolveCommit(ctx context.Context, root, sha string) (string, error) {
	if out, err, handled := heavy.RevParseFast(root, "rev-parse", "--verify", "--quiet", sha+"^{commit}"); handled {
		if err != nil {
			return "", nil
		}
		return strings.TrimSpace(out), nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", "--quiet", sha+"^{commit}")
	out, err := cmd.Output()
	if err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return "", drainmodel.Externalf("resolving fixer commit %s: %v", sha, err)
}

// AwaitedFixers answers the trunk fixers some blocked item waits on as a
// trunk-already-red acquittal.
func AwaitedFixers(r *store.Reader) (map[string]bool, error) {
	rows, err := r.Query(`SELECT item_id FROM items WHERE state=?`, drainmodel.StateBlocked)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	awaited := map[string]bool{}
	for _, id := range ids {
		waiting, _, err := item.ReadWaitingOn(r, id)
		if err != nil {
			return nil, err
		}
		if waiting == nil {
			continue
		}
		if fixer := strings.TrimPrefix(waiting.Waiter, "item:"); fixer != waiting.Waiter && drainmodel.IsTrunkFixer(fixer) {
			awaited[fixer] = true
		}
	}
	// Include trunk fixers whose waiters were already unblocked when the fixer was closed.
	if relRows, err := r.Query(`SELECT DISTINCT json_extract(payload, '$.blocker') FROM events WHERE kind = 'item.wait-released' AND json_extract(payload, '$.blocker') LIKE 'fixer-main-%'`); err == nil {
		for relRows.Next() {
			var fixer string
			if err := relRows.Scan(&fixer); err == nil && drainmodel.IsTrunkFixer(fixer) {
				awaited[fixer] = true
			}
		}
		relRows.Close()
	}
	return awaited, nil
}

// FixerKeepsLive answers whether an open fixer has an active claim/lease/dispatch, a
// live or unexamined worker run, an active examination, or a refused candidate returning
// for repair, so resolveProvedFixers lets it finish instead of closing it. A finished
// worker whose candidate is waiting to gate (position candidate, not actively being
// examined) does not keep the fixer live.
func FixerKeepsLive(r *store.Reader, fixerID, judgeLandedKind string, runBelongsToItem func(r *store.Reader, runID, itemID string, hasReadOnly, hasNodes, hasDispatches bool) (bool, error)) (bool, error) {
	hasReadOnly, err := runhistory.TableExists(r, "read_only_runs")
	if err != nil {
		return false, err
	}
	if hasReadOnly {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM read_only_runs WHERE item_id=? AND settled=0)`, fixerID).Scan(&exists); err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
	}
	hasNodes, err := runhistory.TableExists(r, "node_runs")
	if err != nil {
		return false, err
	}
	if hasNodes {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_runs WHERE item_id=? AND outcome='running')`, fixerID).Scan(&exists); err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
	}
	hasDispatches, err := runhistory.TableExists(r, "dispatches")
	if err != nil {
		return false, err
	}

	// Any leased lane whose run_id belongs to this fixer (including run.allocate leases
	// before runs is written, and -judge leases) keeps the fixer live.
	laneRows, err := r.Query(`SELECT run_id FROM lanes WHERE state='leased' AND run_id IS NOT NULL`)
	if err != nil {
		return false, err
	}
	var leasedRuns []string
	for laneRows.Next() {
		var runID string
		if err := laneRows.Scan(&runID); err != nil {
			laneRows.Close()
			return false, err
		}
		leasedRuns = append(leasedRuns, runID)
	}
	if err := laneRows.Err(); err != nil {
		laneRows.Close()
		return false, err
	}
	laneRows.Close()
	for _, runID := range leasedRuns {
		belongs, err := runBelongsToItem(r, runID, fixerID, hasReadOnly, hasNodes, hasDispatches)
		if err != nil {
			return false, err
		}
		if !belongs {
			continue
		}
		waiting, err := RunIsWaitingCandidate(r, runID, judgeLandedKind)
		if err != nil {
			return false, err
		}
		if !waiting {
			return true, nil
		}
	}

	// Any unexamined drain.started (including a run that just exited before Loop.settle
	// examines its commit) keeps the fixer live unless its worker has finished and its
	// candidate is waiting to gate.
	startedRows, err := r.Query(
		`SELECT DISTINCT e.object_id FROM events e
		 WHERE e.kind = ? AND e.object_type = 'run'
		   AND json_valid(e.payload) AND json_extract(e.payload, '$.decision.item_id') = ?
		   AND NOT EXISTS(SELECT 1 FROM events x WHERE x.kind = ? AND x.object_type = 'run' AND x.object_id = e.object_id)`,
		runhistory.DispatchStartedKind, fixerID, runhistory.ExaminationDoneKind,
	)
	if err != nil {
		return false, err
	}
	var unexaminedRuns []string
	for startedRows.Next() {
		var id string
		if err := startedRows.Scan(&id); err != nil {
			startedRows.Close()
			return false, err
		}
		unexaminedRuns = append(unexaminedRuns, id)
	}
	if err := startedRows.Err(); err != nil {
		startedRows.Close()
		return false, err
	}
	startedRows.Close()
	for _, runID := range unexaminedRuns {
		waiting, err := RunIsWaitingCandidate(r, runID, judgeLandedKind)
		if err != nil {
			return false, err
		}
		if !waiting {
			return true, nil
		}
	}

	// Any active dispatch without a runs row or runhistory.ExaminationDoneKind keeps the fixer live.
	if hasDispatches {
		var pendingDispatch bool
		if err := r.QueryRow(
			`SELECT EXISTS(
				SELECT 1 FROM dispatches d
				WHERE d.item_id = ? AND d.action IN ('dispatch', 'retry') AND d.run_id IS NOT NULL
				  AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.run_id = d.run_id)
				  AND NOT EXISTS(SELECT 1 FROM events x WHERE x.kind = ? AND x.object_type = 'run' AND x.object_id = d.run_id)
			)`,
			fixerID, runhistory.ExaminationDoneKind,
		).Scan(&pendingDispatch); err != nil {
			return false, err
		}
		if pendingDispatch {
			return true, nil
		}
	}

	var runID, state string
	var eventSeq int64
	err = r.QueryRow(
		`SELECT run_id, state, event_seq FROM runs WHERE item_id = ? ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		fixerID,
	).Scan(&runID, &state, &eventSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !runhistory.IsTerminalRunState(state) {
		return true, nil
	}
	var resumed bool
	if err := r.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? AND seq > ?)`,
		run.ResumeKind, runID, eventSeq,
	).Scan(&resumed); err != nil {
		return false, err
	}
	if resumed {
		return true, nil
	}
	var refusalRaw []byte
	err = r.QueryRow(
		`SELECT payload FROM events WHERE kind = ? AND (object_id = ? OR (json_valid(payload) AND json_extract(payload, '$.writer_run_id') = ?)) ORDER BY seq DESC LIMIT 1`,
		storelog.RefusalKind, runID, runID,
	).Scan(&refusalRaw)
	if err == nil {
		var p struct {
			BaseSHA string `json:"base_sha"`
			HeadSHA string `json:"head_sha"`
		}
		if err := json.Unmarshal(refusalRaw, &p); err != nil {
			return false, err
		}
		return p.HeadSHA != "" && p.BaseSHA != "" && p.HeadSHA != p.BaseSHA, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var done bool
	if err := r.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?)`,
		runhistory.ExaminationDoneKind, runID,
	).Scan(&done); err != nil {
		return false, err
	}
	if done {
		return false, nil
	}
	waiting, err := RunIsWaitingCandidate(r, runID, judgeLandedKind)
	if err != nil {
		return false, err
	}
	if waiting {
		return false, nil
	}
	var candRaw []byte
	err = r.QueryRow(
		`SELECT payload FROM events WHERE kind IN (?, ?) AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
		runhistory.CandidateReadyKind, runhistory.CandidatePreparedKind, runID,
	).Scan(&candRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var c struct {
		BaseSHA string `json:"base_sha"`
		HeadSHA string `json:"head_sha"`
	}
	if err := json.Unmarshal(candRaw, &c); err != nil {
		return false, err
	}
	return c.HeadSHA != "" && c.BaseSHA != "" && c.HeadSHA != c.BaseSHA, nil
}

// RunIsWaitingCandidate reports whether runID's worker has finished in a terminal
// (non-resumed) state and produced an unexamined candidate that is waiting to gate
// rather than actively being examined or already landed.
func RunIsWaitingCandidate(r *store.Reader, runID, judgeLandedKind string) (bool, error) {
	var state string
	var eventSeq int64
	err := r.QueryRow(`SELECT state, event_seq FROM runs WHERE run_id = ?`, runID).Scan(&state, &eventSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !runhistory.IsTerminalRunState(state) {
		return false, nil
	}
	var resumed bool
	if err := r.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? AND seq > ?)`,
		run.ResumeKind, runID, eventSeq,
	).Scan(&resumed); err != nil {
		return false, err
	}
	if resumed {
		return false, nil
	}
	var doneOrLanded bool
	if err := r.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE kind IN (?, ?) AND object_type = 'run' AND object_id = ?)`,
		runhistory.ExaminationDoneKind, judgeLandedKind, runID,
	).Scan(&doneOrLanded); err != nil {
		return false, err
	}
	if doneOrLanded {
		return false, nil
	}
	var candSeq, resumeSeq int64
	if err := r.QueryRow(
		`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind IN (?, ?) AND object_type = 'run' AND object_id = ?`,
		runhistory.CandidateReadyKind, runhistory.CandidatePreparedKind, runID,
	).Scan(&candSeq); err != nil {
		return false, err
	}
	if candSeq == 0 {
		return false, nil
	}
	if err := r.QueryRow(
		`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?`,
		run.ResumeKind, runID,
	).Scan(&resumeSeq); err != nil {
		return false, err
	}
	if resumeSeq > candSeq {
		return false, nil
	}
	var latestExamKind string
	err = r.QueryRow(
		`SELECT kind FROM events WHERE kind IN (?, ?) AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
		runhistory.ExaminationClaimedKind, runhistory.ExaminationReleasedKind, runID,
	).Scan(&latestExamKind)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if latestExamKind == runhistory.ExaminationClaimedKind {
		return false, nil
	}
	var ownerRaw []byte
	err = r.QueryRow(
		`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
		runhistory.ExaminationOwnerKind, runID,
	).Scan(&ownerRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil {
		var owner *procguard.LoopOwner
		if err := json.Unmarshal(ownerRaw, &owner); err != nil {
			return false, err
		}
		if owner != nil {
			return false, nil
		}
	}
	return true, nil
}
