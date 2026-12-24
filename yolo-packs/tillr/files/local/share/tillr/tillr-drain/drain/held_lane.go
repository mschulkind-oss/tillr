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
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanelease"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// retainLane enumerates examination outcomes that hold a pending candidate. Only
// the repair handoff owns worktree-dependent progress; the others wait on inputs.
func retainLane(err error) (held, keep bool) {
	switch {
	case errors.Is(err, errRepairPending), errors.Is(err, errJudgeBackendHeld), errors.Is(err, errJudgePaused):
		return true, true
	case errors.Is(err, errGateNoVerdict), errors.Is(err, errGateStallHeld), errors.Is(err, errItemFaultHeld), errors.Is(err, errRepairHeld), errors.Is(err, errDirtyHeld), errors.Is(err, errRedCapHeld), errors.Is(err, errTrunkRewritten), errors.Is(err, errCandidateLaneReleased), errors.Is(err, errTrunkAcquittedHeld), errors.Is(err, errCommentInFlightHeld), errors.Is(err, errPostGateBackendHeld):
		return true, false
	default:
		return false, false
	}
}

func candidateKeepReason(work *pendingWork, reason string) string {
	return lanestate.KeepReason(work.Candidate != nil, work.BoundaryFailed, reason)
}

// pinnedCandidate reads the commit back, not merely the ref name. A successful
// update-ref is insufficient evidence to reset the only checkout holding work.
func (l *Loop) pinnedCandidate(ctx context.Context, c Candidate) error {
	if c.RunID == "" || c.HeadSHA == "" {
		return fmt.Errorf("candidate has no run or head")
	}
	head, err := l.revParse(ctx, l.cfg.Root, pinRef(c.RunID)+"^{commit}")
	if err != nil {
		return err
	}
	if head != c.HeadSHA {
		return fmt.Errorf("pin names %s, want %s", head, c.HeadSHA)
	}
	return nil
}

// claimCandidateRelease revalidates an idle snapshot under the store writer.
// The ordinary examination path may instead borrow its own existing claim.
// Both use the existing no-expiry examiner lease and dead-owner recovery.
func (l *Loop) claimCandidateRelease(ctx context.Context, work *pendingWork, reason string, examining bool) (*LoopOwner, bool, error) {
	owner, err := l.currentLoopOwner()
	if err != nil {
		return nil, false, err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return nil, false, err
	}
	defer s.Close()
	claimed := false
	c := work.Candidate
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		current := works[c.ItemID]
		if current == nil || current.Done || current.LaneReleased || current.Candidate == nil || current.Candidate.RunID != c.RunID || current.Candidate.HeadSHA != c.HeadSHA || (c.BaseRef != "" && (current.Candidate.BaseRef != c.BaseRef || current.Candidate.BaseSHA != c.BaseSHA || current.Candidate.Worktree != c.Worktree)) || current.Decision.LaneID != c.LaneID || candidateKeepReason(current, reason) != "" {
			return nil
		}
		var state string
		var runID *string
		var until *int64
		if err := tx.QueryRow(`SELECT state,run_id,leased_until FROM lanes WHERE lane_id=?`, c.LaneID).Scan(&state, &runID, &until); err != nil {
			return err
		}
		if examining {
			if state != run.LaneStateLeased || runID == nil || *runID != c.RunID || until != nil || !examinationOwnedBy(current, owner) {
				return nil
			}
		} else {
			if state != run.LaneStateIdle || runID != nil {
				return nil
			}
			curState, h, err := lanelease.ReadTxSnapshot(tx, c.LaneID, "")
			if err != nil || !h.Found {
				return err
			}
			h.At = l.cfg.Now()
			h.OnAcquireExamination = func(tx *store.Tx, runID string, at time.Time) error {
				return appendEffect(tx, examinationOwnerKind, runID, owner, at)
			}
			if _, err := lanelease.Step(ctx, curState, lanelease.EventClaimExamination, lanelease.ClaimExaminationInput{
				LaneID:     c.LaneID,
				RunID:      c.RunID,
				OwnerID:    fmt.Sprintf("%d:%s", owner.PID, owner.Start),
				LeaseEpoch: h.Epoch + 1,
			}, h); errors.Is(err, lanelease.ErrUndeclaredTransition) {
				return nil
			} else if err != nil {
				return err
			}
		}
		// Preserve the examination's freshly prepared candidate, while taking
		// interrupted-release and keep state from the current durable reservation.
		work.ReleasePending, work.HeldFence, work.HeldStage, work.LaneKeepReason = current.ReleasePending, current.HeldFence, current.HeldStage, current.LaneKeepReason
		claimed = true
		return nil
	})
	return owner, claimed && err == nil, err
}

func examinationOwnedBy(w *pendingWork, owner *LoopOwner) bool {
	if w == nil || owner == nil {
		return false
	}
	if w.Examiner != nil && *w.Examiner == *owner {
		return true
	}
	return w.Examining && w.Owner != nil && *w.Owner == *owner
}

func candidateReleaseOwned(r *store.Reader, c Candidate, owner *LoopOwner) (bool, error) {
	works, err := readPending(r)
	if err != nil {
		return false, err
	}
	w := works[c.ItemID]
	if w == nil || w.Done || w.Decision.LaneID != c.LaneID || !examinationOwnedBy(w, owner) {
		return false, nil
	}
	var n int
	err = r.QueryRow(`SELECT COUNT(*) FROM lanes WHERE lane_id=? AND state=? AND run_id=? AND leased_until IS NULL`, c.LaneID, run.LaneStateLeased, c.RunID).Scan(&n)
	return n == 1, err
}

// drainLeaseStatePolicy implements lanelease.StateVisitor so adding a new lane
// lease state in lane-lease.sm forces compile-time handling in drain/.
type drainLeaseStatePolicy struct{}

type drainLeaseCapabilities struct {
	canHandoffToReadOnlyGroup bool
	canRestoreExamination     bool
}

func (drainLeaseStatePolicy) OnFree() drainLeaseCapabilities {
	return drainLeaseCapabilities{canRestoreExamination: true}
}
func (drainLeaseStatePolicy) OnLeased() drainLeaseCapabilities {
	return drainLeaseCapabilities{canHandoffToReadOnlyGroup: true}
}
func (drainLeaseStatePolicy) OnRetainingCandidate() drainLeaseCapabilities {
	return drainLeaseCapabilities{}
}
func (drainLeaseStatePolicy) OnExamining() drainLeaseCapabilities {
	return drainLeaseCapabilities{canHandoffToReadOnlyGroup: true}
}
func (drainLeaseStatePolicy) OnReadOnlyGroup() drainLeaseCapabilities {
	return drainLeaseCapabilities{canRestoreExamination: true}
}
func (drainLeaseStatePolicy) OnPreserved() drainLeaseCapabilities  { return drainLeaseCapabilities{} }
func (drainLeaseStatePolicy) OnReclaiming() drainLeaseCapabilities { return drainLeaseCapabilities{} }
func (drainLeaseStatePolicy) OnReclaimed() drainLeaseCapabilities  { return drainLeaseCapabilities{} }

func drainCapabilitiesForState(st lanelease.State) drainLeaseCapabilities {
	caps, err := lanelease.Visit(st, drainLeaseStatePolicy{})
	if err != nil {
		return drainLeaseCapabilities{}
	}
	return caps
}

func clearCandidateRelease(tx *store.Tx, c Candidate, at time.Time) error {
	curState, h, err := lanelease.ReadTxSnapshot(tx, c.LaneID, "")
	if err != nil {
		return err
	}
	if h.Found && curState != lanelease.StateFree {
		h.At = at
		h.RequireLeased = true
		h.OnReleaseExamination = func(tx *store.Tx, runID string, at time.Time) error {
			return appendEffect(tx, examinationOwnerKind, runID, (*LoopOwner)(nil), at)
		}
		_, err = lanelease.Step(context.Background(), curState, lanelease.EventRelease, lanelease.ReleaseInput{
			LaneID:     c.LaneID,
			RunID:      c.RunID,
			LeaseEpoch: h.Epoch + 1,
		}, h)
		if err == nil {
			return nil
		}
		if !errors.Is(err, lanelease.ErrUndeclaredTransition) {
			return err
		}
	}
	return appendEffect(tx, examinationOwnerKind, c.RunID, (*LoopOwner)(nil), at)
}

// recordedHeadKeep answers why a held candidate's lane HEAD keeps the lane, or "" when
// the HEAD is one a release can restore: the candidate head, the reset a failed repair
// staging recorded, or an interrupted release's destination. The loop's own
// document-retirement commit whose parent and tree the candidate's retirement binding
// names (recoverRetirement) keeps the lane as retiredHeadKeep; any other HEAD keeps it
// for inspection. It only reads, so a pass can learn that a recorded keep still stands
// without claiming the lane to find out.
func (l *Loop) recordedHeadKeep(ctx context.Context, work *pendingWork, reason string) (string, error) {
	c := *work.Candidate
	if c.BaseRef != "" {
		return "", nil
	}
	if work.Decision.Workflow != nil {
		if c.Worktree != l.lanePath(c.LaneID) || l.laneTarget(c.LaneID) != c.Worktree {
			return "workflow checkout does not match its recorded target", nil
		}
		if paths, err := l.uncommittedPaths(ctx, c.Worktree); err != nil || len(paths) != 0 {
			return "workflow checkout has uncommitted or unreadable files; inspect before retry", nil
		}
	}
	// Failed repair staging may have reset to its captured trunk, but never
	// authorizes discarding arbitrary later commits in the retained checkout.
	repairReset := ""
	if work.RepairHold != nil {
		repairReset = work.RepairHold.TrunkSHA
	}
	if reason == ReasonRepairStagingFailed {
		// The immediate examination still has its pre-repair snapshot; read the
		// durable basis the failed repair just recorded, rather than guessing main.
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return "", err
		}
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			var raw []byte
			err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, repairHeldKind, c.RunID).Scan(&raw)
			if err == sql.ErrNoRows {
				return nil
			}
			if err != nil {
				return err
			}
			var hold repairHold
			if err := json.Unmarshal(raw, &hold); err != nil {
				return err
			}
			repairReset = hold.TrunkSHA
			return nil
		})
		s.Close()
		if err != nil {
			return "", err
		}
	}
	head, err := l.revParse(ctx, c.Worktree, "HEAD")
	if err != nil {
		return "unrecorded lane HEAD needs inspection", nil
	}
	if head == c.HeadSHA || head == repairReset || head == work.ReleasePending {
		return "", nil
	}
	if (c.WorkerHeadSHA != "" && c.RetirementTreeSHA != "") || c.PendingTakeIn() {
		if retired, err := l.recoverRetirement(ctx, c); err == nil && retired.HeadSHA == head {
			return retiredHeadKeep, nil
		}
	}
	return "unrecorded lane HEAD needs inspection", nil
}

// releaseHeldCandidate claims idle holds; it never borrows another examiner's
// same-run lease, even when that examiner lives in this process.
func (l *Loop) releaseHeldCandidate(ctx context.Context, work *pendingWork, reason string) (bool, error) {
	return l.releaseCandidate(ctx, work, reason, false)
}

// releasePathHeldCandidate pins a waiting candidate held behind a live path holder and releases
// its shared pool lane, so the lane serves other work while the hold lasts. A dedicated
// item worktree is left staged in place, and a lane another run still uses is not touched.
func (l *Loop) releasePathHeldCandidate(ctx context.Context, p plannedApplication) error {
	d, work := p.decision, p.work
	if d.Action != ActionHold || d.Reason != ReasonPathHeld || d.From != "candidate" || work == nil || work.Candidate == nil {
		return nil
	}
	if work.Done || work.LaneReleased || work.NeedsStage || work.Examiner != nil || work.Decision.RunRequest == nil ||
		!isPoolLaneName(work.Decision.LaneID) || l.isActive(work.Decision.RunRequest.RunID) {
		return nil
	}
	_, err := l.releaseHeldCandidate(ctx, work, ReasonPathHeld)
	return err
}

func (l *Loop) releaseCandidate(ctx context.Context, work *pendingWork, reason string, examining bool) (released bool, err error) {
	return l.releaseCandidateMode(ctx, work, reason, examining, false)
}

// releaseCandidateForReplay pins and releases the candidate's lane before a long
// gate-failure trunk replay while keeping examination ownership in this goroutine,
// so waiting items can claim the lane immediately without racing this examination.
func (l *Loop) releaseCandidateForReplay(ctx context.Context, work *pendingWork) (bool, error) {
	return l.releaseCandidateMode(ctx, work, "", true, true)
}

func (l *Loop) releaseCandidateMode(ctx context.Context, work *pendingWork, reason string, examining, keepExaminer bool) (released bool, err error) {
	if work.LaneReleased || work.Done || candidateKeepReason(work, reason) != "" {
		return false, nil
	}
	if l.cfg.ItemWorktrees && work.Candidate != nil && work.Candidate.LaneID == work.Candidate.ItemID {
		c := *work.Candidate
		if err := l.pinCandidateHead(ctx, c); err != nil {
			return false, err
		}
		return false, nil
	}
	if !examining && work.LaneKeepReason != "" {
		// A keep the store already records is re-read before any claim: when the
		// lane's HEAD still keeps it for the same reason, nothing would change, so the
		// pass writes nothing rather than claiming and releasing the lane to find out.
		kept, err := l.recordedHeadKeep(ctx, work, reason)
		if err != nil {
			return false, err
		}
		if kept == work.LaneKeepReason {
			return false, nil
		}
	}
	owner, claimed, err := l.claimCandidateRelease(ctx, work, reason, examining)
	if err != nil || !claimed {
		return false, err
	}
	c := *work.Candidate
	if !examining {
		l.mu.Lock()
		if l.examiningRuns == nil {
			l.examiningRuns = map[string]bool{}
		}
		addedActive := !l.examiningRuns[c.RunID]
		if addedActive {
			l.examiningRuns[c.RunID] = true
		}
		l.mu.Unlock()
		if addedActive {
			defer func() {
				l.mu.Lock()
				delete(l.examiningRuns, c.RunID)
				l.mu.Unlock()
			}()
		}
	}
	// An early operational failure must release only our new claim. An
	// inherited examination still owns its cleanup in launchExamination.
	defer func() {
		if !claimed || examining {
			return
		}
		s, openErr := store.Open(context.WithoutCancel(ctx), l.cfg.Store, true)
		if openErr != nil {
			err = errors.Join(err, openErr)
			return
		}
		defer s.Close()
		err = errors.Join(err, s.WriteTx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
			owned, err := candidateReleaseOwned(tx.Reader(), c, owner)
			if err != nil || !owned {
				return err
			}
			return clearCandidateRelease(tx, c, l.cfg.Now())
		}))
	}()
	kept, err := l.recordedHeadKeep(ctx, work, reason)
	if err != nil {
		return false, err
	}
	if kept == "" && work.ReleasePending == "" {
		pinErr := l.pin(ctx, c.RunID, c.HeadSHA)
		if pinErr == nil {
			pinErr = writeItemPin(ctx, l.git, l.cfg.Root, c.ItemID, c.HeadSHA)
		}
		if pinErr != nil {
			kept = "candidate pin failed: " + pinErr.Error()
		}
	}
	if kept == "" {
		if err := l.pinnedCandidate(ctx, c); err != nil {
			kept = "candidate pin cannot be read back: " + err.Error()
		}
	}
	fence, stage := work.HeldFence, work.HeldStage
	if kept == "" && work.ReleasePending == "" && (fence == "" || c.BaseRef != "" || work.Decision.Workflow != nil) {
		path, err := l.itemFencePath(c.LaneID)
		var raw []byte
		if err == nil {
			raw, err = os.ReadFile(path)
		}
		if err != nil {
			kept = "candidate fence cannot be saved: " + err.Error()
		} else {
			fence = string(raw)
		}
	}
	if kept == "" && (c.BaseRef != "" || work.Decision.Workflow != nil) {
		if work.ReleasePending == "" {
			stage, err = l.saveHeldLaneStage(ctx, c)
		} else if stage == nil {
			err = fmt.Errorf("saved lane stage is missing")
		}
		if err != nil {
			kept = "candidate staging inputs cannot be saved or read back: " + err.Error()
		}
	} else if kept == "" {
		if err := l.preserveWork(ctx, c.LaneID, c.RunID, "held candidate releases its lane"); err != nil {
			kept = "uncommitted work cannot be preserved: " + err.Error()
		}
	}
	resetSHA := work.ReleasePending
	if kept == "" && resetSHA == "" {
		var err error
		resetSHA, err = l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return false, err
		}
	}
	released = kept == ""
	if keepExaminer && !released {
		return false, nil
	}
	if !released && kept == work.LaneKeepReason && fence == work.HeldFence {
		return false, nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	claimLost := false
	writeRelease := func() error {
		return withRunStartLock(ctx, l.cfg.Store, func() error {
			var live map[string]bool
			if released {
				procs, why, err := l.heldLaneProcesses(c, owner)
				if err != nil {
					return err
				}
				live, kept = procs, why
				if kept == "" && work.Decision.Workflow != nil && c.BaseRef == "" {
					kept, err = l.recordedHeadKeep(ctx, work, reason)
					if err != nil {
						return err
					}
				}
				released = kept == ""
			}
			if keepExaminer && !released {
				return nil
			}
			if released {
				// Commit the reset intent separately so Git changes can be recovered
				// if the final receipt is interrupted. No face starts between the
				// liveness check and the reset, and the lane remains examiner-owned.
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					owned, err := candidateReleaseOwned(tx.Reader(), c, owner)
					if err != nil {
						return err
					}
					if !owned {
						claimLost, released, claimed = true, false, false
						return nil
					}
					why, err := l.candidateResetBlocked(tx.Reader(), c, owner, live)
					if err != nil {
						return err
					}
					if why != "" {
						released, kept = false, why
						return nil
					}
					if work.ReleasePending != "" {
						return nil
					}
					intent := candidateLane{Candidate: c, Fence: fence, Stage: stage, ResetSHA: resetSHA, Reason: "candidate lane reset awaits completion"}
					return appendEffect(tx, candidateReleaseStartedKind, c.RunID, intent, l.cfg.Now())
				}); err != nil {
					return err
				}
			}
			// Execute the destructive Git/worktree reset outside SQLite WriteTx
			// while holding the lane claim (and registry/run-start locks) so
			// store.CheckIO is respected and no operator can claim the checkout.
			if released {
				if resetErr := l.resetLaneToRegistryLocked(ctx, c.LaneID, resetSHA); resetErr != nil {
					released, kept = false, "lane reset failed: "+resetErr.Error()
				}
			}
			if claimLost {
				return nil
			}
			return s.WriteTx(ctx, func(tx *store.Tx) error {
				owned, err := candidateReleaseOwned(tx.Reader(), c, owner)
				if err != nil {
					return err
				}
				if !owned {
					// The claim was lost (for example, the item became done or the
					// lane was already released) after validation. If we already
					// reset the lane, still record candidateLaneKind so ReleasePending
					// is cleared, and avoid faulting the loop.
					claimLost, claimed = true, false
					if released {
						now := l.cfg.Now().UTC()
						if err := appendEffect(tx, candidateLaneKind, c.RunID, candidateLane{Candidate: c, Released: true, Reason: kept, Fence: fence, Stage: stage}, now); err != nil {
							return err
						}
						if _, err := run.ReleaseLaneByRun(tx, c.LaneID, c.RunID, true, now); err != nil {
							return err
						}
					} else {
						released = false
					}
					return nil
				}
				now := l.cfg.Now().UTC()
				if released || kept != work.LaneKeepReason || fence != work.HeldFence {
					if err := appendEffect(tx, candidateLaneKind, c.RunID, candidateLane{Candidate: c, Released: released, Reason: kept, Fence: fence, Stage: stage}, now); err != nil {
						return err
					}
				}
				if !released && kept != work.LaneKeepReason {
					if err := appendEffectOn(tx, laneKeptKind, "lane", c.LaneID, laneKept{
						LaneID: c.LaneID,
						ItemID: c.ItemID,
						RunID:  c.RunID,
						Reason: kept,
					}, now); err != nil {
						return err
					}
				}
				if released && keepExaminer {
					if _, err := run.ReleaseLaneByRun(tx, c.LaneID, c.RunID, true, now); err != nil {
						return err
					}
				} else if released || !examining {
					if err := clearCandidateRelease(tx, c, l.cfg.Now()); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
	if released && strings.HasPrefix(c.LaneID, "desk-") {
		// Match landing's order: registry lock, then SQLite writer. Keep both
		// through validation, checkout removal, and the atomic release receipt.
		err = withWorktreeRegistryLock(ctx, l.cfg.Root, writeRelease)
	} else {
		err = writeRelease()
	}
	if err == nil && (released || !examining) {
		claimed = false
	}
	if err == nil && !claimLost {
		if released {
			l.signalPassWake()
		} else if kept != work.LaneKeepReason {
			l.reportf("loop: lane %s kept for %s: %s\n", c.LaneID, c.ItemID, kept)
		}
	}
	return released && err == nil, err
}

// Older loops may have left holds without a release event. Reconcile those before
// planning, so a newly free lane is offered to a ready sibling in this same pass.
func (l *Loop) releaseIdleHeldCandidates(ctx context.Context) error {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var works map[string]*pendingWork
	var faults map[string]ItemFault
	busy := map[string]bool{}
	terminalRuns := map[string]bool{}
	trunkWaits := map[string]bool{}
	trunkLost := false
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		works, err = readPending(r)
		if err != nil {
			return err
		}
		faults, err = ReadItemFaults(r)
		if err != nil {
			return err
		}
		busy, err = readLanes(r, l.cfg.Now())
		if err != nil {
			return err
		}
		for id, w := range works {
			if w.Done || w.LaneReleased || w.Candidate == nil {
				continue
			}
			if w.Decision.RunRequest != nil {
				var runState string
				runErr := r.QueryRow(`SELECT state FROM runs WHERE run_id=?`, w.Decision.RunRequest.RunID).Scan(&runState)
				if runErr != nil && !errors.Is(runErr, sql.ErrNoRows) {
					return runErr
				}
				var candidateAt int64
				candidateErr := r.QueryRow(`SELECT COALESCE(MAX(ts),0) FROM events WHERE kind=? AND object_type='run' AND object_id=?`, candidateReadyKind, w.Decision.RunRequest.RunID).Scan(&candidateAt)
				if candidateErr != nil && !errors.Is(candidateErr, sql.ErrNoRows) {
					return candidateErr
				}
				const terminalReservationGrace = 2 * time.Minute
				terminalRuns[id] = runErr == nil && isTerminalRunState(runState) && candidateErr == nil && candidateAt > 0 && !l.cfg.Now().Before(time.UnixMilli(candidateAt).Add(terminalReservationGrace))
			}
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return err
			}
			if state != StateBlocked {
				continue
			}
			wait, _, err := item.ReadWaitingOn(r, id)
			if err != nil {
				return err
			}
			if wait != nil && candidateHeldWait(*wait) {
				trunkWaits[id] = true
			}
		}
		history, err := readTrunkHistory(r)
		trunkLost = history.Lost != ""
		return err
	})
	s.Close()
	if err != nil {
		return err
	}
	here, err := l.currentLoopOwner()
	if err != nil {
		return err
	}
	for id, w := range works {
		if w.Done || w.LaneReleased || w.NeedsStage || w.Candidate == nil || w.Decision.RunRequest == nil || l.isActive(w.Decision.RunRequest.RunID) {
			continue
		}
		if busy[w.Decision.LaneID] {
			stranded, err := l.reclaimStrandedHeldLease(ctx, w, here)
			if err != nil {
				return err
			}
			if !stranded {
				continue
			}
		}
		reason := faults[id].Reason
		if reason == "" && !terminalRuns[id] && w.GateStall == nil && w.DirtyHold == nil && w.RepairHold == nil && w.RedCapHold == nil && w.ReleasePending == "" && !(w.Gated && trunkLost) && !trunkWaits[id] {
			continue
		}
		if w.RepairHold != nil {
			reason = ReasonRepairStagingFailed
		}
		if l.cfg.ItemWorktrees && w.Decision.LaneID == id && l.pinnedCandidate(ctx, *w.Candidate) == nil {
			continue
		}
		// A passing verdict alone is not a hold. Do not reset a candidate that
		// still needs its recorded HEAD checked by the ordinary landing path.
		if _, err := l.releaseHeldCandidate(ctx, w, reason); err != nil {
			return err
		}
	}
	return nil
}

// reclaimStrandedHeldLease releases a held candidate's lane lease that has no expiry
// when nothing live holds it: no examiner other than this loop or a live owner, and
// no live face or worker of the run. It reports whether the lane was released.
func (l *Loop) reclaimStrandedHeldLease(ctx context.Context, w *pendingWork, here *LoopOwner) (bool, error) {
	runID, laneID := w.Decision.RunRequest.RunID, w.Decision.LaneID
	examiner := w.Examiner
	if examiner == nil && w.Examining {
		examiner = w.Owner
	}
	if examiner != nil && *examiner != *here {
		dead, err := ownerDead(examiner, here)
		if err != nil {
			return false, err
		}
		if !dead {
			return false, nil
		}
	}
	faces, err := liveRunFaces(l.cfg.Store, runID, here)
	if err != nil {
		return false, err
	}
	workers, err := l.liveRunWorkers(l.cfg.Store, runID, here)
	if err != nil {
		return false, err
	}
	if len(faces) > 0 || len(workers) > 0 {
		return false, nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	released := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM lanes WHERE lane_id=? AND state=? AND run_id=? AND leased_until IS NULL`, laneID, run.LaneStateLeased, runID).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			return nil
		}
		released, err = run.ReleaseLaneByRun(tx, laneID, runID, true, l.cfg.Now().UTC())
		return err
	})
	return released, err
}

// finishReleaseIntent finishes only this recovery target's interrupted reset.
// It never reaps a lease or changes another item's assignment.
func (l *Loop) finishReleaseIntent(ctx context.Context, runID string) error {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var work *pendingWork
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		_, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		w := byRun[runID]
		if w == nil || w.Done || w.ReleasePending == "" {
			return nil
		}
		work, err = recoveryWork(r, runID)
		return err
	})
	s.Close()
	if err != nil || work == nil {
		return err
	}
	released, err := l.releaseHeldCandidate(ctx, work, "")
	if err == nil && !released {
		return Externalf("run %s's lane release could not finish; inspect the kept-lane reason", runID)
	}
	return err
}

// assignPinnedCandidate records the ordinary and operator examination's claim
// with the same restartable staging protocol. The caller holds the store writer
// and has verified that the selected lane is free.
func (l *Loop) assignPinnedCandidate(tx *store.Tx, work *pendingWork, d *Decision, at time.Time) error {
	if !work.LaneReleased || work.Candidate == nil {
		return nil
	}
	c := *work.Candidate
	oldTarget, oldLane := c.Worktree, c.LaneID
	c.LaneID, c.Worktree = d.LaneID, l.lanePath(d.LaneID)
	req := *d.RunRequest
	req.LaneID = d.LaneID
	req.WorkingDir = rebaseHeldPath(req.WorkingDir, oldTarget, c.Worktree)
	req.WorkingDir = rebaseHeldPath(req.WorkingDir, l.laneDirPath(oldLane), l.laneDirPath(d.LaneID))
	d.RunRequest = &req
	work.Decision, work.Candidate, work.LaneReleased, work.NeedsStage = *d, &c, false, true
	c.Request, c.Seat = d.RunRequest, d.Seat
	return appendEffect(tx, candidateAssignedKind, c.RunID, work, at)
}

func rebaseHeldPath(path string, from string, to string) string {
	if path == "" || from == "" || to == "" {
		return path
	}
	rel, err := filepath.Rel(from, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	if rel == "." {
		return to
	}
	return filepath.Join(to, rel)
}

func (l *Loop) saveHeldLaneStage(_ context.Context, c Candidate) (*heldLaneStage, error) {
	body, err := os.ReadFile(filepath.Join(l.laneDirPath(c.LaneID), FenceFile))
	if err != nil {
		return nil, err
	}
	nodeBase := l.laneFile(c.LaneID, BaseSHAFile)
	if nodeBase == "" {
		nodeBase = c.BaseSHA
	}
	return &heldLaneStage{SourceLane: c.LaneID, NodeFence: string(body), NodeBase: nodeBase}, nil
}

// stagePinnedCandidate materializes the exact held commit, without a new worker
// or another attempt. The saved fence covers the whole item, not only its last node.
func (l *Loop) stagePinnedCandidate(ctx context.Context, work *pendingWork) error {
	c := *work.Candidate
	if err := l.pinnedCandidate(ctx, c); err != nil {
		return err
	}
	// Reuse ordinary worktree admission without rendering another worker brief
	// or overwriting the archived run inputs and session. Admission compares a
	// free lane with today's trunk, not this candidate's older base.
	trunk, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return err
	}
	spec := StageSpec{LaneID: c.LaneID, ItemID: c.ItemID, RunID: c.RunID, BaseSHA: trunk}
	stager := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store, Now: l.cfg.Now}
	// A crash can leave the checkout materialized before the staged event.
	var head string
	if _, statErr := os.Stat(c.Worktree); statErr == nil {
		var headErr error
		head, headErr = l.revParse(ctx, c.Worktree, "HEAD")
		if headErr != nil {
			return headErr
		}
		paths, err := l.uncommittedPaths(ctx, c.Worktree)
		if err != nil {
			return err
		}
		if len(paths) > 0 {
			// The files are the lane's condition, not the candidate's: the lane leaves
			// rotation with them untouched, and the candidate, still pinned, is offered
			// another lane (releaseRefusedAssignment). A plain error here stopped the loop
			// every few minutes on 2026-11-17.
			shown := paths
			if len(shown) > 5 {
				shown = append(append([]string{}, shown[:5]...), fmt.Sprintf("and %d more", len(paths)-5))
			}
			return laneRefusalf(c.LaneID, ReasonLaneUncommittedWork,
				"commit or remove the files, or reset the lane deliberately (tillr-drain README, \"Resetting a lane\")",
				"lane %s has uncommitted work (%s); pinned candidate %s was not staged", c.LaneID, strings.Join(shown, ", "), c.RunID)
		}
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	if head != c.HeadSHA {
		if err := stager.ensureWorktree(ctx, spec, l.laneDirPath(c.LaneID), c.Worktree); err != nil {
			return err
		}
		if _, err := l.git(ctx, c.Worktree, "checkout", "--force", "-B", LaneBranch(l.cfg.LaneRoot, c.LaneID), "refs/tillr/runs/"+c.RunID); err != nil {
			return err
		}
	}
	for _, name := range []string{TargetFile, PatchRefFile} {
		if err := os.Remove(filepath.Join(l.laneDirPath(c.LaneID), name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	// A released lane may have belonged to another item since this candidate
	// was pinned. Replace both legacy and whole-item metadata with the saved
	// authority; no sibling base or fence may survive the restaging.
	nodeFence, nodeBase := work.HeldFence, c.BaseSHA
	if work.HeldStage != nil {
		nodeFence, nodeBase = work.HeldStage.NodeFence, work.HeldStage.NodeBase
	}
	for name, body := range map[string]string{
		BaseSHAFile: nodeBase + "\n", ItemBaseSHAFile: c.BaseSHA + "\n",
		FenceFile: nodeFence, ItemFenceFile: work.HeldFence,
	} {
		if err := os.WriteFile(filepath.Join(l.laneDirPath(c.LaneID), name), []byte(body), 0600); err != nil {
			return err
		}
	}
	if head, err := l.revParse(ctx, c.Worktree, "HEAD"); err != nil || strings.TrimSpace(head) != c.HeadSHA {
		return fmt.Errorf("staging candidate %s: head %s, want %s: %v", c.RunID, head, c.HeadSHA, err)
	}
	return l.markPinnedStaged(ctx, work)
}

func (l *Loop) markPinnedStaged(ctx context.Context, work *pendingWork) error {
	if err := appendJudgment(ctx, l.cfg.Store, candidateStagedKind, "run", work.Candidate.RunID, struct{}{}, l.cfg.Now()); err != nil {
		return err
	}
	work.NeedsStage = false
	return nil
}

// releaseRefusedAssignment undoes a pinned candidate's assignment to a lane whose own state
// refused the staging (refuseUnlandedCommit, refuseBranchHeld). Nothing was written to that
// lane, and the candidate's pin is unchanged, so the release resets nothing: it records the
// candidate released again, with its saved fence, and frees the claimed lane row. The planner
// then offers the candidate a lane in rotation.
func (l *Loop) releaseRefusedAssignment(ctx context.Context, work *pendingWork) error {
	c := *work.Candidate
	if err := l.pinnedCandidate(ctx, c); err != nil {
		return Externalf("lane %s refused pinned candidate %s, and its pin cannot be read back: %v", c.LaneID, c.RunID, err)
	}
	owner, err := l.currentLoopOwner()
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	released := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		owned, err := candidateReleaseOwned(tx.Reader(), c, owner)
		if err != nil || !owned {
			return err
		}
		if err := appendEffect(tx, candidateLaneKind, c.RunID, candidateLane{Candidate: c, Released: true, Fence: work.HeldFence, Stage: work.HeldStage}, l.cfg.Now().UTC()); err != nil {
			return err
		}
		released = true
		return clearCandidateRelease(tx, c, l.cfg.Now())
	})
	if err == nil && released {
		l.signalPassWake()
	}
	return err
}
