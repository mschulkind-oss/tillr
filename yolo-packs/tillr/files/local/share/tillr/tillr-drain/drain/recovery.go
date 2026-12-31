package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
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
		if err := clearItemFaultHolds(tx, itemID, at); err != nil {
			return err
		}
		return runhistory.RemoveFaultEdgeTx(tx, f)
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
	here, err := l.currentLoopOwner()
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
	owner, err := l.currentLoopOwner()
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

// RestageRequest names one held stale-base run for `tillr-drain restage-lane` (D-OD22).
// Head, ItemBase and Trunk are the evidence the check form printed. All three empty is the
// check form, which changes nothing; any of them set is the acting form, which needs all three
// and a Why.
type RestageRequest struct {
	ItemID   string
	RunID    string
	Head     string
	ItemBase string
	Trunk    string
	Why      string
	By       string
	// Acknowledge is passed to AuthorizeRetry unchanged: "" or the outcome AuthorizeRetry names.
	Acknowledge string
	// automatic marks the loop's own restage (restageHeldStaleBases). It accepts the lane this
	// loop still leases to the held run, and an item base on trunk, and it also requires the
	// hold's saved snapshot. No command sets it.
	automatic bool
}

// RestageResult is the evidence the check form read (Head, ItemBase, Trunk). When Acted is true
// the ref that now holds the lane's saved work is PreservedRef. Recorded is true when the run's
// restage already completed: the values are the recorded result and nothing was written. Resumed
// is true when an interrupted restage is open for the run (D-OD22 rule 5).
type RestageResult struct {
	Lane         string
	Head         string
	ItemBase     string
	Trunk        string
	Acted        bool
	Recorded     bool
	Resumed      bool
	PreservedRef string
}

// restageIntentKind and restageDoneKind are the two durable records of one restage of a held
// run (D-OD22 rules 4.1 and 6). The intent is written before the lane moves; the completion is
// written in the transaction that authorizes the retry.
const (
	restageIntentKind = "drain.restage-intent"
	restageDoneKind   = "drain.restage-done"
)

func init() {
	for _, kind := range []string{restageIntentKind, restageDoneKind} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
}

// restageRecord is the payload of the intent and of the completion: the item, run, lane, the
// three commits, both preservation refs, the actor and the reason.
type restageRecord struct {
	ItemID       string `json:"item_id"`
	RunID        string `json:"run_id"`
	LaneID       string `json:"lane_id"`
	FaultSeq     int64  `json:"fault_seq"`
	Head         string `json:"head"`
	ItemBase     string `json:"item_base"`
	Trunk        string `json:"trunk"`
	LaneTipRef   string `json:"lane_tip_ref"`
	SnapshotRef  string `json:"snapshot_ref"`
	SnapshotHeld bool   `json:"snapshot_held"`
	By           string `json:"by"`
	Why          string `json:"why"`
}

// readRestageRecord returns the latest record of kind for runID, or nil when there is none.
func readRestageRecord(r *store.Reader, kind, runID string) (*restageRecord, error) {
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, kind, runID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec restageRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// acting reports whether any commit flag is set, so the request is the acting form.
func (r RestageRequest) acting() bool {
	return r.Head != "" || r.ItemBase != "" || r.Trunk != ""
}

// restageState is the evidence read under the store's read lock and Git's current state.
type restageState struct {
	lane      string
	faultSeq  int64
	laneState string
	// leasedRun is the run that leases the lane, or "" when none does.
	leasedRun string
	head      string
	itemBase  string
	trunk     string
	// saved is the unlanded head an interrupted automatic restage already saved before it moved
	// the lane to trunk. It is empty when the lane still holds its work.
	saved string
	// snapshotHeld is whether the run's snapshot existed when the restage first read the lane. An
	// operator restage without one is valid; a snapshot that was there and is gone is not.
	snapshotHeld bool
	// intent is the open intent this restage resumes; nil on a first pass.
	intent *restageRecord
	// done is the recorded completion of an earlier restage of the run; nil when there is none.
	done *restageRecord
}

// work is the unlanded head this restage saves or has already saved.
func (st restageState) work() string {
	if st.saved != "" {
		return st.saved
	}
	return st.head
}

// sameEvidence reports whether two reads name the same lane, fault, lease, work and bases. HEAD
// itself may differ between them, because the reset moves it to trunk.
func (st restageState) sameEvidence(o restageState) bool {
	return st.lane == o.lane && st.faultSeq == o.faultSeq && st.laneState == o.laneState &&
		st.leasedRun == o.leasedRun && st.work() == o.work() && st.itemBase == o.itemBase && st.trunk == o.trunk
}

// RestageLane implements D-OD22 for a clean, inactive landing lane held by stale-base. It
// saves the lane's unlanded HEAD at refs/tillr/preserved/lane-tip-<head>, records an intent,
// moves the lane and both base files onto the current trunk, ends the held run as unjudged,
// authorizes one retry, and records the completion in that same transaction. The two saved refs
// are read again before the reset and before the authorization, and a change stops the restage
// with the hold in place. An interrupted restage is finished by running the call again (rule 5),
// and a repeat after completion prints the recorded result (rule 6). An operator runs it, or the
// mechanic seat with --by mechanic on a stale-base investigation (statemap-liveness section 8.7).
// restageHeldStaleBases runs it for the loop. It lands nothing, and it does not change the
// ancestry checks that decide whether a lane is stale.
func (l *Loop) RestageLane(ctx context.Context, req RestageRequest) (RestageResult, error) {
	defer boundaryPkg.EnterLoop()() // an operator recovery command writes refs/tillr as the loop (D-LS8)
	var res RestageResult
	if strings.TrimSpace(req.ItemID) == "" || strings.TrimSpace(req.RunID) == "" {
		return res, Usagef("restage-lane needs --item and --run")
	}
	if req.acting() {
		if req.Head == "" || req.ItemBase == "" || req.Trunk == "" {
			return res, Usagef("restage-lane takes --head, --item-base and --trunk together; run it with only --item and --run first to read them")
		}
		if strings.TrimSpace(req.Why) == "" {
			return res, Usagef("restage-lane needs --why <text> to act")
		}
		if req.By == "" {
			req.By = "operator"
		}
	}
	if l.nonLanding {
		return res, Usagef("restage-lane applies to landing lanes, not plain lane files")
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return res, err
	}
	defer s.Close()
	st, err := l.restageEvidence(ctx, s, req)
	if err != nil {
		return res, err
	}
	if st.done != nil {
		return restageResultOf(st.done, true), nil
	}
	res = RestageResult{Lane: st.lane, Head: st.head, ItemBase: st.itemBase, Trunk: st.trunk, Resumed: st.intent != nil}
	if !req.acting() {
		return res, nil
	}
	if req.Head != st.head || req.ItemBase != st.itemBase || req.Trunk != st.trunk {
		return res, Usagef("restage-lane evidence changed: lane %s now has HEAD %s, item base %s and trunk %s; nothing was changed. Run restage-lane with only --item and --run to read the current values",
			st.lane, st.head, st.itemBase, st.trunk)
	}
	// Validate the retry authorization before anything changes. The authorization runs in a
	// transaction that always rolls back, so a refusal here leaves no preservation ref, reset or
	// fault change behind.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := l.authorizeRestagedRetry(ctx, tx, st, req, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return errRestageValidated
	}); err != nil && !errors.Is(err, errRestageValidated) {
		return res, err
	}
	worktree := l.laneTarget(st.lane)
	work := st.work()
	ref := preservedPrefix + "lane-tip-" + work
	existing := l.pinnedCommit(ctx, worktree, ref)
	if existing != "" && existing != work {
		return res, Usagef("preserved ref %s already names %s, not HEAD %s; nothing was changed", ref, shortSHA(existing), shortSHA(work))
	}
	if existing == "" {
		if _, err := l.git(ctx, worktree, "update-ref", ref, work, strings.Repeat("0", 40)); err != nil {
			return res, Externalf("preserving lane %s before restage failed; nothing was reset: %v", st.lane, err)
		}
	}
	if got := l.pinnedCommit(ctx, worktree, ref); got != work {
		return res, Externalf("preserved ref %s reads back as %q, not HEAD %s; nothing was reset", ref, got, shortSHA(work))
	}
	res.PreservedRef = ref
	if err := l.verifyEarlierCandidatePins(ctx, st.lane, req.ItemID, req.RunID, st.trunk); err != nil {
		return res, Usagef("restage-lane refused: %v; nothing was reset", err)
	}
	rec := restageRecord{
		ItemID: req.ItemID, RunID: req.RunID, LaneID: st.lane, FaultSeq: st.faultSeq,
		Head: work, ItemBase: st.itemBase, Trunk: st.trunk,
		LaneTipRef: ref, SnapshotRef: preservedPrefix + req.RunID, SnapshotHeld: st.snapshotHeld, By: req.By, Why: req.Why,
	}
	if st.intent == nil {
		if err := l.writeRestageIntent(ctx, s, st, rec); err != nil {
			return res, err
		}
	}
	if err := l.restageStep("after-intent"); err != nil {
		return res, err
	}
	if err := l.checkRestageRefs(ctx, worktree, st, req.RunID); err != nil {
		return res, Usagef("restage-lane refused before the reset: %v; nothing was reset and the hold stays", err)
	}
	// Reread the evidence after the intent: a change since the check refuses before the reset.
	again, err := l.restageEvidence(ctx, s, req)
	if err != nil {
		return res, err
	}
	if !again.sameEvidence(st) {
		return res, Usagef("restage-lane evidence changed while saving; the saved work is at %s and nothing was reset", ref)
	}
	if err := l.resetStaleBaseLaneToTrunk(ctx, st.lane, req.RunID, st.trunk); err != nil {
		return res, Externalf("restage-lane reset lane %s to trunk %s failed: %v; the saved work is at %s", st.lane, shortSHA(st.trunk), err, ref)
	}
	if err := l.restageStep("after-reset"); err != nil {
		return res, err
	}
	if err := l.checkRestageRefs(ctx, worktree, st, req.RunID); err != nil {
		return res, Usagef("restage-lane refused before the retry was authorized: %v; the lane is on trunk, the hold stays, and the saved work is at %s", err, ref)
	}
	if req.automatic {
		// restageEvidence verified the clean lane; the post-reset ref check proved its saved work.
		if _, err := holdlifecycle.Step(ctx, holdlifecycle.StateStaleBaseFaultHeld, holdlifecycle.EventRestageHeldStaleBase,
			holdlifecycle.RestageHeldStaleBaseInput{ItemID: req.ItemID, RunID: req.RunID, LaneClean: true, WorkPreserved: true}, holdlifecycle.DefaultHandlers{}); err != nil {
			return res, err
		}
	}

	at := l.cfg.Now().UTC()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		f, ok := faults[req.ItemID]
		if !ok || f.Seq != st.faultSeq || f.Reason != ReasonStaleBase || f.RunID != req.RunID {
			return Usagef("item %q's stale-base hold changed during restage-lane; the lane is on trunk and the saved work is at %s", req.ItemID, ref)
		}
		if err := l.authorizeRestagedRetry(ctx, tx, st, req, at); err != nil {
			return err
		}
		return appendEffect(tx, restageDoneKind, req.RunID, rec, at)
	})
	if err != nil {
		return res, fmt.Errorf("restage-lane moved lane %s to trunk and saved its work at %s, but the retry was not authorized: %w", st.lane, ref, err)
	}
	res.Acted = true
	return res, nil
}

// restageHooks is a test seam: RestageLane calls the hook registered for its loop at each named
// step (D-OD22 rule 5), and an error the hook returns stops the restage there, as an interruption
// would. Production code never registers one.
var restageHooks sync.Map // *Loop -> func(point string) error

// restageStep runs the test hook registered for this loop at a named step of RestageLane.
func (l *Loop) restageStep(point string) error {
	if hook, ok := restageHooks.Load(l); ok {
		if fn, _ := hook.(func(point string) error); fn != nil {
			return fn(point)
		}
	}
	return nil
}

// setRestageHook installs (or, with nil, removes) the restage test hook for one loop.
func setRestageHook(l *Loop, hook func(point string) error) {
	if hook == nil {
		restageHooks.Delete(l)
		return
	}
	restageHooks.Store(l, hook)
}

// restageResultOf turns a recorded restage into the result a repeat prints (rule 6).
func restageResultOf(rec *restageRecord, recorded bool) RestageResult {
	return RestageResult{Lane: rec.LaneID, Head: rec.Head, ItemBase: rec.ItemBase, Trunk: rec.Trunk, Recorded: recorded, PreservedRef: rec.LaneTipRef}
}

// writeRestageIntent records the intent of one restage before the lane moves (D-OD22 rule 4.1).
// It rechecks the fault, the run and the lane lease in the same write transaction.
func (l *Loop) writeRestageIntent(ctx context.Context, s *store.Store, st restageState, rec restageRecord) error {
	at := l.cfg.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		f, ok := faults[rec.ItemID]
		if !ok || f.Seq != st.faultSeq || f.Reason != ReasonStaleBase || f.RunID != rec.RunID {
			return Usagef("item %q's stale-base hold changed before restage-lane recorded its intent; nothing was reset", rec.ItemID)
		}
		var laneNow string
		var leaseNow *string
		err = tx.Reader().QueryRow(`SELECT state,run_id FROM lanes WHERE lane_id=?`, st.lane).Scan(&laneNow, &leaseNow)
		if errors.Is(err, sql.ErrNoRows) {
			laneNow, leaseNow = run.LaneStateIdle, nil
		} else if err != nil {
			return err
		}
		lease := ""
		if leaseNow != nil {
			lease = *leaseNow
		}
		if laneNow != st.laneState || lease != st.leasedRun {
			return Usagef("lane %q changed before restage-lane recorded its intent; nothing was reset", st.lane)
		}
		return appendEffect(tx, restageIntentKind, rec.RunID, rec, at)
	})
}

// checkRestageRefs rereads the two saved refs a restage depends on (D-OD22 rule 3): the lane-tip
// ref must name the work, and the run's snapshot, when there is one, must have the work as its
// first parent. A snapshot the restage read when it started must still exist. Any other value is
// a refusal, and the caller leaves the hold.
func (l *Loop) checkRestageRefs(ctx context.Context, worktree string, st restageState, runID string) error {
	work := st.work()
	ref := preservedPrefix + "lane-tip-" + work
	if got := l.pinnedCommit(ctx, worktree, ref); got != work {
		return fmt.Errorf("%s names %s, not %s", ref, shaOrAbsent(got), shortSHA(work))
	}
	snapshot := preservedPrefix + runID
	parent := l.pinnedCommit(ctx, worktree, snapshot+"^1")
	if parent == "" && st.snapshotHeld {
		return fmt.Errorf("snapshot %s is missing", snapshot)
	}
	if parent != "" && parent != work {
		return fmt.Errorf("snapshot %s has first parent %s, not %s", snapshot, shortSHA(parent), shortSHA(work))
	}
	return nil
}

// shaOrAbsent names a commit, or says the ref is absent.
func shaOrAbsent(sha string) string {
	if sha == "" {
		return "no commit (the ref is absent)"
	}
	return shortSHA(sha)
}

// errRestageValidated ends the validation transaction, which always rolls back.
var errRestageValidated = errors.New("restage-lane validated")

// authorizeRestagedRetry ends the held run as examined and unjudged, clears its stale-base hold,
// and authorizes one retry for it (D-OD22 step 4.3). The caller owns the transaction.
func (l *Loop) authorizeRestagedRetry(ctx context.Context, tx *store.Tx, st restageState, req RestageRequest, at time.Time) error {
	if err := appendEffect(tx, examinationDoneKind, req.RunID, struct{}{}, at); err != nil {
		return err
	}
	if req.automatic {
		// The lane is still leased to the held run; nothing else frees it once the run is examined.
		if _, err := tx.Exec(`UPDATE node_runs SET outcome=? WHERE run_id=? AND outcome='running'`, AttemptUnjudged, req.RunID); err != nil {
			return err
		}
		released, err := run.ReleaseLaneByRun(tx, st.lane, req.RunID, false, at)
		if err != nil {
			return err
		}
		if released {
			if err := appendEffect(tx, laneReleasedKind, req.RunID, laneReleased{LaneID: st.lane, Cause: laneReleaseEnded}, at); err != nil {
				return err
			}
		}
	}
	if _, err := ClearItemFaultHoldBy(tx, req.ItemID, st.faultSeq, at, req.By); err != nil {
		return err
	}
	_, err := AuthorizeRetry(ctx, tx, RetryRequest{
		StorePath: l.cfg.Store, ItemID: req.ItemID, RunID: req.RunID, By: req.By, Why: req.Why,
		At: at, Acknowledge: req.Acknowledge,
	})
	return err
}

// restageEvidence checks every condition D-OD22 rule 2 lists and returns the lane's current
// HEAD, item base and trunk. A run whose restage already completed returns that completion
// (rule 6). A run with an open intent returns the intent's head and item base, because a lane
// that was reset after the intent is on trunk (rule 5). It writes nothing.
func (l *Loop) restageEvidence(ctx context.Context, s *store.Store, req RestageRequest) (restageState, error) {
	var st restageState
	var laneState string
	var leasedRun *string
	var sessions []recoverySession
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		done, err := readRestageRecord(r, restageDoneKind, req.RunID)
		if err != nil {
			return err
		}
		if done != nil {
			if done.ItemID != req.ItemID {
				return Usagef("run %q was restaged for item %q, not %q", req.RunID, done.ItemID, req.ItemID)
			}
			st.done = done
			return nil
		}
		intent, err := readRestageRecord(r, restageIntentKind, req.RunID)
		if err != nil {
			return err
		}
		if intent != nil && intent.ItemID != req.ItemID {
			return Usagef("run %q has an open restage for item %q, not %q", req.RunID, intent.ItemID, req.ItemID)
		}
		st.intent = intent
		if err := refuseTerminalItem(r, req.ItemID, "restage-lane"); err != nil {
			return err
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		f, ok := faults[req.ItemID]
		if !ok || f.Reason != ReasonStaleBase {
			return Usagef("item %q has no active %s hold, so there is nothing to restage", req.ItemID, ReasonStaleBase)
		}
		if f.RunID != req.RunID {
			return Usagef("item %q's %s hold names run %q, not %q", req.ItemID, ReasonStaleBase, f.RunID, req.RunID)
		}
		var latest string
		if err := r.QueryRow(`SELECT run_id FROM runs WHERE item_id=? ORDER BY rowid DESC LIMIT 1`, req.ItemID).Scan(&latest); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if latest != req.RunID {
			return Usagef("run %q is not item %q's latest finished run (%q); restage-lane acts only on the held run", req.RunID, req.ItemID, latest)
		}
		st.lane, st.faultSeq = f.LaneID, f.Seq
		if st.lane == "" {
			return Usagef("item %q's %s hold names no lane", req.ItemID, ReasonStaleBase)
		}
		err = r.QueryRow(`SELECT state,run_id FROM lanes WHERE lane_id=?`, st.lane).Scan(&laneState, &leasedRun)
		if errors.Is(err, sql.ErrNoRows) {
			laneState, leasedRun = run.LaneStateIdle, nil
		} else if err != nil {
			return err
		}
		st.laneState = laneState
		if leasedRun != nil {
			st.leasedRun = *leasedRun
		}
		if req.automatic {
			// Another item can be assigned to an idle pool lane at any moment, so the loop moves
			// only a lane leased to the held run, or the item's own lane.
			if laneState == run.LaneStateIdle && leasedRun == nil && !isPoolLaneName(st.lane) {
				return nil
			}
			if leasedRun == nil || *leasedRun != req.RunID {
				return Usagef("lane %q is not leased to held run %q", st.lane, req.RunID)
			}
		}
		if laneState != run.LaneStateIdle || leasedRun != nil {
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
			return rows.Err()
		}
		return nil
	})
	if err != nil {
		return st, err
	}
	if st.done != nil {
		return st, ctx.Err()
	}
	if l.laneForkTarget(st.lane) != "" {
		return st, Usagef("lane %q is a fork lane; restage-lane applies to landing lanes", st.lane)
	}
	if req.automatic {
		if l.isRunActive(req.RunID) {
			return st, Usagef("run %q is still being examined", req.RunID)
		}
		if sessions, err = l.otherLoopSessions(sessions); err != nil {
			return st, err
		}
	}
	if laneState != run.LaneStateIdle || leasedRun != nil {
		held, err := l.setAsideLaneHeld(sessions, Candidate{ItemID: req.ItemID, RunID: req.RunID, LaneID: st.lane}, leasedRun)
		if err != nil {
			return st, err
		}
		if held {
			return st, Usagef("lane %q is held; stop its loop before restage-lane", st.lane)
		}
	}
	if live, err := liveRunIDs(l.cfg.Store); err != nil {
		return st, err
	} else if live[req.RunID] {
		return st, Usagef("run %q is still live; stop its loop before restage-lane", req.RunID)
	}
	worktree := l.laneTarget(st.lane)
	if info, err := os.Stat(worktree); err != nil || !info.IsDir() {
		return st, Usagef("lane %q has no worktree to restage", st.lane)
	}
	status, err := l.git(ctx, worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return st, err
	}
	if strings.TrimSpace(status) != "" {
		return st, Usagef("lane %q has uncommitted or untracked work; settle it by hand before restage-lane", st.lane)
	}
	if op, err := l.inProgressGitOperation(ctx, worktree); err != nil {
		return st, err
	} else if op != "" {
		return st, Usagef("lane %q is in the middle of a Git %s; settle it before restage-lane", st.lane, op)
	}
	trunk, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return st, err
	}
	st.trunk = strings.TrimSpace(trunk)
	st.snapshotHeld = l.pinnedCommit(ctx, worktree, preservedPrefix+req.RunID) != ""
	if st.intent != nil {
		// The intent was checked when it was written. Only HEAD may have moved: to trunk, by the
		// reset that follows the intent. Anything else is not this restage's lane.
		cur, err := l.revParse(ctx, worktree, "HEAD")
		if err != nil {
			return st, err
		}
		if cur != st.intent.Head && cur != st.trunk {
			return st, Usagef("lane %q is at %s, neither the recorded head %s nor trunk %s; settle it by hand before restage-lane",
				st.lane, shortSHA(cur), shortSHA(st.intent.Head), shortSHA(st.trunk))
		}
		st.head, st.itemBase = st.intent.Head, st.intent.ItemBase
		st.snapshotHeld = st.intent.SnapshotHeld
		return st, ctx.Err()
	}
	st.itemBase = strings.TrimSpace(l.laneFile(st.lane, ItemBaseSHAFile))
	if st.itemBase == "" {
		return st, Usagef("lane %q has no recorded item base", st.lane)
	}
	if st.head, err = l.revParse(ctx, worktree, "HEAD"); err != nil {
		return st, err
	}
	if req.automatic {
		// The hold saved the lane as a snapshot commit whose first parent is the unlanded head. The
		// retry replays that snapshot, so without it the lane stays held.
		saved := l.pinnedCommit(ctx, worktree, preservedPrefix+req.RunID+"^1")
		if saved == "" {
			return st, Usagef("run %q has no saved snapshot", req.RunID)
		}
		if saved != st.head {
			if l.isCommitAncestor(ctx, worktree, st.head, st.trunk) && l.pinnedCommit(ctx, worktree, preservedPrefix+"lane-tip-"+saved) == saved {
				st.saved = saved
				return st, ctx.Err()
			}
			return st, Usagef("the saved snapshot of run %q holds %s, not lane HEAD %s", req.RunID, shortSHA(saved), shortSHA(st.head))
		}
	}
	if l.isCommitAncestor(ctx, worktree, st.itemBase, "HEAD") {
		return st, Usagef("item base %s is an ancestor of lane HEAD; the stale-base hold does not apply here", shortSHA(st.itemBase))
	}
	if !req.automatic && l.isCommitAncestor(ctx, worktree, st.itemBase, st.trunk) {
		return st, Usagef("item base %s is on trunk; restage-lane covers only a base that is on neither HEAD nor trunk", shortSHA(st.itemBase))
	}
	if l.isCommitAncestor(ctx, worktree, st.head, st.trunk) {
		return st, Usagef("lane HEAD %s is already on trunk and holds no unlanded commits", shortSHA(st.head))
	}
	return st, ctx.Err()
}

// otherLoopSessions drops this loop's own session, which does not make a lane busy for its own
// recovery step.
func (l *Loop) otherLoopSessions(sessions []recoverySession) ([]recoverySession, error) {
	here, err := l.currentLoopOwner()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(sessions, func(s recoverySession) bool { return s.owner == *here }), nil
}
