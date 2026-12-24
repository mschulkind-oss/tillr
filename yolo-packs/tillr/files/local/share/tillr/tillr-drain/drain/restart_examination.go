package drain

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"syscall"

	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func (l *Loop) interruptBuildRun(id string) error {
	here, err := l.currentLoopOwner()
	if err != nil {
		return err
	}
	workers, err := l.liveRunWorkers(l.cfg.Store, id, here)
	if err != nil {
		return err
	}
	for _, worker := range workers {
		dead, err := ownerDead(&worker.LoopOwner, here)
		if err != nil {
			return err
		}
		if !dead {
			if err := syscall.Kill(worker.PID, syscall.SIGTERM); err != nil && !processGone(err) {
				return fmt.Errorf("interrupt %s: %w", id, err)
			}
		}
	}
	return nil
}

// Exec keeps its PID and start time, and an orderly fault exit leaves any
// fault-detached candidate gate alive for the next loop. Explicitly relinquish
// examination ownership while keeping the lane lease for runs that still have
// work to hand off.
func (l *Loop) releaseRestartExaminations(ctx context.Context) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	here, err := currentLoopOwner()
	if err != nil {
		return err
	}
	type releaseCheck struct {
		w *pendingWork
	}
	var checks []releaseCheck
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		for _, w := range works {
			owner := w.Examiner
			if w.Examining && owner == nil {
				owner = w.Owner
			}
			if w.Decision.RunRequest == nil || owner == nil || *owner != *here {
				continue
			}
			if awaits, err := runAwaitsPreservation(r, w, faults); err != nil {
				return err
			} else if !awaits {
				checks = append(checks, releaseCheck{w: w})
			}
		}
		return nil
	}); err != nil {
		return err
	}
	keepExternal := map[string]bool{}
	for _, chk := range checks {
		w := chk.w
		id := w.Decision.RunRequest.RunID
		if w.Candidate != nil && !w.LaneReleased {
			dir := detachedGateDir(l.cfg.Root, l.cfg.Store, w.Candidate.Worktree, id)
			liveGate, doneGate := hasDetachedGateInDir(dir, *w.Candidate, false)
			if liveGate || doneGate {
				keepExternal[id] = true
			}
			continue
		}
		for _, node := range parallelNodes(w.Decision) {
			faces, err := liveRunFaces(l.cfg.Store, node.RunRequest.RunID, here)
			if err != nil {
				return err
			}
			if len(faces) > 0 {
				keepExternal[id] = true
				break
			}
		}
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, w := range works {
			owner := w.Examiner
			if w.Examining && owner == nil {
				owner = w.Owner
			}
			if w.Decision.RunRequest == nil || owner == nil || *owner != *here {
				continue
			}
			id := w.Decision.RunRequest.RunID
			if err := appendEffect(tx, examinationReleasedKind, id, struct{}{}, l.cfg.Now()); err != nil {
				return err
			}
			if err := appendEffect(tx, examinationOwnerKind, id, (*LoopOwner)(nil), l.cfg.Now()); err != nil {
				return err
			}
			keepLease := keepExternal[id]
			if !keepLease {
				awaits, err := runAwaitsPreservation(tx.Reader(), w, faults)
				if err != nil {
					return err
				}
				keepLease = awaits
			}
			if !keepLease {
				if _, err := run.ReleaseLaneByRun(tx, w.Decision.LaneID, id, false, l.cfg.Now().UTC()); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func sameExaminationOwner(w *pendingWork, want *LoopOwner) bool {
	if w == nil || want == nil {
		return false
	}
	if w.Examiner != nil {
		return *w.Examiner == *want
	}
	return w.Examining && w.Owner != nil && *w.Owner == *want
}

func (l *Loop) workHasDetachedGate(w *pendingWork) bool {
	if w == nil || w.Candidate == nil || w.LaneReleased || w.Decision.RunRequest == nil {
		return false
	}
	dir := detachedGateDir(l.cfg.Root, l.cfg.Store, w.Candidate.Worktree, w.Decision.RunRequest.RunID)
	live, done := hasDetachedGateInDir(dir, *w.Candidate, true)
	return live || done
}

// ownsExamination reports whether w's examination claim belongs to the loop process here.
func ownsExamination(w *pendingWork, here *LoopOwner) bool {
	if w.Examiner != nil {
		return *w.Examiner == *here
	}
	return w.Examining && (w.Owner == nil || *w.Owner == *here)
}

func (l *Loop) isRunActive(runID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active[runID] || l.examiningRuns[runID] || l.gateLand.HasRun(runID)
}

func (l *Loop) getLoopCtx() context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loopCtx
}

func (l *Loop) reclaimDetachedGateExaminations(ctx context.Context) error {
	return l.reclaimDetachedGateExaminationsWith(ctx, false, nil)
}

// isJudgeRunForItem reports whether runID was recorded as a judge or re-judgment
// request for itemID on laneID.
func isJudgeRunForItem(r *store.Reader, runID, itemID, laneID string) (bool, error) {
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

func (l *Loop) reclaimDetachedGateExaminationsWith(ctx context.Context, stopChecked bool, scope *pollReaderScope) error {
	if l.cfg.Store == "" {
		return nil
	}
	if operatorStopped(ctx) {
		return nil
	}
	if !stopChecked {
		if stopped, err := l.stopRequestedWith(ctx, scope); err != nil {
			return err
		} else if stopped {
			return nil
		}
	}
	type leasedLane struct {
		runID       string
		hasDeadline bool
	}
	type target struct {
		w            *pendingWork
		lane         leasedLane
		laneHeld     bool // the item's lane row is leased to an inactive run
		claimed      bool // a stranded examination claim of this loop
		examOwner    *LoopOwner
		deadExaminer *LoopOwner
		staleLease   bool // an unbounded lease of this run or an earlier ended run of the item
		reclaimJudge bool
		readySeq     int64
		terminal     bool
	}
	here, err := l.currentLoopOwner()
	if err != nil {
		return err
	}
	nowMS := l.cfg.Now().UTC().UnixMilli()
	leased := map[string]leasedLane{}
	busy := map[string]bool{}
	var targets []target
	err = l.withPollReader(ctx, scope, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT lane_id, run_id, leased_until FROM lanes WHERE state=? AND run_id IS NOT NULL AND (leased_until IS NULL OR leased_until > ?)`, run.LaneStateLeased, nowMS)
		if err != nil {
			return err
		}
		for rows.Next() {
			var laneID, runID string
			var leasedUntil sql.NullInt64
			if err := rows.Scan(&laneID, &runID, &leasedUntil); err != nil {
				rows.Close()
				return err
			}
			if l.isRunActive(runID) {
				busy[laneID] = true
			} else {
				leased[laneID] = leasedLane{runID: runID, hasDeadline: leasedUntil.Valid}
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		for _, w := range works {
			if w.Done || w.Decision.RunRequest == nil {
				continue
			}
			termErr := refuseTerminalItem(r, w.Decision.ItemID, "reap")
			if termErr != nil && asItemTerminal(termErr) == nil {
				return termErr
			}
			terminal := termErr != nil
			if w.Candidate == nil && !terminal {
				continue
			}
			id := w.Decision.RunRequest.RunID
			if l.isRunActive(id) || busy[w.Decision.LaneID] {
				continue
			}
			t := target{w: w, terminal: terminal}
			t.lane, t.laneHeld = leased[w.Decision.LaneID]
			if w.Examining || w.Examiner != nil {
				t.claimed = ownsExamination(w, here)
				if !t.claimed {
					examOwner := w.Examiner
					if examOwner == nil && w.Examining {
						examOwner = w.Owner
					}
					if examOwner == nil || (t.laneHeld && t.lane.hasDeadline) {
						continue
					}
					cpOwner := *examOwner
					t.examOwner = &cpOwner
				} else if t.laneHeld && t.lane.hasDeadline {
					continue // a bounded worker lease is never released here
				}
			}
			if t.laneHeld && !t.lane.hasDeadline {
				if t.lane.runID == id {
					t.staleLease = true
				} else {
					rec, err := terminalRecord(r, t.lane.runID)
					if err != nil {
						return err
					}
					t.staleLease = rec != nil && rec.ItemID == w.Decision.ItemID
				}
			}
			if t.laneHeld && !t.claimed && t.examOwner == nil && t.lane.runID != id {
				if t.reclaimJudge, err = isJudgeRunForItem(r, t.lane.runID, w.Decision.ItemID, w.Decision.LaneID); err != nil {
					return err
				}
			}
			if t.claimed || t.staleLease || t.reclaimJudge || t.examOwner != nil {
				if w.Candidate != nil || t.claimed || t.examOwner != nil || (t.laneHeld && !t.lane.hasDeadline) {
					targets = append(targets, t)
				}
			}
		}
		if len(targets) > 1 {
			readySeqs, err := gateland.ReadCandidateReadySeqs(r, candidateReadyKind, candidatePreparedKind, candidateRetirementKind, candidateCarriedKind)
			if err != nil {
				return err
			}
			for i := range targets {
				targets[i].readySeq = readySeqs[targets[i].w.Decision.RunRequest.RunID]
			}
		}
		return nil
	})
	if err != nil || len(targets) == 0 {
		return err
	}
	sort.Slice(targets, func(i, j int) bool {
		a, b := targets[i], targets[j]
		if a.readySeq != b.readySeq {
			if a.readySeq > 0 && b.readySeq > 0 {
				return a.readySeq < b.readySeq
			}
			if a.readySeq > 0 || b.readySeq > 0 {
				return a.readySeq > 0
			}
		}
		da, db := a.w.Decision, b.w.Decision
		if da.ItemID != db.ItemID {
			return da.ItemID < db.ItemID
		}
		return da.RunRequest.RunID < db.RunRequest.RunID
	})

	var ws *store.Store
	defer func() {
		if ws != nil {
			ws.Close()
		}
	}()
	releasedAny := false
	for _, tg := range targets {
		if tg.examOwner != nil {
			dead, err := ownerDead(tg.examOwner, here)
			if err != nil || !dead {
				continue
			}
			tg.deadExaminer = tg.examOwner
		}
		w, lane, reclaimJudge := tg.w, tg.lane, tg.reclaimJudge
		id := w.Decision.RunRequest.RunID
		var live, done bool
		if reclaimJudge {
			live = true
		} else if w.Candidate != nil {
			c, recErr := l.recoverRetirement(ctx, *w.Candidate)
			if recErr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				c = *w.Candidate
			}
			dir := detachedGateDir(l.cfg.Root, l.cfg.Store, c.Worktree, id)
			live, done = hasDetachedGateInDir(dir, c, true)
			if tg.terminal && live {
				if procSteps, isProc := l.cfg.Steps.(*ProcessSteps); isProc {
					if handle, attachErr := procSteps.startOrAttachDetachedGate(ctx, c); attachErr == nil {
						procSteps.stopDetachedGate(handle)
						procSteps.recordGateStopped(ctx, c, "item-terminal")
						live = false
					}
				}
			}
		}
		if !tg.terminal && tg.deadExaminer != nil && !(live || done) {
			continue
		}
		if !tg.terminal && (live || done) && !tg.staleLease && !reclaimJudge && tg.deadExaminer == nil {
			continue
		}
		if tg.terminal && live {
			continue
		}
		if !(live || done) || tg.terminal {
			// Nothing may be released while a process of either run still lives.
			stop := false
			for _, rid := range []string{id, lane.runID} {
				if rid == "" {
					continue
				}
				faces, err := liveRunFaces(l.cfg.Store, rid, here)
				if err != nil {
					return err
				}
				workers, err := l.liveRunWorkers(l.cfg.Store, rid, here)
				if err != nil {
					return err
				}
				if len(faces) > 0 || len(workers) > 0 {
					stop = true
				}
			}
			if stop {
				continue
			}
		}
		if ws == nil {
			ws, err = store.Open(ctx, l.cfg.Store, true)
			if err != nil {
				return err
			}
		}
		now := l.cfg.Now().UTC()
		if !tg.terminal && (live || done) {
			var (
				claimed       bool
				judgeDecision Decision
				claimedWork   *pendingWork
				passTiming    *PassTiming
			)
			err = ws.WriteTx(ctx, func(tx *store.Tx) error {
				pending, err := readPending(tx.Reader())
				if err != nil {
					return err
				}
				w2 := pending[w.Decision.ItemID]
				canClaimExam := w2 != nil && (!w2.Examining && w2.Examiner == nil || ownsExamination(w2, here) || (tg.deadExaminer != nil && sameExaminationOwner(w2, tg.deadExaminer)))
				if w2 == nil || w2.Done || w2.Candidate == nil || w2.Decision.RunRequest == nil || w2.Decision.RunRequest.RunID != id || w2.Decision.LaneID != w.Decision.LaneID || l.isRunActive(id) || !canClaimExam {
					return nil
				}
				var state string
				var runID sql.NullString
				var leasedUntil sql.NullInt64
				if err := tx.QueryRow(`SELECT state, run_id, leased_until FROM lanes WHERE lane_id=?`, w2.Decision.LaneID).Scan(&state, &runID, &leasedUntil); err != nil {
					if err == sql.ErrNoRows {
						return nil
					}
					return err
				}
				if state != run.LaneStateLeased || !runID.Valid || runID.String != lane.runID {
					return nil
				}
				if reclaimJudge {
					if leasedUntil.Valid && leasedUntil.Int64 <= now.UnixMilli() {
						return nil
					}
				} else if leasedUntil.Valid {
					return nil
				}
				tickID, err := allocateGeneration(tx)
				if err != nil {
					return err
				}
				judgeDecision = w2.Decision
				judgeDecision.DecisionID = fmt.Sprintf("decision-%s-reclaim-%s", w2.Decision.ItemID, tickID)
				judgeDecision.Action = ActionJudge
				judgeDecision.PassID = tickID
				req := *judgeDecision.RunRequest
				req.CorrelationID = tickID
				judgeDecision.RunRequest = &req
				if w2.Decision.Workflow != nil {
					if w2.Examiner != nil {
						if err := appendEffect(tx, examinationOwnerKind, id, (*LoopOwner)(nil), now); err != nil {
							return err
						}
					}
					if err := appendEffect(tx, examinationClaimedKind, id, here, now); err != nil {
						return err
					}
				} else {
					if w2.Examining {
						if err := appendEffect(tx, examinationReleasedKind, id, struct{}{}, now); err != nil {
							return err
						}
					}
					if err := appendEffect(tx, examinationOwnerKind, id, here, now); err != nil {
						return err
					}
				}
				if err := recordPassDecision(tx, judgeDecision, now); err != nil {
					return err
				}
				copyWork := *w2
				copyWork.Decision = judgeDecision
				copyWork.Examining = true
				copyWork.Examiner = here
				claimedWork = &copyWork
				passTiming = &PassTiming{
					TickID:         tickID,
					AtMS:           now.UnixMilli(),
					EndMS:          now.UnixMilli(),
					GateBudgetMS:   l.gateBudget.Milliseconds(),
					DecisionCounts: map[string]int{ActionJudge: 1},
					Applied:        1,
				}
				claimed = true
				return nil
			})
			if err != nil {
				return err
			}
			if claimed {
				if err := recordPassTiming(context.WithoutCancel(ctx), l.cfg.Store, *passTiming); err != nil {
					return err
				}
				launchCtx := ctx
				if loopCtx := l.getLoopCtx(); loopCtx != nil {
					launchCtx = loopCtx
				}
				if !reclaimJudge && live && !done && claimedWork != nil && claimedWork.Candidate != nil {
					l.setPreAcquiredGatePermit(id, l.acquireAdoptedGateSlot(launchCtx, *claimedWork.Candidate, true))
				}
				l.launchExamination(launchCtx, judgeDecision, claimedWork, now, passTiming, nil)
			}
		} else {
			err = ws.WriteTx(ctx, func(tx *store.Tx) error {
				pending, err := readPending(tx.Reader())
				if err != nil {
					return err
				}
				w2 := pending[w.Decision.ItemID]
				var terminal bool
				if w2 != nil {
					termErr := refuseTerminalItem(tx.Reader(), w2.Decision.ItemID, "reap")
					if termErr != nil && asItemTerminal(termErr) == nil {
						return termErr
					}
					terminal = termErr != nil
				}
				canReleaseExam := w2 != nil && ((!w2.Examining && w2.Examiner == nil) || ownsExamination(w2, here) || (terminal && tg.deadExaminer != nil && sameExaminationOwner(w2, tg.deadExaminer)))
				if w2 == nil || w2.Done || (!terminal && w2.Candidate == nil) || w2.Decision.RunRequest == nil || w2.Decision.RunRequest.RunID != id || w2.Decision.LaneID != w.Decision.LaneID || l.isRunActive(id) || !canReleaseExam {
					return nil
				}
				if !terminal {
					faults, err := ReadItemFaults(tx.Reader())
					if err != nil {
						return err
					}
					if awaits, err := runAwaitsPreservation(tx.Reader(), w2, faults); err != nil || awaits {
						return err
					}
				}
				var state string
				var runID sql.NullString
				var leasedUntil sql.NullInt64
				err = tx.QueryRow(`SELECT state, run_id, leased_until FROM lanes WHERE lane_id=?`, w2.Decision.LaneID).Scan(&state, &runID, &leasedUntil)
				if err != nil && err != sql.ErrNoRows {
					return err
				}
				laneLeased := err == nil && state == run.LaneStateLeased && runID.Valid
				if laneLeased && (leasedUntil.Valid || !tg.laneHeld || runID.String != lane.runID || l.isRunActive(runID.String)) {
					return nil
				}
				if w2.Examining || w2.Examiner != nil {
					if err := appendEffect(tx, examinationReleasedKind, id, struct{}{}, now); err != nil {
						return err
					}
					if err := appendEffect(tx, examinationOwnerKind, id, (*LoopOwner)(nil), now); err != nil {
						return err
					}
					releasedAny = true
				}
				if !laneLeased {
					return nil
				}
				if _, err := run.ReleaseLaneByRun(tx, w2.Decision.LaneID, lane.runID, true, now); err != nil {
					return err
				}
				releasedAny = true
				return appendEffect(tx, laneReleasedKind, lane.runID, laneReleased{LaneID: w2.Decision.LaneID, Cause: laneReleaseReap}, now)
			})
			if err != nil {
				return err
			}
		}
	}
	if releasedAny {
		l.signalGateWake()
	}
	return nil
}
