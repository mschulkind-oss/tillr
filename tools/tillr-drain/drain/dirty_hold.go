package drain

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func (l *Loop) holdDirty(ctx context.Context, c Candidate, paths []string) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	hold := dirtyHold{Root: l.cfg.Root, Candidate: c}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, "trunk-path-dirty"); err != nil {
			return err
		}
		if err := appendEffect(tx, dirtyHeldKind, c.RunID, hold, at); err != nil {
			return err
		}
		d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, RunRequest: c.Request, Seat: c.Seat, From: "candidate", Action: ActionHold, Reason: dirtyReason(paths), PassID: c.TickID}
		identifyDecision(&d)
		return recordDirtyDecision(tx, d, at)
	})
	if err != nil {
		return err
	}
	l.reportf("loop: holding %s (%s); commit, restore, or change your edit on %s; the landing proceeds as soon as it no longer conflicts\n", c.ItemID, dirtyReason(paths), strings.Join(paths, ", "))
	return errDirtyHeld
}

// latestHoldMatches reports whether the latest dispatch for itemID is already an
// ActionHold with the exact same reason, along with its dispatched_at timestamp.
func latestHoldMatches(r *store.Reader, itemID, reason string) (bool, int64, error) {
	var action, prevReason string
	var latest int64
	err := r.QueryRow(`SELECT action,reason,dispatched_at FROM dispatches WHERE item_id=? ORDER BY dispatched_at DESC,decision_id DESC LIMIT 1`, itemID).Scan(&action, &prevReason, &latest)
	if err == sql.ErrNoRows {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	return action == ActionHold && prevReason == reason, latest, nil
}

// Store a new decision only when the wait changes, including a return to a
// previously seen path set. Ordinary stable decision IDs would deduplicate that
// return and leave the face showing the intervening wait forever.
func recordDirtyDecision(tx *store.Tx, d Decision, at time.Time) error {
	if err := requireHold(tx.Reader(), d.Reason); err != nil {
		return err
	}
	same, latest, err := latestHoldMatches(tx.Reader(), d.ItemID, d.Reason)
	if err != nil {
		return err
	}
	if same {
		return nil
	}
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id=?`, d.ItemID).Scan(&count); err != nil {
		return err
	}
	d.DecisionID += fmt.Sprintf("-wait-%d", count)
	if at.UnixMilli() <= latest {
		at = time.UnixMilli(latest + 1).UTC()
	}
	return recordPassDecision(tx, d, at)
}
