package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/redcap"
	"github.com/mschulkind-oss/tillr/store"
)

func (l *Loop) holdRedCap(ctx context.Context, c Candidate, cap *redcap.Hold) error {
	if cap == nil {
		return Internalf("red-cap refusal for %s carries no bound or fixer evidence", c.ItemID)
	}
	if err := l.pinCandidateHead(ctx, c); err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	deferredBy := capDeferredBy(cap)
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "red-cap"); err != nil {
			return err
		}
		if err := appendEffect(tx, redCapHeldKind, c.RunID, redCapHold{Root: l.cfg.Root, Store: l.cfg.Store, Candidate: c, Cap: *cap}, at); err != nil {
			return err
		}
		d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: c.Request, Seat: c.Seat, From: "candidate", Action: ActionHold, Reason: cap.Reason(), DeferredBy: deferredBy, PassID: c.TickID}
		identifyDecision(&d)
		return recordDirtyDecision(tx, d, at)
	})
	if err != nil {
		return err
	}
	l.reportf("loop: holding %s (%s)\n", c.ItemID, cap.Reason())
	return errRedCapHeld
}
