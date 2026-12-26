package drain

import (
	"context"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// designBlockRevision is the revision of the item's block the design seat is given now:
// the digest of the block's body on the trunk. An ending is settled right after its run,
// so this is the block the next design run would be given; the item's stored run inputs
// are not used, because a blocked item's design dispatch records none. A block that cannot
// be read leaves the ending keyed by its conflict alone.
func (l *Loop) designBlockRevision(ctx context.Context, c item.Conflict) string {
	file, _, _ := strings.Cut(c.BodyRef, "#")
	if file == "" {
		return ""
	}
	raw, err := l.git(ctx, l.cfg.Root, "show", l.trunkRef()+":"+file)
	if err != nil {
		return ""
	}
	return evidenceDigest(item.DefinitionBodyContent(c.BodyRef, c.ItemID, []byte(raw)), "")
}

// routeDesignRepeat moves a conflict to whale (if active) else owner on an identical
// repeat: the conflict names the latest design run, so `tillr drain retry --run` accepts
// it, and the mark records the repeat in place of a re-raise.
func (l *Loop) routeDesignRepeat(ctx context.Context, c *item.Conflict, mark *designUnanswered, earlier string) {
	var reports reportBuffer
	l.routeDesignRepeatTo(ctx, c, mark, earlier, &reports)
	l.flushReports(reports)
}

// routeDesignRepeatTo routes as routeDesignRepeat does, but buffers its report line in
// reports so a caller inside a WriteTx callback emits it only after the commit.
func (l *Loop) routeDesignRepeatTo(ctx context.Context, c *item.Conflict, mark *designUnanswered, earlier string, reports *reportBuffer) {
	c.Text += "\n\n" + designRepeatQuestion(*c, *mark, earlier)
	if err := l.routeEscalation(ctx, c, false); err != nil {
		route := escalation.RouteEscalation(escalation.Input{})
		c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
	}
	c.DesignRunID = mark.RunID
	mark.Reraised, mark.Repeat, mark.RepeatOf = false, true, earlier
	reports.addf("loop: %s conflict %s goes to %s: design run %s ended exactly as design run %s did\n", c.ItemID, c.ConflictID, c.WaitingOn, mark.RunID, earlier)
}

// itemSpendText answers the item's total reported spend for a circuit-breaker hold. A
// store that cannot report it says so rather than failing the routing.
func (l *Loop) itemSpendText(ctx context.Context, itemID string) string {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "unavailable"
	}
	defer r.Close()
	var out string
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		out = itemSpendTextOf(tx, itemID)
		return nil
	})
	if err != nil {
		return "unavailable"
	}
	return out
}

// itemSpendTextOf formats an item's total reported spend from an open read.
func itemSpendTextOf(tx *store.Reader, itemID string) string {
	spends, err := runhistory.ReadItemSpends(tx, []string{itemID})
	if err != nil {
		return "unavailable"
	}
	sp := spends[itemID]
	if sp == nil || (sp.Tokens == nil && sp.CostUSD == nil) {
		return "not reported"
	}
	out := fmt.Sprintf("%d runs", sp.Runs)
	if sp.CostUSD != nil {
		out += fmt.Sprintf(", $%.2f", *sp.CostUSD)
	}
	if sp.Tokens != nil {
		out += fmt.Sprintf(", %d tokens", *sp.Tokens)
	}
	return out
}

// routeDesignCycleCeiling moves a conflict to the whale (if active) else owner when its
// reraise allowance is spent, in place of another design run. spend is the item's spend text.
func (l *Loop) routeDesignCycleCeiling(ctx context.Context, c *item.Conflict, mark *designUnanswered, spent int, spend string) {
	var reports reportBuffer
	l.routeDesignCycleCeilingTo(ctx, c, mark, spent, spend, &reports)
	l.flushReports(reports)
}

// routeDesignCycleCeilingTo routes as routeDesignCycleCeiling does, but buffers its report
// line in reports so a caller inside a WriteTx callback emits it only after the commit.
func (l *Loop) routeDesignCycleCeilingTo(ctx context.Context, c *item.Conflict, mark *designUnanswered, spent int, spend string, reports *reportBuffer) {
	c.Text += "\n\n" + designCycleCeilingQuestion(*c, *mark, spent, spend)
	if err := l.routeEscalation(ctx, c, false); err != nil {
		route := escalation.RouteEscalation(escalation.Input{})
		c.Status, c.WaitingOn, c.Mover = route.Status, route.WaitingOn, route.Mover
	}
	c.DesignRunID = mark.RunID
	mark.Reraised = false
	mark.CycleCeiling = true
	reports.addf("loop: %s conflict %s goes to %s: circuit breaker after %d design launches (design run %s)\n", c.ItemID, c.ConflictID, c.WaitingOn, spent, mark.RunID)
}

// readItemDesignMarks reads an item's design records in a read transaction, outside the
// write lock the routing then takes.
func (l *Loop) readItemDesignMarks(ctx context.Context, itemID string) ([]designUnanswered, error) {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []designUnanswered
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		marks, err := readDesignUnanswered(tx)
		out = itemDesignMarks(marks, itemID)
		return err
	})
	return out, err
}

// saveDesignEnding records a conflict the design seat's ending moves, and the ending's
// drain.design-unanswered record, in one transaction.
func (l *Loop) saveDesignEnding(ctx context.Context, c item.Conflict, mark designUnanswered) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "blocked-report"); err != nil {
			return err
		}
		hasLanded, err := obstacles.HasLanded(tx.Reader(), c.ItemID)
		if err != nil {
			return err
		}
		if hasLanded {
			c.Text = obstacles.StripCloseRemedy(c.Text)
		}
		at := l.cfg.Now().UTC()
		if err := item.RecordConflict(tx, c, at); err != nil {
			return err
		}
		return appendEffect(tx, designUnansweredKind, mark.RunID, mark, at)
	})
}

// conflictAnswerInputDigest answers the input digest of an answer run of c, staged on base,
// with feedback the ending key ("" when none). It reads the store once, outside any write lock.
func (l *Loop) conflictAnswerInputDigest(ctx context.Context, c item.Conflict, base, feedback string) (string, error) {
	block := l.designBlockRevision(ctx, c)
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer r.Close()
	var digest string
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		digest, err = conflictAnswerDigestOf(tx, c, block, base, feedback)
		return err
	})
	return digest, err
}

// settleDesignStatement routes a design run's ending that would otherwise go back to the
// design seat (raise): the design seat again, or the owner on an identical repeat.
// base is the staged base the ended run answered on.
func (l *Loop) settleDesignStatement(ctx context.Context, c item.Conflict, runID, base, cause, outcome string, raise func(*item.Conflict)) error {
	block := l.designBlockRevision(ctx, c)
	mark := designUnanswered{ConflictID: c.ConflictID, ItemID: c.ItemID, RunID: runID, Outcome: outcome, Changes: []string{}, Reraised: true}
	mark.Cause, mark.Key = designEndingKey(designEndingFacts{Step: cause, ConflictID: c.ConflictID, Block: block, RunID: runID})
	digest, err := l.conflictAnswerInputDigest(ctx, c, base, mark.Key)
	if err != nil {
		return err
	}
	mark.InputDigest = digest
	marks, err := l.readItemDesignMarks(ctx, c.ItemID)
	if err != nil {
		return err
	}
	earlier, repeat := designRepeatOf(marks, mark)
	if !repeat {
		earlier, repeat = designDigestRepeatOf(append(conflictDesignMarks(marks, c.ConflictID), mark), c.ItemID)
	}
	if repeat {
		l.routeDesignRepeat(ctx, &c, &mark, earlier)
	} else {
		raise(&c)
	}
	return l.saveDesignEnding(ctx, c, mark)
}
