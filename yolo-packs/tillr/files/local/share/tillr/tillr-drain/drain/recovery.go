package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const setAsideKind = "drain.set-aside"

func init() {
	if err := event.Register(setAsideKind, Utility); err != nil {
		panic(err)
	}
}

// AcquitRun closes the current attributed fault, retaining both the diagnosis and
// the operator's explanation. It does not erase gate verdicts or authorize a retry.
// Verifier triage can only be cleared by authorizing a retry.
func AcquitRun(tx *store.Tx, runID, why string, at time.Time) error {
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(why) == "" {
		return Usagef("acquit needs --run and --why")
	}
	faults, err := ReadItemFaults(tx.Reader())
	if err != nil {
		return err
	}
	for itemID, f := range faults {
		if f.RunID != runID {
			continue
		}
		if f.Reason == reasonVerifyTriage {
			return Usagef("item %q is held for verifier triage; %s", itemID, f.ClearCommand(""))
		}
		body, err := json.Marshal(struct {
			ItemFault
			Why string `json:"why"`
		}{f, why})
		if err != nil {
			return err
		}
		if _, err = tx.Append(event.Event{Kind: itemFaultClearedKind, ObjectType: "item", ObjectID: &itemID, Payload: body, At: at}); err != nil {
			return err
		}
		return item.ClearActiveHoldsByCause(tx, itemID, item.HoldCauseItemFault, "operator", "", at)
	}
	return Usagef("run %q has no conviction", runID)
}

// recoveryWork validates the assignment under the same write lock that claims or
// releases it. No lease, including an expired-looking lease, is stolen here.
func recoveryWork(r *store.Reader, runID string) (*pendingWork, error) {
	w, _, _, err := recoveryWorkState(r, runID, false)
	return w, err
}

func recoveryWorkState(r *store.Reader, runID string, allowLeased bool) (*pendingWork, string, *string, error) {
	works, byRun, err := readPendingHistory(r)
	if err != nil {
		return nil, "", nil, err
	}
	w := byRun[runID]
	if w == nil || w.Done || works[w.Decision.ItemID] != w || w.Decision.RunRequest == nil {
		return nil, "", nil, Usagef("run %q has no pending candidate in its lane", runID)
	}
	var state string
	var leasedRun *string
	if !w.LaneReleased {
		err := r.QueryRow(`SELECT state,run_id FROM lanes WHERE lane_id=?`, w.Decision.LaneID).Scan(&state, &leasedRun)
		if err != nil && (err != sql.ErrNoRows || isPoolLaneName(w.Decision.LaneID)) {
			return nil, "", nil, err
		}
		if err == sql.ErrNoRows {
			state = run.LaneStateIdle
		} else if !allowLeased && (state != run.LaneStateIdle || leasedRun != nil) {
			return nil, "", nil, Usagef("lane %q is held; stop its loop before recovery", w.Decision.LaneID)
		}
	}
	rec, err := terminalRecord(r, runID)
	if err != nil {
		return nil, "", nil, err
	}
	if rec == nil {
		return nil, "", nil, Usagef("run %q has no terminal record", runID)
	}
	return w, state, leasedRun, nil
}

type recoverySession struct {
	owner      LoopOwner
	nextPassAt int64
}

func equalLeaseHolder(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (l *Loop) setAsideLaneHeld(sessions []recoverySession, c Candidate, leasedRun *string) (bool, error) {
	here, err := currentLoopOwner()
	if err != nil {
		return false, err
	}
	at := l.cfg.Now()
	for _, s := range sessions {
		if s.owner.Domain != here.Domain || s.owner.UID != here.UID {
			if at.UnixMilli() <= s.nextPassAt+SessionGrace.Milliseconds() {
				return true, nil
			}
			continue
		}
		dead, err := ownerDead(&s.owner, here)
		if err != nil {
			return false, err
		}
		if !dead {
			return true, nil
		}
	}
	live, err := liveRunIDs(l.cfg.Store)
	if err != nil {
		return false, err
	}
	if live[c.RunID] || (leasedRun != nil && *leasedRun != "" && live[*leasedRun]) {
		return true, nil
	}
	checkGate := func(cand Candidate) bool {
		if cand.RunID == "" {
			return false
		}
		for _, dir := range candidateGateDirsForStore(l.cfg.Store, cand) {
			face, ok := readDetachedGateFace(dir)
			if !ok || face.RunID != cand.RunID {
				continue
			}
			running, err := heavySupervisorRunning(face.PID, face.StartTicks)
			if err == nil && running {
				return true
			}
		}
		return false
	}
	if checkGate(c) {
		return true, nil
	}
	if leasedRun != nil && *leasedRun != "" && *leasedRun != c.RunID {
		leasedCand := c
		leasedCand.RunID = *leasedRun
		if checkGate(leasedCand) {
			return true, nil
		}
	}
	return false, nil
}

// Examine claims one pending lane and calls the loop's actual examination worker.
// Gate, landing, item verdict, reset and examination records therefore have one
// implementation rather than a second operator-only sequence.
func (l *Loop) Examine(ctx context.Context, runID string) (LoopResult, error) {
	defer boundaryPkg.EnterLoop()() // an operator recovery command writes refs/tillr as the loop (D-LS8)
	result := LoopResult{}
	if strings.TrimSpace(runID) == "" {
		return result, Usagef("examine needs --run")
	}
	if err := l.finishReleaseIntent(ctx, runID); err != nil {
		return result, err
	}
	owner, err := currentLoopOwner()
	if err != nil {
		return result, err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return result, err
	}
	defer s.Close()
	var w *pendingWork
	var d Decision
	at := l.cfg.Now().UTC()
	err = writeGathered(ctx, s, func(txCtx context.Context, tx *store.Tx) error {
		w, d = nil, Decision{}
		result.FirstGeneration, result.LastGeneration = "", ""
		var err error
		w, err = recoveryWork(tx.Reader(), runID)
		if err != nil {
			return err
		}
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		if f, ok := faults[w.Decision.ItemID]; ok {
			return Usagef("item %q is held by fault %d: %s; diagnose and acquit first", f.ItemID, f.Seq, f.Detail)
		}
		if w.BoundaryFailed {
			return Usagef("run %q has a boundary conviction; acquit it first", runID)
		}
		// Use the complete planner, not pendingDecision alone: it observes
		// current repair inputs and invalidates changed workflows. Planning
		// does not apply other items or reap other lanes for this command.
		itemWorktrees := l.cfg.ItemWorktrees || (!isPoolLaneName(w.Decision.LaneID) && !documentDesk(w.Decision.LaneID))
		lanes := []string{w.Decision.LaneID}
		if w.LaneReleased {
			if itemWorktrees {
				lanes = []string{w.Decision.ItemID}
			} else {
				lanes = l.cfg.Lanes
			}
		}
		tick := Pass{ExamineItem: w.Decision.ItemID, Build: l.plannerBuild(), Now: at.Format(time.RFC3339), AvailableLanes: &lanes, ItemWorktrees: itemWorktrees}
		if stager, ok := l.cfg.Stage.(*LaneStager); ok {
			tick.BriefTemplate = &stager.Template
		}
		var questions QuestionSource
		if len(l.cfg.QuestionsCmd) > 0 {
			questions = &VantageQuestions{Root: l.cfg.Root, Command: l.cfg.QuestionsCmd, Context: txCtx}
		} else {
			questions = docquestions.NewTreeQuestions(l.cfg.Root)
		}
		plans, err := Plan(tx.Reader(), tick, l.cfg.Policy, questions)
		if err != nil {
			return err
		}
		for _, plan := range plans {
			var next Decision
			if err := json.Unmarshal(plan.Payload, &next); err != nil {
				return err
			}
			if next.ItemID == w.Decision.ItemID {
				d = next
				break
			}
		}
		if d.RunRequest != nil && d.RunRequest.RunID != runID {
			return Usagef("run %q is no longer the item's pending transition", runID)
		}
		if d.Action != ActionJudge && d.Action != ActionSettle {
			return Usagef("run %q cannot be examined: %s", runID, d.Reason)
		}
		generation, err := allocateGeneration(tx)
		if err != nil {
			return err
		}
		d.PassID = generation
		request := *d.RunRequest
		request.CorrelationID = generation
		d.RunRequest = &request
		result.FirstGeneration, result.LastGeneration = generation, generation
		releasedUnstaged := w.LaneReleased && w.Candidate == nil
		if !releasedUnstaged {
			var state string
			var leasedRun *string
			if err := tx.QueryRow(`SELECT state,run_id FROM lanes WHERE lane_id=?`, d.LaneID).Scan(&state, &leasedRun); err != nil && err != sql.ErrNoRows {
				return err
			} else if err == nil && (state != run.LaneStateIdle || leasedRun != nil) {
				return Usagef("lane %q is held; stop its loop before recovery", d.LaneID)
			}
			if err := l.assignPinnedCandidate(tx, w, &d, at); err != nil {
				return err
			}
		}
		kind := examinationOwnerKind
		if d.Workflow != nil {
			kind = examinationClaimedKind
		}
		if err := appendEffect(tx, kind, runID, owner, at); err != nil {
			return err
		}
		if !releasedUnstaged {
			if _, err := run.LeaseLane(tx, d.LaneID, runID, nil, at); err != nil {
				return err
			}
		}
		return recordPassDecision(tx, d, at)
	})
	if err != nil {
		return result, err
	}
	l.launchExamination(ctx, d, w, at, &PassTiming{TickID: d.PassID, AtMS: at.UnixMilli()}, nil)
	completion := l.completions.Take()
	l.examinations.Wait()
	mergeExamination(&result, completion.result)
	result.Stop = completion.outcome.stop
	result.Detail = completion.detail
	if completion.outcome.err == nil && result.Stop == "" && !l.nonLanding {
		l.reportRefSweepFailure(l.pruneRunRefs(ctx))
	}
	if completion.outcome.err != nil || result.Stop != "" || d.Action != ActionSettle {
		return result, completion.outcome.err
	}
	// Settlement prepares an unrecorded terminal candidate; the ordinary
	// loop judges it on its next pass. Advance only that same run, never a
	// new workflow node or retry. Judgment itself is still one transition.
	prepared := false
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		work := works[d.ItemID]
		prepared = work != nil && !work.Done && work.Candidate != nil && work.Decision.RunRequest != nil && work.Decision.RunRequest.RunID == runID
		return nil
	})
	if err != nil || !prepared {
		return result, err
	}
	next, err := l.Examine(ctx, runID)
	mergeExamination(&result, &next)
	result.LastGeneration, result.Stop, result.Detail = next.LastGeneration, next.Stop, next.Detail
	return result, err
}

func recordSetAside(tx *store.Tx, c Candidate, ref, why string, at time.Time) error {
	body := struct {
		Candidate Candidate `json:"candidate"`
		Ref       string    `json:"ref"`
		Why       string    `json:"why"`
	}{c, ref, why}
	if err := appendEffect(tx, setAsideKind, c.RunID, body, at); err != nil {
		return err
	}
	if err := appendEffect(tx, examinationDoneKind, c.RunID, struct{}{}, at); err != nil {
		return err
	}
	f := ItemFault{ItemID: c.ItemID, RunID: c.RunID, LaneID: c.LaneID, Reason: ReasonLandRefused, Detail: fmt.Sprintf("candidate set aside at %s for rework: %s", ref, why)}
	return appendEffect(tx, itemFaultKind, c.ItemID, f, at)
}

// legacyPoolLaneWorktree reports whether a candidate recorded before item worktrees
// lives in a pool lane's worktree under an alternate or retired lane root. Set-aside
// then works in that recorded checkout instead of the current lane target.
func legacyPoolLaneWorktree(c Candidate) bool {
	if !drainmodel.IsPoolLaneName(c.LaneID) || filepath.Base(c.Worktree) != WorktreeDir || filepath.Base(filepath.Dir(c.Worktree)) != c.LaneID {
		return false
	}
	info, err := os.Stat(c.Worktree)
	return err == nil && info.IsDir()
}

// SetAside preserves a committed candidate at the run's named retention ref and
// releases the lane together with an append-only rework hold. Git cannot enlist
// in SQLite: the retention ref is written first, and a failed database commit
// restores the lane head. An interrupted invocation can be retried using that ref.
func (l *Loop) SetAside(ctx context.Context, itemID, why string) (string, error) {
	defer boundaryPkg.EnterLoop()() // an operator recovery command writes refs/tillr as the loop (D-LS8)
	if strings.TrimSpace(itemID) == "" || strings.TrimSpace(why) == "" {
		return "", Usagef("set-aside needs --item and --why")
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var ref, head, worktree, laneState string
	var leasedRun *string
	var sessions []recoverySession
	var c Candidate
	var laneReleased bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		w := works[itemID]
		if w == nil || w.Decision.RunRequest == nil {
			return Usagef("item %q has no pending candidate", itemID)
		}
		w, laneState, leasedRun, err = recoveryWorkState(r, w.Decision.RunRequest.RunID, true)
		if err != nil {
			return err
		}
		if err := refuseTerminalItem(r, itemID, "set-aside"); err != nil {
			return err
		}
		if w.Candidate == nil {
			return Usagef("item %q has no recorded candidate to set aside; examine its terminal run first", itemID)
		}
		c = *w.Candidate
		if c.BaseRef != "" {
			return Usagef("set-aside does not release patch-branch candidates")
		}
		laneReleased = w.LaneReleased
		ref = "refs/tillr/runs/" + c.RunID
		if !laneReleased && c.Worktree != l.laneTarget(c.LaneID) && !legacyPoolLaneWorktree(c) {
			return Usagef("candidate %q is not in its assigned lane", c.RunID)
		}
		if !laneReleased && (laneState != run.LaneStateIdle || leasedRun != nil) {
			rows, err := r.Query(`SELECT loop_owner, next_pass_at FROM drain_sessions WHERE ended_at IS NULL AND loop_owner IS NOT NULL`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var raw []byte
				var next int64
				if err := rows.Scan(&raw, &next); err != nil {
					return err
				}
				var owner LoopOwner
				if err := json.Unmarshal(raw, &owner); err != nil {
					return err
				}
				sessions = append(sessions, recoverySession{owner: owner, nextPassAt: next})
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if !laneReleased && (laneState != run.LaneStateIdle || leasedRun != nil) {
		held, err := l.setAsideLaneHeld(sessions, c, leasedRun)
		if err != nil {
			return "", err
		}
		if held {
			return "", Usagef("lane %q is held; stop its loop before recovery", c.LaneID)
		}
	}
	moved := false
	if laneReleased {
		if err := l.pinnedCandidate(ctx, c); err != nil {
			return "", err
		}
	} else {
		worktree = c.Worktree
		head = c.HeadSHA
		status, err := l.git(ctx, worktree, "status", "--porcelain")
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(status) != "" {
			return "", Usagef("lane %q has uncommitted work; commit it before set-aside", c.LaneID)
		}
		current, err := l.revParse(ctx, worktree, "HEAD")
		if err != nil {
			return "", err
		}
		base, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return "", err
		}
		pinned, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--format=%(objectname)", ref)
		if err != nil {
			return "", err
		}
		// Preserve the reset destination independently of trunk movement. This
		// intent survives rollback or process death before SQLite's commit.
		resetRef := "refs/tillr/runs/" + c.RunID + "-set-aside-base"
		resetHead, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--format=%(objectname)", resetRef)
		if err != nil {
			return "", err
		}
		resetHead = strings.TrimSpace(resetHead)
		if current != head && !(resetHead != "" && current == resetHead && strings.TrimSpace(pinned) == head) {
			return "", Usagef("lane HEAD differs from recorded candidate %s", head)
		}
		if strings.TrimSpace(pinned) != "" && strings.TrimSpace(pinned) != head {
			return "", Usagef("retention ref %s already names another candidate", ref)
		}
		if resetHead == "" {
			if _, err := l.git(ctx, l.cfg.Root, "update-ref", resetRef, base, strings.Repeat("0", 40)); err != nil {
				return "", err
			}
			resetHead = base
		}
		if err := l.pin(ctx, c.RunID, head); err != nil {
			return "", err
		}
		if err := writeItemPin(ctx, l.git, l.cfg.Root, c.ItemID, head); err != nil {
			return "", err
		}
		if _, err := l.git(ctx, worktree, "reset", "--hard", resetHead); err != nil {
			return "", err
		}
		moved = true
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		w := works[itemID]
		if w == nil || w.Decision.RunRequest == nil || w.Decision.RunRequest.RunID != c.RunID {
			return Usagef("item %q has no pending candidate", itemID)
		}
		w, txState, txLeasedRun, err := recoveryWorkState(tx.Reader(), w.Decision.RunRequest.RunID, true)
		if err != nil {
			return err
		}
		if !w.LaneReleased && (txState != run.LaneStateIdle || txLeasedRun != nil) {
			if laneState == run.LaneStateIdle && leasedRun == nil {
				return Usagef("lane %q is held; stop its loop before recovery", c.LaneID)
			}
			if txState != laneState || !equalLeaseHolder(txLeasedRun, leasedRun) {
				return Usagef("lane %q is held; stop its loop before recovery", c.LaneID)
			}
		}
		if err := refuseTerminalItem(tx.Reader(), itemID, "set-aside"); err != nil {
			return err
		}
		if w.Candidate == nil || w.Candidate.HeadSHA != c.HeadSHA || w.LaneReleased != laneReleased {
			return Usagef("item %q candidate changed during set-aside", itemID)
		}
		at := l.cfg.Now().UTC()
		if err := recordSetAside(tx, c, ref, why, at); err != nil {
			return err
		}
		if !laneReleased {
			_, err = run.ReleaseLaneAnyRun(tx, c.LaneID, nil, true, false, at)
		}
		return err
	})
	if err != nil && moved {
		if _, restoreErr := l.git(context.WithoutCancel(ctx), worktree, "reset", "--hard", head); restoreErr != nil {
			return ref, Externalf("set-aside failed: %v; restoring retained candidate also failed: %v", err, restoreErr)
		}
	}
	return ref, err
}
