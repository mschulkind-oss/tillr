package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr/store"
)

func isTransientPreservationStoreError(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && isStoreBusyError(err)
}

func (l *Loop) retainUnpreserved(ctx context.Context, lane, runID, headSHA string, cause error) string {
	if isTransientPreservationStoreError(ctx, cause) {
		l.reportf("loop: lane %s preservation deferred: store busy or timed out; will retry on a later pass: %v\n", lane, cause)
		return stopPreserveStoreBusy
	}
	l.reportf("loop: lane %s retained: could not preserve its work: %v\n", lane, cause)
	itemID, err := l.runItem(ctx, runID)
	if err == nil && itemID == "" {
		err = errors.New("no item to hold for the retained lane")
	}
	reason := ReasonPreserveFailed
	var ph *lanepool.PreserveHoldError
	if errors.As(cause, &ph) && ph.Reason != "" {
		reason = ph.Reason
	}
	if err == nil {
		err = l.holdItemFault(ctx, Candidate{ItemID: itemID, RunID: runID, LaneID: lane}, reason, cause.Error())
	}
	if terminal := asItemTerminal(err); terminal != nil {
		return l.discardTerminalLane(ctx, lane, runID, headSHA, terminal, cause)
	}
	if err != nil {
		if isTransientPreservationStoreError(ctx, err) {
			l.reportf("loop: lane %s preservation hold deferred: store busy or timed out; will retry on a later pass: %v\n", lane, err)
			return stopPreserveStoreBusy
		}
		l.reportf("loop: lane %s retained, and its item could not be held: %v\n", lane, err)
		return StopFault
	}
	return stopLaneRetained
}

func (l *Loop) discardTerminalLane(ctx context.Context, lane, runID, headSHA string, terminal *itemTerminalError, cause error) string {
	target := l.laneTarget(lane)
	status, _ := l.git(ctx, target, "status", "--porcelain", "--untracked-files=normal")
	lines := []string{}
	for _, line := range strings.Split(status, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if l.abortInProgress(ctx, target) || headSHA == "" {
		headSHA, _ = l.revParse(ctx, target, "HEAD")
	}
	if headSHA != "" {
		if err := l.pinLane(ctx, lane, terminal.ItemID, runID, headSHA); err != nil {
			if holdErr := l.holdItemFault(ctx, Candidate{ItemID: terminal.ItemID, LaneID: lane}, ReasonSettleFailed, err.Error()); holdErr != nil {
				l.reportf("loop: lane %s retained, and its pin failure could not be recorded: %v\n", lane, holdErr)
				return StopFault
			}
			return stopLaneRetained
		}
	}
	body := laneDiscarded{RunID: runID, ItemID: terminal.ItemID, ItemState: terminal.State, LaneID: lane, HeadSHA: headSHA, Status: lines, Cause: cause.Error()}
	if err := appendJudgment(ctx, l.cfg.Store, laneDiscardedKind, "run", runID, body, l.cfg.Now().UTC()); err != nil {
		l.reportf("loop: lane %s's discard for the %s item %s could not be recorded: %v\n", lane, terminal.State, terminal.ItemID, err)
		return StopFault
	}
	l.reportf("loop: lane %s: item %s is already %s, so its unpreservable state is discarded (%d paths recorded) and the lane is reset\n",
		lane, terminal.ItemID, terminal.State, len(lines))
	if err := l.resetLane(ctx, lane); err != nil {
		l.reportf("loop: lane %s could not be reset: %v\n", lane, err)
	}
	return ""
}

// retainedOutcome turns a settlement's laneRetainedError back into the lane's stop,
// and turns a transient preservation store-busy stop into a retryable pass error.
func retainedOutcome(o laneOutcome) laneOutcome {
	if o.stop == stopPreserveStoreBusy {
		if o.err == nil {
			o.err = &preserveStoreBusyError{}
		}
		o.stop = ""
		return o
	}
	var retained *laneRetainedError
	if o.stop == "" && errors.As(o.err, &retained) {
		return laneOutcome{stop: stopLaneRetained}
	}
	return o
}

// laneWorktreeMissing reports whether lane's Git worktree is unusable on disk. A
// directory with a .git entry but no resolvable HEAD is the same recovery case as a
// missing worktree: settlement cannot inspect or preserve a candidate through it.
func (l *Loop) laneWorktreeMissing(lane string) bool {
	return !l.nonLanding && l.laneWorktreeUnavailable(lane)
}

// laneWorktreeUnavailable checks one lane's filesystem state without applying the
// loop's definition-level Git exemption.
func (l *Loop) laneWorktreeUnavailable(lane string) bool {
	if lane == "" {
		return false
	}
	target := l.laneTarget(lane)
	if target == "" {
		return false
	}
	gitEntry := filepath.Join(target, ".git")
	info, err := os.Stat(gitEntry)
	if err != nil {
		return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
	}
	gitDir := gitEntry
	if !info.IsDir() {
		raw, readErr := os.ReadFile(gitEntry)
		if readErr != nil {
			return true
		}
		entry := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(entry, "gitdir:") {
			return true
		}
		gitDir = strings.TrimSpace(strings.TrimPrefix(entry, "gitdir:"))
		if gitDir == "" {
			return true
		}
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(target, gitDir)
		}
	}
	rawHead, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return true
	}
	head := strings.TrimSpace(string(rawHead))
	if head == "" {
		return true
	}
	if !strings.HasPrefix(head, "ref:") {
		return false
	}
	ref := strings.TrimSpace(strings.TrimPrefix(head, "ref:"))
	if ref == "" {
		return true
	}
	commonDir := gitDir
	if raw, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		commonDir = strings.TrimSpace(string(raw))
		if !filepath.IsAbs(commonDir) {
			commonDir = filepath.Join(gitDir, commonDir)
		}
	}
	if _, err := os.Stat(filepath.Join(gitDir, ref)); err == nil {
		return false
	}
	if commonDir != gitDir {
		if _, err := os.Stat(filepath.Join(commonDir, ref)); err == nil {
			return false
		}
	}
	packed, err := os.ReadFile(filepath.Join(commonDir, "packed-refs"))
	if err != nil {
		return true
	}
	for _, line := range strings.Split(string(packed), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == ref {
			return false
		}
	}
	return true
}

func isRetainedPreservationLease(work *pendingWork, d Decision, leases []LaneLease) bool {
	if work == nil || work.Done || work.Ready || work.LaneReleased || work.Examining || work.Examiner != nil {
		return false
	}
	if d.Action != ActionSettle && d.Action != ActionJudge {
		return false
	}
	if d.RunRequest == nil || d.RunRequest.RunID == "" || len(leases) == 0 {
		return false
	}
	for _, lease := range leases {
		if lease.LaneID != d.LaneID || lease.RunID != d.RunRequest.RunID || lease.LeasedUntil != nil {
			return false
		}
	}
	return true
}

func runAwaitsPreservation(r *store.Reader, w *pendingWork, faults map[string]ItemFault) (bool, error) {
	if w == nil || w.Done || w.LaneReleased || w.Decision.RunRequest == nil || w.Decision.RunRequest.RunID == "" {
		return false, nil
	}
	if f, ok := faults[w.Decision.ItemID]; ok && lanepool.IsPreserveHoldReason(f.Reason) {
		return true, nil
	}
	if w.Candidate != nil {
		return false, nil
	}
	runID := w.Decision.RunRequest.RunID
	rec, err := terminalRecord(r, runID)
	if err != nil || rec == nil {
		return false, err
	}
	var preserved bool
	err = r.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?, ?, ?))`,
		runID, workPreservedKind, laneDiscardedKind, endedWorkSavedKind, missingWorktreeSettledKind,
	).Scan(&preserved)
	if err != nil {
		return false, err
	}
	return !preserved, nil
}

func readPendingWorkViews(r *store.Reader) ([]procguard.PendingWorkView[*pendingWork], error) {
	works, err := readPending(r)
	if err != nil {
		return nil, err
	}
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	out := make([]procguard.PendingWorkView[*pendingWork], 0, len(works))
	for _, w := range works {
		v := toPendingWorkView(w)
		awaits, err := runAwaitsPreservation(r, w, faults)
		if err != nil {
			return nil, err
		}
		v.AwaitsPreservation = awaits
		out = append(out, v)
	}
	return out, nil
}

func (l *Loop) settleMissingWorktreePreservation(ctx context.Context, lane, runID, reason string) (MissingWorktreeSettled, error) {
	return l.lanepoolHost().SettleMissingWorktreePreservation(ctx, lane, runID, reason, l.lanePinRepository(lane), pinRef(runID))
}

// healMissingRefHolds repairs the two missing-ref holds whose evidence is still
// recoverable: a dirty held candidate can recreate its run pin from the recorded head,
// and a preserve-failed hold can be reconciled when its missing preserved ref no longer
// represents live lane work. It never discards a ref failure while the work is still live.
func (l *Loop) healMissingRefHolds(ctx context.Context) error {
	if l.nonLanding || l.cfg.Store == "" {
		return nil
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var works map[string]*pendingWork
	var faults map[string]ItemFault
	if err := r.ReadTx(ctx, func(reader *store.Reader) error {
		var err error
		works, err = readPending(reader)
		if err != nil {
			return err
		}
		faults, err = ReadItemFaults(reader)
		return err
	}); err != nil {
		r.Close()
		return err
	}
	r.Close()

	for _, work := range works {
		if work == nil || work.Candidate == nil || work.DirtyHold == nil {
			continue
		}
		c := *work.Candidate
		if err := l.pinnedCandidate(ctx, c); err == nil {
			continue
		}
		// Rebuilding a pin is safe only when the recorded object is still present.
		if c.HeadSHA == "" || c.Worktree == "" {
			continue
		}
		if _, err := l.revParse(ctx, c.Worktree, c.HeadSHA+"^{commit}"); err != nil {
			continue
		}
		if err := l.pinLane(ctx, c.LaneID, c.ItemID, c.RunID, c.HeadSHA); err != nil {
			return err
		}
		l.reportf("loop: healed missing dirty-hold pin %s from recorded candidate %s\n", pinRef(c.RunID), c.HeadSHA)
	}

	var reconciled []ItemFault
	for _, f := range faults {
		if !lanepool.IsPreserveHoldReason(f.Reason) || !strings.Contains(f.Detail, "missing preserved ref ") {
			continue
		}
		w := works[f.ItemID]
		if w == nil {
			continue
		}
		lane := f.LaneID
		if lane == "" {
			lane = w.Decision.LaneID
		}
		if w.Candidate != nil && l.pinnedCandidate(ctx, *w.Candidate) == nil {
			// A recorded, pinned candidate is already the authoritative retention for
			// its committed head; a missing auxiliary preserved ref is stale.
			reconciled = append(reconciled, f)
			continue
		}
		base := w.BaseSHA
		if base == "" {
			base = w.Decision.NodeBaseSHA
		}
		if lane == "" || w.Decision.RunRequest == nil || base == "" {
			continue
		}
		if err := l.preserveWorkFromBase(ctx, lane, w.Decision.RunRequest.RunID, base, "reconcile stale missing-ref hold"); err != nil {
			return err
		}
		reconciled = append(reconciled, f)
	}
	if len(reconciled) == 0 {
		return nil
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var reports reportBuffer
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		current, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range reconciled {
			cur, ok := current[f.ItemID]
			if !ok || cur.Seq != f.Seq {
				continue
			}
			if err := clearItemFault(tx, cur, at); err != nil {
				return err
			}
			reports.addf("loop: healed %s hold on %s after reconciling its stale missing preserved ref\n", cur.Reason, cur.ItemID)
		}
		return nil
	}); err != nil {
		return err
	}
	l.flushReports(reports)
	return nil
}

func (l *Loop) releaseMissingWorktreePreserveFaults(ctx context.Context) error {
	if l.nonLanding || l.cfg.Store == "" {
		return nil
	}
	matchingFaults := func(r *store.Reader) ([]ItemFault, map[string]*pendingWork, error) {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return nil, nil, err
		}
		works, err := readPending(r)
		if err != nil {
			return nil, nil, err
		}
		var out []ItemFault
		for _, f := range faults {
			settlementFault := f.Reason == ReasonSettleFailed
			candidateMismatch := f.Reason == ReasonCandidateMismatch
			if !lanepool.IsPreserveHoldReason(f.Reason) && !settlementFault && !candidateMismatch {
				continue
			}
			lane := f.LaneID
			if lane == "" {
				if w := works[f.ItemID]; w != nil {
					lane = w.Decision.LaneID
				}
			}
			if lane == "" || !l.laneWorktreeMissing(lane) {
				continue
			}
			// A candidate-bearing, HEAD-less lane is retained by its recorded
			// commit. Clear the derived fault once and settle the ended run through
			// the missing-worktree path rather than re-raising the same mismatch.
			out = append(out, f)
		}
		return out, works, nil
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var toClear []ItemFault
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		toClear, _, err = matchingFaults(tx)
		return err
	})
	r.Close()
	if err != nil || len(toClear) == 0 {
		return err
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []ItemFault
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		current, works, err := matchingFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range current {
			runID, laneID := autoClearEffective(f, works[f.ItemID])
			again, err := autoClearRecorded(tx.Reader(), missingWorktreeAutoClearKind, f.ItemID, runID, laneID)
			if err != nil {
				return err
			}
			if again {
				// D-OD14 rule 3: a second marked clear for the same run stays held.
				continue
			}
			if err := clearItemFaultWith(tx, f, at, "drain", map[string]any{
				autoClearField:      missingWorktreeAutoClearKind,
				"effective_run_id":  runID,
				"effective_lane_id": laneID,
			}); err != nil {
				return err
			}
			if err := l.releaseInactiveExaminationTx(tx, works[f.ItemID], at); err != nil {
				return err
			}
			cleared = append(cleared, f)
		}
		return nil
	})
	if err == nil {
		for _, f := range cleared {
			l.reportf("loop: cleared %s hold on %s: lane worktree %s no longer exists; run will settle without preservation fault\n",
				f.Reason, f.ItemID, l.laneTarget(f.LaneID))
		}
	}
	return err
}

const (
	autoClearField               = "auto_clear"
	missingWorktreeAutoClearKind = "missing-worktree-preserve"
	staleItemBaseAutoClearKind   = "stale-item-base-settle"
	// infrastructureRepeatAutoClearKind marks a clear made once a recorded backend recovered (D-OD21).
	infrastructureRepeatAutoClearKind = "infrastructure-repeat-recovered"
)

// releaseInactiveExaminationTx releases the examination owner and lease of a pending work
// whose run is no longer active, so the planner can examine the item again.
func (l *Loop) releaseInactiveExaminationTx(tx *store.Tx, w *pendingWork, at time.Time) error {
	if w == nil || w.Done || w.Decision.RunRequest == nil {
		return nil
	}
	runID := w.Decision.RunRequest.RunID
	if l.isRunActive(runID) {
		return nil
	}
	if w.Examiner != nil {
		if err := appendEffect(tx, examinationOwnerKind, runID, (*LoopOwner)(nil), at); err != nil {
			return err
		}
	}
	if w.Examining {
		if err := appendEffect(tx, examinationReleasedKind, runID, struct{}{}, at); err != nil {
			return err
		}
	}
	return nil
}

// autoClearEffective names the run and lane an automatic clear acts on: the
// fault's own IDs, or the pending work's when the fault names none (D-OD14 rule 2).
func autoClearEffective(f ItemFault, w *pendingWork) (runID, laneID string) {
	runID, laneID = f.RunID, f.LaneID
	if w == nil {
		return runID, laneID
	}
	if runID == "" && w.Decision.RunRequest != nil {
		runID = w.Decision.RunRequest.RunID
	}
	if laneID == "" {
		laneID = w.Decision.LaneID
	}
	return runID, laneID
}

// autoClearRecorded reports whether an earlier clear marked with kind already covers this
// run (or, for a run-less fault, this lane), so a returning fault stays held (D-OD14 rule 3,
// D-OD15 rule 5).
func autoClearRecorded(r *store.Reader, kind, itemID, runID, laneID string) (bool, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? ORDER BY seq`, itemFaultClearedKind, itemID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	matched := false
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		var p map[string]any
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return false, err
		}
		str := func(k string) string { s, _ := p[k].(string); return s }
		if str(autoClearField) == kind {
			if runID != "" && str("effective_run_id") == runID {
				return true, nil
			}
			if runID == "" && str("effective_run_id") == "" && str("effective_lane_id") == laneID {
				matched = true
			}
			continue
		}
		if by := str("by"); (by != "" && by != "drain") || str("effective_run_id") != "" || str("run_id") != "" {
			matched = false
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return runID == "" && matched, nil
}

func isPreserveUntrackedStageFault(f ItemFault) bool {
	return f.Reason == ReasonStageFailed && strings.Contains(f.Detail, "untracked files left unsaved and on disk")
}

func isEmptyCherryPickPreserveStageFault(f ItemFault) bool {
	return f.Reason == ReasonStageFailed &&
		strings.Contains(f.Detail, "apply preserved work: applying preserved commit") &&
		strings.Contains(f.Detail, "The previous cherry-pick is now empty")
}

// releasePreserveStageFaults clears stage-failed holds recorded when preserving a
// workflow lane hit an untracked-file bound once the lane's worktree is missing or its
// untracked files are back within bounds (for example after .gitignore updates or
// cleanup on disk), or when applying preserved work failed on an empty cherry-pick
// that is now dropped automatically.
func (l *Loop) releasePreserveStageFaults(ctx context.Context) error {
	if l.nonLanding || l.cfg.Store == "" {
		return nil
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var faults map[string]ItemFault
	var works map[string]*pendingWork
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		faults, err = ReadItemFaults(tx)
		if err != nil {
			return err
		}
		works, err = readPending(tx)
		return err
	})
	r.Close()
	if err != nil || len(faults) == 0 {
		return err
	}
	host := l.lanepoolHost()
	var toClear []ItemFault
	reasons := map[string]string{}
	for _, f := range faults {
		if isEmptyCherryPickPreserveStageFault(f) {
			toClear = append(toClear, f)
			reasons[f.ItemID] = "empty preserved commit cherry-pick is now dropped automatically"
			continue
		}
		if !isPreserveUntrackedStageFault(f) {
			continue
		}
		lane := f.LaneID
		if lane == "" {
			if w := works[f.ItemID]; w != nil {
				lane = w.Decision.LaneID
			}
		}
		if lane == "" {
			continue
		}
		if l.laneWorktreeMissing(lane) {
			toClear = append(toClear, f)
			reasons[f.ItemID] = "lane worktree " + l.laneTarget(lane) + " no longer exists"
			continue
		}
		over, err := host.UntrackedOverBound(ctx, lane)
		if err != nil || over != "" {
			continue
		}
		toClear = append(toClear, f)
		reasons[f.ItemID] = "lane " + lane + " untracked files are now within preservation bounds"
	}
	if len(toClear) == 0 {
		return nil
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []ItemFault
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		current, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range toClear {
			cur, ok := current[f.ItemID]
			if !ok || cur.Seq != f.Seq {
				continue
			}
			if err := clearItemFault(tx, cur, at); err != nil {
				return err
			}
			cleared = append(cleared, cur)
		}
		return nil
	})
	if err == nil {
		for _, f := range cleared {
			l.reportf("loop: cleared %s hold on %s: %s\n", f.Reason, f.ItemID, reasons[f.ItemID])
		}
	}
	return err
}
