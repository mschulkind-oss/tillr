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
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func (l *Loop) settleUnavailableCandidate(ctx context.Context, c Candidate, base string) (stop string, handled bool, err error) {
	if !l.laneWorktreeUnavailable(c.LaneID) {
		return "", false, nil
	}
	settled, err := l.settleMissingWorktreePreservation(ctx, c.LaneID, c.RunID, "candidate worktree missing before examination")
	if err != nil {
		return "", true, err
	}
	if base == "" {
		base = c.BaseSHA
	}
	l.reportf("loop: %s candidate lane worktree %s is unavailable (work kept: %t: %s); settling without candidate mismatch fault\n", c.RunID, l.laneTarget(c.LaneID), settled.WorkKept, settled.Reason)
	worktree := l.laneTarget(c.LaneID)
	if _, statErr := os.Stat(worktree); statErr == nil {
		if _, removeErr := l.git(ctx, l.cfg.Root, "worktree", "remove", "--force", worktree); removeErr != nil {
			if err := os.RemoveAll(worktree); err != nil {
				return "", true, fmt.Errorf("remove unusable candidate worktree %s: %w", worktree, err)
			}
			if _, pruneErr := l.git(ctx, l.cfg.Root, "worktree", "prune"); pruneErr != nil {
				return "", true, fmt.Errorf("prune unusable candidate worktree %s: %w", worktree, pruneErr)
			}
		}
	} else if !errors.Is(statErr, os.ErrNotExist) && !errors.Is(statErr, syscall.ENOTDIR) {
		return "", true, fmt.Errorf("stat unusable candidate worktree %s: %w", worktree, statErr)
	}
	if stop = l.abandonFromBase(ctx, c.LaneID, c.RunID, "", base, settled.Reason); stop != "" {
		return stop, true, nil
	}
	req := &run.Request{RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID}
	if c.Request != nil {
		copied := *c.Request
		req = &copied
	}
	if err := l.markExamined(ctx, Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: req}); err != nil {
		return "", true, err
	}
	// The invalid worktree was removed and the run is recorded as examined.
	// Settlement is lane-local: report no global stop so the loop continues
	// with other items; the next stage recreates the worktree before dispatch.
	return "", true, nil
}

func (l *Loop) runCandidateExamination(ctx context.Context, work *pendingWork, local *LoopResult, timing *PassTiming) laneOutcome {
	c := *work.Candidate
	if stop, handled, err := l.settleUnavailableCandidate(ctx, c, work.BaseSHA); handled {
		return laneOutcome{stop: stop, err: err}
	}
	if err := l.attachWorkflowCandidateWriters(ctx, work.Decision, &c); err != nil {
		return laneOutcome{err: err}
	}
	c.TickID = timing.TickID
	c.ReplayRelease = &replayLaneRelease{
		Release: func(rctx context.Context, cur Candidate) (bool, error) {
			if IsTrunkFixer(cur.ItemID) {
				return false, nil
			}
			cp := *work
			cp.Candidate = &cur
			released, err := l.releaseCandidateForReplay(rctx, &cp)
			if released {
				work.LaneReleased = true
			}
			return released, err
		},
	}
	if IsTrunkFixer(c.ItemID) {
		if resolved, err := l.resolveKeptProvedFixer(ctx, c.ItemID); err != nil {
			return laneOutcome{err: err}
		} else if resolved {
			stop := l.abandon(ctx, c.LaneID, c.RunID, c.HeadSHA, "resolved elsewhere: rerun passed")
			if stop == "" {
				err = l.markExamined(ctx, work.Decision)
			}
			return laneOutcome{stop: stop, err: err}
		}
	}
	var stop string
	var landed bool
	var err error
	if c.NoChange != nil {
		stop, landed, err = l.verifyNoChange(ctx, work.Decision, &c, local)
	} else if work.RepairHold != nil {
		// Retry the retained repair, not another gate and land of the same
		// original candidate. The original conflict remains the evidence.
		endConflict := timeHandoffPhase(ctx, "conflict_fix")
		stop, landed, err = l.conflictFix(ctx, c, work.RepairHold.Conflict, local, timing, work.RepairHold.TrunkSHA)
		endConflict()
	} else if work.ConflictTrunkSHA != "" && c.BaseRef == "" && (work.ConflictHeadSHA == "" || c.HeadSHA == "" || work.ConflictHeadSHA == c.HeadSHA) {
		mainSHA, trunkErr := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if trunkErr != nil {
			err = trunkErr
		} else if mainSHA == work.ConflictTrunkSHA {
			endConflict := timeHandoffPhase(ctx, "conflict_fix")
			if c.LandingKind == "early" && c.BlockConflict != nil && c.Request != nil {
				l.cleanupCutWorktree(ctx, c.LaneID)
				branchHead := c.BlockConflict.DesignBranchHeadSHA
				if branchHead == "" {
					branchHead = l.headOf(ctx, c.LaneID)
				}
				outcome := l.handleEarlyCutConflict(ctx, Decision{ItemID: c.ItemID, LaneID: c.LaneID, ConflictID: c.BlockConflict.ConflictID, BlockConflict: c.BlockConflict}, *c.Request, c.LaneID, l.laneTarget(c.LaneID), branchHead, mainSHA, work.ConflictPaths)
				stop, landed, err = outcome.stop, false, outcome.err
			} else {
				stop, landed, err = l.conflictFix(ctx, c, LandOutcome{Result: LandSquashConflict, TrunkAfter: mainSHA, ConflictPaths: work.ConflictPaths}, local, timing)
			}
			endConflict()
		} else if work.DirtyHold != nil || work.Gated {
			stop, landed, err = l.landCandidate(ctx, c, local, timing)
		} else {
			stop, landed, err = l.verify(ctx, &c, local, timing)
			if err == nil && stop == "" && c.TrunkAcquitted {
				err = errTrunkAcquittedHeld
			}
		}
	} else if work.DirtyHold != nil || work.Gated {
		stop, landed, err = l.landCandidate(ctx, c, local, timing)
	} else {
		stop, landed, err = l.verify(ctx, &c, local, timing)
		if err == nil && stop == "" && c.TrunkAcquitted {
			err = errTrunkAcquittedHeld
		}
	}
	return l.finishCandidateOutcome(ctx, work, &c, stop, landed, err)
}

func (l *Loop) finishCandidateOutcome(ctx context.Context, work *pendingWork, c *Candidate, stop string, landed bool, err error) laneOutcome {
	if terminal := asItemTerminal(err); terminal != nil {
		// The item went terminal by another route during this examination.
		endTerminal := timeHandoffPhase(ctx, "settle_terminal")
		termErr := l.settleTerminalItem(ctx, work, terminal)
		endTerminal()
		return laneOutcome{err: termErr}
	}
	if errors.Is(err, errRestartPending) || (l.keepsDetachedGateOnCancel() && errors.Is(err, context.Canceled)) {
		if !c.LaneReleasedForReplay() {
			dir := detachedGateDir(l.cfg.Root, l.cfg.Store, c.Worktree, c.RunID)
			if live, done := hasDetachedGateInDir(dir, *c, true); live || done {
				return laneOutcome{stop: stopLaneRetained, err: errRestartPending}
			}
		}
	}
	held, keep := retainLane(err)
	if errors.Is(err, errGateNoVerdict) {
		exhausted, exhaustedErr := l.gateNoVerdictExhausted(ctx, c)
		if exhaustedErr != nil {
			return laneOutcome{err: exhaustedErr}
		}
		keep = !exhausted
	}
	itemFault := errors.Is(err, errItemFaultHeld)
	repairHeld := errors.Is(err, errRepairHeld)
	if held {
		err = nil
		if !keep {
			cp := *work
			relCand := *c
			if relCand.WorkerHeadSHA != "" && relCand.RetirementTreeSHA != "" {
				relCand.HeadSHA = relCand.WorkerHeadSHA
			}
			cp.Candidate = &relCand
			reason := ""
			if repairHeld {
				reason = ReasonRepairStagingFailed
			}
			// A candidate mismatch must retain the unexpected checkout.
			if itemFault {
				if head, headErr := l.revParse(ctx, c.Worktree, "HEAD"); headErr != nil || head != c.HeadSHA {
					reason = ReasonCandidateMismatch
				}
			}
			endRelease := timeHandoffPhase(ctx, "release_candidate")
			_, err = l.releaseCandidate(ctx, &cp, reason, true)
			endRelease()
		}
	}
	var pinErr *runPinError
	if (err != nil || stop != "") && !errors.As(err, &pinErr) && !c.LaneReleasedForReplay() {
		endPin := timeHandoffPhase(ctx, "pin_candidate_head")
		pinCand := *c
		if c.LandingKind == "early" {
			l.cleanupCutWorktree(ctx, c.LaneID)
			if c.BlockConflict != nil && c.BlockConflict.DesignBranchHeadSHA != "" {
				pinCand.HeadSHA = c.BlockConflict.DesignBranchHeadSHA
			} else if h := l.headOf(ctx, c.LaneID); h != "" {
				pinCand.HeadSHA = h
			}
			if target := l.laneTarget(c.LaneID); target != "" {
				pinCand.Worktree = target
			}
		}
		pinFail := l.pinCandidateHead(ctx, pinCand)
		endPin()
		if pinFail != nil {
			if err == nil {
				return laneOutcome{err: pinFail}
			}
			// Keep the original error when the pin was a secondary failure.
			l.reportf("loop: %v\n", pinFail)
		}
	}
	if err == nil && stop == "" && !held {
		endCleanup := timeHandoffPhase(ctx, "lane_cleanup")
		if c.LandingKind == "early" {
			l.cleanupCutWorktree(ctx, c.LaneID)
			branchHead := ""
			if c.BlockConflict != nil && c.BlockConflict.DesignBranchHeadSHA != "" {
				branchHead = c.BlockConflict.DesignBranchHeadSHA
			} else {
				branchHead = l.headOf(ctx, c.LaneID)
			}
			stop = l.releaseItemLaneWithoutReset(ctx, c.LaneID, work.Decision, c.RunID, branchHead)
			if landed {
				l.reportRefSweepFailure(l.prunePreservedWork(ctx))
			}
		} else if c.LaneReleasedForReplay() {
			if landed {
				l.reportRefSweepFailure(l.prunePreservedWork(ctx))
			}
		} else if landed {
			stop = l.abandon(ctx, c.LaneID, "", "")
			l.reportRefSweepFailure(l.prunePreservedWork(ctx))
		} else {
			stop = l.abandon(ctx, c.LaneID, c.RunID, c.HeadSHA)
		}
		if stop == "" && err == nil {
			err = l.markExamined(ctx, work.Decision)
		}
		endCleanup()
	}
	if !c.LaneReleasedForReplay() || landed {
		runs := 0
		if landed {
			runs = 1
		}
		l.sweepLaneScratchFor(ctx, runs, c.ItemID, c.LaneID)
	}
	return laneOutcome{stop: stop, err: err}
}

// bindGateFailure keeps the exact gate observations when attribution rebases the
// candidate or replaces its logs with trunk replay logs.
func (l *Loop) bindGateFailure(c *Candidate, gate GateOutcome) {
	if len(gate.FailingChecks) == 0 {
		return
	}
	recordGatedBinding(c)
	c.FailingChecks = append([]string(nil), gate.FailingChecks...)
	observed := gateFailingChecksForCandidate(RunDir(l.cfg.Root, c.RunID), *c, l.cfg.Root)
	c.RequiredFailures = nil
	ids := slices.Clone(gate.FailingChecks)
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		check := EndingCheck{CheckID: id, LogRef: gate.CheckLogs[id]}
		if i := slices.IndexFunc(observed, func(c EndingCheck) bool { return c.CheckID == id }); i >= 0 {
			check = observed[i]
		}
		check.Paths = append([]string(nil), gate.CheckWatches[id]...)
		c.RequiredFailures = append(c.RequiredFailures, check)
	}
}

// settleOfferedCheckProof consumes only explicit passing results from the gate
// verdict for this base/tree. A green aggregate, skip, or different ID proves nothing.
func (l *Loop) settleOfferedCheckProof(ctx context.Context, c Candidate, gate *GateOutcome) (bool, error) {
	var prior map[string]recoveryEpisode
	if err := l.readStore(ctx, func(r *store.Reader) (err error) {
		prior, err = offeredCheckEpisodes(r, c)
		return err
	}); err != nil || len(prior) == 0 {
		return false, err
	}
	passed := map[string]bool{}
	if tree, err := l.revParse(ctx, c.Worktree, c.HeadSHA+"^{tree}"); err == nil {
		for _, name := range []string{GateFastVerdictFile, GateVerdictRecord} {
			var verdict struct {
				Payload struct {
					BaseSHA string `json:"base_sha"`
					TreeSHA string `json:"tree_sha"`
					Checks  []struct {
						ID     string `json:"check_id"`
						Result string `json:"result"`
					} `json:"checks"`
				} `json:"payload"`
			}
			raw, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, c.RunID), name))
			if err != nil || json.Unmarshal(raw, &verdict) != nil || verdict.Payload.BaseSHA != c.BaseSHA || verdict.Payload.TreeSHA != tree {
				continue
			}
			for _, check := range verdict.Payload.Checks {
				if check.Result == checkresult.DetailSkipped {
					continue
				}
				result := checkresult.Classify(checkresult.Observation{Source: checkresult.CachedRecord, Word: check.Result})
				passed[check.ID] = result.Outcome == checkresult.Pass && !slices.Contains(gate.FailingChecks, check.ID)
			}
		}
	}
	var outstanding []string
	for id, e := range prior {
		if !passed[id] && e.runID != c.RunID && !slices.Contains(gate.FailingChecks, id) {
			outstanding = append(outstanding, id)
		}
	}
	slices.Sort(outstanding)
	gate.FailingChecks = append(gate.FailingChecks, outstanding...)
	blocked := len(outstanding) > 0
	for _, id := range gate.FailingChecks {
		if e, ok := prior[id]; ok && e.runID != c.RunID {
			blocked = true
		}
	}
	if (gate.Outcome == GatePassed || gate.Outcome == GatePassedInherited) && len(gate.FailingChecks) != 0 {
		gate.Outcome = GateFailed
	}
	if len(passed) == 0 {
		return blocked, nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return blocked, err
	}
	defer s.Close()
	return blocked, l.writeTx(ctx, s, func(tx *store.Tx) error {
		for id, e := range prior {
			if passed[id] {
				if err := l.consumeRecoveryEpisode(tx, e.id, c.ItemID, "offered-check-passed", id+":"+c.BaseSHA+":"+c.HeadSHA, l.cfg.Now().UTC()); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// judgeSettledCandidate continues into gate and land when the standalone gate
// coordinator is not active (for example, direct single-pass l.pass callers).
// It claims directly by per-item CAS without calling planDefinition or checking
// numbered-lane preemption (D-SN4).
func (l *Loop) judgeSettledCandidate(ctx context.Context, d Decision, local *LoopResult, timing *PassTiming) (laneOutcome, string) {
	work, claimed, err := l.claimSettledCandidateDirect(ctx, d, timing)
	if err != nil {
		return laneOutcome{err: err}, ActionJudge
	}
	if !claimed {
		return laneOutcome{}, ActionSettle
	}
	return l.runCandidateExamination(ctx, work, local, timing), ActionJudge
}

func (l *Loop) claimSettledCandidateDirect(ctx context.Context, d Decision, timing *PassTiming) (*pendingWork, bool, error) {
	if l.nonLanding || d.RunRequest == nil || d.LaneID == "" {
		return nil, false, nil
	}
	if stopped, err := l.stopRequested(ctx); err != nil || stopped {
		return nil, false, err
	}
	if l.cfg.Restart != nil && !l.restartActionDeferred() {
		if l.restartReplaced.Load() {
			return nil, false, nil
		}
		if pending, err := l.restarterPendingWith(ctx, nil); err != nil || pending {
			return nil, false, err
		}
	}
	here, err := l.currentLoopOwner()
	if err != nil {
		return nil, false, err
	}
	ws, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return nil, false, err
	}
	defer ws.Close()
	claimAt := l.cfg.Now().UTC()
	var claimed *pendingWork
	err = ws.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		w := works[d.ItemID]
		if w == nil || w.Done || w.Candidate == nil || w.LaneReleased || w.Decision.LaneID != d.LaneID || w.Decision.RunRequest == nil || w.Decision.RunRequest.RunID != d.RunRequest.RunID {
			return nil
		}
		owned, err := examinationOwned(r, w, d, here)
		if err != nil || !owned {
			return err
		}
		available, err := availableRotationLanes(r, []string{d.LaneID})
		if err != nil || len(available) == 0 {
			return err
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, faulted := faults[d.ItemID]; faulted {
			return nil
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return readFailure(err)
		}
		itemState, itemKind, err := readItemStateAndKind(r, d.ItemID)
		if err != nil {
			if err == sql.ErrNoRows {
				return nil
			}
			return readFailure(err)
		}
		if !pendingWorkStateEligible(declared.Parsed, w, itemState, itemKind) {
			return nil
		}
		exclByID, err := readExclusiveByID(r)
		if err != nil {
			return readFailure(err)
		}
		if len(exclByID) > 0 {
			otherExcl, err := collectActiveExclusiveItems(r, claimAt, works, byRun, exclByID, d.ItemID)
			if err != nil {
				return readFailure(err)
			}
			if len(otherExcl) > 0 {
				return nil
			}
		}

		passID := timing.TickID
		if passID == "" {
			passID, err = allocateGeneration(tx)
			if err != nil {
				return err
			}
			timing.TickID = passID
		}
		judgeDecision := w.Decision
		judgeDecision.From = "candidate"
		judgeDecision.To = "landed"
		judgeDecision.Action = ActionJudge
		judgeDecision.Reason = ActionJudge
		judgeDecision.PassID = passID
		req := *judgeDecision.RunRequest
		req.CorrelationID = passID
		judgeDecision.RunRequest = &req
		identifyDecision(&judgeDecision)
		if err := recordPassDecision(tx, judgeDecision, claimAt); err != nil {
			return err
		}
		cp := *w
		cp.Decision = judgeDecision
		claimed = &cp
		return nil
	})
	return claimed, claimed != nil && err == nil, err
}

func examinationOwned(r *store.Reader, w *pendingWork, d Decision, here *LoopOwner) (bool, error) {
	if d.Workflow != nil {
		if !w.Examining || w.Owner == nil || *w.Owner != *here {
			return false, nil
		}
	} else {
		if w.Examiner == nil || *w.Examiner != *here {
			return false, nil
		}
	}
	var n int
	err := r.QueryRow(`SELECT COUNT(*) FROM lanes WHERE lane_id=? AND state=? AND run_id=? AND leased_until IS NULL`, d.LaneID, run.LaneStateLeased, d.RunRequest.RunID).Scan(&n)
	return n == 1, err
}

func availableRotationLanes(r *store.Reader, offered []string) ([]string, error) {
	events, err := r.EventsOfKind(0, laneRefusedKind, laneRestoredKind)
	if err != nil {
		return nil, readFailure(err)
	}
	refused := map[string]bool{}
	for _, e := range events {
		if e.ObjectType != "lane" || e.ObjectID == nil {
			continue
		}
		switch e.Kind {
		case laneRefusedKind:
			refused[*e.ObjectID] = true
		case laneRestoredKind:
			delete(refused, *e.ObjectID)
		}
	}
	lanes := make([]string, 0, len(offered))
	for _, lane := range offered {
		if !refused[lane] {
			lanes = append(lanes, lane)
		}
	}
	return lanes, nil
}

type gateClaim struct {
	decision   Decision
	work       *pendingWork
	tickID     string
	claimed    bool
	lockStart  time.Time
	lockEnd    time.Time
	claimStart time.Time
	claimEnd   time.Time
}

func pendingEligibility(work *pendingWork) gateland.Eligibility {
	if work == nil {
		return gateland.Eligibility{}
	}
	var runID string
	if work.Decision.RunRequest != nil {
		runID = work.Decision.RunRequest.RunID
	}
	return gateland.Eligibility{
		Done:                work.Done,
		HasCandidate:        work.Candidate != nil,
		Gated:               work.Gated,
		HasDirtyHold:        work.DirtyHold != nil,
		HasRepairHold:       work.RepairHold != nil,
		LaneReleased:        work.LaneReleased,
		NeedsStage:          work.NeedsStage,
		ReopenedPausedJudge: work.ReopenedPausedJudge,
		HasNoChange:         work.Candidate != nil && work.Candidate.NoChange != nil,
		HasExaminer:         work.Examiner != nil,
		Examining:           work.Examining,
		RunID:               runID,
		LaneID:              work.Decision.LaneID,
	}
}

// pendingWorkStateEligible reports whether an already-dispatched pending work item
// may advance through direct settlement, gating, or landing in itemState.
// Finished items settle as terminal in the planner; ready items advance; blocked
// items advance only when the pending work carries a block conflict (such as a
// design answer or conflict-answer@v1 run).
func pendingWorkStateEligible(d definition.Definition, work *pendingWork, itemState string, itemKind ...string) bool {
	kind := ""
	if len(itemKind) > 0 {
		kind = itemKind[0]
	}
	lc := lifecycleFor(d, kind)
	if itemState == "" || lc.IsFinished(itemState) {
		return false
	}
	if itemState == lc.Ready {
		return true
	}
	if itemState != lc.Blocked || work == nil {
		return false
	}
	return work.Decision.BlockConflict != nil || (work.Candidate != nil && work.Candidate.BlockConflict != nil)
}

func isCandidateGateEligible(work *pendingWork, runID string) bool {
	return gateland.GateEligible(pendingEligibility(work), runID)
}

func (l *Loop) signalGateWake() {
	l.mu.Lock()
	ch := l.gateLand.Gate.Wake
	l.mu.Unlock()
	gateland.SignalWake(ch)
}

func (l *Loop) isGateCoordinatorActive() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.gateLand.Gate.Active
}

func (l *Loop) coordinatorOwnsJudge(work *pendingWork) bool {
	if l.isGateCoordinatorActive() && isCandidateGateEligible(work, "") {
		return true
	}
	if l.isLandCoordinatorActive() && isCandidateLandEligible(work, "") {
		return true
	}
	return false
}

// startGateCoordinator runs Step 4 (candidate gating) outside the scheduling
// pass, woken by candidate.ready / gate.finished / resync relay notifications
// and reconciled on StorePollInterval (15s default) when notifications are
// absent or disabled.
func (l *Loop) startGateCoordinator(ctx context.Context, result *LoopResult) func() {
	coordCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.mu.Lock()
	l.gateLand.Gate.Ensure()
	l.gateLand.Gate.Active = true
	l.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.gateLand.Gate.Active = false
			l.mu.Unlock()
		}()
		wait := l.cfg.StorePollInterval
		if wait <= 0 {
			wait = DefaultFallbackPollInterval
		}
		gateland.RunLoopWithSource(
			coordCtx,
			wait,
			l.coordinatorFallbackTimer(l.gateLand.Gate.Timer),
			func() <-chan struct{} {
				l.mu.Lock()
				ch := l.gateLand.Gate.Wake
				l.mu.Unlock()
				return ch
			},
			func(fromFallback bool) {
				l.scanAndGate(coordCtx, result)
			},
			func(fromFallback bool) bool {
				return !l.idleFallbackUnchanged(coordCtx, false)
			},
		)
	}()

	return func() {
		cancel()
		<-done
	}
}

func (l *Loop) busyRunIDsLocked() map[string]bool {
	busy := make(map[string]bool, len(l.active)+len(l.activeBrackets)+len(l.examiningRuns)+l.gateLand.RunCount())
	for id := range l.active {
		busy[id] = true
	}
	for id := range l.activeBrackets {
		busy[id] = true
	}
	for id := range l.examiningRuns {
		busy[id] = true
	}
	for id := range l.gateLand.Gate.Runs {
		busy[id] = true
	}
	for id := range l.gateLand.Land.Runs {
		busy[id] = true
	}
	return busy
}

func (l *Loop) scanAndGate(ctx context.Context, result *LoopResult) {
	if ctx.Err() != nil || l.nonLanding || l.ownerMigrationItem != "" {
		return
	}
	l.checkActiveGatesOnItemTerminal(ctx)
	if stopped, err := l.stopRequested(ctx); stopped || err != nil {
		return
	}
	candidates, err := l.findGateableCandidates(ctx)
	if err != nil || len(candidates) == 0 {
		return
	}
	for _, c := range candidates {
		l.mu.Lock()
		if ctx.Err() != nil {
			l.mu.Unlock()
			return
		}
		if l.active[c.RunID] || l.activeBrackets[c.RunID] || l.examiningRuns[c.RunID] || l.gateLand.HasRun(c.RunID) {
			l.mu.Unlock()
			continue
		}
		l.gateLand.Gate.MarkStart(c.ItemID, c.RunID)
		l.examinations.Add(1)
		l.mu.Unlock()

		go l.runCoordinatedGate(ctx, c.ItemID, c.RunID, result)
	}
}

func (l *Loop) findGateableCandidates(ctx context.Context) ([]gateland.GateCandidate, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer s.Close()

	var found []gateland.GateCandidate
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return readFailure(err)
		}
		states, err := gateland.ReadItemStates(r)
		if err != nil {
			return err
		}
		exclByID, err := readExclusiveByID(r)
		if err != nil {
			return readFailure(err)
		}
		var activeExcl []exclusiveBlocker
		if len(exclByID) > 0 {
			activeExcl, _, err = collectExclusiveState(r, l.cfg.Now().UTC(), works, nil, exclByID, Pass{})
			if err != nil {
				return readFailure(err)
			}
		}

		l.mu.Lock()
		busy := l.busyRunIDsLocked()
		l.mu.Unlock()

		gates := l.gateCount()
		policy := l.currentPolicy()
		var shut map[string]bool
		var judgeModes map[string]string
		if policy != nil {
			shut, err = readQuotaShutBackends(r, l.cfg.Now().UTC(), policy)
			if err != nil {
				return err
			}
			itemIDs := make([]string, 0, len(works))
			for itemID := range works {
				itemIDs = append(itemIDs, itemID)
			}
			declared, err := definition.ForReader(r)
			if err != nil {
				return err
			}
			itemRows, err := readItemsByIDs(r, declared.Parsed, itemIDs...)
			if err != nil {
				return err
			}
			judgeModes = make(map[string]string, len(itemRows))
			for _, row := range itemRows {
				judgeModes[row.ItemID] = row.JudgeMode
			}
		}
		for itemID, work := range works {
			if !isCandidateGateEligible(work, "") {
				continue
			}
			if len(activeExcl) > 0 && len(filterExclusiveBlockers(activeExcl, itemID)) > 0 {
				continue
			}
			runID := work.Decision.RunRequest.RunID
			if busy[runID] {
				continue
			}
			if _, faulted := faults[itemID]; faulted {
				continue
			}
			_, kind, _ := readItemStateAndKind(r, itemID)
			if !pendingWorkStateEligible(declared.Parsed, work, states[itemID], kind) {
				continue
			}
			if work.GateStall != nil && !work.GateStall.CanRetry(gates) {
				continue
			}
			if policy != nil {
				if _, _, held, err := candidateReviewBackendHold(r, work, judgeModes[itemID], policy, shut); err != nil {
					return err
				} else if held {
					continue
				}
			}
			found = append(found, gateland.GateCandidate{ItemID: itemID, RunID: runID})
		}
		if len(found) > 0 {
			readySeqs, err := gateland.ReadCandidateReadySeqs(r, candidateReadyKind, candidatePreparedKind, candidateRetirementKind, candidateCarriedKind)
			if err != nil {
				return err
			}
			for i := range found {
				found[i].ReadySeq = readySeqs[found[i].RunID]
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	gateland.SortGateCandidates(found)
	return found, nil
}

const itemJudgeModeQuery = `SELECT COALESCE(judge_mode, '') FROM items WHERE item_id = ?`

// readItemJudgeMode preserves the empty default used by legacy stores and by
// missing or nullable rows without hydrating any other item metadata.
func readItemJudgeMode(r *store.Reader, itemID string) (string, error) {
	hasJudgeMode, err := hasItemsColumn(r, "judge_mode")
	if err != nil || !hasJudgeMode {
		return "", err
	}
	var judgeMode string
	if err := r.QueryRow(itemJudgeModeQuery, itemID).Scan(&judgeMode); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	return judgeMode, nil
}

// claimCandidateGate claims exclusive gate ownership of (itemID, runID) by a
// direct per-item compare-and-set in one WriteTx, without calling planDefinition
// or checking numbered-lane preemption (D-SN3, D-SN4).
func (l *Loop) claimCandidateGate(ctx context.Context, itemID, runID string, at time.Time) (gateClaim, error) {
	var out gateClaim
	if l.nonLanding || itemID == "" || runID == "" {
		return out, nil
	}
	if stopped, err := l.stopRequested(ctx); stopped || err != nil {
		return out, err
	}
	if l.cfg.Restart != nil && !l.restartActionDeferred() {
		if l.restartReplaced.Load() {
			return out, nil
		}
		if pending, err := l.restarterPendingWith(ctx, nil); err != nil || pending {
			return out, err
		}
	}
	// The store opens before the barrier; only the claim WriteTx below runs under it (D-SN2).
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return out, err
	}
	defer s.Close()
	out.lockStart = time.Now()
	claimCtx, unlock, err := l.lockRestartMechanical(ctx)
	out.lockEnd = time.Now()
	if err != nil {
		return out, err
	}

	gates := l.gateCount()
	out.claimStart = time.Now()
	err = s.WriteTx(claimCtx, func(tx *store.Tx) error {
		r := tx.Reader()
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		work := works[itemID]
		if !isCandidateGateEligible(work, runID) {
			return nil
		}
		if work.GateStall != nil && !work.GateStall.CanRetry(gates) {
			return nil
		}
		d := work.Decision
		available, err := availableRotationLanes(r, []string{d.LaneID})
		if err != nil || len(available) == 0 {
			return err
		}
		leases, err := activeLeases(r, at, []string{d.LaneID})
		if err != nil || len(leases) > 0 {
			return err
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, faulted := faults[itemID]; faulted {
			return nil
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return readFailure(err)
		}
		itemState, itemKind, err := readItemStateAndKind(r, itemID)
		if err != nil {
			if err == sql.ErrNoRows {
				return nil
			}
			return readFailure(err)
		}
		if !pendingWorkStateEligible(declared.Parsed, work, itemState, itemKind) {
			return nil
		}
		// An exhausted no-verdict binding is parked by the planner. Do not claim
		// an examination lease for it here: claim-settle would otherwise toggle
		// the lane free/leased on every sync tick despite the stable hold.
		if exhausted, err := gateNoVerdictExhausted(r, work.Candidate); err != nil {
			return err
		} else if exhausted {
			return nil
		}
		if policy := l.currentPolicy(); policy != nil {
			shut, err := readQuotaShutBackendsFrom(r, at, policy, byRun)
			if err != nil {
				return err
			}
			judgeMode, err := readItemJudgeMode(r, itemID)
			if err != nil {
				return err
			}
			if _, _, held, err := candidateReviewBackendHold(r, work, judgeMode, policy, shut); err != nil {
				return err
			} else if held {
				return nil
			}
		}
		exclByID, err := readExclusiveByID(r)
		if err != nil {
			return readFailure(err)
		}
		if len(exclByID) > 0 {
			otherExcl, err := collectActiveExclusiveItems(r, at, works, byRun, exclByID, itemID)
			if err != nil {
				return readFailure(err)
			}
			if len(otherExcl) > 0 {
				return nil
			}
		}

		d.From = "candidate"
		d.To = "landed"
		d.Action = ActionJudge
		d.Reason = ActionJudge
		identifyDecision(&d)

		gen, err := allocateGeneration(tx)
		if err != nil {
			return err
		}
		d.PassID = gen
		reqCopy := *d.RunRequest
		reqCopy.CorrelationID = gen
		d.RunRequest = &reqCopy

		copyWork := *work
		copyWork.Decision = d
		claimedWork := &copyWork
		owner, err := l.currentLoopOwner()
		if err != nil {
			return err
		}
		if d.Workflow != nil {
			claimedWork.Owner, claimedWork.Examining = owner, true
			if err := appendEffect(tx, examinationClaimedKind, d.RunRequest.RunID, owner, at); err != nil {
				return err
			}
		} else {
			claimedWork.Examiner = owner
			if err := appendEffect(tx, examinationOwnerKind, d.RunRequest.RunID, owner, at); err != nil {
				return err
			}
		}
		if _, err := run.LeaseLane(tx, d.LaneID, d.RunRequest.RunID, nil, at); err != nil {
			return err
		}
		if err := recordPassDecision(tx, d, at); err != nil {
			return err
		}
		out.decision = d
		out.work = claimedWork
		out.tickID = gen
		out.claimed = true
		return nil
	})
	unlock()
	out.claimEnd = time.Now()
	if err != nil {
		out.claimed = false
		return out, err
	}
	return out, nil
}

func (l *Loop) runCoordinatedGate(ctx context.Context, itemID, runID string, _ *LoopResult) {
	defer l.examinations.Done()
	cleared := false
	// claimed is set only once this coordinator owns the candidate's gate (or sends a
	// real error completion). An unclaimed exit did no work: it must not bump the
	// completion epoch or wake the land coordinator, or the pass re-plans in a loop.
	claimed := false
	clearGate := func(completion *runCompletion) {
		if cleared {
			return
		}
		cleared = true
		// A planner cannot observe the run as idle until its result is already queued.
		l.mu.Lock()
		if completion != nil {
			l.pushCompletion(*completion)
		}
		if claimed {
			l.gateLand.Gate.MarkDone(itemID, runID)
		} else {
			l.gateLand.Gate.MarkUnclaimed(itemID, runID)
		}
		l.mu.Unlock()
		if claimed && l.isLandCoordinatorActive() {
			l.signalLandWake()
		}
	}
	defer clearGate(nil)

	handoffStart := time.Now()
	at := l.cfg.Now().UTC()
	claim, err := l.claimCandidateGate(ctx, itemID, runID, at)
	if err != nil {
		if errors.Is(err, errRestartPending) || ctx.Err() != nil {
			return
		}
		claimed = true
		clearGate(&runCompletion{
			id:                  runID,
			itemID:              itemID,
			step:                ActionJudge,
			outcome:             laneOutcome{err: err},
			fromGateCoordinator: true,
		})
		return
	}
	if !claim.claimed {
		return
	}
	claimed = true

	timing := &PassTiming{TickID: claim.tickID, AtMS: at.UnixMilli(), GateBudgetMS: l.gateBudget.Milliseconds()}
	preSpans := []handoffSpan{
		newHandoffSpan("restart_lock_wait", claim.lockStart, claim.lockEnd),
		newHandoffSpan("claim_candidate_gate", claim.claimStart, claim.claimEnd),
	}
	comp := l.executeGateCandidate(withPreHandoffSpans(ctx, handoffStart, preSpans), claim.decision, claim.work, timing)
	timing.Applied = 1
	timing.DecisionCounts = map[string]int{ActionJudge: 1}
	timing.EndMS = l.cfg.Now().UnixMilli()
	comp.fromGateCoordinator = true
	clearGate(&comp)
}

func (l *Loop) executeGateCandidate(ctx context.Context, d Decision, work *pendingWork, timing *PassTiming) runCompletion {
	local := &LoopResult{}
	completion := runCompletion{id: d.RunRequest.RunID, itemID: d.ItemID, step: ActionJudge, result: local, timing: timing}
	ctx, recordTiming := l.timeHandoff(ctx, work.Decision, "gate")
	defer recordTiming()

	endProc := timeHandoffPhase(ctx, "check_surviving_processes")
	survivingOut, survivingHeld := l.checkSurvivingRunProcesses(ctx, d.ItemID, d.LaneID, examinationRunIDs(work)...)
	endProc()
	if survivingHeld {
		completion.outcome = survivingOut
		completion.laneRefusal = survivingOut.laneRefusal
	} else {
		completion.outcome = l.runCandidateGateOnly(ctx, work, local, timing)
	}
	completion.outcome = retainedOutcome(completion.outcome)
	if completion.outcome.stop == "" && completion.outcome.err != nil {
		endHold := timeHandoffPhase(ctx, "hold_examination_failure")
		completion.outcome.err = l.holdExaminationFailure(ctx, d, work, completion.step, completion.outcome.err)
		endHold()
		completion.outcome = retainedOutcome(completion.outcome)
		if completion.outcome.stop == "" && completion.outcome.err == nil && !l.keepsDetachedGateOnCancel() && work != nil && work.Candidate != nil {
			cp := *work
			relCand := *work.Candidate
			if relCand.WorkerHeadSHA != "" && relCand.RetirementTreeSHA != "" {
				relCand.HeadSHA = relCand.WorkerHeadSHA
			}
			cp.Candidate = &relCand
			endRelease := timeHandoffPhase(ctx, "release_candidate")
			if _, relErr := l.releaseCandidate(ctx, &cp, "", true); relErr != nil {
				completion.outcome.err = relErr
			}
			endRelease()
		}
	}
	if completion.outcome.stop != stopLaneRetained && !l.isRestartReplaced() {
		endRel := timeHandoffPhase(ctx, "release_examination")
		if err := l.releaseExamination(context.WithoutCancel(ctx), d); err != nil && completion.outcome.err == nil {
			completion.outcome.err = err
		}
		endRel()
	}
	completion.detail = local.Detail
	return completion
}

// runCandidateGateOnly executes Step 4 (gate) for a claimed candidate. When the
// gate passes and records candidateGatedKind, it hands off to Step 5 (land)
// without abandoning the lane or marking the work examined.
func (l *Loop) runCandidateGateOnly(ctx context.Context, work *pendingWork, local *LoopResult, timing *PassTiming) laneOutcome {
	c := *work.Candidate
	if exhausted, err := l.gateNoVerdictExhausted(ctx, &c); err != nil {
		return laneOutcome{err: err}
	} else if exhausted {
		// A stale coordinator claim may already be queued when the second
		// no-verdict outcome releases this candidate. The release owns the lane;
		// do not run the gate or release the same lane a second time here.
		return laneOutcome{}
	}
	if err := l.attachWorkflowCandidateWriters(ctx, work.Decision, &c); err != nil {
		return laneOutcome{err: err}
	}
	c.TickID = timing.TickID
	c.ReplayRelease = &replayLaneRelease{
		Release: func(rctx context.Context, cur Candidate) (bool, error) {
			if IsTrunkFixer(cur.ItemID) {
				return false, nil
			}
			cp := *work
			cp.Candidate = &cur
			released, err := l.releaseCandidateForReplay(rctx, &cp)
			if released {
				work.LaneReleased = true
			}
			return released, err
		},
	}
	if IsTrunkFixer(c.ItemID) {
		if resolved, err := l.resolveKeptProvedFixer(ctx, c.ItemID); err != nil {
			return laneOutcome{err: err}
		} else if resolved {
			stop := l.abandon(ctx, c.LaneID, c.RunID, c.HeadSHA, "resolved elsewhere: rerun passed")
			if stop == "" {
				err = l.markExamined(ctx, work.Decision)
			}
			return laneOutcome{stop: stop, err: err}
		}
	}

	stop, gated, alreadyLanded, err := l.verifyOnly(ctx, &c, local, timing)
	if err == nil && stop == "" && c.TrunkAcquitted {
		err = errTrunkAcquittedHeld
	}
	if err == nil && stop == "" && gated {
		// Gate passed and candidateGatedKind is committed (publishing gate.passed).
		// Leave the candidate on its worktree for Step 5 (land coordinator).
		return laneOutcome{}
	}
	return l.finishCandidateOutcome(ctx, work, &c, stop, alreadyLanded, err)
}

// postGateReaderBackendShut names the closed review backend that refused a post-gate
// reader of the writer run, or "" when none of those backends is shut now.
func postGateReaderBackendShut(r *store.Reader, writerRunID, itemID string, policy *Policy, shut map[string]bool) (string, error) {
	rows, err := r.Query(`WITH readers AS (
  SELECT json_extract(payload,'$.seat') AS seat,
         json_extract(payload,'$.request.backend') AS backend,
         row_number() OVER (
           PARTITION BY json_extract(payload,'$.post_gate_reader')
           ORDER BY seq DESC
         ) AS newest
    FROM events
   WHERE kind=? AND json_valid(payload)
     AND json_extract(payload,'$.writer_run_id')=?
     AND json_extract(payload,'$.post_gate_reader') IS NOT NULL
 ) SELECT seat,backend FROM readers WHERE newest=1`, judgeRequestKind, writerRunID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var seat, backend sql.NullString
		if err := rows.Scan(&seat, &backend); err != nil {
			return "", err
		}
		resolved, _, ok := resolveStepBackend(policy, itemID, seat.String, backend.String, shut)
		if ok && shut[resolved] {
			return resolved, nil
		}
	}
	return "", rows.Err()
}

func candidateReviewBackendHold(r *store.Reader, work *pendingWork, judgeMode string, policy *Policy, shut map[string]bool) (string, string, bool, error) {
	if work == nil || work.Candidate == nil || work.Candidate.Evaluator != nil || policy == nil {
		return "", "", false, nil
	}
	c := work.Candidate
	itemID := work.Decision.ItemID
	// A post-gate reader refused by a closed window holds an unreviewed candidate
	// until it reopens. Gated candidates have already finished that review.
	if !work.Gated {
		shutReader, err := postGateReaderBackendShut(r, c.RunID, itemID, policy, shut)
		if err != nil {
			return "", "", false, err
		}
		if shutReader != "" {
			return ReasonBackendWindow, shutReader, true, nil
		}
	}
	if c.Judge != nil {
		workerHead := c.HeadSHA
		if c.WorkerHeadSHA != "" {
			workerHead = c.WorkerHeadSHA
		}
		rebasedNeedsJudge := c.RebasedFromHead != "" && c.Judge.Options.ItemID == itemID && c.Judge.Options.Head == c.RebasedFromHead && c.Judge.Options.Head != workerHead && (len(c.Judge.Raw) == 0 || c.Judge.JudgedBase == "")
		if len(c.Judge.Raw) > 0 && !rebasedNeedsJudge {
			return "", "", false, nil
		}
		var hasTerminal bool
		if len(c.Judge.Raw) == 0 {
			rec, err := activeJudgeTerminalRecord(r, c.Judge.Request.RunID)
			if err != nil {
				return "", "", false, err
			}
			hasTerminal = rec != nil
		}
		if !rebasedNeedsJudge && !hasTerminal {
			return "", "", false, nil
		}
		blocked := c.Judge.Request.Backend
		open := blocked != "" && !shut[blocked]
		if blocked != "" {
			target, move, hasBackend := resolveStepBackend(policy, itemID, "review", blocked, shut)
			if !hasBackend {
				return backendMissingReason("review", blocked), blocked, true, nil
			}
			if move != nil {
				blocked, open = target, policy.SeatMayStart("", "review", target, shut)
			}
		}
		if !open {
			return ReasonBackendWindow, blocked, true, nil
		}
		return "", "", false, nil
	}
	if judgeMode != "agent" {
		return "", "", false, nil
	}
	seat := policy.SeatList("review")
	if len(seat) == 0 {
		return "", "", false, nil
	}
	blocked := seat[0]
	open := policy.SeatMayStart("", "review", blocked, shut)
	if len(policy.SeatShares["review"]) > 0 {
		saved, err := waitingSeatBackend(r, judgeRunID(c.RunID), "review", seat)
		if err != nil {
			return "", "", false, err
		}
		if saved != "" {
			blocked, open = saved, !shut[saved]
		}
	}
	var recorded string
	err := r.QueryRow(`SELECT json_extract(payload,'$.request.backend') FROM events
		WHERE object_type='run' AND object_id=? AND kind=? ORDER BY seq DESC LIMIT 1`,
		judgeRunID(c.RunID), judgeRequestKind).Scan(&recorded)
	if err != nil && err != sql.ErrNoRows {
		return "", "", false, err
	}
	if recorded != "" {
		blocked, open = recorded, !shut[recorded]
	}
	failure, err := readRecordedInfrastructureFailure(r, itemID, "$.node", "review:judge")
	if err != nil {
		return "", "", false, err
	}
	if stem, _, _ := splitRunID(failure.RunID); stem == judgeRunID(c.RunID) {
		blocked, open = failure.Backend, !shut[failure.Backend]
	}
	if blocked != "" {
		target, move, hasBackend := resolveStepBackend(policy, itemID, "review", blocked, shut)
		if !hasBackend {
			return backendMissingReason("review", blocked), blocked, true, nil
		}
		if move != nil {
			blocked, open = target, policy.SeatMayStart("", "review", target, shut)
		}
	}
	if !open {
		return ReasonBackendWindow, blocked, true, nil
	}
	return "", "", false, nil
}
