package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// ReasonPreserveFailed holds an item whose settled run left work in its lane
// that the loop could not preserve. The lane is retained as it stands — not reset, and not
// released for the next staging to clear — and the item waits for the operator, who
// repairs the cause and clears the fault so the next pass settles the run again.
const ReasonPreserveFailed = "preserve-failed"

// stopLaneRetained is the settlement's stop for that case. It ends the one examination
// without recording it examined — which would release the lane — and the loop takes it as
// that lane's condition, not its own: the hold keeps the item from being re-examined, so
// nothing spins, and every other lane goes on.
const stopLaneRetained = "lane-retained"

// retainUnpreserved answers abandon when preservation failed. It does not hide that
// failure: the cause is reported and recorded as the item's fault detail. Only a store
// that cannot record the hold stops the loop, because then nothing would keep the lane's
// work from the next staging.
//
// On 2026-11-17 the loop stopped on exactly this ("lane lane-14 retained: could not
// preserve uncommitted work: ... database is locked"), so one lane's settlement took
// every other lane's work down with it.
//
// An item that is already terminal is not held, and its lane is not retained: there is
// nothing to keep a closed item's lane for beyond its head, which is pinned. What the lane
// held besides is recorded and discarded, and the lane is reset and returned to rotation
// (discardTerminalLane). On 2026-11-18 the loop stopped on exactly this ("lane lane-1
// retained, and its item could not be held: item fixer-main-5ca0b0ff82bc is already
// closed"), over a lane a failed fixer rebase had left with unmerged paths.
func (l *Loop) retainUnpreserved(ctx context.Context, lane, runID, headSHA string, cause error) string {
	l.reportf("loop: lane %s retained: could not preserve its work: %v\n", lane, cause)
	itemID, err := l.runItem(ctx, runID)
	if err == nil && itemID == "" {
		err = errors.New("no item to hold for the retained lane")
	}
	if err == nil {
		err = l.holdItemFault(ctx, Candidate{ItemID: itemID, RunID: runID, LaneID: lane}, ReasonPreserveFailed, cause.Error())
	}
	if terminal := asItemTerminal(err); terminal != nil {
		return l.discardTerminalLane(ctx, lane, runID, headSHA, terminal, cause)
	}
	if err != nil {
		l.reportf("loop: lane %s retained, and its item could not be held: %v\n", lane, err)
		return StopFault
	}
	return stopLaneRetained
}

// runItem answers the item a run belongs to, or "" for no run.
func (l *Loop) runItem(ctx context.Context, runID string) (string, error) {
	if runID == "" {
		return "", nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var itemID sql.NullString
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM runs WHERE run_id = ?`, runID).Scan(&itemID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return itemID.String, err
}

// laneDiscardedKind records what a terminal item's lane held when its work could not be
// preserved and was discarded.
const laneDiscardedKind = "drain.lane-discarded"

// missingWorktreeSettledKind records how an ended run was settled when its lane worktree
// no longer existed, stating whether its work was kept (via a preserved ref or recorded
// candidate) and why.
const missingWorktreeSettledKind = "drain.missing-worktree-settled"

func init() {
	for _, kind := range []string{laneDiscardedKind, missingWorktreeSettledKind} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
}

// MissingWorktreeSettled is drain.missing-worktree-settled's payload.
type MissingWorktreeSettled struct {
	RunID            string `json:"run_id"`
	ItemID           string `json:"item_id,omitempty"`
	LaneID           string `json:"lane_id"`
	Worktree         string `json:"worktree"`
	WorkKept         bool   `json:"work_kept"`
	KeptRef          string `json:"kept_ref,omitempty"`
	CandidateHeadSHA string `json:"candidate_head_sha,omitempty"`
	Reason           string `json:"reason"`
}

// laneDiscarded is drain.lane-discarded's payload. Status is the lane's `git status
// --porcelain` before the reset: the record of what was discarded.
type laneDiscarded struct {
	RunID     string   `json:"run_id"`
	ItemID    string   `json:"item_id"`
	ItemState string   `json:"item_state"`
	LaneID    string   `json:"lane_id"`
	HeadSHA   string   `json:"head_sha,omitempty"`
	Status    []string `json:"status"`
	Cause     string   `json:"cause"`
}

// discardTerminalLane settles the lane of a terminal item whose work could not be
// preserved: the head is pinned (it is already a ref once pinned), what else the lane held
// is recorded, and the lane is reset and returned to rotation. Only a store that cannot
// record the discard stops the loop, because then the discarded state would have no record.
func (l *Loop) discardTerminalLane(ctx context.Context, lane, runID, headSHA string, terminal *itemTerminalError, cause error) string {
	target := l.laneTarget(lane)
	status, _ := l.git(ctx, target, "status", "--porcelain", "--untracked-files=all")
	lines := []string{}
	for _, line := range strings.Split(status, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	// Mid-rebase, HEAD is the rebase's own position on the trunk, not the lane's work: the
	// abort restores the branch, and that head is the one pinned.
	if l.abortInProgress(ctx, target) || headSHA == "" {
		headSHA, _ = l.revParse(ctx, target, "HEAD")
	}
	if err := l.pinLane(ctx, lane, terminal.ItemID, runID, headSHA); err != nil {
		if holdErr := l.holdItemFault(ctx, Candidate{ItemID: terminal.ItemID, LaneID: lane}, ReasonSettleFailed, err.Error()); holdErr != nil {
			l.reportf("loop: lane %s retained, and its pin failure could not be recorded: %v\n", lane, holdErr)
			return StopFault
		}
		return stopLaneRetained
	}
	body := laneDiscarded{RunID: runID, ItemID: terminal.ItemID, ItemState: terminal.State, LaneID: lane, HeadSHA: headSHA, Status: lines, Cause: cause.Error()}
	if err := appendJudgment(ctx, l.cfg.Store, laneDiscardedKind, "run", runID, body, l.cfg.Now().UTC()); err != nil {
		l.reportf("loop: lane %s's discard for the %s item %s could not be recorded: %v\n", lane, terminal.State, terminal.ItemID, err)
		return StopFault
	}
	l.reportf("loop: lane %s: item %s is already %s, so its unpreservable state is discarded (%d paths recorded) and the lane is reset\n",
		lane, terminal.ItemID, terminal.State, len(lines))
	if err := l.resetLane(ctx, lane); err != nil {
		// The next staging resets the lane again; one lane's reset is not the loop's fault.
		l.reportf("loop: lane %s could not be reset: %v\n", lane, err)
	}
	return ""
}

// abortInProgress aborts a rebase, merge, cherry-pick or revert left in progress in one
// checkout, and answers whether one was found. Each is looked for first, so a clean
// checkout costs one git call.
func (l *Loop) abortInProgress(ctx context.Context, dir string) bool {
	names := []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD"}
	args := []string{"rev-parse"}
	for _, name := range names {
		args = append(args, "--git-path", name)
	}
	out, err := l.git(ctx, dir, args...)
	if err != nil {
		return false
	}
	abort := map[string][]string{
		"rebase-merge": {"rebase", "--abort"}, "rebase-apply": {"rebase", "--abort"},
		"MERGE_HEAD": {"merge", "--abort"}, "CHERRY_PICK_HEAD": {"cherry-pick", "--abort"}, "REVERT_HEAD": {"revert", "--abort"},
	}
	found := false
	paths := strings.Split(strings.TrimSpace(out), "\n")
	for i, path := range paths {
		if i >= len(names) {
			break
		}
		path = strings.TrimSpace(path)
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		found = true
		if _, err := l.git(ctx, dir, abort[names[i]]...); err != nil {
			l.reportf("loop: aborting the %s left in %s failed: %v\n", abort[names[i]][0], dir, err)
		} else {
			l.reportf("loop: aborted the %s left in progress in %s\n", abort[names[i]][0], dir)
		}
	}
	return found
}

// laneRetainedError is a settlement step's answer when abandon retained its lane
// (stopLaneRetained). The step's caller cannot return a stop, so the retention travels as
// this error, and the examination's completion turns it back into the lane's stop
// (retainedOutcome): one lane's retained work is that lane's condition, never the loop's.
type laneRetainedError struct{ lane string }

func (e *laneRetainedError) Error() string {
	return "lane " + e.lane + " retained after preservation failed"
}

// retainedAfter answers the error for a non-empty abandon stop: a retained lane is the
// lane's condition, and only StopFault — the store could not record the hold or the
// discard — is the loop's.
func retainedAfter(lane, stop string) error {
	if stop == stopLaneRetained {
		return &laneRetainedError{lane: lane}
	}
	return Externalf("lane %s retained after preservation failed", lane)
}

// retainedOutcome turns a settlement's laneRetainedError back into the lane's stop.
func retainedOutcome(o laneOutcome) laneOutcome {
	var retained *laneRetainedError
	if o.stop == "" && errors.As(o.err, &retained) {
		return laneOutcome{stop: stopLaneRetained}
	}
	return o
}

// laneWorktreeMissing reports whether lane's Git worktree no longer exists on disk
// (either the directory or its .git entry is absent).
func (l *Loop) laneWorktreeMissing(lane string) bool {
	if l.nonLanding || lane == "" {
		return false
	}
	target := l.laneTarget(lane)
	if target == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(target, ".git"))
	return errors.Is(err, os.ErrNotExist)
}

// isRetainedPreservationLease reports whether leases consists solely of an
// unbounded preservation lease retained for work's own ended run after its
// prior examiner ended without releasing the lane.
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

// runAwaitsPreservation reports whether an unfinished pending run on its lane still
// awaits preservation — either because its item is held preserve-failed, or because
// the run has ended with no recorded candidate and no preservation/discard record yet.
// Reapers must not release a lane while this is true so the worktree is not removed
// before its work is kept.
func runAwaitsPreservation(r *store.Reader, w *pendingWork, faults map[string]ItemFault) (bool, error) {
	if w == nil || w.Done || w.LaneReleased || w.Decision.RunRequest == nil || w.Decision.RunRequest.RunID == "" {
		return false, nil
	}
	if f, ok := faults[w.Decision.ItemID]; ok && f.Reason == ReasonPreserveFailed {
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

// settleMissingWorktreePreservation records the settlement disposition for an ended
// run whose lane worktree no longer exists. If a preserved ref or recorded candidate
// exists for the run, that is what is kept; otherwise the record states that the run's
// work was not kept and why.
func (l *Loop) settleMissingWorktreePreservation(ctx context.Context, lane, runID, reason string) (MissingWorktreeSettled, error) {
	if runID == "" {
		return MissingWorktreeSettled{}, nil
	}
	var existing *MissingWorktreeSettled
	var itemID, candidateHead string
	if l.cfg.Store != "" {
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var raw []byte
			err := r.QueryRow(
				`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
				missingWorktreeSettledKind, runID,
			).Scan(&raw)
			if err == nil && len(raw) > 0 {
				var rec MissingWorktreeSettled
				if uErr := json.Unmarshal(raw, &rec); uErr == nil {
					existing = &rec
					return nil
				}
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			var runItem sql.NullString
			if err := r.QueryRow(`SELECT item_id FROM runs WHERE run_id = ?`, runID).Scan(&runItem); err == nil && runItem.Valid {
				itemID = runItem.String
			}
			var candHead sql.NullString
			err = r.QueryRow(
				`SELECT COALESCE(json_extract(payload, '$.head_sha'), json_extract(payload, '$.worker_head_sha'), '')
				 FROM events WHERE object_id = ? AND kind IN ('drain.candidate-ready', 'drain.candidate', 'drain.prepared-candidate', 'drain.candidate-gated', 'drain.retirement')
				 ORDER BY seq DESC LIMIT 1`,
				runID,
			).Scan(&candHead)
			if err == nil && candHead.Valid {
				candidateHead = strings.TrimSpace(candHead.String)
			}
			return nil
		}); err != nil {
			return MissingWorktreeSettled{}, err
		}
	}
	if existing != nil {
		return *existing, nil
	}
	if itemID == "" {
		itemID, _ = l.runItem(ctx, runID)
	}
	target := l.laneTarget(lane)
	repo := l.lanePinRepository(lane)
	ref := preservedPrefix + runID
	rec := MissingWorktreeSettled{
		RunID:    runID,
		ItemID:   itemID,
		LaneID:   lane,
		Worktree: target,
	}
	if repo != "" {
		if refs, err := l.git(ctx, repo, "for-each-ref", "--format=%(refname)", ref); err == nil {
			for _, name := range strings.Split(refs, "\n") {
				if strings.TrimSpace(name) == ref {
					rec.WorkKept = true
					rec.KeptRef = ref
					rec.Reason = "lane worktree no longer exists; preserved ref kept"
					if old, terminal, dispErr := l.preservationDisposition(ctx, runID); dispErr == nil && !terminal && old == nil {
						if body, showErr := l.git(ctx, repo, "show", "-s", "--format=%B", ref); showErr == nil {
							var p PreservedWork
							if json.Unmarshal([]byte(body), &p) == nil && p.RunID == runID {
								_ = appendJudgment(ctx, l.cfg.Store, workPreservedKind, "run", runID, p, l.cfg.Now().UTC())
							}
						}
					}
					break
				}
			}
		}
	}
	if !rec.WorkKept {
		runPin := pinRef(runID)
		pinFound := ""
		if repo != "" {
			if out, err := l.git(ctx, repo, "for-each-ref", "--format=%(objectname)", runPin); err == nil {
				pinFound = strings.TrimSpace(out)
			}
		}
		if candidateHead != "" {
			rec.WorkKept = true
			rec.CandidateHeadSHA = candidateHead
			if pinFound != "" {
				rec.KeptRef = runPin
			}
			rec.Reason = "lane worktree no longer exists; recorded candidate kept"
		} else if pinFound != "" {
			rec.WorkKept = true
			rec.KeptRef = runPin
			rec.CandidateHeadSHA = pinFound
			rec.Reason = "lane worktree no longer exists; pinned run ref kept"
		} else {
			rec.WorkKept = false
			rec.Reason = "lane worktree no longer exists; no preserved ref or recorded candidate exists"
			if reason != "" {
				rec.Reason = fmt.Sprintf("%s (%s)", rec.Reason, reason)
			}
		}
	}
	if l.cfg.Store != "" {
		if err := appendJudgment(ctx, l.cfg.Store, missingWorktreeSettledKind, "run", runID, rec, l.cfg.Now().UTC()); err != nil {
			return MissingWorktreeSettled{}, err
		}
	}
	return rec, nil
}

// releaseMissingWorktreePreserveFaults clears active preserve-failed holds whose
// lane worktree no longer exists so the next pass settles the ended run without a
// preservation fault and offers the item again with no operator command.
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
			if f.Reason != ReasonPreserveFailed {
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
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			if w := works[f.ItemID]; w != nil && !w.Done && w.Decision.RunRequest != nil {
				runID := w.Decision.RunRequest.RunID
				if !l.isRunActive(runID) {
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
				}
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
