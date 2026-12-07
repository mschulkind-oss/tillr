package drain

import (
	"context"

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
		return l.answerBlock(ctx, candidate)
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
