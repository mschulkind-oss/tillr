package drain

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// LandAlreadyOnTrunk is the lander's refusal for a change the trunk already carries
// (tillr-land's `already-on-trunk`): the squash reproduced the tip's own tree, so nothing
// moved and no commit was written.
const LandAlreadyOnTrunk = land.ReasonAlreadyOnTrunk

// StateResolvedElsewhere is the item state for work whose change reached the trunk by
// another route. It is one of the item model's finished states in the store’s definition, so the
// item stops blocking its dependents and is not planned again.
const StateResolvedElsewhere = "resolved-elsewhere"

// settleAlreadyOnTrunk is landing principle 10 on the dispatch side: work whose change is
// already on the trunk exits the queue on that finding, never waits for a person. The
// lander found the whole change already there — the owner committed the candidate's
// content (as a dirty-path hold advises), applied it by hand, or this run's own landing
// lost both its receipt and its marker. The gate passed, so the verdict is recorded; the
// item did not land through this candidate, so it is resolved elsewhere rather than
// landed. The caller then marks the work examined and releases the lane, as after a
// landing, and the lander has already pinned the head.
func (l *Loop) settleAlreadyOnTrunk(ctx context.Context, candidate Candidate) error {
	// A hand landing that put the change there may already have moved the item to a
	// terminal state; it keeps that state, and no second verdict is recorded.
	if err := l.checkItemTerminal(ctx, candidate.ItemID, "already-on-trunk"); err != nil {
		return err
	}
	l.reportf("loop: %s is already on the trunk (%s): resolving it elsewhere\n", candidate.ItemID, candidate.HeadSHA)
	if candidate.BlockConflict != nil {
		if err := l.answerBlock(ctx, candidate); err != nil {
			return err
		}
		return l.clearSupersededPostGateConflictForCandidate(ctx, candidate, "", false)
	}
	if err := l.clearSupersededPostGateConflictForCandidate(ctx, candidate, "", false); err != nil {
		return err
	}
	if err := l.cfg.Steps.Verdict(ctx, candidate, VerdictPassed); err != nil {
		return err
	}
	// The state write rereads the item in its own transaction (resolveElsewhere), so a
	// hand landing that commits after the check above is never overwritten.
	return l.resolveElsewhere(ctx, candidate)
}

func (l *Loop) itemKindLifecycle(ctx context.Context, itemID, kind string) (definition.Definition, definition.Lifecycle, bool, error) {
	if l.cfg.Store == "" {
		d := defaultDefinition()
		lc, ok := d.LifecycleFor(kind)
		return d, lc, ok, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return definition.Definition{}, definition.Lifecycle{}, false, err
	}
	defer s.Close()
	var def definition.Definition
	var resolvedKind = kind
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rec, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		def = rec.Parsed
		if resolvedKind == "" && itemID != "" {
			_, k, readErr := readItemStateAndKind(r, itemID)
			if readErr == nil {
				resolvedKind = k
			}
		}
		return nil
	}); err != nil {
		return definition.Definition{}, definition.Lifecycle{}, false, err
	}
	lc, ok := def.LifecycleFor(resolvedKind)
	return def, lc, ok, nil
}

func (l *Loop) resolveKindElsewhere(ctx context.Context, candidate Candidate) error {
	if err := l.checkItemTerminal(ctx, candidate.ItemID, StateResolvedElsewhere); err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), candidate.ItemID, StateResolvedElsewhere); err != nil {
			return err
		}
		via := "commit:" + candidate.BaseSHA
		if candidate.BaseSHA == "" {
			via = "item:" + candidate.ItemID
		}
		if _, err := item.SetStateWithReceipt(ctx, tx, candidate.ItemID, StateResolvedElsewhere, l.cfg.Now().UTC(), item.MoveReceipt{
			ResolvesVia: via, Reason: "resolved without repository diff", By: Utility,
		}); err != nil {
			return err
		}
		return endItemUnfinishedRunsInTx(ctx, tx, candidate.ItemID, candidate.RunID, l.cfg.Now().UTC())
	})
}

// preflightTrunkBeforeDispatch runs a cheap read-only trunk/doc-status preflight before
// staging a worktree or spawning a worker on a non-fixer item. Returning proceed=false
// means the item is already terminal or its target document/companion plan is already
// settled on trunk (and has been transitioned to resolved-elsewhere), so no worker runs.
func (l *Loop) preflightTrunkBeforeDispatch(ctx context.Context, d Decision, baseSHA string) (bool, error) {
	if d.ItemID == "" || l.cfg.Store == "" || l.nonLanding || evaluatorNode(d) {
		return true, nil
	}
	if d.BlockConflict != nil || d.SplitCall != nil || d.RewriteCall != nil || d.FilingRead || len(d.LeftUndone) > 0 {
		return true, nil
	}
	var (
		finished     bool
		kind         string
		intakeSource string
		seat         string
		designDoc    string
		bodyRef      string
	)
	if err := l.readStore(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		var state string
		if err := r.QueryRow(
			`SELECT state, COALESCE(kind, ''), COALESCE(intake_source, ''), COALESCE(seat, ''), COALESCE(design_doc, ''), COALESCE(body_ref, '')
			   FROM items WHERE item_id = ?`,
			d.ItemID,
		).Scan(&state, &kind, &intakeSource, &seat, &designDoc, &bodyRef); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				finished = true
				return nil
			}
			return err
		}
		if finishedState(declared.Parsed, state) {
			finished = true
		}
		return nil
	}); err != nil {
		return false, err
	}
	if finished {
		return false, nil
	}
	if l.cfg.Root == "" {
		return true, nil
	}
	nodeID := ""
	if d.RunRequest != nil {
		nodeID = d.RunRequest.NodeID
	}
	if seat == "" {
		seat = d.Seat
	}
	if kind == "" {
		kind = d.Kind
	}
	if intakeSource == "" {
		intakeSource = d.IntakeSource
	}
	readDoc := func(relPath string) (string, bool) {
		if baseSHA != "" {
			if out, err := l.git(ctx, l.cfg.Root, "show", baseSHA+":"+relPath); err == nil {
				return out, true
			}
		}
		raw, err := os.ReadFile(filepath.Join(l.cfg.Root, filepath.FromSlash(relPath)))
		if err != nil {
			return "", false
		}
		return string(raw), true
	}
	outcome := docintake.EvaluateTrunkPreflight(docintake.TrunkPreflightInput{
		ItemID:           d.ItemID,
		Kind:             kind,
		IntakeSource:     intakeSource,
		Seat:             seat,
		NodeID:           nodeID,
		DesignDoc:        designDoc,
		BodyRef:          bodyRef,
		IsComment:        item.IsCommentItem(d.ItemID),
		HasBlockConflict: d.BlockConflict != nil,
	}, readDoc)
	if !outcome.Resolved {
		return true, nil
	}
	l.reportf("loop: pre-dispatch trunk preflight resolved %s (%s): resolving it elsewhere\n", d.ItemID, outcome.Reason)
	runID := ""
	if d.RunRequest != nil {
		runID = d.RunRequest.RunID
	}
	if err := l.resolvePreflightElsewhere(ctx, d.ItemID, runID, baseSHA, outcome.Reason); err != nil {
		var termErr *itemTerminalError
		if errors.As(err, &termErr) {
			return false, nil
		}
		return false, err
	}
	return false, nil
}

func (l *Loop) resolvePreflightElsewhere(ctx context.Context, itemID, runID, baseSHA, reason string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), itemID, StateResolvedElsewhere); err != nil {
			return err
		}
		via := "commit:" + baseSHA
		if baseSHA == "" {
			via = "item:" + itemID
		}
		at := l.cfg.Now().UTC()
		_, err := item.SetStateWithReceipt(ctx, tx, itemID, StateResolvedElsewhere, at, item.MoveReceipt{
			ResolvesVia: via,
			Reason:      "pre-dispatch trunk preflight: " + reason,
			By:          Utility,
		})
		if rejection, ok := item.RejectionOf(err); ok && rejection.Rule == "already-landed" {
			// The item already has a current final landed receipt, so it is landed, not resolved
			// elsewhere. A plain landed move would also demand every criterion done and fail the
			// stage while one is open; the receipt-backed finish is the declared in-queue -> landed
			// path (as reconcileLandedItems uses) and writes no criterion verdict.
			err = finishPreflightWithFinalReceipt(ctx, tx, itemID, reason, at, err)
		}
		if err != nil {
			return err
		}
		return endItemUnfinishedRunsInTx(ctx, tx, itemID, runID, l.cfg.Now().UTC())
	})
}

// finishPreflightWithFinalReceipt moves an item that already has a current final landed
// receipt to landed, citing that receipt's trunk commit. It returns refusal unchanged when no
// usable receipt is found, so the caller reports the original already-landed rejection.
func finishPreflightWithFinalReceipt(ctx context.Context, tx *store.Tx, itemID, reason string, at time.Time, refusal error) error {
	landing, err := item.CurrentLanding(tx.Reader(), itemID)
	if err != nil {
		return err
	}
	if landing == nil || !isHexSHA(landing.TrunkAfter) {
		return refusal
	}
	receiptReason := "pre-dispatch trunk preflight: " + reason
	if landing.LandingID != "" {
		receiptReason += " " + landing.LandingID
	}
	_, err = item.SetStateWithReceipt(ctx, tx, itemID, StateLanded, at, item.MoveReceipt{
		FinishExistingLanding: true,
		By:                    Utility,
		Reason:                receiptReason,
		ResolvesVia:           "commit:" + landing.TrunkAfter,
	})
	return err
}

// candidateDiffEmpty reports whether baseSHA..headSHA changes no path. Identical commits
// are empty by definition; any Git error is returned so the caller records a fault rather
// than treating an unreadable diff as a no-op.
func (l *Loop) candidateDiffEmpty(ctx context.Context, dir, baseSHA, headSHA string) (bool, error) {
	if headSHA == baseSHA {
		return true, nil
	}
	out, err := l.git(ctx, dir, "diff", "--no-renames", "--name-only", baseSHA, headSHA)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "", nil
}

// readOnlyCandidateSeat reports whether the candidate's seat is read-only by policy, so an
// empty diff is its ordinary outcome (a scout answers in its report, not in a commit).
func (l *Loop) readOnlyCandidateSeat(seat string) bool {
	if seat == "scout" {
		return true
	}
	return l.cfg.Policy != nil && seat != "" && slices.Contains(l.cfg.Policy.ReadOnlySeats, seat)
}

// emptyDiffExempt lists the candidates whose empty diff is a legitimate outcome and is
// settled by their own path rather than refused as a no-op.
func (l *Loop) emptyDiffExempt(ctx context.Context, c Candidate) (bool, error) {
	if c.NoChange != nil || item.IsCommentItem(c.ItemID) || IsRevertItem(c.ItemID) || l.readOnlyCandidateSeat(c.Seat) {
		return true, nil
	}
	_, lc, hasLC, err := l.itemKindLifecycle(ctx, c.ItemID, c.Kind)
	if err != nil {
		return false, err
	}
	return hasLC && lc.AllowsResolvedElsewhere, nil
}

// workerCandidate returns the candidate with the head the worker actually produced, so a
// fence or diff check judges the commit the builder wrote rather than a rebased replay.
func workerCandidate(c Candidate) Candidate {
	worker := c
	if c.WorkerHeadSHA != "" {
		worker.HeadSHA = c.WorkerHeadSHA
	}
	return worker
}

// refuseEmptyCandidateDiff is the pre-judge fast-fail (D-BRF4): an empty diff is refused
// mechanically before any judge or gate session is dispatched. handled reports that the
// candidate was settled here and the caller must return without advancing.
func (l *Loop) refuseEmptyCandidateDiff(ctx context.Context, c Candidate, result *LoopResult) (handled bool, err error) {
	exempt, err := l.emptyDiffExempt(ctx, c)
	if err != nil {
		return true, err
	}
	if exempt {
		return false, nil
	}
	worker := workerCandidate(c)
	empty, err := l.candidateDiffEmpty(ctx, worker.Worktree, worker.BaseSHA, worker.HeadSHA)
	if err != nil {
		return true, l.candidateFault(ctx, c, err.Error())
	}
	if !empty {
		return false, nil
	}
	if c.RebasedFromHead != "" {
		return true, l.settleAlreadyOnTrunk(ctx, c)
	}
	l.reportf("loop: refusing %s before the judge: empty diff against base %s\n", c.ItemID, shortSHA(worker.BaseSHA))
	if c.RefusalDetail == "" {
		c.RefusalDetail = "empty diff against base " + shortSHA(worker.BaseSHA)
	}
	if err := l.refuse(ctx, c, result, RefusalNoOp); err != nil {
		return true, err
	}
	return true, nil
}

// refuseOutOfFenceCandidate is the pre-judge fence fast-fail (D-BRF4): a candidate that
// changes a path outside its scope, or leaves its worktree dirty, is refused before the
// judge or a gate session is dispatched. handled reports that the caller must return.
func (l *Loop) refuseOutOfFenceCandidate(ctx context.Context, c Candidate, result *LoopResult) (bool, error) {
	escape, err := l.fenceViolation(ctx, workerCandidate(c))
	if err != nil {
		return true, err
	}
	if escape == "" {
		return false, nil
	}
	l.reportf("loop: refusing %s before the judge: %s\n", c.ItemID, escape)
	if c.RefusalDetail == "" {
		c.RefusalDetail = escape
	}
	if err := l.refuse(ctx, c, result, RefusalFence); err != nil {
		return true, err
	}
	return true, nil
}

// settleBoundaryCandidate is the writing-boundary fast-fail (D-BRF4, seam 1) for a node whose
// next stage is read-only: the cumulative fence and the empty-diff refusal run before any
// verify, judge or check stage. handled reports that the node was refused and the caller must
// return without advancing.
func (l *Loop) settleBoundaryCandidate(ctx context.Context, d Decision, c Candidate, result *LoopResult) (bool, error) {
	handled, err := l.refuseOutOfFenceCandidate(ctx, c, result)
	if err != nil || !handled {
		if err != nil || c.Worktree == "" {
			return handled, err
		}
		handled, err = l.refuseEmptyCandidateDiff(ctx, c, result)
		if err != nil || !handled {
			return handled, err
		}
	}
	if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
		return true, err
	}
	if stop := l.abandon(ctx, d.LaneID, c.RunID, c.HeadSHA, c.RefusalDetail); stop != "" {
		return true, retainedAfter(d.LaneID, stop)
	}
	return true, l.markExamined(ctx, d)
}
