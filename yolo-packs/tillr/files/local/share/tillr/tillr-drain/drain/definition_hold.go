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
				if conflicts, err = item.ReadConflicts(r); err != nil {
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
		conflicts, err := item.ReadConflicts(tx.Reader())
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
