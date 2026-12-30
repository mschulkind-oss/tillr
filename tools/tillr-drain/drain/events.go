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
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/checkloop"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanic"
	"github.com/mschulkind-oss/tillr-drain/internal/originreconcile"
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/patchmoves"
	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	nodeOutputAcceptedKind  = "drain.node-output-accepted"
	splitClosingStartedKind = splitclosing.StartedKind
	splitClosingFindingKind = splitclosing.FindingKind
	splitClosingRefusedKind = splitclosing.RefusedKind
	splitClosingHeldKind    = splitclosing.HeldKind
	splitClosingClosedKind  = splitclosing.ClosedKind

	earlyCutRepairQueuedKind      = "drain.early-cut-repair-queued"
	earlyCutRepairClearedKind     = "drain.early-cut-repair-cleared"
	repairWatermarkClearedKind    = "drain.repair-cleared"
	trunkRepairRemainingTestsKind = "drain.trunk-repair-remaining-tests"
	conflictCheckRearmedKind      = "drain.conflict-check-rearmed"
)

func init() {
	eventKinds := []string{gateNoVerdictKind, auxiliaryAttemptKind, judgeRequestKind, judgeLandedKind, verifyTriageResetKind, verifyRepeatedUnfixedKind, verifyRepeatedUnfixedClearedKind, "drain.graph-completed", nodeOutputAcceptedKind, nodeAnswerConsumedKind, baseAdvancedKind, RevertKind, callOffered, callAnswered, callLanded, callDelivered, callClosed, endingCapabilitiesKind, piFeaturesKind, splitClosingStartedKind, splitClosingFindingKind, splitClosingRefusedKind, splitClosingHeldKind, splitClosingClosedKind, "drain.flake-quarantined", "drain.flake-claim-rejected", earlyCutRepairQueuedKind, earlyCutRepairClearedKind, repairWatermarkClearedKind, trunkRepairRemainingTestsKind, conflictCheckRearmedKind, PrePauseCompactKind, PreflightStaleCheckedKind, checkloop.EventPassKind, checkloop.EventFindingsKind, checkloop.EventInfraStalledKind, checkloop.EventConfigHoldKind, checkloop.EventJudgeUnreadableKind, checkloop.EventRepeatedFindingKind, checkloop.EventHardFailKind, checkloop.EventUnlaunchableKind}
	eventKinds = append(eventKinds, originwatchEventKinds()...)
	eventKinds = append(eventKinds, originreconcile.EventKinds()...)
	for _, kind := range eventKinds {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
	// Post-gate review events are the loop's alone (docs/design/tillr-review-rules.md, Section 7).
	for _, kind := range postGateEventKinds {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
}

// gateStepJudgment is what the loop observed of one gate step: which program it started, how
// it exited, how long it took, and the outcome that exit maps onto.
type gateStepJudgment struct {
	FirstStallHold *gateStallHold
	// TickID is the tick the judgment belongs to (plan's clock stamp and the run set).
	TickID string
	// Run is the candidate the gate judged.
	Run runRef
	// Outcome is the loop's reading of the exit: GatePassed, GateFailed or GateErrored.
	Outcome string
	// Program is the argv the step ran, exit code and duration its span.
	Program    []string
	ExitCode   int
	DurationMS int64
}

// recordBoundaryCheck appends one closed bracket's `boundary.check`. A bracket that found
// nothing appends the clean event too: the design's whole point is that a passing check
// leaves a record, and a stream that only logged violations could not distinguish a clean
// tick from one whose check never ran.
func (l *Loop) recordBoundaryCheck(ctx context.Context, scope, passID string, runs []runRef, targets []string, violations []Violation, at time.Time, observed ...Violation) error {
	objectID := passID
	if len(runs) == 1 {
		if scope == BoundaryScopeRun {
			objectID = runs[0].RunID
		}
		if scope == BoundaryScopeResume {
			objectID = runs[0].RunID + "-resume"
		}
	}
	return appendJudgment(ctx, l.cfg.Store, BoundaryCheckKind, scope, objectID, boundaryCheckPayloadOf(scope, passID, runs, targets, violations, observed), at)
}

// appendBoundaryCheck appends one closed bracket whose owner is not the loop: a resume's
// bracket, keyed by the segment it covers (<run-id>@<stamp>) so two real resumes of one run
// are two events and a replayed append of one is still one.
func appendBoundaryCheck(ctx context.Context, storePath, scope, segmentID, runID string, row resumeRun, targets []string, violations []Violation, at time.Time, observed ...Violation) error {
	refs := []runRef{{RunID: runID, ItemID: row.ItemID, LaneID: row.LaneID}}
	return appendJudgment(ctx, storePath, BoundaryCheckKind, scope, segmentID, boundaryCheckPayloadOf(scope, segmentID, refs, targets, violations, observed), at)
}

// boundaryCheckPayloadOf is the payload both bracket writers share, so a resume's event and
// a tick's cannot disagree about its shape.
func boundaryCheckPayloadOf(scope, passID string, runs []runRef, targets []string, violations, observed []Violation) boundaryCheckPayload {
	payload := boundaryCheckPayload{
		TickID: passID, Scope: scope, Clean: len(violations) == 0,
		Targets: targets, Runs: runs, Violations: len(violations),
	}
	if len(violations) > 0 {
		payload.FirstViolation = &boundaryViolation{
			Kind: violations[0].Kind, Target: violations[0].Where, Detail: violations[0].Detail,
		}
	}
	payload.Observed = len(observed)
	for _, o := range observed {
		if o.Kind == "ref" && strings.HasPrefix(o.Ref, "refs/heads/patch/") {
			payload.PatchMoves = append(payload.PatchMoves, patchmoves.Move{Ref: o.Ref, Old: o.Old, New: o.New})
		}
	}
	for i, o := range observed {
		if i == maxBoundaryObservations {
			break
		}
		payload.Observations = append(payload.Observations, boundaryViolation{Kind: o.Kind, Target: o.Where, Detail: o.Detail})
	}
	return payload
}

// refusalPayload is the `drain.refusal` payload: the step that refused the candidate, and
// the correlation a reader needs to find the item, lane and tick it belongs to. Step is the
// one field the planner reads; the rest are what a reader of `tillr view events` needs to
// follow the event back to its run.

// attachRepairedChecks embeds the check IDs a refused fixer item was repairing so
// per-check repair refusal alerts can group by check_id without altering refusal_causes.
func (l *Loop) attachRepairedChecks(ctx context.Context, p *refusalPayload) {
	if p == nil || len(p.RepairedChecks) > 0 || p.ItemID == "" || l.cfg.Store == "" {
		return
	}
	if !IsTrunkFixer(p.ItemID) && !IsDisabledRepair(p.ItemID) {
		return
	}
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return
	}
	defer db.Close()
	var text string
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = ? AND criterion_id = 'trunk-green'`, p.ItemID).Scan(&text)
	})
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			l.reportf("loop: repaired checks for %s unavailable: %v\n", p.ItemID, err)
		}
		return
	}
	p.RepairedChecks = storelog.ToRepairedChecks(fixer.FixerChecks(text))
}

// attachMechanicReadings embeds the item's readings, counting this refusal itself, on a
// candidate-verdict refusal payload. A failure to read is reported and leaves the field
// out: the readings only observe, so they never block recording the refusal.
func (l *Loop) attachMechanicReadings(ctx context.Context, p *refusalPayload) {
	if p.ItemID == "" || l.cfg.Store == "" || l.nonLanding {
		return
	}
	if !mechanic.ChargesStep(p.Step, p.Detail) {
		return
	}
	m := l.postLandingSettings().Mechanic
	if m == (settings.MechanicSettings{}) {
		m = settings.DefaultMechanicSettings()
	}
	pending, err := json.Marshal(p)
	if err != nil {
		return
	}
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		l.reportf("loop: mechanic readings for %s unavailable: %v\n", p.ItemID, err)
		return
	}
	defer db.Close()
	var readings mechanic.Readings
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		red, err := mechanic.OpenFixer(r, func(state string) bool {
			return state != StateInQueue && state != StateBlocked && state != StateInProgress
		})
		if err != nil {
			return err
		}
		readings, err = mechanic.ComputeWith(r, p.ItemID, m, mechanic.ReadTrunk(ctx, l.cfg.Root, l.trunkRef(), red), pending)
		return err
	})
	if err != nil {
		l.reportf("loop: mechanic readings for %s unavailable: %v\n", p.ItemID, err)
		return
	}
	p.MechanicReadings = &readings
}

// computeRefusalCauses derives the countable cross-item cause keys for a `drain.refusal`
// payload (docs/reference/tillr-watch/repeated-refusal-shared-cause.md: D-TW-RRS1, D-TW-RRS2, D-TW-RRS5). It always returns a non-nil slice so JSON marshaling
// writes `"refusal_causes":[]` rather than null when a refusal class is excluded.
func computeRefusalCauses(p refusalPayload) []RefusalCause {
	switch p.Step {
	case RefusalGate:
		return GateRefusalCauses(p.Checks)
	case RefusalStaging:
		if reason := strings.TrimSpace(p.Reason); reason != "" {
			return []RefusalCause{{Cause: "staging:" + reason}}
		}
		return []RefusalCause{{Cause: "staging"}}
	case RefusalVerifyNotDone, ReasonEvalFailed:
		return verifyReturnCauses(p.VerifyFeedback)
	case RefusalNoOp:
		if triage.IsInvalidTrunkObstacleDetail(p.Detail) {
			return []RefusalCause{{Cause: "obstacle-schema"}}
		}
		return []RefusalCause{{Cause: p.Step}}
	case RefusalFence,
		RefusalLand,
		RefusalNodeOutput,
		RefusalLeftUndoneNotRequest,
		RefusalLeftUndoneInvalid,
		RefusalReportMissing,
		RefusalVerifyNoVerdict,
		RefusalPlanWrong,
		RefusalDeliveryOrder,
		RefusalWordsMissing,
		RefusalWordsAltered,
		RefusalIdeaNoOutcome,
		RefusalDesignZeroOQStageMismatch:
		return []RefusalCause{{Cause: p.Step}}
	case RefusalTrunkAlreadyRed,
		RefusalToolingDefect,
		RefusalConflict,
		RefusalReverted,
		RefusalLiveRun,
		RefusalPlanOutput,
		RefusalClassifyNoDecision,
		ReasonJudgeUnreadable,
		ReasonJudgeBlocked,
		ReasonJudgeDefective,
		ReasonJudgeDefectiveMismatch,
		ReasonJudgeCloseRefused:
		return []RefusalCause{}
	default:
		return []RefusalCause{}
	}
}

// verifyReturnCauses keys a not-done verifier return (docs/reference/tillr-watch/repeated-refusal-shared-cause.md#D-TW-RRS5) on the repo-relative
// files its findings name, line numbers dropped, so two unrelated items' findings share
// no cause. A return whose findings name no file counts nothing: verifier faults are
// their own refusal steps (`verify-no-verdict`, `judge-unreadable`), never a finding.
func verifyReturnCauses(feedback *verifyFeedback) []RefusalCause {
	out := []RefusalCause{}
	if feedback == nil {
		return out
	}
	seen := map[string]bool{}
	for _, rec := range feedback.Findings {
		for _, finding := range rec.Findings {
			for _, locator := range finding.Paths {
				if path := normalizeFindingPath(locator); path != "" {
					seen[path] = true
				}
			}
		}
	}
	paths := make([]string, 0, len(seen))
	for path := range seen {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		out = append(out, RefusalCause{Cause: "verify-not-done:" + path})
	}
	return out
}

// recordRefusal appends one `drain.refusal`, idempotently by the run it names: a step
// retried after a half-completed tick finds the first append and writes nothing.
func (l *Loop) recordRefusal(ctx context.Context, candidate Candidate, step string) error {
	payload := refusalPayload{
		Detail:            candidate.RefusalDetail,
		Step:              step,
		ItemID:            candidate.ItemID,
		LaneID:            candidate.LaneID,
		TickID:            candidate.TickID,
		FailingChecks:     append([]string(nil), candidate.FailingChecks...),
		OutsideFencePaths: candidate.OutsideFencePaths,
	}
	if step == RefusalGate && candidate.BlockConflict != nil && candidate.BlockConflict.TriageVersion == "" {
		pinCand := candidate
		if candidate.LandingKind == "early" && candidate.BlockConflict.DesignBranchHeadSHA != "" {
			pinCand.HeadSHA = candidate.BlockConflict.DesignBranchHeadSHA
			if target := l.laneTarget(candidate.LaneID); target != "" {
				pinCand.Worktree = target
			}
			if candidate.BlockConflict.LastTakeInSHA != "" {
				pinCand.BaseSHA = candidate.BlockConflict.LastTakeInSHA
			}
		}
		// Do not publish continuation feedback before its candidate is reachable.
		if err := l.pinCandidateHead(ctx, pinCand); err != nil {
			return err
		}
		payload.DesignBaseSHA, payload.DesignHeadSHA = pinCand.BaseSHA, pinCand.HeadSHA
	}
	if returnedCauses[step] {
		payload.Checks, payload.Evidence = l.endingEvidence(ctx, candidate, step)
		if step == RefusalGate {
			payload.BaseSHA, payload.HeadSHA = candidate.BaseSHA, candidate.HeadSHA
			if pair := candidate.GatedBinding; pair.BaseSHA != "" && pair.HeadSHA != "" {
				payload.BaseSHA, payload.HeadSHA = pair.BaseSHA, pair.HeadSHA
			}
			payload.Detail = gateRefusalDetail(RunDir(l.cfg.Root, candidate.RunID), payload.Detail, payload.Checks)
		}
		switch step {
		case RefusalGate:
			if candidate.BlockConflict == nil && !candidate.RestartOnTip {
				// Keep the refused candidate commit reachable so a fresh build run can
				// stage on it when the worker's session cannot be resumed.
				if candidate.HeadSHA != "" {
					if err := l.pinCandidateHead(ctx, candidate); err != nil {
						return err
					}
				}
				var err error
				payload.WorkerSession, err = l.gateBuildSession(ctx, candidate)
				if err != nil {
					return err
				}
			}
		case RefusalVerifyNotDone:
			payload.VerifyFeedback = candidate.VerifyFeedback
			payload.UnmetCriteria = candidate.UnmetCriteria
			if len(payload.UnmetCriteria) == 0 && payload.VerifyFeedback != nil {
				for _, finding := range payload.VerifyFeedback.Findings {
					if finding.Criterion != "" {
						payload.UnmetCriteria = append(payload.UnmetCriteria, finding.Criterion)
					}
				}
			}
			if candidate.VerifyReplan {
				payload.Replan = true
			}
		case RefusalPlanOutput, RefusalClassifyNoDecision:
			var err error
			payload.WorkerSession, err = l.capturePlanSession(ctx, candidate)
			if err != nil {
				return err
			}
		case RefusalPlanWrong, RefusalDeliveryOrder, RefusalNodeOutput, RefusalLeftUndoneNotRequest, RefusalLeftUndoneInvalid:
			// Return the feedback, not a session working on the wrong plan or target.
		case RefusalFence:
			if candidate.BlockConflict != nil && candidate.HeadSHA != "" {
				// A conflict-check candidate refused before landing stays reachable under its
				// run pin, so a lane reset cannot strand the answer that recovery must repair.
				if err := l.pinCandidateHead(ctx, candidate); err != nil {
					return err
				}
			}
			if candidate.PieceScope != nil {
				// The piece runs again from its own start, with the escaped paths named.
				payload.WorkerSession, payload.ScopeEscapes = candidate.PieceScope.Session, candidate.PieceScope.Paths
				break
			}
			if candidate.ReadOnlyEscape != nil {
				// A first read-only agent worktree violation returns cleanly to the same step.
				payload.WorkerSession, payload.ReadOnlyEscape = candidate.ReadOnlyEscape, true
				break
			}
			var err error
			payload.WorkerSession, err = l.captureWorkerSession(ctx, candidate)
			if err != nil {
				return err
			}
		default:
			var err error
			payload.WorkerSession, err = l.captureWorkerSession(ctx, candidate)
			if err != nil {
				return err
			}
		}
	}
	var repeated bool
	var repeatedFinding string
	var signalA *verifyRepeatedUnfixed
	if payload.VerifyFeedback != nil {
		db, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return err
		}
		err = db.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			payload.Detail, repeatedFinding, signalA, err = collectVerifyFeedbackAndSignalA(r, candidate.ItemID, candidate.RunID, judgeWriterRun(candidate), payload.VerifyFeedback)
			return err
		})
		db.Close()
		if err != nil {
			return err
		}
	} else if step != RefusalVerifyNotDone {
		var err error
		repeated, err = l.landingRefusalRepeats(ctx, candidate, payload)
		if err != nil {
			return err
		}
	}
	if !repeated && step != RefusalGate {
		payload.BaseSHA, payload.HeadSHA = candidate.BaseSHA, candidate.HeadSHA
	}
	var checkRecoveryExhausted bool
	if step == RefusalGate && slices.ContainsFunc(payload.Checks, func(c EndingCheck) bool { return exactOfferedCheck(c.CheckID) }) {
		if err := l.readStore(ctx, func(r *store.Reader) error {
			prior, err := offeredCheckEpisodes(r, candidate)
			for _, check := range payload.Checks {
				if e, ok := prior[check.CheckID]; ok && e.runID != candidate.RunID {
					checkRecoveryExhausted = true
				}
			}
			return err
		}); err != nil {
			return err
		}
		if checkRecoveryExhausted {
			repeated = false // exact-check exhaustion owns this transition, not the generic repeat ladder
			payload.Reason = "check-repair-unproved"
			payload.WorkerSession = nil
			payload.Detail += "\nThe exact check remains unproved after its repair return; inspect the recovery episode before retrying."
		}
	}

	at := l.cfg.Now().UTC()
	var splitCall *item.SplitCall
	if step == RefusalVerifyNotDone {
		size, err := l.measureCandidateSize(ctx, candidate)
		if err != nil {
			payload.CandidateSizeError = err.Error()
		} else {
			payload.CandidateSize = &size
		}
		db, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return err
		}
		err = db.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			payload.VerdictComparison, err = compareWithPreviousRefusal(r, candidate.ItemID, candidate.RunID, payload.VerifyFeedback, payload.CandidateSize)
			return err
		})
		db.Close()
		if err != nil {
			return err
		}
		splitCall, err = l.verifierSplitCall(ctx, candidate, payload.CandidateSize, refusalFailureKeys(computeRefusalCauses(payload)), at)
		if err != nil {
			return err
		}
		if escalation.Precedence(splitCall != nil, signalA != nil, false) == escalation.SignalB {
			// Signal B outranks Signal A and the repeated-finding hold: one seat is
			// chosen, so neither of the others routes on this refusal.
			signalA, repeatedFinding = nil, ""
		}
		if splitCall != nil || signalA != nil {
			// Pin the refused candidate head (even when VerifyReplan is true)
			// and leave WorkerSession nil so abandon releases the lane cleanly.
			if err := l.pinCandidateHead(ctx, candidate); err != nil {
				return err
			}
			if signalA != nil {
				signalA.BaseSHA = candidate.BaseSHA
				signalA.HeadSHA = candidate.HeadSHA
				signalA.CandidateRef = pinRef(candidate.RunID)
			}
		} else if !candidate.VerifyReplan {
			// The next run is the writer step on the checked candidate. A declarative
			// check may name an arbitrary workflow writer; otherwise retain the
			// evaluator's existing build-return selection.
			if err := l.pinCandidateHead(ctx, candidate); err != nil {
				return err
			}
			if candidate.WorkerSession != nil {
				payload.WorkerSession = candidate.WorkerSession
			} else {
				var err error
				payload.WorkerSession, err = l.verifyBuildSession(ctx, candidate)
				if err != nil {
					return err
				}
			}
		}
	} else if step == RefusalGate && !repeated && !checkRecoveryExhausted && candidate.BlockConflict == nil && !candidate.RestartOnTip && candidate.HeadSHA != "" {
		// A gate refusal measures the candidate too; a verifier-accepted head never splits.
		if size, err := l.measureCandidateSize(ctx, candidate); err == nil {
			payload.CandidateSize = &size
			if splitCall, err = l.verifierSplitCall(ctx, candidate, &size, refusalFailureKeys(computeRefusalCauses(payload)), at); err != nil {
				return err
			}
		}
		if splitCall != nil {
			if err := l.pinCandidateHead(ctx, candidate); err != nil {
				return err
			}
			// Leave no worker session so abandon releases the lane cleanly.
			payload.WorkerSession = nil
		}
	}
	payload.RefusalCauses = computeRefusalCauses(payload)
	if len(candidate.SplitSignals) > 0 {
		payload.SplitSignals = append([]string(nil), candidate.SplitSignals...)
	}
	if err := l.annotateRefusalAttempts(ctx, candidate, &payload); err != nil {
		return err
	}
	l.attachRepairedChecks(ctx, &payload)
	l.attachMechanicReadings(ctx, &payload)
	evidence := l.readRefusalEvidence(candidate.RunID, payload)
	var landingAnswer *landingAnswerPublication
	var refusalBody any = payload
	if writerRunID := judgeWriterRun(candidate); writerRunID != "" && writerRunID != candidate.RunID {
		refusalBody = struct {
			refusalPayload
			WriterRunID string `json:"writer_run_id"`
		}{refusalPayload: payload, WriterRunID: writerRunID}
	}
	if err := appendJudgmentThen(ctx, l.cfg.Store, RefusalKind, "run", candidate.RunID, refusalBody, at, func(tx *store.Tx) error {
		if counted, err := recordPilotCandidateRejection(tx, candidate, payload); counted || err != nil {
			return err
		}
		if signalA != nil {
			return appendEffectOn(tx, verifyRepeatedUnfixedKind, "item", candidate.ItemID, *signalA, at)
		}
		if repeatedFinding != "" {
			return l.recordItemFaultTx(tx, l.verifyRepeatHold(candidate, repeatedFinding))
		}
		if step == RefusalGate {
			if err := l.recordOfferedCheckRecovery(tx, candidate, payload.Checks, checkRecoveryExhausted, at); err != nil {
				return err
			}
		}
		if repeated {
			return nil
		}
		if splitCall != nil {
			if _, err := item.RecordSplitCall(ctx, tx, *splitCall); err != nil {
				return err
			}
		}
		var err error
		landingAnswer, err = l.answerLandingRefusal(tx, candidate, payload, evidence, at)
		return err
	}); err != nil {
		return err
	}
	if err := publishLandingAnswer(landingAnswer); err != nil {
		return err
	}
	if step == RefusalFence && drainmodel.ShouldEscalateNoSplitFence(candidate.PieceScope != nil || candidate.ReadOnlyEscape != nil, candidate.RefusalDetail) {
		return l.escalateNoSplitFence(ctx, candidate)
	}
	return nil
}

// refusalDispatchReason names why the refused run was dispatched, from the candidate's
// own fields: a split-call assessment, a conflict answer, a rewrite call, a filing read, a
// trunk fix, or otherwise an ordinary build.
func refusalDispatchReason(candidate Candidate) string {
	switch {
	case candidate.SplitCall != nil:
		return "split-call assessment"
	case candidate.BlockConflict != nil:
		return "conflict answer"
	case candidate.RewriteCall != nil:
		return "rewrite call"
	case candidate.FilingRead:
		return "filing read"
	case candidate.TrunkFixer != nil:
		return "trunk fix"
	default:
		return "build"
	}
}

func (l *Loop) annotateRefusalAttempts(ctx context.Context, candidate Candidate, payload *refusalPayload) error {
	payload.ConsecutiveRefusalAttempts = 1
	payload.Seat = candidate.Seat
	payload.DispatchReason = refusalDispatchReason(candidate)
	payload.Attempt = drainmodel.AttemptFromRunID(candidate.ItemID, candidate.RunID)
	if candidate.Request != nil {
		if candidate.Request.Attempt > 0 {
			payload.Attempt = candidate.Request.Attempt
		}
		payload.PostLandingAttempt = candidate.Request.PostLandingAttempt
	}
	if payload.PostLandingAttempt == 0 && candidate.SplitCall == nil {
		payload.PostLandingAttempt = payload.Attempt
	}
	if candidate.SplitCall != nil || l.cfg.Store == "" {
		return nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	defer s.Close()
	var kind, raw string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT kind, payload FROM events
			WHERE json_valid(payload) AND json_extract(payload,'$.item_id')=?
			AND kind IN (?, 'land.landing', 'drain.operator-hold', 'drain.obstacle-hold', 'drain.item-fault')
			ORDER BY seq DESC LIMIT 1`, candidate.ItemID, RefusalKind).Scan(&kind, &raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if kind != RefusalKind {
		return nil
	}
	var previous refusalPayload
	if err := json.Unmarshal([]byte(raw), &previous); err != nil {
		return err
	}
	same := previous.Step == payload.Step &&
		previous.Evidence == payload.Evidence &&
		previous.Detail == payload.Detail &&
		previous.Seat == payload.Seat &&
		previous.DispatchReason == payload.DispatchReason
	if same && previous.Attempt == payload.Attempt && previous.ConsecutiveRefusalAttempts > 0 {
		payload.ConsecutiveRefusalAttempts = previous.ConsecutiveRefusalAttempts
	} else if same {
		payload.ConsecutiveRefusalAttempts = previous.ConsecutiveRefusalAttempts + 1
		if payload.ConsecutiveRefusalAttempts == 1 {
			payload.ConsecutiveRefusalAttempts = 2
		}
	}
	return nil
}

// gateRefusalDetail records the same gate evidence that is returned to the worker, without
// discarding a diagnostic supplied by the caller. The step log contains the gate's stderr
// tail; check output, when the gate started checks, lives in the sibling logs directory.
func gateRefusalDetail(runDir, detail string, checks []EndingCheck) string {
	var summary string
	if len(checks) != 0 {
		var ids []string
		for _, check := range checks {
			found := false
			for _, failing := range check.Failing {
				if failing.ID != "" {
					ids = append(ids, failing.ID)
					found = true
				}
			}
			if !found {
				ids = append(ids, check.CheckID)
			}
		}
		answer := strings.TrimPrefix(failureSummary(checks), failureHeading+"\n")
		summary = "failing checks: " + strings.Join(ids, ", ") + "\n" + strings.TrimSpace(answer)
	} else {
		verdict := false
		for _, name := range []string{GateFastVerdictFile, GateVerdictRecord} {
			body, err := os.ReadFile(filepath.Join(runDir, name))
			if err != nil {
				continue
			}
			var record struct {
				Payload struct {
					Result  string `json:"result"`
					Verdict string `json:"verdict"`
				} `json:"payload"`
			}
			if json.Unmarshal(body, &record) == nil && (record.Payload.Result != "" || record.Payload.Verdict != "") {
				verdict = true
				break
			}
		}
		if verdict {
			summary = "the gate produced no usable failure verdict (the record names no failing check)"
		} else {
			summary = "the gate produced no verdict (or no readable verdict)"
		}
		summary += fmt.Sprintf("; gate step log: %s; check logs, if any: %s", filepath.Join(runDir, StepsFile), filepath.Join(runDir, "logs"))
	}
	if strings.TrimSpace(detail) == "" {
		return summary
	}
	return detail + "\n" + summary
}

// recordGateStarted appends one `gate.started` event when the drain starts a candidate's gate.
func (s *ProcessSteps) recordGateStarted(ctx context.Context, candidate Candidate) error {
	return storelog.RecordGateStarted(ctx, s.Store, s.Now, gateStartedPayload{
		ItemID:  candidate.ItemID,
		RunID:   candidate.RunID,
		LaneID:  candidate.LaneID,
		BaseSHA: candidate.BaseSHA,
	})
}

// recordGateStopped appends one `gate.stopped` event when a started gate ends without a verdict.
func (s *ProcessSteps) recordGateStopped(ctx context.Context, candidate Candidate, reason string) {
	storelog.RecordGateStopped(ctx, s.Store, s.Now, gateStoppedPayload{
		ItemID:  candidate.ItemID,
		RunID:   candidate.RunID,
		LaneID:  candidate.LaneID,
		BaseSHA: candidate.BaseSHA,
		Reason:  reason,
	})
}

// recordGateJudgment appends the gate step's plan and verdict events, in that order: the plan
// the gate computed and then the verdict it answered, each carrying its own record's fields
// plus what the loop observed of the step.
//
// The verdict's transaction is also the spans' transaction. `gate.spans.json` is the gate's
// measurement of its own checks, and the rows that land in `gate_spans` are inserted beside
// the verdict event rather than after it: a verdict recorded with no spans and a spans set
// recorded with no verdict are both a record that disagrees with itself. A spans file that is
// missing or unparseable is not a gate failure — the verdict is the judgment, and the row
// insert degrades to zero rows with `spans_state` saying which of the two happened.
func (s *ProcessSteps) recordGateJudgment(ctx context.Context, candidate Candidate, judgment gateStepJudgment) (err error) {
	defer func() {
		if err != nil {
			err = &gateJudgmentRecordError{Err: err}
		}
	}()
	if s.Root == "" {
		return nil
	}
	at := s.Now().UTC()
	obs := storelog.GateStepObservation{
		TickID: judgment.TickID, Run: judgment.Run, Outcome: judgment.Outcome,
		Program: judgment.Program, ExitCode: judgment.ExitCode, DurationMS: judgment.DurationMS,
	}
	planPayload, err := storelog.GateJudgmentPayload(s.Root, GatePlanKind, obs, GatePlanRecord)
	if err != nil {
		return err
	}
	if err := appendJudgment(ctx, s.Store, GatePlanKind, "run", candidate.RunID, planPayload, at); err != nil {
		return err
	}
	verdictPayload, err := storelog.GateJudgmentPayload(s.Root, GateVerdictKind, obs, GateVerdictRecord)
	if err != nil {
		return err
	}
	verdictID := payloadString(verdictPayload, "verdict_id")
	epoch, err := s.gateJudgmentEpoch(ctx, candidate.RunID)
	if err != nil {
		return err
	}
	spans, spansState := readGateSpans(s.Root, candidate.RunID, verdictID, candidate.TickID)
	executionID := verdictID
	if epoch > 0 {
		executionID = fmt.Sprintf("%s/after-%d", verdictID, epoch)
		for i := range spans {
			spans[i].SpanID = gateSpanID(executionID, spans[i].CheckID)
			spans[i].ParentSpanID = gateParentSpanID(executionID)
		}
	}
	verdictPayload, err = withPayloadField(verdictPayload, "gate_execution_id", executionID)
	if err != nil {
		return err
	}
	verdictPayload, err = withPayloadField(verdictPayload, "spans_state", spansState)
	if err != nil {
		return err
	}
	if err := appendJudgmentWithSpans(ctx, s.Store, GateVerdictKind, "run", candidate.RunID,
		verdictPayload, at, spans, judgment.FirstStallHold); err != nil {
		return err
	}
	if s.Store != "" {
		if spansState != GateSpansRead {
			_ = recordSideDutyEvent(ctx, s.Store, at, "gate-spans",
				fmt.Sprintf("gate spans %s for run %s (verdict %s)", spansState, candidate.RunID, verdictID), true)
		} else {
			_ = recordSideDutyEvent(ctx, s.Store, at, "gate-spans", "", false)
		}
		var parsed struct {
			Checks []struct {
				CheckID         string `json:"check_id"`
				OutputReadError string `json:"output_read_error"`
			} `json:"checks"`
		}
		if json.Unmarshal(verdictPayload, &parsed) == nil {
			var errs []string
			for _, c := range parsed.Checks {
				if c.OutputReadError != "" {
					errs = append(errs, c.CheckID+": "+c.OutputReadError)
				}
			}
			if len(errs) > 0 {
				_ = recordSideDutyEvent(ctx, s.Store, at, "watchdog-output", strings.Join(errs, "; "), true)
			} else if len(parsed.Checks) > 0 {
				_ = recordSideDutyEvent(ctx, s.Store, at, "watchdog-output", "", false)
			}
		}
	}
	return nil
}

// appendJudgmentWithSpans appends one judgment event and inserts its gate spans in the
// same transaction.
func appendJudgmentWithSpans(ctx context.Context, storePath, kind, objectType, objectID string, payload any, at time.Time, spans []gateSpanRow, firstStall *gateStallHold) error {
	return storelog.WriteJudgmentTx(ctx, storePath, kind, objectType, objectID, payload, at, func(tx *store.Tx, seen int) error {
		if seen == 0 && firstStall != nil {
			if err := recordGateStallHold(tx, *firstStall, at); err != nil {
				return err
			}
		}
		for _, span := range spans {
			if _, err := tx.Exec(
				`INSERT INTO gate_spans (span_id, trace_id, parent_span_id, verdict_id, run_id,
				   tick_id, check_id, kind, label, status, start_unix_nano, end_unix_nano,
				   waited_ms_json, attributes_json)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				 ON CONFLICT(span_id) DO UPDATE SET
				   trace_id = excluded.trace_id, parent_span_id = excluded.parent_span_id,
				   verdict_id = excluded.verdict_id, run_id = excluded.run_id,
				   tick_id = excluded.tick_id, kind = excluded.kind, label = excluded.label,
				   status = excluded.status, start_unix_nano = excluded.start_unix_nano,
				   end_unix_nano = excluded.end_unix_nano,
				   waited_ms_json = excluded.waited_ms_json,
				   attributes_json = excluded.attributes_json`,
				span.SpanID, span.TraceID, span.ParentSpanID, span.VerdictID, span.RunID,
				span.TickID, span.CheckID, span.Kind, span.Label, span.Status,
				span.StartUnixNano, span.EndUnixNano, span.WaitedMSJSON, span.AttributesJSON,
			); err != nil {
				return Internalf("recording the gate span %s for %s: %v", span.CheckID, objectID, err)
			}
		}
		return nil
	})
}

// runRefs answers the decisions' runs in decision order, which is the order the loop's own
// stop detail names them.
func runRefs(decisions []Decision) []runRef {
	refs := make([]runRef, 0, len(decisions))
	for _, decision := range decisions {
		if decision.RunRequest == nil {
			continue
		}
		refs = append(refs, runRef{RunID: decision.RunRequest.RunID, ItemID: decision.ItemID, LaneID: decision.LaneID})
	}
	return refs
}

// keptCandidateFixerAttachedPayload is the run-scoped `drain.fixer-attached` payload
// recorded after `gate.finishJudgment()` when a kept candidate is held behind a
// `fixer-main-*` trunk fixer.
type keptCandidateFixerAttachedPayload struct {
	ItemID        string   `json:"item_id"`
	RunID         string   `json:"run_id"`
	LaneID        string   `json:"lane_id"`
	FixerItem     string   `json:"fixer_item"`
	RedSHA        string   `json:"red_sha"`
	FailingChecks []string `json:"failing_checks"`
	KeptCandidate bool     `json:"kept_candidate"`
}

func (l *Loop) recordKeptCandidateFixerAttached(ctx context.Context, candidate Candidate, hold trunkFixerHold) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return Incompatiblef("%v", err)
	}
	defer s.Close()
	checks := hold.FailingChecks
	if checks == nil {
		checks = []string{}
	}
	payload := keptCandidateFixerAttachedPayload{
		ItemID:        candidate.ItemID,
		RunID:         candidate.RunID,
		LaneID:        candidate.LaneID,
		FixerItem:     hold.FixerID,
		RedSHA:        hold.RedSHA,
		FailingChecks: checks,
		KeptCandidate: true,
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var afterGateSeq int64
		if err := tx.QueryRow(
			`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind IN (?, ?) AND object_type = 'run' AND object_id = ?`,
			GateVerdictKind, LegacyGateVerdictKind, candidate.RunID,
		).Scan(&afterGateSeq); err != nil {
			return err
		}
		var seen int
		if err := tx.QueryRow(
			`SELECT count(*) FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? AND seq > ? AND json_extract(payload, '$.kept_candidate') = 1`,
			FixerAttachedKind, candidate.RunID, afterGateSeq,
		).Scan(&seen); err != nil {
			return err
		}
		if seen > 0 {
			return nil
		}
		return appendEffect(tx, FixerAttachedKind, candidate.RunID, payload, l.cfg.Now().UTC())
	})
}
func (s *ProcessSteps) gateJudgmentEpoch(ctx context.Context, runID string) (int64, error) {
	st, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	var seq int64
	err = st.ReadTx(ctx, func(r *store.Reader) error { var err error; seq, err = gateJudgmentEpoch(r, runID); return err })
	return seq, err
}
