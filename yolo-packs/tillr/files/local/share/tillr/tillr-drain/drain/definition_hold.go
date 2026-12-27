package drain

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A definition-sync-failed hold says the trunk's document could not be applied to its
// item. It is a condition of the trunk and the store, so it ends when they change so that
// the document applies: the mover is whoever corrects the definition on the trunk (or, for
// a reverted landing, the withdrawal of its verdicts), and the next document sync, which
// every trunk move and every loop start runs, observes the correction. No one clears it by
// hand, and nothing is retried on a clock or counted.
//
//   - A held landed design answer (its conflict still awaiting the design run that landed
//     and was examined) is recorded again from the trunk's document. When it applies, the
//     conflict is answered for the build seat and the hold is cleared in the same
//     transaction; when it does not, the hold stands with the new detail.
//   - A hold the whole-document sync wrote (no run) is cleared once a whole sync applies
//     that item's block without a frozen definition or a finding.

// settleDefinitionHolds applies the rule above after a whole-document sync.
func (l *Loop) settleDefinitionHolds(ctx context.Context, outcome SyncOutcome) error {
	if outcome.Skipped != "" {
		return nil
	}
	type heldAnswer struct {
		fault     ItemFault
		candidate Candidate
	}
	var answers []heldAnswer
	var superseded []ItemFault
	if err := l.readStore(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		var conflicts map[string]item.Conflict
		for _, f := range faults {
			if f.Reason == ReasonDefinitionSyncFailed {
				if conflicts, err = l.readConflictsCached(r); err != nil {
					return err
				}
				break
			}
		}
		for _, f := range faults {
			if f.Reason != ReasonDefinitionSyncFailed {
				continue
			}
			c, hasConflict := conflicts[f.ItemID]
			if hasConflict && c.Status == "awaiting" && c.DesignRunID != "" {
				head, landed, err := examinedLanding(r, f.ItemID, c.DesignRunID)
				if err != nil {
					return err
				}
				if landed {
					conflict := c
					answers = append(answers, heldAnswer{f, Candidate{ItemID: f.ItemID, RunID: c.DesignRunID, LaneID: f.LaneID, HeadSHA: head, BlockConflict: &conflict}})
					continue
				}
			}
			_, failing := outcome.ItemFaults[f.ItemID]
			// A run-bound check exists to make the still-awaiting landed answer apply again.
			// Once the conflict moved on (for example, its referenced question was answered),
			// a clean whole-document sync supersedes that old check without replaying the run.
			conflictMovedOn := hasConflict && c.Status != "awaiting"
			if !failing && (f.RunID == "" || conflictMovedOn) {
				superseded = append(superseded, f)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	sort.Slice(answers, func(i, j int) bool { return answers[i].fault.ItemID < answers[j].fault.ItemID })
	for _, a := range answers {
		fault := a.fault
		err := l.recordBlockAnswerThen(ctx, a.candidate, func(tx *store.Tx) error {
			return clearCurrentFault(tx, fault, l.cfg.Now().UTC())
		})
		var held *answerDefinitionError
		switch {
		case errors.As(err, &held):
			if err := l.holdItemFault(ctx, a.candidate, ReasonDefinitionSyncFailed, held.detail); err != nil {
				return err
			}
		case asItemTerminal(err) != nil:
			// A finished item's answer is its terminal settlement, which the pass records.
		case err != nil:
			return err
		default:
			l.reportf("loop: %s: landed design answer %s now applies; conflict %s answered for the build seat\n", a.candidate.ItemID, a.candidate.RunID, a.candidate.BlockConflict.ConflictID)
		}
	}
	if len(superseded) == 0 {
		return nil
	}
	sort.Slice(superseded, func(i, j int) bool { return superseded[i].ItemID < superseded[j].ItemID })
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, f := range superseded {
			if err := clearCurrentFault(tx, f, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, f := range superseded {
		l.reportf("loop: %s: its block now syncs; definition-sync-failed hold %d cleared\n", f.ItemID, f.Seq)
	}
	return nil
}

func isAnswerDefinitionSettleDetail(detail string) bool {
	// Pre-fix owner-question settlements for a companion-plan task failed with this.
	if strings.Contains(detail, "no document block exists for ") {
		return true
	}
	// Pre-fix settlements refused a placement beside a source tied with an unread item;
	// the narrowed sync now places it, so the settlement re-runs.
	if strings.Contains(detail, "narrowed sync cannot place item ") && strings.Contains(detail, " left no key gap") {
		return true
	}
	return strings.Contains(detail, "landed conflict answer ") &&
		(strings.Contains(detail, " does not declare item ") || strings.Contains(detail, " could not sync its definition: "))
}

// releaseAnswerDefinitionSettleFaults clears pre-fix settle-failed holds written when a
// landed conflict answer could not sync its definition (for example, a companion-plan
// item whose answer was synced without companion-plan support or held before
// holdSettleFailure mapped answerDefinitionError to definition-sync-failed). Clearing
// the hold lets pending examinations re-settle or answers re-apply without operator action.
func (l *Loop) releaseAnswerDefinitionSettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []ItemFault
	var pendingAnswers []struct {
		fault     ItemFault
		candidate Candidate
	}
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		var candidates []ItemFault
		for _, f := range faults {
			if f.Reason == ReasonSettleFailed && isAnswerDefinitionSettleDetail(f.Detail) {
				candidates = append(candidates, f)
			}
		}
		if len(candidates) == 0 {
			return nil
		}
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		conflicts, err := l.readConflictsCached(tx.Reader())
		if err != nil {
			return err
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].ItemID < candidates[j].ItemID })
		for _, f := range candidates {
			if w := works[f.ItemID]; w != nil && !w.Done && !w.LaneReleased {
				if err := clearItemFault(tx, f, at); err != nil {
					return err
				}
				cleared = append(cleared, f)
				continue
			}
			if c, ok := conflicts[f.ItemID]; ok && c.Status == "awaiting" && c.DesignRunID != "" {
				head, landed, err := examinedLanding(tx.Reader(), f.ItemID, c.DesignRunID)
				if err != nil {
					return err
				}
				if landed {
					conflict := c
					pendingAnswers = append(pendingAnswers, struct {
						fault     ItemFault
						candidate Candidate
					}{
						fault:     f,
						candidate: Candidate{ItemID: f.ItemID, RunID: c.DesignRunID, LaneID: f.LaneID, HeadSHA: head, BlockConflict: &conflict},
					})
					continue
				}
			}
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			cleared = append(cleared, f)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, f := range cleared {
		l.reportf("loop: cleared %s hold on %s: landed conflict answer now re-settles\n", f.Reason, f.ItemID)
	}
	for _, a := range pendingAnswers {
		fault := a.fault
		err := l.recordBlockAnswerThen(ctx, a.candidate, func(tx *store.Tx) error {
			return clearCurrentFault(tx, fault, l.cfg.Now().UTC())
		})
		var held *answerDefinitionError
		switch {
		case errors.As(err, &held):
			if err := l.holdItemFault(ctx, a.candidate, ReasonDefinitionSyncFailed, held.detail); err != nil {
				return err
			}
		case asItemTerminal(err) != nil:
		case err != nil:
			return err
		default:
			l.reportf("loop: %s: landed design answer %s now applies; conflict %s answered for the build seat\n", a.candidate.ItemID, a.candidate.RunID, a.candidate.BlockConflict.ConflictID)
		}
	}
	return nil
}

// releaseSplitStatementSettleFaults clears pre-fix settle-failed holds written when a filed
// request's conflict-answer split statement was refused by the store after landing (D-WBE7).
// A hold is released only when the item's awaiting conflict still names a saved n1 split
// statement that the store refuses now, with the same reason the hold records. The conflict is
// then raised back to design with that reason, and the examination closes after the clear so
// the landed candidate is not published again. Every other settle-failed hold is left as it is.
var releaseSplitStatementSettleFaultsScan func()

func (l *Loop) releaseSplitStatementSettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	if releaseSplitStatementSettleFaultsScan != nil {
		releaseSplitStatementSettleFaultsScan()
	}
	type heldSplit struct {
		fault    ItemFault
		conflict item.Conflict
		runID    string
		stmtRun  string
	}
	var held []heldSplit
	if err := l.readStore(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(faults))
		for id, f := range faults {
			if f.Reason == ReasonSettleFailed && (strings.HasPrefix(f.Detail, ActionJudge+": ") || strings.HasPrefix(f.Detail, ActionSettle+": ")) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return nil
		}
		conflicts, err := l.readConflictsCached(r)
		if err != nil {
			return err
		}
		pending := make([]heldSplit, 0, len(ids))
		for _, id := range ids {
			f := faults[id]
			c, ok := conflicts[f.ItemID]
			if !ok || c.Status != "awaiting" || c.QuestionRef != "" || c.TriageVersion != "" || c.BodyRef != "" {
				continue
			}
			runID := f.RunID
			if runID == "" {
				runID = c.DesignRunID
			}
			if runID == "" {
				continue
			}
			pending = append(pending, heldSplit{fault: f, conflict: c, runID: runID})
		}
		if len(pending) == 0 {
			return nil
		}
		_, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		for _, h := range pending {
			stmtRun, err := orphanedAnswerRunID(r, h.fault.ItemID, h.runID, byRun[h.runID])
			if err != nil {
				return err
			}
			h.stmtRun = stmtRun
			held = append(held, h)
		}
		sort.Slice(held, func(i, j int) bool { return held[i].fault.ItemID < held[j].fault.ItemID })
		return nil
	}); err != nil {
		return err
	}
	at := l.cfg.Now().UTC()
	for _, h := range held {
		f := h.fault
		amendRaw, splitRaw := l.readRewriteAnswerFiles(f.LaneID, h.stmtRun)
		ans := parseRewriteDesignAnswer(amendRaw, splitRaw, "")
		if ans.Kind != amendmentSettleSplit {
			continue
		}
		valErr := validateObstacleSplit(ctx, l.cfg.Store, f.ItemID, ans.Raw, at)
		if valErr == nil {
			continue
		}
		if !isStatementRejection(valErr) {
			return valErr
		}
		if f.Detail != ActionJudge+": "+valErr.Error() && f.Detail != ActionSettle+": "+valErr.Error() {
			continue
		}
		if err := l.ensureRunReleased(ctx, releaseRunRequest{ItemID: f.ItemID, RunID: h.runID, NodeID: "check", LaneID: f.LaneID}); err != nil {
			if isRunReleaseFailed(err) {
				continue
			}
			return err
		}
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return err
		}
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			if err := refuseTerminalItem(tx.Reader(), f.ItemID, ActionSettle); err != nil {
				return err
			}
			faults, err := ReadItemFaults(tx.Reader())
			if err != nil {
				return err
			}
			cur, ok := faults[f.ItemID]
			if !ok || cur.Reason != ReasonSettleFailed || cur.Detail != f.Detail {
				return nil
			}
			conflicts, err := l.readConflictsCached(tx.Reader())
			if err != nil {
				return err
			}
			c, ok := conflicts[f.ItemID]
			if !ok || c.Status != "awaiting" || c.ConflictID != h.conflict.ConflictID {
				return nil
			}
			if _, err := refuseObstacleStatement(ctx, tx, c, h.stmtRun, "split statement", valErr.Error(), at); err != nil {
				return err
			}
			if err := clearItemFault(tx, cur, at); err != nil {
				return err
			}
			if cur.RunID != "" {
				// Appended after the clear, so recoverClearedSettleFaultCandidates does not
				// re-publish the candidate of an examination that already settled.
				if err := appendEffect(tx, examinationDoneKind, cur.RunID, struct{}{}, at); err != nil {
					return err
				}
			}
			return closeStaleExaminationTx(tx, f.LaneID, h.runID, at)
		})
		s.Close()
		if err != nil {
			return err
		}
		l.reportf("loop: cleared settle-failed hold on %s: split statement %s is refused, conflict %s is raised to design\n", f.ItemID, h.stmtRun, h.conflict.ConflictID)
	}
	return nil
}
