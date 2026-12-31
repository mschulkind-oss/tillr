package drain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/candland"
	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-drain/internal/diffreview"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-drain/internal/joinmerge"
	"github.com/mschulkind-oss/tillr-drain/internal/lanelease"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/postgatereview"
	"github.com/mschulkind-oss/tillr-drain/internal/reviewcheck"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// A handed-off judge may outlive the supervisor and mutate its checkout before
// terminating. Recover that run before generic worker-head or retirement guards.
// A completed checked receipt instead follows the ordinary prepared-head guards.
func (l *Loop) recoverJudgeHandoff(ctx context.Context, c Candidate, result *LoopResult) (Candidate, bool, error) {
	raw, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, c.RunID), judgeReceiptFile))
	if os.IsNotExist(err) {
		return c, true, nil
	}
	if err != nil {
		return c, false, err
	}
	var receipt JudgeReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return c, false, err
	}
	if len(receipt.Raw) != 0 {
		return c, true, nil
	}
	return l.judgeCandidate(ctx, c, result)
}

// checkJudgeForLanding also covers gated work resumed across the migration.
// Adopt legacy receipts in place, validating their saved verdict bytes without
// rerunning the evaluator or the gate.
func (l *Loop) checkJudgeForLanding(ctx context.Context, c Candidate) (*JudgeReceipt, error) {
	receipt := *c.Judge
	if receipt.Legacy && receipt.Options.At.IsZero() {
		receipt.Options.At = l.cfg.Now()
	}
	head := c.HeadSHA
	if c.WorkerHeadSHA != "" {
		head = c.WorkerHeadSHA
	}
	if receipt.Options.ItemID != c.ItemID {
		return nil, item.Rejectionf("evaluator-candidate", c.ItemID, "saved judgment belongs to a different candidate")
	}
	repo := l.cfg.Root
	if repo == "" {
		repo = c.Worktree
	}
	if receipt.Options.Head == head {
		treeRepo := c.Worktree
		if treeRepo == "" {
			treeRepo = repo
		}
		tree, err := l.revParse(ctx, treeRepo, head+"^{tree}")
		if err != nil {
			return nil, err
		}
		if receipt.Options.Tree != tree {
			return nil, item.Rejectionf("evaluator-candidate", c.ItemID, "saved judgment belongs to a different candidate")
		}
	} else {
		if c.RebasedFromHead == "" || c.RebasedFromHead != receipt.Options.Head {
			return nil, item.Rejectionf("evaluator-candidate", c.ItemID, "saved judgment belongs to a different candidate")
		}
		preserves, err := checkCarriedJudgePreservesTree(ctx, repo, c.Judge, c.BaseSHA, head)
		if err != nil {
			return nil, err
		}
		if !preserves {
			return nil, item.Rejectionf("evaluator-candidate", c.ItemID, "saved judgment belongs to a different candidate")
		}
		h0Tree, err := l.revParse(ctx, repo, receipt.Options.Head+"^{tree}")
		if err != nil {
			return nil, err
		}
		if receipt.Options.Tree != h0Tree {
			return nil, item.Rejectionf("evaluator-candidate", c.ItemID, "saved judgment belongs to a different candidate")
		}
	}
	err := l.readStore(ctx, func(r *store.Reader) error {
		if receipt.Options.EvaluatorBinding == (item.EvaluatorBinding{}) {
			if err := bindSavedJudge(ctx, r, repo, c, c.Judge, &receipt.Options); err != nil {
				return err
			}
		} else {
			binding, err := item.ReadEvaluatorBinding(r, c.ItemID)
			if err == nil && binding != receipt.Options.EvaluatorBinding {
				return item.Rejectionf("evaluator-binding", c.ItemID, "saved judgment does not match workflow %q evaluator %q", binding.Workflow, binding.EvaluatorNode)
			}
			if err != nil {
				return err
			}
			latest, err := item.LatestAmendmentID(r, c.ItemID)
			if err != nil {
				return err
			}
			if receipt.Options.AmendmentID != latest {
				return item.Rejectionf("amendment-stale", c.ItemID, "saved judgment was judged under amendment %q, but latest is %q", receipt.Options.AmendmentID, latest)
			}
			currentRev, err := item.CurrentEditRevision(r, c.ItemID)
			if err != nil {
				return err
			}
			if receipt.Options.EditRevision != currentRev {
				return item.Rejectionf("edit-stale", c.ItemID, "saved judgment was judged under edit_revision %d, but current is %d", receipt.Options.EditRevision, currentRev)
			}
		}
		checked, err := item.CheckJudge(ctx, r, receipt.Raw, receipt.Options)
		if err != nil {
			return err
		}
		if checked.Outcome != "pass" {
			return item.Rejectionf("evaluator-outcome", c.ItemID, "saved judgment did not pass")
		}
		return nil
	})
	return &receipt, err
}

// The successful landing's exact commit is retained before retirement intake.
// Recovery settles that publication only; it never judges, gates or lands again.
func (l *Loop) recoverJudgePublication(ctx context.Context, c Candidate, result *LoopResult) (bool, error) {
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	var raw []byte
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, judgeLandedKind, c.RunID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&raw)
		}
		return rows.Err()
	})
	db.Close()
	if err != nil || raw == nil {
		return false, err
	}
	var published Candidate
	if err := json.Unmarshal(raw, &published); err != nil {
		return true, err
	}
	if published.ItemID != c.ItemID || published.Judge == nil || published.Judge.Options.Landed == "" {
		return true, Internalf("invalid saved judge publication for %s", c.RunID)
	}
	if err := l.recordLandedJudge(ctx, published); err != nil {
		return true, err
	}
	l.mu.Lock()
	result.Landed++
	l.mu.Unlock()
	if err := l.bumpLandings(ctx); err != nil {
		l.reportf("loop: settled landed %s but could not record the landing count: %v\n", c.ItemID, err)
	}
	l.syncPostLanding(ctx, published, published.Judge.Options.Landed, result)
	return true, nil
}

type landClaim struct {
	decision   Decision
	work       *pendingWork
	tickID     string
	claimed    bool
	lockStart  time.Time
	lockEnd    time.Time
	claimStart time.Time
	claimEnd   time.Time
}

func isCandidateLandEligible(work *pendingWork, runID string) bool {
	return gateland.LandEligible(pendingEligibility(work), runID)
}

func (l *Loop) signalLandWake() {
	l.mu.Lock()
	ch := l.gateLand.Land.Wake
	l.mu.Unlock()
	gateland.SignalWake(ch)
}

func (l *Loop) isLandCoordinatorActive() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.gateLand.Land.Active
}

// startLandCoordinator runs Step 5 (FIFO landing via tillr-land) outside the
// scheduling pass, woken by gate.passed / trunk.moved / proof.green / resync
// relay notifications and reconciled on StorePollInterval (15s default) when
// notifications are absent or disabled.
func (l *Loop) startLandCoordinator(ctx context.Context, result *LoopResult) func() {
	coordCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.mu.Lock()
	l.gateLand.Land.Ensure()
	l.gateLand.Land.Active = true
	l.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.gateLand.Land.Active = false
			l.mu.Unlock()
		}()
		wait := l.cfg.StorePollInterval
		if wait <= 0 {
			wait = DefaultFallbackPollInterval
		}
		var empty bgactors.LandingSweepMark
		gateland.RunLoopWithSource(
			coordCtx,
			wait,
			l.coordinatorFallbackTimer(l.gateLand.Land.Timer),
			func() <-chan struct{} {
				l.mu.Lock()
				ch := l.gateLand.Land.Wake
				l.mu.Unlock()
				return ch
			},
			func(fromFallback bool) {
				mark, _ := l.landingSweepInputs(coordCtx, bgactors.LandingSweepMark{})
				if blockers, settled := l.scanAndLand(coordCtx, result); settled {
					mark.Blockers = blockers
					empty = mark
				} else {
					empty = bgactors.LandingSweepMark{}
				}
			},
			func(fromFallback bool) bool {
				if !empty.Valid {
					return true
				}
				mark, unchanged := l.landingSweepInputs(coordCtx, empty)
				if !unchanged {
					return true
				}
				for _, unblocked := range empty.Blockers {
					if unblocked(coordCtx) {
						return true
					}
				}
				empty.Seq = mark.Seq
				return false
			},
		)
	}()

	return func() {
		cancel()
		<-done
	}
}

func landingSweepAdvisory(kind, objectType string) bool {
	if isActionableFrontierAdvisory(kind, objectType) || isBackendQuotaUpdate(kind, objectType) ||
		telemetrydb.IsTier2Kind(kind) || strings.HasPrefix(kind, "watch.alert.") {
		return true
	}
	switch kind {
	case "perf.pressure.breach", "drain.heartbeat", "run.heartbeat", policy.BackendProbeKind, policy.BackendOutcomeKind,
		policy.BackendQuotaRefusedKind, policy.BackendQuotaReopenedKind, "backend.changed", "backend.outcome",
		"drain.ci-probe-ok", "drain.ci-probe-error", "drain.live-env-ok", "drain.live-env-error":
		return true
	}
	return false
}

// landingSweepInputs checks only events appended since the last empty scan (or
// unchanged wake). Gate state is event-backed: telemetry and quota probes cannot
// create a gated candidate. A ref move always invalidates the empty mark.
func (l *Loop) landingSweepInputs(ctx context.Context, prev bgactors.LandingSweepMark) (bgactors.LandingSweepMark, bool) {
	trunk, green, ok := l.readLiveIdleRefs(ctx)
	mark := bgactors.LandingSweepMark{Trunk: trunk, Green: green}
	if !ok || l.cfg.Store == "" {
		return mark, false
	}
	unchanged := false
	err := l.readStore(ctx, func(r *store.Reader) error {
		head, err := r.EventHeadSeq()
		if err != nil {
			return err
		}
		mark.Seq = head
		// The trunk-history observer can update lost_tip without appending an event.
		history, err := readTrunkHistory(r)
		if err != nil {
			return err
		}
		mark.LostTrunk = history.Lost
		if !prev.Valid || prev.Trunk != trunk || prev.Green != green || prev.LostTrunk != mark.LostTrunk || head < prev.Seq {
			return nil
		}
		if head > prev.Seq {
			rows, err := r.Query(`SELECT kind, COALESCE(object_type,'') FROM events WHERE seq > ? ORDER BY seq`, prev.Seq)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var kind, objectType string
				if err := rows.Scan(&kind, &objectType); err != nil {
					return err
				}
				if !landingSweepAdvisory(kind, objectType) {
					return nil
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		unchanged = true
		return nil
	})
	mark.Valid = err == nil
	return mark, mark.Valid && unchanged
}

// scanAndLand drains all currently landable candidates serially in FIFO order
// on the single landing coordinator goroutine (Section 5.6). A successful empty
// scan returns true and the temporary blockers to recheck before rescanning.
func (l *Loop) scanAndLand(ctx context.Context, result *LoopResult) ([]func(context.Context) bool, bool) {
	if ctx.Err() != nil || l.nonLanding || l.ownerMigrationItem != "" {
		return nil, false
	}
	if stopped, err := l.stopRequested(ctx); stopped || err != nil {
		return nil, false
	}
	for ctx.Err() == nil {
		l.actors.LandingScans.Add(1)
		candidates, err := l.findLandableCandidates(ctx)
		if err != nil || len(candidates.found) == 0 {
			return candidates.blockers, err == nil
		}
		progressed := false
		for _, c := range candidates.found {
			if ctx.Err() != nil {
				return nil, false
			}
			if stopped, err := l.stopRequested(ctx); stopped || err != nil {
				return nil, false
			}
			l.mu.Lock()
			if ctx.Err() != nil {
				l.mu.Unlock()
				return nil, false
			}
			if l.active[c.RunID] || l.activeBrackets[c.RunID] || l.examiningRuns[c.RunID] || l.gateLand.HasRun(c.RunID) {
				l.mu.Unlock()
				continue
			}
			l.gateLand.Land.MarkStart(c.ItemID, c.RunID)
			l.examinations.Add(1)
			l.mu.Unlock()

			if l.runCoordinatedLand(ctx, c.ItemID, c.RunID, result) {
				progressed = true
			}
		}
		if !progressed {
			return nil, false
		}
	}
	return nil, false
}

type landableCandidates struct {
	found    []gateland.LandCandidate
	pending  bool
	blockers []func(context.Context) bool
}

func (l *Loop) findLandableCandidates(ctx context.Context) (landableCandidates, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return landableCandidates{}, err
	}
	defer s.Close()

	var result landableCandidates
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		for _, work := range works {
			if work.Gated && !work.Done {
				result.pending = true
				break
			}
		}
		if !result.pending {
			return nil
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		trunkHist, err := readTrunkHistory(r)
		if err != nil {
			return err
		}
		if trunkHist.Lost != "" {
			return nil
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return readFailure(err)
		}
		states, err := gateland.ReadItemStates(r)
		if err != nil {
			return err
		}
		gatedSeqs, err := gateland.ReadGatedSeqs(r, candidateGatedKind)
		if err != nil {
			return err
		}

		l.mu.Lock()
		busy := l.busyRunIDsLocked()
		l.mu.Unlock()
		for itemID, work := range works {
			if !isCandidateLandEligible(work, "") {
				continue
			}
			runID := work.Decision.RunRequest.RunID
			if _, faulted := faults[itemID]; faulted {
				continue
			}
			_, kind, err := readItemStateAndKind(r, itemID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if !pendingWorkStateEligible(declared.Parsed, work, states[itemID], kind) {
				continue
			}
			// In-memory work and uncommitted owner edits can disappear without an event.
			if busy[runID] {
				result.blockers = append(result.blockers, func(context.Context) bool {
					l.mu.Lock()
					defer l.mu.Unlock()
					return !l.active[runID] && !l.activeBrackets[runID] && !l.examiningRuns[runID] && !l.gateLand.HasRun(runID)
				})
				continue
			}
			if hold := work.DirtyHold; hold != nil {
				paths, err := hold.Paths(ctx)
				if err != nil {
					return err
				}
				if len(paths) > 0 {
					result.blockers = append(result.blockers, func(ctx context.Context) bool {
						paths, err := hold.Paths(ctx)
						return err != nil || len(paths) == 0
					})
					continue
				}
			}
			result.found = append(result.found, gateland.LandCandidate{
				ItemID:   itemID,
				RunID:    runID,
				GatedSeq: gatedSeqs[runID],
			})
		}
		return nil
	})
	if err != nil {
		return landableCandidates{}, err
	}
	gateland.SortLandCandidates(result.found)
	return result, nil
}

// claimCandidateLand claims exclusive landing ownership of (itemID, runID) by a
// direct per-item compare-and-set in one WriteTx, without calling planDefinition.
func (l *Loop) claimCandidateLand(ctx context.Context, itemID, runID string, at time.Time) (landClaim, error) {
	var out landClaim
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
	// The store opens, the pre-claim read, and the dirty-path inspection all run before the
	// barrier. The claim WriteTx below re-checks eligibility under restartMechanical (D-SN2).
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return out, err
	}
	defer s.Close()

	var preDirtyHold *dirtyHold
	var preEligible bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		work := works[itemID]
		if isCandidateLandEligible(work, runID) {
			preEligible = true
			preDirtyHold = work.DirtyHold
		}
		return nil
	}); err != nil {
		return out, err
	}
	if !preEligible {
		return out, nil
	}
	if preDirtyHold != nil {
		paths, err := preDirtyHold.Paths(ctx)
		if err != nil {
			return out, err
		}
		if len(paths) > 0 {
			return out, nil
		}
	}

	out.lockStart = time.Now()
	claimCtx, unlock, err := l.lockRestartMechanical(ctx)
	out.lockEnd = time.Now()
	if err != nil {
		return out, err
	}

	out.claimStart = time.Now()
	err = s.WriteTx(claimCtx, func(tx *store.Tx) error {
		r := tx.Reader()
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		work := works[itemID]
		if !isCandidateLandEligible(work, runID) {
			return nil
		}
		if work.DirtyHold != nil && preDirtyHold == nil {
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
		trunkHist, err := readTrunkHistory(r)
		if err != nil {
			return err
		}
		if trunkHist.Lost != "" {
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

func (l *Loop) runCoordinatedLand(ctx context.Context, itemID, runID string, _ *LoopResult) bool {
	defer l.examinations.Done()
	cleared := false
	// claimed is set only once this coordinator owns the candidate's land (or sends a
	// real error completion); an unclaimed exit must not bump the completion epoch.
	claimed := false
	clearLand := func(completion *runCompletion) {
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
			l.gateLand.Land.MarkDone(itemID, runID)
		} else {
			l.gateLand.Land.MarkUnclaimed(itemID, runID)
		}
		l.mu.Unlock()
	}
	defer clearLand(nil)

	handoffStart := time.Now()
	at := l.cfg.Now().UTC()
	claim, err := l.claimCandidateLand(ctx, itemID, runID, at)
	if err != nil {
		if errors.Is(err, errRestartPending) || ctx.Err() != nil {
			return false
		}
		claimed = true
		clearLand(&runCompletion{
			id:                  runID,
			itemID:              itemID,
			step:                ActionJudge,
			outcome:             laneOutcome{err: err},
			fromLandCoordinator: true,
		})
		return false
	}
	if !claim.claimed {
		return false
	}
	claimed = true

	timing := &PassTiming{TickID: claim.tickID, AtMS: at.UnixMilli(), GateBudgetMS: l.gateBudget.Milliseconds()}
	preSpans := []handoffSpan{
		newHandoffSpan("restart_lock_wait", claim.lockStart, claim.lockEnd),
		newHandoffSpan("claim_candidate_land", claim.claimStart, claim.claimEnd),
	}
	comp := l.executeLandCandidate(withPreHandoffSpans(ctx, handoffStart, preSpans), claim.decision, claim.work, timing)
	timing.Applied = 1
	timing.DecisionCounts = map[string]int{ActionJudge: 1}
	timing.EndMS = l.cfg.Now().UnixMilli()
	comp.fromLandCoordinator = true
	clearLand(&comp)
	return true
}

func (l *Loop) executeLandCandidate(ctx context.Context, d Decision, work *pendingWork, timing *PassTiming) runCompletion {
	local := &LoopResult{}
	completion := runCompletion{id: d.RunRequest.RunID, itemID: d.ItemID, step: ActionJudge, result: local, timing: timing}
	ctx, recordTiming := l.timeHandoff(ctx, work.Decision, "land")
	defer recordTiming()

	completion.outcome = l.runCandidateLandOnly(ctx, work, local, timing)
	completion.outcome = retainedOutcome(completion.outcome)
	if completion.outcome.stop == "" && completion.outcome.err != nil {
		endHold := timeHandoffPhase(ctx, "hold_examination_failure")
		completion.outcome.err = l.holdExaminationFailure(ctx, d, work, completion.step, completion.outcome.err)
		endHold()
		completion.outcome = retainedOutcome(completion.outcome)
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

// runCandidateLandOnly executes Step 5 (tillr-land) for a claimed gated candidate.
func (l *Loop) runCandidateLandOnly(ctx context.Context, work *pendingWork, local *LoopResult, timing *PassTiming) laneOutcome {
	c := *work.Candidate
	if err := l.attachWorkflowCandidateWriters(ctx, work.Decision, &c); err != nil {
		return laneOutcome{err: err}
	}
	c.TickID = timing.TickID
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
	stop, landed, err := l.landCandidate(ctx, c, local, timing)
	return l.finishCandidateOutcome(ctx, work, &c, stop, landed, err)
}

// Post-gate review (docs/design/tillr-review-rules.md, Section 7): after a passed gate the
// loop classifies the gated candidate, runs the triggered compliance and review readers
// concurrently as read-only sessions against its head, and routes their verdicts. The
// readers write nothing to the store; every review event below is the loop's.
const (
	postGateRouteKind = "review.post_gate.route"
	// postGateVerdictToken stands for the verdict path in a reader's brief until its
	// session, whose run id names the output directory, is staged.
	postGateVerdictToken = "@POST_GATE_VERDICT_PATH@"
	postGateVerdictFile  = "verdict.json"
	postGateOwnerWaiter  = "owner"
	postGateRepairOrder  = "repair the designer's objections below first, then the worker's"
)

var postGateEventKinds = []string{
	postGateRouteKind,
	postgatereview.EventVerdict, postgatereview.EventTainted, postgatereview.EventMalformed,
	postgatereview.EventRetry, postgatereview.EventUnreadable,
}

// postGateRoute is the payload of postGateRouteKind: one routing decision for one head.
type postGateRoute struct {
	ItemID         string            `json:"item_id"`
	RunID          string            `json:"run_id"`
	HeadSHA        string            `json:"head_sha"`
	Stage          string            `json:"stage"`
	Action         string            `json:"action"`
	Skipped        string            `json:"skipped,omitempty"`
	Readers        []string          `json:"readers,omitempty"`
	ReaderPasses   map[string]string `json:"reader_passes,omitempty"`
	Reused         []string          `json:"reused,omitempty"`
	Keys           []string          `json:"keys,omitempty"`
	Repeats        []string          `json:"repeats,omitempty"`
	Turns          []string          `json:"turns,omitempty"`
	Objection      string            `json:"objection,omitempty"`
	WriterResponse string            `json:"writer_response,omitempty"`
	Unreadable     []string          `json:"unreadable,omitempty"`
	Advisory       []string          `json:"advisory,omitempty"`
}

// postGateStage names the commit point a gated candidate stands at. Early design landing
// (docs/design/tillr-early-design-landing.md) has no cut node in the drain yet, so a design
// item's own landing is the designer's cut; every other landing is an item's final merge.
func postGateStage(c Candidate) string {
	res, err := candland.Step(context.Background(), candland.StateCandidateReady, candland.EventRoutePostGate, candland.RoutePostGateInput{
		LandingKind:  c.LandingKind,
		IsDesignItem: isDesignItemWithSource(c.Kind, c.IntakeSource, c.ItemID),
	}, candland.DefaultHandlers{})
	if err == nil {
		if out, ok := res.Output.(candland.RoutePostGateOutput); ok && out.Stage == "early_cut" {
			return reviewrules.StageEarlyCut
		}
	}
	return reviewrules.StageFinalMerge
}

// postGateReviewEnabled: a reader needs a seat to run on. Without an injected launcher the
// review runs only when the backend policy names the compliance seat. The git-lean charter
// omits the post-gate loop, so its store never runs readers.
func (l *Loop) postGateReviewEnabled(ctx context.Context) (bool, error) {
	if l.nonLanding {
		return false, nil
	}
	pol := l.currentPolicy()
	if l.cfg.PostGateReaders == nil && (pol == nil || len(pol.SeatList(reviewcheck.ReaderCompliance)) == 0) {
		return false, nil
	}
	lean, err := l.storeCharterIs(ctx, definition.GitLeanName)
	if err != nil {
		return false, err
	}
	return !lean, nil
}

// storeCharterIs reports whether the store's recorded definition has the named charter.
func (l *Loop) storeCharterIs(ctx context.Context, name string) (bool, error) {
	var recorded definition.Record
	err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		recorded, err = definition.ForReader(r)
		return err
	})
	if err != nil {
		return false, err
	}
	return recorded.Name == name, nil
}

// reviewRules answers the layered rulebooks and the [review] scope, loading the rulebooks
// from the trunk checkout on first use.
func (l *Loop) reviewRules() ([]reviewrules.Rulebook, settings.Review, error) {
	l.settingsMu.RLock()
	books, loaded, running := l.cfg.reviewBooks, l.cfg.reviewBooksLoaded, l.cfg.PostLanding
	l.settingsMu.RUnlock()
	if loaded {
		return books, running.Review, nil
	}
	books, err := reviewrules.LoadLayered(l.cfg.Root, running.ComplianceRulebookDir())
	if err != nil {
		return nil, running.Review, err
	}
	l.settingsMu.Lock()
	l.cfg.reviewBooks, l.cfg.reviewBooksLoaded = books, true
	l.settingsMu.Unlock()
	return books, running.Review, nil
}

// postGateReview runs the post-gate readers on a gated candidate and answers whether it
// advances to landing. Every other outcome has already been recorded when it returns false:
// a returned repair turn, an owner stop, or an unreadable hold.
func (l *Loop) postGateReview(ctx context.Context, c Candidate, result *LoopResult) (bool, error) {
	if c.Worktree == "" || c.HeadSHA == "" || c.BaseSHA == "" {
		return true, nil
	}
	enabled, err := l.postGateReviewEnabled(ctx)
	if err != nil {
		return false, err
	}
	if !enabled {
		return true, nil
	}
	// A lane released to waiting work during trunk replay no longer holds the candidate's
	// checkout to read.
	if c.LaneReleasedForReplay() {
		l.reportf("loop: post-gate review of %s skipped: its lane was released during trunk replay\n", c.ItemID)
		return true, nil
	}
	if handled, err := l.refuseOutOfFenceCandidate(ctx, c, result); handled || err != nil {
		return false, err
	}
	if handled, err := l.refuseEmptyCandidateDiff(ctx, c, result); handled || err != nil {
		return false, err
	}
	group := judgeRunID(c.RunID + "-pgr-" + shortSHA(c.HeadSHA))
	prior, priorPasses, advanced, err := l.postGateHistory(ctx, c)
	if err != nil {
		return false, err
	}
	if advanced {
		return true, nil
	}
	stage := postGateStage(c)
	books, scope, err := l.reviewRules()
	if err != nil {
		return false, l.holdJudge(ctx, c, group, ReasonJudgeUnreadable, "compliance rulebooks unreadable: "+err.Error(), result)
	}
	cand, err := l.postGateCandidate(ctx, c, stage)
	if err != nil {
		return false, err
	}
	cls := postgatereview.Classify(books, scope, cand)
	route := postGateRoute{ItemID: c.ItemID, RunID: c.RunID, HeadSHA: c.HeadSHA, Stage: stage, Skipped: cls.Skipped}
	if !postgatereview.NeedsReaders(cls) {
		route.Action = postgatereview.ActionAdvance
		if err := l.recordPostGate(ctx, c, route, nil); err != nil {
			return false, err
		}
		if c.BlockConflict == nil || !internalplanner.IsPostGateConflict(*c.BlockConflict) {
			if err := l.clearSupersededPostGateConflict(ctx, c.ItemID, c.RunID, c.HeadSHA, "cleared by clean post-gate review"); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	readers, err := l.postGateReaders(ctx, c, cls, cand)
	if err != nil {
		return false, err
	}
	if c.Judge != nil {
		landedTree, err := l.revParse(ctx, c.Worktree, c.HeadSHA+"^{tree}")
		if err != nil {
			return false, err
		}
		readers = skipJudgedLandingReader(readers, c.Judge, landedTree)
	}
	for _, r := range readers {
		route.Readers = append(route.Readers, r.Name)
	}
	pendingReaders, reused := reusablePostGateReaders(readers, priorPasses)
	for _, name := range reused {
		route.Reused = append(route.Reused, name)
	}
	var restartMu sync.Mutex
	var restart error
	var readerRunIDs sync.Map
	readerKey := func(s postgatereview.Session) string {
		return fmt.Sprintf("%s#%d", s.Reader, s.Attempt)
	}
	hooks := postgatereview.Hooks{
		Acquire: func(rctx context.Context, s postgatereview.Session) (func(), error) {
			var backend string
			if pol := l.currentPolicy(); pol != nil {
				if backends := pol.SeatList(s.Seat); len(backends) > 0 {
					backend = backends[0]
				}
			}
			slug := postGateSlug(s.Reader)
			runID := fmt.Sprintf("pgr:%s:%s:%d", c.RunID, slug, s.Attempt)
			if l.cfg.PostGateReaders == nil && l.cfg.Store != "" {
				if allocated, err := l.nextUnusedJudgeRunID(rctx, judgeRunID(c.RunID+"-pgr-"+slug), "fresh"); err == nil {
					runID = allocated
					readerRunIDs.Store(readerKey(s), runID)
				}
			}
			release, err := l.waitAcquireAdHocCapSlot(rctx, runID, c.LaneID, c.ItemID, backend, s.Seat, "post-gate-review", "")
			if err != nil && (errors.Is(err, errRestartPending) || ctx.Err() != nil) {
				restartMu.Lock()
				restart = err
				restartMu.Unlock()
			}
			return release, err
		},
		Run: func(rctx context.Context, s postgatereview.Session) ([]byte, error) {
			var preRunID string
			if v, ok := readerRunIDs.LoadAndDelete(readerKey(s)); ok {
				preRunID, _ = v.(string)
			}
			raw, err := l.runPostGateReader(rctx, c, group, s, preRunID)
			var quotaErr *postGateQuotaError
			if errors.As(err, &quotaErr) {
				// A quota refusal is not an unreadable verdict: it halts the round rather
				// than retrying or charging a review attempt.
				return nil, &postgatereview.Halt{Err: quotaErr}
			}
			if err != nil && (errors.Is(err, errRestartPending) || ctx.Err() != nil) {
				restartMu.Lock()
				restart = err
				restartMu.Unlock()
			}
			return raw, err
		},
		Probe: func(rctx context.Context, _ string) (postgatereview.WorktreeState, error) {
			return l.probeLaneWorktree(rctx, c.Worktree)
		},
		Restore: func(rctx context.Context, _, head string) error {
			return l.restoreLaneWorktree(rctx, c, group, head)
		},
	}
	handedOff, err := l.handoffPostGateLaneLease(ctx, c, group)
	if err != nil {
		return false, err
	}
	res, err := postgatereview.RunReaders(ctx, c.HeadSHA, pendingReaders, hooks)
	if handedOff {
		if restoreErr := l.restorePostGateLaneLease(context.WithoutCancel(ctx), c, group); restoreErr != nil {
			return false, errors.Join(err, restoreErr)
		}
	}
	if restart != nil {
		return false, errors.Join(restart, err)
	}
	// The candidate stays pending and its lane berth is released; the pass holds it on
	// backend-window until the refused review backend reopens.
	var quotaErr *postGateQuotaError
	if errors.As(err, &quotaErr) {
		return false, fmt.Errorf("%w: %s", errPostGateBackendHeld, quotaErr.Error())
	}
	if err != nil {
		return false, err
	}
	res.Verdicts = mergePostGateVerdicts(readers, reused, res.Verdicts)
	route.ReaderPasses = postGateReaderPasses(readers, res.Verdicts)
	var writerResponse string
	if len(prior) > 0 {
		writerResponse, _ = l.git(ctx, c.Worktree, "log", "-1", "--format=%B", c.HeadSHA)
		writerResponse = strings.TrimSpace(writerResponse)
	}
	landedDocs := map[string]bool{}
	for _, f := range cand.Files {
		if !f.Deleted && f.Before != "" {
			landedDocs[path.Clean(f.Path)] = true
		}
	}
	decided := postgatereview.DecideWithOptions(res, prior, writerResponse, postgatereview.DecideOptions{
		IsBuildPhase: !isDesignItemWithSource(c.Kind, c.IntakeSource, c.ItemID) && stage != reviewrules.StageEarlyCut,
		LandedDocs:   landedDocs,
	})
	route.Action, route.Keys, route.Repeats, route.Turns = decided.Action, decided.Keys, decided.Repeats, decided.Turns
	route.Advisory = decided.Advisory
	if decided.Action == postgatereview.ActionReturn && postGateDesignerStaged(c, decided) {
		route.Keys = decided.DesignerKeys
	}
	route.Objection, route.WriterResponse, route.Unreadable = decided.Objection, decided.WriterResponse, decided.Unreadable
	if err := l.recordPostGate(ctx, c, route, res.Events); err != nil {
		return false, err
	}
	if len(decided.Advisory) > 0 {
		l.reportf("loop: %s post-gate prose-only compliance objections downgraded to advisory (%d)\n", c.ItemID, len(decided.Advisory))
	}
	switch decided.Action {
	case postgatereview.ActionAdvance:
		if c.BlockConflict == nil || !internalplanner.IsPostGateConflict(*c.BlockConflict) {
			if err := l.clearSupersededPostGateConflict(ctx, c.ItemID, c.RunID, c.HeadSHA, "cleared by clean post-gate review"); err != nil {
				return false, err
			}
		}
		return true, nil
	case postgatereview.ActionUnreadable:
		detail := "post-gate reader unreadable after a retry in a fresh session: " + strings.Join(decided.Unreadable, ", ")
		return false, l.holdJudge(ctx, c, group, ReasonJudgeUnreadable, detail, result)
	case postgatereview.ActionOwnerStop:
		return false, l.stopPostGateForOwner(ctx, c, group, decided, result)
	default:
		return false, l.returnPostGateObjections(ctx, c, decided, result)
	}
}

// skipJudgedLandingReader drops the landing reader when a completed judge pass already
// covers the exact landed tree: the judge answered the same whole-candidate question on that
// tree. Any other receipt, including none, leaves the readers unchanged.
func skipJudgedLandingReader(readers []postgatereview.Reader, receipt *JudgeReceipt, landedTree string) []postgatereview.Reader {
	if receipt == nil || len(receipt.Raw) == 0 || receipt.Options.Tree != landedTree {
		return readers
	}
	kept := make([]postgatereview.Reader, 0, len(readers))
	for _, r := range readers {
		if r.Name != "landing" {
			kept = append(kept, r)
		}
	}
	return kept
}

func reusablePostGateReaders(readers []postgatereview.Reader, priorPasses map[string]string) ([]postgatereview.Reader, []string) {
	var pending []postgatereview.Reader
	var reused []string
	for _, r := range readers {
		if r.InputKey != "" && priorPasses[r.Name] == r.InputKey {
			reused = append(reused, r.Name)
			continue
		}
		pending = append(pending, r)
	}
	return pending, reused
}

func mergePostGateVerdicts(readers []postgatereview.Reader, reused []string, actual []postgatereview.Verdict) []postgatereview.Verdict {
	byName := make(map[string]postgatereview.Verdict, len(actual)+len(reused))
	for _, v := range actual {
		byName[v.Reader] = v
	}
	for _, name := range reused {
		for _, r := range readers {
			if r.Name == name {
				byName[name] = postgatereview.Verdict{Reader: name, Seat: r.Seat, Pass: true}
				break
			}
		}
	}
	merged := make([]postgatereview.Verdict, 0, len(readers))
	for _, r := range readers {
		if v, ok := byName[r.Name]; ok {
			merged = append(merged, v)
		}
	}
	return merged
}

func postGateReaderPasses(readers []postgatereview.Reader, verdicts []postgatereview.Verdict) map[string]string {
	keys := make(map[string]string, len(readers))
	for _, r := range readers {
		keys[r.Name] = r.InputKey
	}
	passes := make(map[string]string)
	for _, v := range verdicts {
		if v.Pass && keys[v.Reader] != "" {
			passes[v.Reader] = keys[v.Reader]
		}
	}
	return passes
}

// postGateHistory answers the objection keys and still-current reader passes recorded for
// the item's earlier heads, plus whether this head already advanced. Only pass receipts
// with a matching reader-input fingerprint are reusable; old rows without fingerprints
// conservatively rerun.
func (l *Loop) postGateHistory(ctx context.Context, c Candidate) ([]string, map[string]string, bool, error) {
	var prior []string
	passes := map[string]string{}
	advanced := false
	err := l.readStore(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind=? AND object_type='item' AND object_id=? ORDER BY seq`, postGateRouteKind, c.ItemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p postGateRoute
			if json.Unmarshal(raw, &p) != nil {
				continue
			}
			if p.HeadSHA == c.HeadSHA {
				// A pass replayed on the same head compares with the writer's earlier
				// answers, never with its own recorded objection.
				advanced = advanced || p.Action == postgatereview.ActionAdvance
				continue
			}
			prior = append(prior, p.Keys...)
			for _, name := range p.Readers {
				delete(passes, name)
			}
			for name, key := range p.ReaderPasses {
				if key != "" {
					passes[name] = key
				}
			}
		}
		return rows.Err()
	})
	return prior, passes, advanced, err
}

// recordPostGate writes the readers' events and the routing decision in one transaction.
func (l *Loop) recordPostGate(ctx context.Context, c Candidate, route postGateRoute, events []postgatereview.Event) error {
	if l.cfg.Store == "" {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	itemID := c.ItemID
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, e := range events {
			body, err := json.Marshal(map[string]any{"item_id": c.ItemID, "run_id": c.RunID, "head_sha": c.HeadSHA, "reader": e.Reader, "attempt": e.Attempt, "detail": e.Detail})
			if err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{Kind: e.Kind, ObjectType: "item", ObjectID: &itemID, Payload: body, At: at}); err != nil {
				return err
			}
		}
		body, err := json.Marshal(route)
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: postGateRouteKind, ObjectType: "item", ObjectID: &itemID, Payload: body, At: at})
		return err
	})
}

// postGateCandidate reads the gated range base..head into a classification input.
func (l *Loop) postGateCandidate(ctx context.Context, c Candidate, stage string) (reviewrules.Candidate, error) {
	out := reviewrules.Candidate{Stage: stage, HeadSHA: c.HeadSHA, Revert: IsRevertItem(c.ItemID)}
	raw, err := l.git(ctx, c.Worktree, "diff", "--no-renames", "--name-status", "-z", c.BaseSHA, c.HeadSHA, "--")
	if err != nil {
		return out, err
	}
	fields := strings.Split(strings.TrimRight(raw, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		status, p := fields[i], fields[i+1]
		f := reviewrules.FileChange{Path: p, Deleted: strings.HasPrefix(status, "D")}
		if strings.HasSuffix(p, ".md") {
			if !strings.HasPrefix(status, "A") {
				f.Before, _ = l.git(ctx, c.Worktree, "show", c.BaseSHA+":"+p)
			}
			if !f.Deleted {
				f.After, _ = l.git(ctx, c.Worktree, "show", c.HeadSHA+":"+p)
			}
		}
		out.Files = append(out.Files, f)
	}
	arts, err := l.conflictAnswerArtifacts(ctx, c)
	if err != nil {
		return out, err
	}
	out.Artifacts = arts
	return out, nil
}

// conflictAnswerCheckAudit returns the run and audited head of the item's latest
// conflict-answer check, when that check was dispatched after its latest answer run.
// It returns an empty run when no such check audited the item.
func (l *Loop) conflictAnswerCheckAudit(ctx context.Context, itemID string) (string, string, error) {
	if l.cfg.Store == "" {
		return "", "", nil
	}
	var answerSeq, checkSeq int64
	var checkRun, checkHead string
	err := l.readStore(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT seq, COALESCE(json_extract(payload,'$.decision.run_request.node_id'),''), COALESCE(json_extract(payload,'$.decision.run_request.run_id'),''), COALESCE(json_extract(payload,'$.decision.node_base_sha'),'')
 FROM events WHERE kind IN (?,?) AND json_valid(payload) AND json_extract(payload,'$.decision.item_id')=? AND json_extract(payload,'$.decision.run_request.workflow')=? ORDER BY seq`,
			dispatchStartedKind, nodeAdvancedKind, itemID, reviewrules.ConflictAnswerWorkflow)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var seq int64
			var node, runID, nodeBase string
			if err := rows.Scan(&seq, &node, &runID, &nodeBase); err != nil {
				return err
			}
			switch node {
			case "answer":
				answerSeq = seq
			case "check":
				checkSeq, checkRun, checkHead = seq, runID, nodeBase
			}
		}
		return rows.Err()
	})
	if err != nil || checkRun == "" || checkHead == "" || checkSeq < answerSeq {
		return "", "", err
	}
	return checkRun, checkHead, nil
}

// conflictAnswerAuditedNoOp reports whether a conflict-answer head that equals the stale
// design continuation head is really a no-op. A check that audited a different commit
// means the answer amended or rewrote the commit, so the candidate is the audited head,
// not the continuation head.
func conflictAnswerAuditedNoOp(d Decision, headSHA, auditedHead string) bool {
	if d.DesignContinuationHead == "" || headSHA != d.DesignContinuationHead {
		return false
	}
	if auditedHead != "" && d.Workflow != nil && d.Workflow.Name == reviewrules.ConflictAnswerWorkflow {
		return auditedHead == d.DesignContinuationHead
	}
	return true
}

// conflictAnswerCandidateHead returns the commit a conflict-answer candidate is built from. A
// head that is still the stale design continuation head, while the check audited a different
// commit, means the answer amended or rewrote that commit: the audited commit is the candidate.
func conflictAnswerCandidateHead(d Decision, headSHA, auditedHead string) string {
	if auditedHead == "" || auditedHead == headSHA || d.DesignContinuationHead == "" || headSHA != d.DesignContinuationHead {
		return headSHA
	}
	if d.Workflow == nil || d.Workflow.Name != reviewrules.ConflictAnswerWorkflow {
		return headSHA
	}
	return auditedHead
}

// conflictAnswerArtifacts answers the conflict-answer@v1 check verdict that audited this
// head: the item's latest check run, dispatched after its latest answer run, whose
// declared verdict output is on disk (D-RJ6).
func (l *Loop) conflictAnswerArtifacts(ctx context.Context, c Candidate) ([]reviewrules.CheckArtifact, error) {
	checkRun, checkHead, err := l.conflictAnswerCheckAudit(ctx, c.ItemID)
	if err != nil || checkRun == "" {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(nodeOutputsDir(l.cfg.Root, checkRun), "verdict"))
	if err != nil {
		return nil, nil
	}
	var v struct {
		Verdict     string                     `json:"verdict"`
		Corrections []conflictcheck.Correction `json:"corrections"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return nil, nil
	}
	if v.Verdict == conflictcheck.OutcomePass {
		// A passing check on checkHead carries across a clean pre-land rebase (D-RJ7).
		if c.RebasedFromHead == checkHead {
			carried, err := l.conflictAnswerRebaseCarries(ctx, c, checkRun, checkHead)
			if err != nil {
				return nil, err
			}
			if carried {
				return []reviewrules.CheckArtifact{{Workflow: reviewrules.ConflictAnswerWorkflow, HeadSHA: c.HeadSHA, Passed: true}}, nil
			}
		}
		return []reviewrules.CheckArtifact{{Workflow: reviewrules.ConflictAnswerWorkflow, HeadSHA: checkHead, Passed: true}}, nil
	}
	if v.Verdict == conflictcheck.OutcomeContradiction && len(v.Corrections) > 0 && c.Worktree != "" && c.HeadSHA != "" {
		if parent, err := l.revParse(ctx, c.Worktree, c.HeadSHA+"^"); err == nil && parent == checkHead {
			return []reviewrules.CheckArtifact{{Workflow: reviewrules.ConflictAnswerWorkflow, HeadSHA: c.HeadSHA, Passed: true}}, nil
		}
		// A qualifying corrections fixup that was itself rebased: RebasedFromHead names the
		// fixup, whose parent is checkHead (D-RJ7).
		if fixup := c.RebasedFromHead; fixup != "" && fixup != c.HeadSHA && c.Worktree != "" {
			if parent, err := l.revParse(ctx, c.Worktree, fixup+"^"); err == nil && parent == checkHead {
				carried, err := l.conflictAnswerRebaseCarries(ctx, c, checkRun, fixup)
				if err != nil {
					return nil, err
				}
				if carried {
					return []reviewrules.CheckArtifact{{Workflow: reviewrules.ConflictAnswerWorkflow, HeadSHA: c.HeadSHA, Passed: true}}, nil
				}
			}
		}
	}
	return []reviewrules.CheckArtifact{{Workflow: reviewrules.ConflictAnswerWorkflow, HeadSHA: checkHead, Passed: false}}, nil
}

// conflictAnswerRebaseCarries reports whether the audited commit audited (the checked head,
// or a corrections fixup on it) survives the drain's pre-land rebase to c.HeadSHA onto
// c.BaseSHA without a non-mirror change (D-RJ7). The judged base is the base the check
// recorded for its run, and is inferred only when none was recorded.
func (l *Loop) conflictAnswerRebaseCarries(ctx context.Context, c Candidate, checkRun, audited string) (bool, error) {
	if c.Worktree == "" || c.BaseSHA == "" || c.HeadSHA == "" || audited == "" {
		return false, nil
	}
	repo := c.Worktree
	judgedBase := ""
	if raw, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, checkRun), ItemBaseSHAFile)); err == nil {
		judgedBase = strings.TrimSpace(string(raw))
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if judgedBase == "" {
		inferred, ok, err := joinmerge.InferPreUpgradeJudgedBase(ctx, repo, audited, c.BaseSHA)
		if err != nil || !ok {
			return false, err
		}
		judgedBase = inferred
	}
	return joinmerge.RebasePreservesTree(ctx, repo, judgedBase, audited, c.BaseSHA, c.HeadSHA)
}

// postGateReaders builds each triggered reader with its brief and strict validator.
func (l *Loop) postGateReaders(ctx context.Context, c Candidate, cls reviewrules.Classification, cand reviewrules.Candidate) ([]postgatereview.Reader, error) {
	show := func(rev, p string) string {
		out, _ := l.git(ctx, c.Worktree, "show", rev+":"+p)
		return out
	}
	after := map[string]string{}
	var changed []string
	var candidateTexts []string
	for _, f := range cand.Files {
		changed = append(changed, f.Path)
		after[f.Path] = f.After
		if f.After != "" {
			candidateTexts = append(candidateTexts, f.After)
		}
	}
	var candidateDiff, headTree string
	var err error
	if c.Worktree != "" && c.BaseSHA != "" && c.HeadSHA != "" {
		candidateDiff, err = l.git(ctx, c.Worktree, "diff", "--binary", c.BaseSHA, c.HeadSHA)
		if err != nil {
			return nil, err
		}
		headTree, err = l.revParse(ctx, c.Worktree, c.HeadSHA+"^{tree}")
		if err != nil {
			return nil, err
		}
	}
	fcRoot := c.Worktree
	if fcRoot == "" {
		fcRoot = l.cfg.Root
	}
	cacheRoot := l.cfg.Root
	if cacheRoot == "" {
		cacheRoot = fcRoot
	}
	var rulingsRoadmap string
	if l.cfg.ContextDAG {
		snapshot, _ := contextdag.LoadOrBuildRulingsRoadmap(ctx, cacheRoot, cacheRoot, c.BaseSHA)
		rulingsRoadmap = snapshot.Body
	}
	fcReport, _ := contextdag.BuildFactCheckReport(ctx, contextdag.FactCheckInput{
		RepoRoot:           fcRoot,
		CacheRoot:          cacheRoot,
		BaseSHA:            c.BaseSHA,
		HeadSHA:            c.HeadSHA,
		ChangedPaths:       changed,
		CandidateTexts:     candidateTexts,
		CandidateDiff:      candidateDiff,
		RulingsRoadmap:     rulingsRoadmap,
		SkipRulingsRoadmap: !l.cfg.ContextDAG,
	})
	fingerprint := postgatereview.FingerprintContext{
		BaseSHA:       c.BaseSHA,
		HeadTree:      headTree,
		CandidateDiff: candidateDiff,
		Preflight: postgatereview.CompliancePreflight{
			CheckedPaths:   fcReport.CheckedPaths,
			MissingPaths:   fcReport.MissingPaths,
			AncestryChecks: fcReport.AncestryChecks,
			PackMirror:     fcReport.PackMirror,
			RulingsRoadmap: fcReport.RulingsRoadmap,
		},
	}
	// The item's stored topics, design doc and title route the seats' linked context, as the
	// stage brief routes it. A candidate with no stored item routes by its touched paths alone.
	var itemRoute contextdag.RouteInput
	if l.cfg.ContextDAG && c.ItemID != "" && l.cfg.Store != "" {
		if recorded, err := readStagedItem(ctx, l.cfg.Store, cacheRoot, c.ItemID); err == nil {
			itemRoute = contextdag.RouteInput{Title: recorded.Title, ExplicitTags: recorded.Topics, SourceDoc: recorded.DesignDoc}
		}
	}
	// seatFacts appends the seat's linked design/topic digest to the fact-check preflight.
	seatFactsMemo := make(map[string]string)
	seatFacts := func(seat string) string {
		if !l.cfg.ContextDAG {
			return fcReport.Rendered
		}
		if memo, ok := seatFactsMemo[seat]; ok {
			return memo
		}
		route := itemRoute
		route.RepoRoot, route.CacheRoot, route.TouchedPaths, route.StorePath = cacheRoot, cacheRoot, changed, l.cfg.Store
		bundle := contextdag.SeatBundle(ctx, seat, route, c.BaseSHA, c.BaseSHA)
		digest := bundle.Rendered
		facts := fcReport.Rendered
		if strings.TrimSpace(digest) != "" {
			facts += "\n## Linked context digests\n\n" + contextdag.MetricsMarker(bundle) + digest
		}
		seatFactsMemo[seat] = facts
		return facts
	}
	var readers []postgatereview.Reader
	if len(cls.Rulebooks) > 0 {
		in := reviewcheck.ComplianceInput{
			BaseSHA:         c.BaseSHA,
			HeadSHA:         c.HeadSHA,
			Policies:        cls.Rulebooks,
			VerdictPath:     postGateVerdictToken,
			FactCheckReport: seatFacts("compliance"),
			RulingsRoadmap:  fcReport.RulingsRoadmap, ContextDAG: l.cfg.ContextDAG,
		}
		seen := map[string]bool{}
		for _, m := range cls.Rulebooks {
			for _, p := range m.Files {
				if seen[p] {
					continue
				}
				seen[p] = true
				content, ok := after[p]
				if !ok || content == "" {
					content = show(c.HeadSHA, p)
				}
				diff, err := l.git(ctx, c.Worktree, "diff", "--binary", c.BaseSHA, c.HeadSHA, "--", p)
				if err != nil {
					return nil, err
				}
				in.Files = append(in.Files, reviewcheck.ComplianceFile{Path: p, Content: content, Diff: diff})
			}
		}
		sort.Slice(in.Files, func(i, j int) bool { return in.Files[i].Path < in.Files[j].Path })
		readers = append(readers, postgatereview.ComplianceReader(in, fingerprint))
	}
	if cls.Landing.Triggered {
		brief, reqSuffix, err := l.postGateLandingBrief(ctx, c)
		if err != nil {
			return nil, err
		}
		in := reviewcheck.LandingInput{
			BriefInput:      brief,
			ProgramChanged:  cls.Landing.ProgramChanged,
			ChangedPaths:    changed,
			FactCheckReport: seatFacts("review"),
			RulingsRoadmap:  fcReport.RulingsRoadmap, ContextDAG: l.cfg.ContextDAG,
			RequestWordsSuffix: reqSuffix,
		}
		readers = append(readers, postgatereview.LandingReader(in, fingerprint))
	}
	reviewFacts := fcReport.Rendered
	if cls.Landing.Triggered || cls.PlanReadiness.Triggered || cls.DesignAudit.Triggered {
		reviewFacts = seatFacts("review")
	}
	if cls.PlanReadiness.Triggered {
		for _, p := range cls.PlanReadiness.Files {
			topic := strings.TrimSuffix(p, "-plan.md") + ".md"
			topicText := show(c.HeadSHA, topic)
			readers = append(readers, postgatereview.PlanReader(reviewcheck.PlanInput{
				PlanPath: p, PlanText: after[p], TopicPath: topic, TopicText: topicText,
				OpenQuestions: openQuestionIDs(topicText), VerdictPath: postGateVerdictToken,
				FactCheckReport: reviewFacts, RulingsRoadmap: fcReport.RulingsRoadmap, ContextDAG: l.cfg.ContextDAG,
			}, fingerprint))
		}
	}
	if cls.DesignAudit.Triggered {
		for _, p := range cls.DesignAudit.Files {
			in := reviewcheck.AuditInput{
				DocPath: p, DocText: after[p], VerdictPath: postGateVerdictToken,
				FactCheckReport: reviewFacts, RulingsRoadmap: fcReport.RulingsRoadmap, ContextDAG: l.cfg.ContextDAG,
			}
			readers = append(readers, postgatereview.AuditReader(in, fingerprint))
		}
	}
	return readers, nil
}

// openQuestionIDs answers the OQ-* anchors of a topic document whose row records no
// ruling or answer yet.
func openQuestionIDs(doc string) []string {
	var out []string
	for _, line := range strings.Split(doc, "\n") {
		_, rest, ok := strings.Cut(line, `id="OQ-`)
		if !ok {
			continue
		}
		id, _, ok := strings.Cut(rest, `"`)
		lower := strings.ToLower(line)
		if !ok || strings.Contains(lower, "ruling") || strings.Contains(lower, "answered") {
			continue
		}
		if q := "OQ-" + id; !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	return out
}

// postGateLandingBrief fills the landing review's brief from the item and the range.
func (l *Loop) postGateLandingBrief(ctx context.Context, c Candidate) (diffreview.BriefInput, string, error) {
	var in diffreview.BriefInput
	var reqSuffix string
	if l.cfg.Store != "" {
		if err := l.readStore(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT COALESCE(title,'') FROM items WHERE item_id=?`, c.ItemID).Scan(&in.ItemTitle); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			rows, err := r.Query(`SELECT criterion_id,text FROM item_criteria WHERE item_id=? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), c.ItemID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var cr diffreview.Criterion
				if err := rows.Scan(&cr.ID, &cr.Text); err != nil {
					return err
				}
				in.Criteria = append(in.Criteria, cr)
			}
			return rows.Err()
		}); err != nil {
			return in, "", err
		}
		itemText, suffix, err := l.requestLandingContext(ctx, c.ItemID, c.Seat)
		if err != nil {
			return in, "", err
		}
		if itemText != "" {
			var deferredNote string
			in.Criteria, deferredNote = scopePromotedRequestCriteria(in.Criteria)
			in.ItemText = itemText + deferredNote
		}
		reqSuffix = suffix
	}
	msg, err := l.git(ctx, c.Worktree, "log", "--format=%B", c.BaseSHA+".."+c.HeadSHA)
	if err != nil {
		return in, "", err
	}
	in.CommitMessage = strings.TrimSpace(msg)
	diff, err := l.git(ctx, c.Worktree, "diff", "--binary", c.BaseSHA, c.HeadSHA)
	if err != nil {
		return in, "", err
	}
	dir := run.DurableDir(l.laneDirPath(c.LaneID), judgeRunID(c.RunID+"-pgr-"+shortSHA(c.HeadSHA)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return in, "", err
	}
	in.DiffPath = filepath.Join(dir, "candidate.diff")
	if abs, err := filepath.Abs(in.DiffPath); err == nil {
		in.DiffPath = abs
	}
	if err := os.WriteFile(in.DiffPath, []byte(diff), 0o644); err != nil {
		return in, "", err
	}
	in.VerdictPath = postGateVerdictToken
	in.PassedChecks = l.preGatePassedChecks(c.RunID)
	return in, reqSuffix, nil
}

func (l *Loop) preGatePassedChecks(runID string) []string {
	if runID == "" || l.cfg.Root == "" {
		return nil
	}
	payload, ok := readRecordPayload(filepath.Join(RunDir(l.cfg.Root, runID), GateVerdictRecord))
	if !ok {
		return nil
	}
	var verdict struct {
		Checks []struct {
			CheckID string `json:"check_id"`
			Result  string `json:"result"`
		} `json:"checks"`
	}
	if json.Unmarshal(payload, &verdict) != nil {
		return nil
	}
	var passed []string
	seen := map[string]bool{}
	for _, ch := range verdict.Checks {
		if ch.CheckID == "" || seen[ch.CheckID] ||
			checkresult.Classify(checkresult.Observation{Source: checkresult.CachedRecord, Word: ch.Result}).Outcome != checkresult.Pass {
			continue
		}
		seen[ch.CheckID] = true
		passed = append(passed, ch.CheckID)
	}
	return passed
}

// handoffPostGateLaneLease transfers c.LaneID's lease from c.RunID to the post-gate
// read-only group before concurrent reader sessions call run.ClaimLease, so readers do
// not collide with the examination lease held on c.RunID. It answers whether it
// transferred the lease (so the caller restores it to c.RunID once readers finish).
func (l *Loop) handoffPostGateLaneLease(ctx context.Context, c Candidate, group string) (bool, error) {
	if l.cfg.Store == "" || c.LaneID == "" || c.RunID == "" || group == "" {
		return false, nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	transferred := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		curState, h, err := lanelease.ReadTxSnapshot(tx, c.LaneID, "")
		if err != nil || !h.Found {
			return err
		}
		if !drainCapabilitiesForState(curState).canHandoffToReadOnlyGroup {
			return nil
		}
		h.At = l.cfg.Now().UTC()
		res, err := lanelease.Step(ctx, curState, lanelease.EventHandoffReadOnlyGroup, lanelease.HandoffReadOnlyGroupInput{
			LaneID:         c.LaneID,
			CandidateRunID: c.RunID,
			GroupID:        group,
			LeaseEpoch:     h.Epoch + 1,
		}, h)
		if errors.Is(err, lanelease.ErrUndeclaredTransition) {
			return nil
		}
		if err != nil {
			return err
		}
		if out, ok := res.Output.(lanelease.HandoffReadOnlyGroupOutput); ok {
			transferred = out.Transferred
		}
		return nil
	})
	return transferred, err
}

// restorePostGateLaneLease returns c.LaneID's lease to c.RunID after post-gate readers
// finish (when the lane is free because the last reader settled, or still leased to
// group because a reader did not settle), so landing and releaseExamination still see
// the candidate's examination lease.
func (l *Loop) restorePostGateLaneLease(ctx context.Context, c Candidate, group string) error {
	if l.cfg.Store == "" || c.LaneID == "" || c.RunID == "" {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		curState, h, err := lanelease.ReadTxSnapshot(tx, c.LaneID, group)
		if err != nil || !h.Found {
			return err
		}
		if !drainCapabilitiesForState(curState).canRestoreExamination {
			return nil
		}
		h.At = l.cfg.Now().UTC()
		_, err = lanelease.Step(ctx, curState, lanelease.EventRestoreExamination, lanelease.RestoreExaminationInput{
			LaneID:         c.LaneID,
			CandidateRunID: c.RunID,
			GroupID:        group,
			LeaseEpoch:     h.Epoch + 1,
		}, h)
		if errors.Is(err, lanelease.ErrUndeclaredTransition) {
			return nil
		}
		return err
	})
}

// errPostGateBackendHeld holds a candidate whose post-gate review reader was refused
// by a closed backend window. The candidate stays pending; its lane berth is released.
var errPostGateBackendHeld = errors.New("post-gate review waits for an open review backend")

type postGateQuotaError struct {
	backend string
	runID   string
}

func (e *postGateQuotaError) Error() string {
	return fmt.Sprintf("post-gate review backend %s refused quota for run %s", e.backend, e.runID)
}

// runPostGateReader launches one fresh read-only reader session through the backend
// policy, in the item's read-only group so concurrent readers share the lane's lease, and
// answers the verdict it wrote to its declared output directory.
func (l *Loop) runPostGateReader(ctx context.Context, c Candidate, group string, s postgatereview.Session, preRunID string) ([]byte, error) {
	if l.cfg.PostGateReaders != nil {
		return l.cfg.PostGateReaders(ctx, c, s)
	}
	pol := l.currentPolicy()
	if pol == nil {
		return nil, Usagef("post-gate review requires a backend policy")
	}
	backends := pol.SeatList(s.Seat)
	if len(backends) == 0 {
		return nil, Usagef("post-gate review requires the %s seat", s.Seat)
	}
	slug := postGateSlug(s.Reader)
	runID := preRunID
	if runID == "" {
		var err error
		runID, err = l.nextUnusedJudgeRunID(ctx, judgeRunID(c.RunID+"-pgr-"+slug), "fresh")
		if err != nil {
			return nil, err
		}
	}
	req := pol.Request(c.ItemID, c.LaneID, runID, backends[0])
	if req == nil {
		return nil, Usagef("cannot build a %s request", s.Seat)
	}
	req.Seat, req.Access, req.ReadOnlyGroup = s.Seat, run.AccessReadOnly, group
	req.NodeID, req.Node = "post-gate-"+slug, "post-gate-"+slug
	req.TimeoutMS = boundPostGateReaderWallMS(req.TimeoutMS)
	lane := l.laneDirPath(c.LaneID)
	dir := run.NodeDir(lane, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	outputs := nodeOutputsDir(l.cfg.Root, runID)
	if err := os.MkdirAll(outputs, 0o755); err != nil {
		return nil, err
	}
	verdict := filepath.Join(outputs, postGateVerdictFile)
	if abs, err := filepath.Abs(verdict); err == nil {
		verdict = abs
	}
	brief := formatPostGateReaderBrief(s.Brief, verdict)
	session, err := NewSessionID()
	if err != nil {
		return nil, err
	}
	files := map[string]string{
		BriefFile:            brief,
		braceLiteralsFile:    strconv.Itoa(braceLiteralCount(brief)) + "\n",
		"brief-kind":         "post-gate-reader\n",
		endingCapabilityFile: run.EndingFooter + "\n",
		SessionIDFile:        session + "\n",
	}
	for _, name := range []string{FenceFile, BaseSHAFile} {
		if body, err := os.ReadFile(filepath.Join(lane, name)); err == nil {
			files[name] = string(body)
		}
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return nil, err
		}
	}
	req.Command = setRequestBrief(req.Command, filepath.Join(dir, BriefFile))
	if err := appendJudgment(ctx, l.cfg.Store, judgeRequestKind, "run", runID, map[string]any{"item_id": c.ItemID, "writer_run_id": c.RunID, "seat": s.Seat, "request": req, "post_gate_reader": s.Reader, "attempt": s.Attempt}, l.cfg.Now()); err != nil {
		return nil, err
	}
	rec, logPath, err := l.runRestartable(ctx, *req)
	if err != nil {
		return nil, err
	}
	if _, _, _, refused := refusedWindow(rec); refused {
		if err := l.recordBackendWindow(ctx, rec); err != nil {
			return nil, err
		}
		return nil, &postGateQuotaError{backend: rec.Backend, runID: rec.RunID}
	}
	raw, verdictSource, readErr := readPostGateVerdict(verdict, outputs, dir, rec, logPath)
	if readErr != nil {
		return nil, readErr
	}
	settlePostGateReaderEnding(lane, runID, rec, verdictSource)
	return raw, nil
}

// postGateReaderWallMS bounds one read-only post-gate reader run. A reader only writes a
// verdict, so a run past this wall is stuck and fails fast instead of holding its lane lease
// until the lease is reclaimed.
const postGateReaderWallMS = 20 * 60 * 1000

// boundPostGateReaderWallMS returns the wall a post-gate reader run gets: the backend's own
// wall when it is positive and within postGateReaderWallMS, otherwise postGateReaderWallMS.
// A zero or negative backend wall means unbounded, so it takes the bound too.
func boundPostGateReaderWallMS(timeoutMS int) int {
	if timeoutMS <= 0 || timeoutMS > postGateReaderWallMS {
		return postGateReaderWallMS
	}
	return timeoutMS
}

// formatPostGateReaderBrief substitutes verdictPath for postGateVerdictToken and adds
// the footer ending contract ("RESULT: done") required by run.EndingFooter so tillr-run
// settles post-gate reader runs as submitted rather than missing-output / silent-exit.
// When the brief carries a byte-counted saved-words suffix, the ending section is
// inserted immediately above that suffix so preflight_brief's byte count stays exact.
func formatPostGateReaderBrief(rawBrief, verdictPath string) string {
	brief := strings.ReplaceAll(rawBrief, postGateVerdictToken, verdictPath)
	endingSection := fmt.Sprintf(
		"\n## Verdict output and ending\n\nWrite your JSON verdict object to %s without modifying any files in the worktree.\nAfter writing the verdict file, end your final message with:\n\nRESULT: done\n",
		verdictPath,
	)
	if idx := savedWordsSuffixStart(brief); idx >= 0 {
		head := brief[:idx]
		if !strings.HasSuffix(head, "\n") {
			head += "\n"
		}
		return head + endingSection + "\n" + brief[idx:]
	}
	if !strings.HasSuffix(brief, "\n") {
		brief += "\n"
	}
	return brief + endingSection
}

// savedWordsSuffixStart returns the byte offset of a genuine trailing byte-counted
// "## Saved (idea|request) words (verbatim; N bytes)" heading matching preflight.sh,
// or -1 when no such suffix is present.
func savedWordsSuffixStart(brief string) int {
	pos := 0
	for pos < len(brief) {
		nl := strings.IndexByte(brief[pos:], '\n')
		var line string
		var next int
		if nl < 0 {
			line = brief[pos:]
			next = len(brief)
		} else {
			line = brief[pos : pos+nl]
			next = pos + nl + 1
		}
		if n, ok := parseSavedWordsHeading(line); ok && len(brief)-next == n {
			return pos
		}
		pos = next
	}
	return -1
}

func parseSavedWordsHeading(line string) (int, bool) {
	var rest string
	switch {
	case strings.HasPrefix(line, "## Saved request words (verbatim; "):
		rest = strings.TrimPrefix(line, "## Saved request words (verbatim; ")
	case strings.HasPrefix(line, "## Saved idea words (verbatim; "):
		rest = strings.TrimPrefix(line, "## Saved idea words (verbatim; ")
	default:
		return 0, false
	}
	if !strings.HasSuffix(rest, " bytes)") {
		return 0, false
	}
	numStr := strings.TrimSuffix(rest, " bytes)")
	if numStr == "" {
		return 0, false
	}
	for i := 0; i < len(numStr); i++ {
		if numStr[i] < '0' || numStr[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(numStr)
	if err != nil {
		return 0, false
	}
	return n, true
}

// readPostGateVerdict returns the raw verdict bytes for a finished post-gate reader run
// and the ending source label ("verdict-file" or "verdict-fallback"). When verdictPath
// holds valid JSON (or fenced JSON), it is used directly; when verdictPath is missing or
// empty, it falls back to outputs/verdict and to the run's extracted report or log,
// persisting any recovered JSON verdict back to verdictPath.
func readPostGateVerdict(verdictPath, outputsDir, nodeDir string, rec run.Record, logPath string) ([]byte, string, error) {
	raw, readErr := os.ReadFile(verdictPath)
	if readErr == nil && len(bytes.TrimSpace(raw)) > 0 {
		trimmed := bytes.TrimSpace(raw)
		if json.Valid(trimmed) {
			return trimmed, "verdict-file", nil
		}
		if extracted, ok := extractPostGateVerdictJSON(raw); ok {
			_ = os.WriteFile(verdictPath, extracted, 0o644)
			return extracted, "verdict-file", nil
		}
		// Preserve non-empty malformed verdict bytes so the reader validator rejects it
		// with its specific diagnostic rather than masking it as missing-output.
		return raw, "", nil
	}

	// Fallback 1: alternate "verdict" filename without .json in the same outputs directory.
	altPath := filepath.Join(outputsDir, "verdict")
	if altRaw, err := os.ReadFile(altPath); err == nil && len(bytes.TrimSpace(altRaw)) > 0 {
		if extracted, ok := extractPostGateVerdictJSON(altRaw); ok {
			_ = os.WriteFile(verdictPath, extracted, 0o644)
			return extracted, "verdict-fallback", nil
		}
	}

	// Fallback 2: extract a valid verdict JSON object from the run's report artifact or log.
	var reportPaths []string
	for _, ref := range rec.ArtifactRefs {
		if ref.Kind == "report" && strings.TrimSpace(ref.Ref) != "" {
			reportPaths = append(reportPaths, ref.Ref)
		}
	}
	if nodeDir != "" {
		if rec.RunID != "" {
			reportPaths = append(reportPaths, filepath.Join(nodeDir, rec.RunID+".report.md"))
		}
		reportPaths = append(reportPaths, filepath.Join(nodeDir, "report.md"))
	}
	if strings.TrimSpace(logPath) != "" {
		reportPaths = append(reportPaths, logPath)
	}
	seen := map[string]bool{}
	for _, p := range reportPaths {
		if seen[p] {
			continue
		}
		seen[p] = true
		body, err := os.ReadFile(p)
		if err != nil || len(bytes.TrimSpace(body)) == 0 {
			continue
		}
		if extracted, ok := extractPostGateVerdictJSON(body); ok {
			_ = os.WriteFile(verdictPath, extracted, 0o644)
			return extracted, "verdict-fallback", nil
		}
	}

	if readErr != nil {
		return nil, "", readErr
	}
	return raw, "", nil
}

// extractPostGateVerdictJSON extracts the last valid JSON verdict object (carrying an
// "outcome" of pass, objection, or cannot-judge) from raw text, supporting plain JSON,
// markdown code fences, and inline JSON embedded in a reader's final report.
func extractPostGateVerdictJSON(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if isPostGateVerdictJSON(trimmed) {
		return trimmed, true
	}

	// Scan fenced code blocks first, preferring the last valid verdict object.
	var last []byte
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
			continue
		}
		var block strings.Builder
		for j := i + 1; j < len(lines); j++ {
			if strings.HasPrefix(strings.TrimSpace(lines[j]), "```") {
				cand := bytes.TrimSpace([]byte(block.String()))
				if isPostGateVerdictJSON(cand) {
					last = cand
				}
				i = j
				break
			}
			block.WriteString(lines[j])
			block.WriteByte('\n')
		}
	}
	if len(last) > 0 {
		return last, true
	}

	// Fall back to scanning top-level JSON objects embedded in prose.
	for i := 0; i < len(raw); i++ {
		if raw[i] != '{' {
			continue
		}
		var cand json.RawMessage
		dec := json.NewDecoder(bytes.NewReader(raw[i:]))
		if err := dec.Decode(&cand); err != nil {
			continue
		}
		trimmedCand := bytes.TrimSpace(cand)
		if isPostGateVerdictJSON(trimmedCand) {
			last = trimmedCand
		}
	}
	if len(last) > 0 {
		return last, true
	}
	return nil, false
}

func isPostGateVerdictJSON(b []byte) bool {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(b, &obj); err != nil || obj == nil {
		return false
	}
	rawOutcome, ok := obj["outcome"]
	if !ok {
		return false
	}
	var outcome string
	if err := json.Unmarshal(rawOutcome, &outcome); err != nil {
		return false
	}
	switch strings.TrimSpace(outcome) {
	case reviewcheck.OutcomePass, reviewcheck.OutcomeObjection, "cannot-judge":
		return true
	default:
		return false
	}
}

// settlePostGateReaderEnding upgrades a missing-output (or absent) durable ending.json
// to submitted when a clean-exit post-gate reader delivered a valid verdict JSON.
func settlePostGateReaderEnding(laneDir, runID string, rec run.Record, verdictSource string) {
	if laneDir == "" || runID == "" || verdictSource == "" {
		return
	}
	if rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0 {
		return
	}
	if rec.StatedEnding != nil && rec.StatedEnding.Cause != "" && rec.StatedEnding.Cause != "missing-output" {
		return
	}
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		return
	}
	_ = run.WriteStatedEnding(durableDir, &run.StatedEnding{
		Cause:  "submitted",
		Source: verdictSource,
	})
}

func postGateSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > 24 {
		slug = slug[:24]
	}
	sum := sha256.Sum256([]byte(name))
	return slug + "-" + hex.EncodeToString(sum[:4])
}

// probeLaneWorktree reads the lane worktree after a reader round.
func (l *Loop) probeLaneWorktree(ctx context.Context, worktree string) (postgatereview.WorktreeState, error) {
	head, err := l.revParse(ctx, worktree, "HEAD")
	if err != nil {
		return postgatereview.WorktreeState{}, err
	}
	dirty, err := l.git(ctx, worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return postgatereview.WorktreeState{}, err
	}
	return postgatereview.WorktreeState{Head: head, Dirty: strings.TrimSpace(dirty) != ""}, nil
}

// restoreLaneWorktree keeps what a reader changed as evidence and puts the lane worktree
// back on the gated head with nothing else in it.
func (l *Loop) restoreLaneWorktree(ctx context.Context, c Candidate, group, head string) error {
	evidence, _ := l.git(ctx, c.Worktree, "diff", head)
	dir := run.DurableDir(l.laneDirPath(c.LaneID), group)
	if err := os.MkdirAll(dir, 0o755); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "reader-worktree-change.patch"), []byte(evidence), 0o644)
	}
	if _, err := l.git(ctx, c.Worktree, "reset", "--hard", head); err != nil {
		return err
	}
	_, err := l.git(ctx, c.Worktree, "clean", "-fd")
	return err
}

// postGateDesignerStaged reports whether the designer's objections need a design session
// before the worker's turn: the item's writer is a worker and the first batch is the
// designer's (D-RJ4). A design item's own session, or a conflict-answer run already
// executing on the design seat, repairs both in one turn.
func postGateDesignerStaged(c Candidate, route postgatereview.Route) bool {
	if c.BlockConflict != nil || c.Workflow == reviewrules.ConflictAnswerWorkflow {
		return false
	}
	return route.DesignerFirst && !isDesignItemWithSource(c.Kind, c.IntakeSource, c.ItemID)
}

// stagePostGateDesignerRepair raises the designer's batch to the design seat as a
// conflict on the item, so a design session repairs it before the worker is returned.
// The worker's batch is not sent: once the answer lands the worker resumes on a trunk
// holding it and the next post-gate read returns whatever the worker still owes.
func (l *Loop) stagePostGateDesignerRepair(ctx context.Context, c Candidate, route postgatereview.Route, result *LoopResult) error {
	text := "Post-gate review objections the designer repairs before the worker is returned:\n\n" + route.Turns[0]
	if len(route.Turns) > 1 {
		text += "\n\nThe worker's objections follow once this repair lands, and stay unsent until then."
	}
	conf := item.Conflict{ConflictID: "post-gate-" + c.RunID + "-" + shortSHA(c.HeadSHA), ItemID: c.ItemID, RunID: c.RunID, Text: text, BlockedCriteria: []string{}, WaitingOn: "design", Status: "raised"}
	if l.cfg.Store != "" {
		err := l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COALESCE(body_ref,'') FROM items WHERE item_id=?`, c.ItemID).Scan(&conf.BodyRef)
		})
		if err != nil {
			return err
		}
		if err := l.saveBlockConflict(ctx, conf); err != nil {
			return err
		}
	}
	l.mu.Lock()
	result.Rejected++
	l.mu.Unlock()
	l.reportf("loop: %s post-gate designer objections go to the design seat before the worker's return\n", c.ItemID)
	return nil
}

// clearSupersededPostGateConflict resolves any open post-gate-* conflict for itemID
// when a subsequent run's commit lands on trunk or passes post-gate review cleanly, so
// stale post-gate-* conflicts cannot be re-injected into later attempts (TILLR-134 c3).
func (l *Loop) clearSupersededPostGateConflict(ctx context.Context, itemID, runID, headSHA, detail string) error {
	if l.cfg.Store == "" || itemID == "" {
		return nil
	}
	var openConflict item.Conflict
	var hasOpen bool
	if err := l.readStore(ctx, func(r *store.Reader) error {
		cs, err := item.ReadConflictsForItems(r, []string{itemID})
		if err != nil {
			return err
		}
		if c, ok := cs[itemID]; ok && internalplanner.IsOpenPostGateConflict(c) {
			openConflict = c
			hasOpen = true
		}
		return nil
	}); err != nil {
		return err
	}
	if !hasOpen {
		return nil
	}
	if runID != "" && openConflict.RunID != "" && runID != openConflict.RunID {
		cAttempt := drainmodel.AttemptFromRunID(itemID, openConflict.RunID)
		rAttempt := drainmodel.AttemptFromRunID(itemID, runID)
		if cAttempt > 0 && rAttempt > 0 && rAttempt < cAttempt {
			return nil
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), itemID, "clear-post-gate-conflict"); err != nil {
			return nil
		}
		cs, err := item.ReadConflictsForItems(tx.Reader(), []string{itemID})
		if err != nil {
			return err
		}
		c, ok := cs[itemID]
		if !ok || !internalplanner.IsOpenPostGateConflict(c) {
			return nil
		}
		if runID != "" && c.RunID != "" && runID != c.RunID {
			cAttempt := drainmodel.AttemptFromRunID(itemID, c.RunID)
			rAttempt := drainmodel.AttemptFromRunID(itemID, runID)
			if cAttempt > 0 && rAttempt > 0 && rAttempt < cAttempt {
				return nil
			}
		}
		c.Status = "closed"
		c.WaitingOn = "build"
		c.Mover = ""
		if runID != "" && c.DesignRunID == "" {
			c.DesignRunID = runID
		}
		if headSHA != "" {
			c.AnswerHead = headSHA
		}
		if detail != "" {
			c.AnswerDetail = detail
		}
		return item.RecordConflict(tx, c, at)
	})
}

func (l *Loop) clearSupersededPostGateConflictForCandidate(ctx context.Context, candidate Candidate, trunkAfter string, skipOwnPostGateBlock bool) error {
	if skipOwnPostGateBlock && candidate.BlockConflict != nil && internalplanner.IsPostGateConflict(*candidate.BlockConflict) {
		return nil
	}
	head := trunkAfter
	if head == "" {
		head = candidate.HeadSHA
	}
	return l.clearSupersededPostGateConflict(ctx, candidate.ItemID, candidate.RunID, head, "cleared by landed commit")
}

// returnPostGateObjections sends first or changed objections back to the writer as one
// verify return, which resumes the writer's retained session (D-RJ4). When repair actors
// differ, the designer's batch comes first in the turn.
func (l *Loop) returnPostGateObjections(ctx context.Context, c Candidate, route postgatereview.Route, result *LoopResult) error {
	if postGateDesignerStaged(c, route) {
		return l.stagePostGateDesignerRepair(ctx, c, route, result)
	}
	feedback := &verifyFeedback{}
	if len(route.Batches) > 1 {
		// The returned detail is rendered from the findings, so the order travels as one.
		feedback.Findings = append(feedback.Findings, verifyFindingRecord{Criterion: "post-gate review", Reason: postGateRepairOrder})
	}
	for _, b := range route.Batches {
		for _, o := range b.Objections {
			reason := o.Text
			if o.File != "" {
				reason = o.File + ": " + reason
			}
			feedback.Findings = append(feedback.Findings, verifyFindingRecord{Criterion: "post-gate " + o.Reader + " (" + b.Actor + ")", Reason: reason})
		}
	}
	detail := strings.Join(route.Turns, "\n\n")
	if len(route.Batches) > 1 {
		detail = postGateRepairOrder + "\n\n" + detail
	}
	c.VerifyFeedback = feedback
	c.RefusalDetail = detail
	if err := l.refuse(ctx, c, result, RefusalVerifyNotDone); err != nil {
		return err
	}
	if c.LandingKind == "early" {
		return l.handleEarlyCutGateRefusal(ctx, c, detail)
	}
	return nil
}

// stopPostGateForOwner stops the item under owner attention on an identical repeat,
// keeping the repeated objection and the writer's response together (OQ-DR2).
func (l *Loop) stopPostGateForOwner(ctx context.Context, c Candidate, group string, route postgatereview.Route, result *LoopResult) error {
	reason := "Post-gate review repeated an objection (" + strings.Join(route.Repeats, "; ") + ").\n\nObjection:\n" + route.Objection + "\n\nWriter's response:\n" + route.WriterResponse
	if l.cfg.Store != "" {
		db, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return err
		}
		err = db.WriteTx(ctx, func(tx *store.Tx) error {
			if err := refuseTerminalItem(tx.Reader(), c.ItemID, "post-gate"); err != nil {
				return err
			}
			_, err := item.SetState(ctx, tx, c.ItemID, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: postGateOwnerWaiter, Reason: reason})
			return err
		})
		db.Close()
		if err != nil {
			return err
		}
		l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookBlocked, c.ItemID, StateBlocked, "")
	}
	return l.holdJudge(ctx, c, group, ReasonJudgeBlocked, reason, result)
}
